package backup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path"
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
	BundleID  string   `json:"bundleId"`
	BackupDir string   `json:"backupDir"`
	Manifest  Manifest `json:"manifest"`
}

// ValidateBundleID enforces a strict single-segment bundle identifier with no separators or traversal.
func ValidateBundleID(id string) error {
	if id == "" || len(id) > 128 {
		return domain.ValidationError("INVALID_BUNDLE_ID", "bundleId must be 1..128 safe characters")
	}
	if id == "." || id == ".." || strings.Contains(id, "..") {
		return domain.ValidationError("INVALID_BUNDLE_ID", "bundleId must not contain path traversal")
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.'
		if !ok {
			return domain.ValidationError("INVALID_BUNDLE_ID", "bundleId contains disallowed characters")
		}
	}
	return nil
}

// validateRelativeBundlePath ensures a manifest file entry is strictly relative, normalized,
// non-absolute, free of "..", backslashes, or drive prefixes.
func validateRelativeBundlePath(rel string) (string, error) {
	if rel == "" || strings.ContainsRune(rel, '\\') || strings.ContainsRune(rel, 0) {
		return "", fmt.Errorf("invalid manifest path")
	}
	if strings.HasPrefix(rel, "/") || strings.Contains(rel, ":") {
		return "", fmt.Errorf("absolute or drive-qualified manifest path rejected")
	}
	cleaned := path.Clean(rel)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.Contains(cleaned, "/../") {
		return "", fmt.Errorf("path traversal in manifest rejected")
	}
	return cleaned, nil
}

// CreateBackup performs an atomic, WAL-safe backup:
// 1. VACUUM INTO a temporary SQLite file
// 2. Runs PRAGMA integrity_check and PRAGMA foreign_key_check on the temporary file
// 3. Copies optional receipts & config files using streaming SHA-256 checksums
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

	dbHash, err := streamFileSHA256(tempDBPath)
	if err != nil {
		return Result{}, fmt.Errorf("hash backup db: %w", err)
	}

	manifest := Manifest{
		SchemaVersion:  "1.0",
		CreatedAtUTC:   ts.Format(time.RFC3339Nano),
		DatabaseFile:   "openportfolio.sqlite",
		DatabaseSHA256: dbHash,
		IntegrityCheck: "ok",
		ForeignKeyRows: 0,
	}

	// 3. Copy optional original receipts and configuration files with streaming SHA-256 hashes.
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

	// Keep live WAL file bounded after backup and log any busy state.
	if res, err := store.CheckpointTruncateResult(ctx); err != nil {
		slog.Warn("post-backup wal checkpoint failed", "errorType", fmt.Sprintf("%T", err))
	} else if res.Busy != 0 {
		slog.Warn("post-backup wal checkpoint incomplete", "busy", res.Busy, "logFrames", res.LogFrames)
	}

	return Result{
		BundleID:  bundleName,
		BackupDir: finalDir,
		Manifest:  manifest,
	}, nil
}

// VerifyBackupInRoot strictly resolves bundleID inside backupRootDir using OS-level os.OpenRoot,
// rejecting absolute paths, traversal, symlinks/reparse points, and path swaps (K29).
func VerifyBackupInRoot(ctx context.Context, backupRootDir, bundleID string) (Manifest, error) {
	if strings.TrimSpace(backupRootDir) == "" {
		return Manifest{}, domain.ValidationError("BACKUP_DIR_NOT_CONFIGURED", "backup root directory is not configured")
	}
	if err := ValidateBundleID(bundleID); err != nil {
		return Manifest{}, err
	}
	absRoot, err := filepath.Abs(backupRootDir)
	if err != nil {
		return Manifest{}, domain.ValidationError("BACKUP_INVALID", "backup root cannot be resolved")
	}
	root, err := os.OpenRoot(absRoot)
	if err != nil {
		return Manifest{}, domain.NotFoundError("BACKUP_NOT_FOUND", "backup root is unavailable")
	}
	defer root.Close()

	info, err := root.Lstat(bundleID)
	if err != nil {
		return Manifest{}, domain.NotFoundError("BACKUP_NOT_FOUND", "backup bundle not found")
	}
	if info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
		return Manifest{}, domain.ValidationError("INVALID_BUNDLE_ID", "backup bundle must be a regular directory inside backup root")
	}

	bundleRoot, err := root.OpenRoot(bundleID)
	if err != nil {
		return Manifest{}, domain.ValidationError("BACKUP_INVALID", "unable to open backup bundle safely")
	}
	defer bundleRoot.Close()

	absBundleDir := filepath.Join(absRoot, bundleID)
	return verifyBundleRoot(ctx, bundleRoot, absBundleDir)
}

// VerifyBackup validates a local backup directory (used by CLI) with full os.OpenRoot confinement,
// streaming SHA-256 verification of DB, receipts, and config files, plus SQLite integrity & FK checks.
func VerifyBackup(ctx context.Context, backupDir string) (Manifest, error) {
	if strings.TrimSpace(backupDir) == "" {
		return Manifest{}, fmt.Errorf("backup directory is required")
	}
	absDir, err := filepath.Abs(backupDir)
	if err != nil {
		return Manifest{}, fmt.Errorf("resolve backup dir: %w", err)
	}
	info, err := os.Lstat(absDir)
	if err != nil {
		return Manifest{}, fmt.Errorf("stat backup dir: %w", err)
	}
	if info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
		return Manifest{}, fmt.Errorf("backup path must be a regular directory")
	}
	bundleRoot, err := os.OpenRoot(absDir)
	if err != nil {
		return Manifest{}, fmt.Errorf("open backup bundle root: %w", err)
	}
	defer bundleRoot.Close()

	return verifyBundleRoot(ctx, bundleRoot, absDir)
}

func verifyBundleRoot(ctx context.Context, bundleRoot *os.Root, absBundleDir string) (Manifest, error) {
	manifestBytes, err := readRegularFileFromRoot(bundleRoot, "manifest.json", 4<<20)
	if err != nil {
		return Manifest{}, fmt.Errorf("read manifest: %w", err)
	}
	var m Manifest
	if err := json.Unmarshal(manifestBytes, &m); err != nil {
		return Manifest{}, fmt.Errorf("parse manifest: %w", err)
	}

	dbFile, err := validateRelativeBundlePath(m.DatabaseFile)
	if err != nil || strings.Contains(dbFile, "/") {
		return Manifest{}, fmt.Errorf("invalid databaseFile in manifest")
	}

	actualHash, err := hashRegularFileFromRoot(bundleRoot, dbFile)
	if err != nil {
		return Manifest{}, fmt.Errorf("hash backup db: %w", err)
	}
	if actualHash != m.DatabaseSHA256 {
		return Manifest{}, fmt.Errorf("database checksum mismatch")
	}

	// SQLite driver requires a path string; dbFile is verified as a single-segment non-symlink inside absBundleDir.
	if err := verifySQLiteFile(ctx, filepath.Join(absBundleDir, dbFile)); err != nil {
		return Manifest{}, err
	}

	for rel, expected := range m.ReceiptFiles {
		cleanRel, err := validateRelativeBundlePath(rel)
		if err != nil {
			return Manifest{}, fmt.Errorf("invalid receipt path in manifest: %w", err)
		}
		actual, err := hashRegularFileFromRoot(bundleRoot, path.Join("receipts", cleanRel))
		if err != nil {
			return Manifest{}, fmt.Errorf("verify receipt entry: %w", err)
		}
		if actual != expected {
			return Manifest{}, fmt.Errorf("receipt checksum mismatch")
		}
	}

	for rel, expected := range m.ConfigFiles {
		cleanRel, err := validateRelativeBundlePath(rel)
		if err != nil {
			return Manifest{}, fmt.Errorf("invalid config path in manifest: %w", err)
		}
		actual, err := hashRegularFileFromRoot(bundleRoot, path.Join("config", cleanRel))
		if err != nil {
			return Manifest{}, fmt.Errorf("verify config entry: %w", err)
		}
		if actual != expected {
			return Manifest{}, fmt.Errorf("config checksum mismatch")
		}
	}

	return m, nil
}

func readRegularFileFromRoot(root *os.Root, rel string, maxBytes int64) ([]byte, error) {
	info, err := root.Lstat(rel)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("entry is not a regular file")
	}
	f, err := root.Open(rel)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("file exceeds maximum allowed size")
	}
	return data, nil
}

func hashRegularFileFromRoot(root *os.Root, rel string) (string, error) {
	info, err := root.Lstat(rel)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("entry is not a regular file")
	}
	f, err := root.Open(rel)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func streamFileSHA256(filePath string) (string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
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

	// Remove stale WAL/SHM/journal sidecar files before swapping DB file.
	_ = os.Remove(absTarget + "-wal")
	_ = os.Remove(absTarget + "-shm")
	_ = os.Remove(absTarget + "-journal")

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
	if err := verifySQLiteFile(ctx, absTarget); err != nil {
		if hadOld {
			_ = os.Remove(absTarget)
			_ = os.Rename(oldBackup, absTarget)
		}
		return Manifest{}, fmt.Errorf("post-restore verification failed: %w", err)
	}
	if hadOld {
		_ = os.Remove(oldBackup)
	}
	return manifest, nil
}

func verifySQLiteFile(ctx context.Context, dbPath string) error {
	uriPath := filepath.ToSlash(dbPath)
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
	err := filepath.WalkDir(srcDir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("symlink rejected in backup source")
		}
		rel, err := filepath.Rel(srcDir, p)
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dstDir, rel), 0o750)
		}
		dstPath := filepath.Join(dstDir, rel)
		hash, err := copyFileWithHash(p, dstPath)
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
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(out, h), in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return "", err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return "", err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(dst)
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
