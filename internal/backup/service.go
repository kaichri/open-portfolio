package backup

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/domain"
	_ "modernc.org/sqlite"
)

type Options struct {
	BackupRootDir string
	ReceiptsDir   string // Optional private receipts directory included in backup bundle
	ConfigFiles   []string
	Timestamp     time.Time
}

type Manifest struct {
	SchemaVersion  string            `json:"schemaVersion"`
	CreatedAtUTC   string            `json:"createdAtUtc"`
	DatabaseFile   string            `json:"databaseFile"`
	DatabaseSHA256 string            `json:"databaseSha256"`
	IntegrityCheck string            `json:"integrityCheck"`
	ForeignKeyRows int               `json:"foreignKeyRows"`
	ReceiptFiles   map[string]string `json:"receiptFiles,omitempty"` // relative path -> sha256
	ConfigFiles    map[string]string `json:"configFiles,omitempty"`  // filename -> sha256
}

type Result struct {
	BackupDir string   `json:"backupDir"`
	Manifest  Manifest `json:"manifest"`
}

// CreateBackup performs an atomic, WAL-safe backup:
// 1. VACUUM INTO a temporary SQLite file
// 2. Runs PRAGMA integrity_check and PRAGMA foreign_key_check on the temporary file
// 3. Copies optional receipts & config files and computes SHA-256 checksums
// 4. Atomically renames the verified staging bundle to the final published backup directory
// Previous valid backups remain untouched if any step fails.
func CreateBackup(ctx context.Context, store *db.Store, opts Options) (Result, error) {
	if strings.TrimSpace(opts.BackupRootDir) == "" {
		return Result{}, fmt.Errorf("backup root directory is required")
	}
	if err := os.MkdirAll(opts.BackupRootDir, 0o750); err != nil {
		return Result{}, fmt.Errorf("create backup root: %w", err)
	}

	ts := opts.Timestamp
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	bundleName := "openportfolio-backup-" + ts.Format("20060102T150405.000000000Z")
	finalDir := filepath.Join(opts.BackupRootDir, bundleName)
	stageDir, err := os.MkdirTemp(opts.BackupRootDir, ".staging-*")
	if err != nil {
		return Result{}, fmt.Errorf("create staging dir: %w", err)
	}
	// Clean up staging directory automatically unless atomic publish succeeds.
	published := false
	defer func() {
		if !published {
			_ = os.RemoveAll(stageDir)
		}
	}()

	tempDBPath := filepath.Join(stageDir, "openportfolio.sqlite")
	escapedPath := strings.ReplaceAll(filepath.ToSlash(tempDBPath), "'", "''")

	// 1. VACUUM INTO writes a consistent, compacted standalone SQLite file including current WAL state.
	if _, err := store.WriteDB().ExecContext(ctx, fmt.Sprintf("VACUUM INTO '%s'", escapedPath)); err != nil {
		return Result{}, fmt.Errorf("VACUUM INTO failed: %w", err)
	}

	// 2. Verify temporary SQLite file strictly BEFORE publication.
	if err := verifySQLiteFile(ctx, tempDBPath); err != nil {
		return Result{}, fmt.Errorf("backup verification failed: %w", err)
	}

	dbBytes, err := os.ReadFile(tempDBPath)
	if err != nil {
		return Result{}, fmt.Errorf("read backup db for checksum: %w", err)
	}
	dbHash := domain.SHA256Hex(dbBytes)

	manifest := Manifest{
		SchemaVersion:  "1.0",
		CreatedAtUTC:   ts.Format(time.RFC3339Nano),
		DatabaseFile:   "openportfolio.sqlite",
		DatabaseSHA256: dbHash,
		IntegrityCheck: "ok",
		ForeignKeyRows: 0,
	}

	// 3. Copy optional original receipts and configuration files with SHA-256 hashes.
	if opts.ReceiptsDir != "" {
		if st, err := os.Stat(opts.ReceiptsDir); err == nil && st.IsDir() {
			receiptHashes, err := copyDirWithHashes(opts.ReceiptsDir, filepath.Join(stageDir, "receipts"))
			if err != nil {
				return Result{}, fmt.Errorf("copy receipts: %w", err)
			}
			manifest.ReceiptFiles = receiptHashes
		}
	}
	if len(opts.ConfigFiles) > 0 {
		manifest.ConfigFiles = map[string]string{}
		cfgDestDir := filepath.Join(stageDir, "config")
		if err := os.MkdirAll(cfgDestDir, 0o750); err != nil {
			return Result{}, err
		}
		for _, cfg := range opts.ConfigFiles {
			if _, err := os.Stat(cfg); err != nil {
				continue
			}
			base := filepath.Base(cfg)
			hash, err := copyFileWithHash(cfg, filepath.Join(cfgDestDir, base))
			if err != nil {
				return Result{}, fmt.Errorf("copy config %s: %w", base, err)
			}
			manifest.ConfigFiles[base] = hash
		}
	}

	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return Result{}, err
	}
	if err := os.WriteFile(filepath.Join(stageDir, "manifest.json"), manifestBytes, 0o640); err != nil {
		return Result{}, fmt.Errorf("write manifest: %w", err)
	}
	if err := os.WriteFile(filepath.Join(stageDir, "SHA256SUMS"), []byte(fmt.Sprintf("%s  openportfolio.sqlite\n", dbHash)), 0o640); err != nil {
		return Result{}, fmt.Errorf("write SHA256SUMS: %w", err)
	}

	// 4. Atomic publish on the same filesystem.
	if err := os.Rename(stageDir, finalDir); err != nil {
		return Result{}, fmt.Errorf("atomic publish backup dir: %w", err)
	}
	published = true

	// Keep live WAL file bounded after backup.
	_ = store.CheckpointTruncate(ctx)

	return Result{
		BackupDir: finalDir,
		Manifest:  manifest,
	}, nil
}

// VerifyBackup validates manifest, SHA-256 checksums, SQLite PRAGMA integrity_check, and PRAGMA foreign_key_check.
func VerifyBackup(ctx context.Context, backupDir string) (Manifest, error) {
	manifestBytes, err := os.ReadFile(filepath.Join(backupDir, "manifest.json"))
	if err != nil {
		return Manifest{}, fmt.Errorf("read manifest: %w", err)
	}
	var m Manifest
	if err := json.Unmarshal(manifestBytes, &m); err != nil {
		return Manifest{}, fmt.Errorf("parse manifest: %w", err)
	}

	dbPath := filepath.Join(backupDir, m.DatabaseFile)
	raw, err := os.ReadFile(dbPath)
	if err != nil {
		return Manifest{}, fmt.Errorf("read backup db: %w", err)
	}
	actualHash := domain.SHA256Hex(raw)
	if actualHash != m.DatabaseSHA256 {
		return Manifest{}, fmt.Errorf("database checksum mismatch: expected %s, got %s", m.DatabaseSHA256, actualHash)
	}

	if err := verifySQLiteFile(ctx, dbPath); err != nil {
		return Manifest{}, err
	}

	for rel, expected := range m.ReceiptFiles {
		b, err := os.ReadFile(filepath.Join(backupDir, "receipts", filepath.FromSlash(rel)))
		if err != nil {
			return Manifest{}, fmt.Errorf("read backed up receipt %s: %w", rel, err)
		}
		if domain.SHA256Hex(b) != expected {
			return Manifest{}, fmt.Errorf("receipt checksum mismatch for %s", rel)
		}
	}
	return m, nil
}

// RestoreBackup verifies a backup bundle strictly first, then restores it atomically to targetDBPath.
func RestoreBackup(ctx context.Context, backupDir, targetDBPath string) (Manifest, error) {
	manifest, err := VerifyBackup(ctx, backupDir)
	if err != nil {
		return Manifest{}, fmt.Errorf("refusing restore of invalid backup: %w", err)
	}

	absTarget, err := filepath.Abs(targetDBPath)
	if err != nil {
		return Manifest{}, err
	}
	if err := os.MkdirAll(filepath.Dir(absTarget), 0o750); err != nil {
		return Manifest{}, err
	}

	srcDB := filepath.Join(backupDir, manifest.DatabaseFile)
	tempTarget := absTarget + ".restore-tmp"
	if _, err := copyFileWithHash(srcDB, tempTarget); err != nil {
		_ = os.Remove(tempTarget)
		return Manifest{}, fmt.Errorf("stage restore db: %w", err)
	}

	// Remove stale WAL/SHM sidecar files before swapping DB file.
	_ = os.Remove(absTarget + "-wal")
	_ = os.Remove(absTarget + "-shm")

	// Windows os.Rename fails if destination exists; backup existing file briefly if present.
	oldBackup := absTarget + ".pre-restore-old"
	hadOld := false
	if _, err := os.Stat(absTarget); err == nil {
		_ = os.Remove(oldBackup)
		if err := os.Rename(absTarget, oldBackup); err != nil {
			_ = os.Remove(tempTarget)
			return Manifest{}, fmt.Errorf("preserve prior target db: %w", err)
		}
		hadOld = true
	}

	if err := os.Rename(tempTarget, absTarget); err != nil {
		if hadOld {
			_ = os.Rename(oldBackup, absTarget)
		}
		_ = os.Remove(tempTarget)
		return Manifest{}, fmt.Errorf("swap restored db: %w", err)
	}
	if hadOld {
		_ = os.Remove(oldBackup)
	}

	if err := verifySQLiteFile(ctx, absTarget); err != nil {
		return Manifest{}, fmt.Errorf("post-restore verification failed: %w", err)
	}
	return manifest, nil
}

func verifySQLiteFile(ctx context.Context, path string) error {
	uriPath := filepath.ToSlash(path)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	u := url.URL{Scheme: "file", Path: uriPath}
	q := u.Query()
	q.Add("mode", "ro")
	q.Add("_pragma", "foreign_keys(1)")
	u.RawQuery = q.Encode()

	conn, err := sql.Open("sqlite", u.String())
	if err != nil {
		return fmt.Errorf("open verification db: %w", err)
	}
	defer conn.Close()

	var integrity string
	if err := conn.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil {
		return fmt.Errorf("PRAGMA integrity_check query failed: %w", err)
	}
	if !strings.EqualFold(integrity, "ok") {
		return fmt.Errorf("PRAGMA integrity_check failed: %s", integrity)
	}

	fkRows, err := conn.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return fmt.Errorf("PRAGMA foreign_key_check query failed: %w", err)
	}
	defer fkRows.Close()
	fkViolations := 0
	for fkRows.Next() {
		fkViolations++
	}
	if err := fkRows.Err(); err != nil {
		return err
	}
	if fkViolations > 0 {
		return fmt.Errorf("PRAGMA foreign_key_check reported %d violation(s)", fkViolations)
	}
	return nil
}

func copyDirWithHashes(srcDir, dstDir string) (map[string]string, error) {
	hashes := map[string]string{}
	err := filepath.WalkDir(srcDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dstDir, rel), 0o750)
		}
		dstPath := filepath.Join(dstDir, rel)
		hash, err := copyFileWithHash(path, dstPath)
		if err != nil {
			return err
		}
		hashes[filepath.ToSlash(rel)] = hash
		return nil
	})
	return hashes, err
}

func copyFileWithHash(src, dst string) (string, error) {
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return "", err
	}
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer in.Close()
	data, err := io.ReadAll(in)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(dst, data, 0o640); err != nil {
		return "", err
	}
	return domain.SHA256Hex(data), nil
}
