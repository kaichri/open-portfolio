package backup

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/domain"
	_ "modernc.org/sqlite"
)

// ErrSimulatedCrash may be returned by RestoreHooks/RecoveryHooks in crash-recovery tests
// to simulate abrupt termination without running in-process rollback.
var ErrSimulatedCrash = errors.New("simulated abrupt process crash during restore")

// RequiredExternalSecrets lists secrets intentionally excluded from backups.
var RequiredExternalSecrets = []string{
	"OPENPORTFOLIO_AUTH_TOKEN",
}

// Options configures CreateBackup.
// Zero-value safety (B-13): AllowIncompleteReceipts defaults to FALSE (STRICT fail-closed!).
// Every import_documents row MUST have its original receipt file unless AllowIncompleteReceipts is explicitly true.
// Advisory-Lock note (B-15): Callers must hold DataDirLock on the store's data directory for concurrent restore isolation.
type Options struct {
	BackupRootDir           string
	ReceiptsDir             string   // Original uploaded Flatex PDFs & Parqet/Coinbase CSVs
	ConfigFiles             []string // Explicit non-secret configuration files
	AllowIncompleteReceipts bool     // Default false = STRICT (fail-closed MISSING_ORIGINAL_RECEIPT); true = explicit opt-out
	ScratchDir              string   // Optional writable scratch directory for pre-publish verification
	Timestamp               time.Time
}

type Manifest struct {
	SchemaVersion           string            `json:"schemaVersion"`
	AppVersion              string            `json:"appVersion,omitempty"`
	CreatedAtUTC            string            `json:"createdAtUtc"`
	SQLiteVersion           string            `json:"sqliteVersion,omitempty"`
	MaxMigrationVersion     int               `json:"maxMigrationVersion,omitempty"`
	MigrationCount          int               `json:"migrationCount,omitempty"`
	InputRevision           int64             `json:"inputRevision,omitempty"`
	DatabaseFile            string            `json:"databaseFile"`
	DatabaseSHA256          string            `json:"databaseSha256"`
	DatabaseSizeBytes       int64             `json:"databaseSizeBytes,omitempty"`
	IntegrityCheck          string            `json:"integrityCheck"`
	ForeignKeyRows          int               `json:"foreignKeyRows"`
	LedgerEventCount        int               `json:"ledgerEventCount,omitempty"`
	ImportDocumentCount     int               `json:"importDocumentCount,omitempty"`
	ReceiptFileCount        int               `json:"receiptFileCount,omitempty"`
	ConfigFileCount         int               `json:"configFileCount,omitempty"`
	ReceiptFiles            map[string]string `json:"receiptFiles,omitempty"`
	ConfigFiles             map[string]string `json:"configFiles,omitempty"`
	DocumentReceipts        map[string]string `json:"documentReceipts,omitempty"`
	MissingReceiptCount     int               `json:"missingReceiptCount,omitempty"`
	MissingReceiptDocuments []string          `json:"missingReceiptDocuments,omitempty"`
	RequiredExternalSecrets []string          `json:"requiredExternalSecrets,omitempty"`
	BundleComplete          bool              `json:"bundleComplete"`
}

type Result struct {
	BundleID  string   `json:"bundleId"`
	BackupDir string   `json:"backupDir"`
	Manifest  Manifest `json:"manifest"`
}

// ValidateBundleID enforces a strict single-segment bundle identifier with no separators or traversal (K29).
func ValidateBundleID(id string) error {
	if id == "" || len(id) > 128 {
		return domain.ValidationError("INVALID_BUNDLE_ID", "bundleId must be 1..128 safe characters")
	}
	if id == "." || id == ".." || strings.Contains(id, "..") {
		return domain.ValidationError("INVALID_BUNDLE_ID", "bundleId must not contain path traversal")
	}
	if strings.HasPrefix(id, backupStagePrefix) || strings.HasPrefix(id, verifyScratchPrefix) {
		return domain.ValidationError("INVALID_BUNDLE_ID", "bundleId must not reference internal staging or scratch directories")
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

// validateConfigFileForBackup enforces K13 secret exclusion and fail-closed config checks.
func validateConfigFileForBackup(cfgPath string) error {
	if err := validateRawPathSegments(cfgPath, "configFile"); err != nil {
		return err
	}
	absCfg, err := filepath.Abs(cfgPath)
	if err != nil {
		return domain.ValidationError("INVALID_CONFIG_FILE", "cannot resolve config file path")
	}
	if err := validatePathChainSafe(filepath.Dir(absCfg), true, "INVALID_CONFIG_FILE"); err != nil {
		return err
	}
	unsafe, uErr := isReparseOrUnsafePath(absCfg)
	if uErr != nil {
		return domain.ValidationError("MISSING_CONFIG_FILE", fmt.Sprintf("configured backup file is missing or unreadable: %s", filepath.Base(cfgPath)))
	}
	info, err := os.Lstat(absCfg)
	if err != nil {
		return domain.ValidationError("MISSING_CONFIG_FILE", fmt.Sprintf("configured backup file is missing or unreadable: %s", filepath.Base(cfgPath)))
	}
	if unsafe || !isRegularSafeMode(info.Mode()) {
		return domain.ValidationError("INVALID_CONFIG_FILE", fmt.Sprintf("configured backup file must be a regular non-symlink file: %s", filepath.Base(cfgPath)))
	}
	base := filepath.Base(absCfg)
	if err := validatePathSegmentCommon(base, "configFile"); err != nil {
		return err
	}
	f, err := os.Open(absCfg)
	if err != nil {
		return err
	}
	defer f.Close()
	sample, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		return err
	}
	return validateConfigNameAndContentForBackup(base, sample)
}

// CreateBackup creates a Manifest 2.1, WAL-safe, Scratch-verified, atomically published backup bundle:
// 1. Pre-validates explicit config files (fail-closed on missing files, symlinks, duplicates, or secrets).
// 2. Under store.WithWriterLock: executes VACUUM INTO staging DB AND copies ReceiptsDir AND ConfigFiles consistently (B-15).
// 3. Runs Scratch-only SQLite verification (D-01, D-06), computes SHA-256, cross-checks ALL import_documents.
//    By default (AllowIncompleteReceipts == false), ANY missing original fails closed with MISSING_ORIGINAL_RECEIPT!
// 4. Writes manifest.json (schemaVersion 2.1) and SHA256SUMS INCLUDING manifest.json (B-10).
// 5. Recursive dir fsync + full VerifyBackup pre-publish check BEFORE atomic os.Rename publication.
func CreateBackup(ctx context.Context, store *db.Store, opts Options) (Result, error) {
	if strings.TrimSpace(opts.BackupRootDir) == "" {
		return Result{}, domain.ValidationError("BACKUP_DIR_NOT_CONFIGURED", "backup root directory is required")
	}
	var dbPath string
	if store != nil {
		dbPath = store.Path()
	}
	// B1 / M-03 / M-04 / M-05 / L-22: Validate backup root and all config paths through the central
	// TargetLayout policy (incl. config-dir containment and case-insensitive active names) BEFORE any MkdirAll or mutation.
	if strings.TrimSpace(dbPath) == "" {
		return Result{}, domain.ValidationError("INVALID_TARGET_PATH", "backup store path is required")
	}
	layout, err := resolveLayoutForBackupCreate(dbPath, opts.ReceiptsDir, opts.ConfigFiles)
	if err != nil {
		return Result{}, err
	}
	canonBackupRoot, _, err := ValidateBackupDirForLayout(layout, opts.BackupRootDir)
	if err != nil {
		return Result{}, err
	}
	if strings.TrimSpace(opts.ScratchDir) != "" {
		forbidden := []string{layout.ReceiptsPath(), layout.ConfigPath()}
		if strings.TrimSpace(opts.ReceiptsDir) != "" {
			forbidden = append(forbidden, opts.ReceiptsDir)
		}
		if _, sErr := ValidateScratchDir(opts.ScratchDir, forbidden...); sErr != nil {
			return Result{}, sErr
		}
	}
	seenCfgFolded := map[string]bool{}
	for _, cfg := range opts.ConfigFiles {
		if err := validateConfigFileForBackup(cfg); err != nil {
			return Result{}, err
		}
		absCfg, aErr := filepath.Abs(cfg)
		if aErr != nil {
			return Result{}, domain.ValidationError("INVALID_CONFIG_FILE", "cannot resolve config file path")
		}
		parentCanon, pErr := canonicalizeExistingOrParentDirWithCode(filepath.Dir(absCfg), "INVALID_CONFIG_FILE")
		if pErr != nil {
			return Result{}, pErr
		}
		canonCfg := filepath.Join(parentCanon, filepath.Base(absCfg))
		if sameCanonicalDirPath(canonCfg, canonBackupRoot) {
			return Result{}, domain.ValidationError("BACKUP_DIR_OVERLAPS_TARGET_LAYOUT", "backup root directory overlaps config file")
		}
		if _, cfgInsideBk := relPathIfInsideDir(canonCfg, canonBackupRoot); cfgInsideBk {
			return Result{}, domain.ValidationError("BACKUP_DIR_OVERLAPS_TARGET_LAYOUT", "backup root directory must not contain active config files")
		}
		folded := strings.ToLower(filepath.Base(cfg))
		if seenCfgFolded[folded] {
			return Result{}, domain.ValidationError("DUPLICATE_CONFIG_FILENAME", fmt.Sprintf("duplicate config filename %q", filepath.Base(cfg)))
		}
		seenCfgFolded[folded] = true
	}

	absBackupRoot, err := EnsureTargetDirSafe(canonBackupRoot)
	if err != nil {
		return Result{}, fmt.Errorf("prepare backup root: %w", err)
	}

	ts := opts.Timestamp
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	bundleName := "openportfolio-backup-" + ts.Format("20060102T150405.000000000Z")
	finalDir := filepath.Join(absBackupRoot, bundleName)
	stageDir, err := os.MkdirTemp(absBackupRoot, backupStagePrefix+"*")
	if err != nil {
		return Result{}, fmt.Errorf("create staging dir: %w", err)
	}
	published := false
	defer func() {
		if !published {
			_ = os.RemoveAll(stageDir)
		}
	}()

	stageRoot, err := os.OpenRoot(stageDir)
	if err != nil {
		return Result{}, fmt.Errorf("open staging root: %w", err)
	}
	defer func() {
		if stageRoot != nil {
			_ = stageRoot.Close()
		}
	}()

	tempDBPath := filepath.Join(stageDir, defaultDBFilename)
	escapedPath := strings.ReplaceAll(filepath.ToSlash(tempDBPath), "'", "''")

	var receiptHashes map[string]string
	var configHashes map[string]string

	// 1. Capture SQLite VACUUM INTO snapshot, original receipts, AND config files consistently under writer lock (B-15).
	if err := store.WithWriterLock(ctx, func(writeDB *sql.DB) error {
		if _, err := writeDB.ExecContext(ctx, fmt.Sprintf("VACUUM INTO '%s'", escapedPath)); err != nil {
			return fmt.Errorf("VACUUM INTO failed: %w", err)
		}
		if opts.ReceiptsDir != "" {
			absRec, aErr := filepath.Abs(opts.ReceiptsDir)
			if aErr != nil {
				return domain.ValidationError("INVALID_RECEIPTS_DIR", "cannot resolve receipts dir")
			}
			st, statErr := os.Lstat(absRec)
			if statErr == nil {
				unsafe, uErr := isReparseOrUnsafePath(absRec)
				if uErr != nil || unsafe || !isDirSafeMode(st.Mode()) {
					return domain.ValidationError("INVALID_RECEIPTS_DIR", "receipts path must be a regular non-symlink directory")
				}
				recSrcRoot, rErr := os.OpenRoot(absRec)
				if rErr != nil {
					return fmt.Errorf("open receipts source root: %w", rErr)
				}
				defer recSrcRoot.Close()
				var copyErr error
				receiptHashes, copyErr = copyReceiptsForBackup(recSrcRoot, absRec, stageRoot, stageDir)
				if copyErr != nil {
					return fmt.Errorf("copy receipts: %w", copyErr)
				}
			} else if !errors.Is(statErr, os.ErrNotExist) {
				return fmt.Errorf("stat receipts dir: %w", statErr)
			}
		}
		if len(opts.ConfigFiles) > 0 {
			configHashes = map[string]string{}
			if err := stageRoot.Mkdir("config", 0o750); err != nil {
				return err
			}
			for _, cfg := range opts.ConfigFiles {
				absCfg, aErr := filepath.Abs(cfg)
				if aErr != nil {
					return aErr
				}
				srcParent, pErr := os.OpenRoot(filepath.Dir(absCfg))
				if pErr != nil {
					return pErr
				}
				base := filepath.Base(absCfg)
				h, cErr := copyFileExclusiveWithHash(srcParent, filepath.Dir(absCfg), base, stageRoot, stageDir, "config/"+base, 0o640, fsIOHooks{})
				_ = srcParent.Close()
				if cErr != nil {
					return fmt.Errorf("copy config %s: %w", base, cErr)
				}
				configHashes[base] = h
			}
		}
		return nil
	}); err != nil {
		return Result{}, err
	}

	// 2. Scratch-only SQLite verification of the VACUUM INTO snapshot (D-01, D-06, never opens staged DB in-place!).
	scratchParent, shouldCleanScratch, err := resolveVerifyScratchParent(opts.ScratchDir, stageDir)
	if err != nil {
		return Result{}, err
	}
	if shouldCleanScratch {
		defer func() { _ = os.RemoveAll(scratchParent) }()
	}
	sqRes := verifySQLiteOnScratch(ctx, stageRoot, stageDir, defaultDBFilename, scratchParent, false, fsIOHooks{})
	if sqRes.Health != SQLiteHealthHealthy {
		return Result{}, fmt.Errorf("backup verification failed (%s): %v", sqRes.Health, sqRes.Err)
	}
	insp := sqRes.Inspection

	dbStat, err := stageRoot.Lstat(defaultDBFilename)
	if err != nil {
		return Result{}, fmt.Errorf("stat backup db: %w", err)
	}
	dbHash := sqRes.DBHash

	// 3. Cross-check ALL import_documents rows against content-addressed receipts (by-hash/<sha[:2]>/<sha>).
	docReceipts := map[string]string{}
	var missingReceiptDocs []string
	for docID, docSHA := range insp.importDocuments {
		if !ValidateLowerHex64(docSHA) {
			missingReceiptDocs = append(missingReceiptDocs, docID)
			continue
		}
		rel := path.Join("by-hash", docSHA[:2], docSHA)
		if actualHash, ok := receiptHashes[rel]; ok {
			if actualHash != docSHA {
				return Result{}, fmt.Errorf("receipt hash mismatch for import document %s", docID)
			}
			docReceipts[docID] = rel
		} else {
			missingReceiptDocs = append(missingReceiptDocs, docID)
		}
	}
	sort.Strings(missingReceiptDocs)

	// B-13: STRICT by default (AllowIncompleteReceipts == false)!
	if len(missingReceiptDocs) > 0 && !opts.AllowIncompleteReceipts {
		return Result{}, domain.ValidationError("MISSING_ORIGINAL_RECEIPT",
			fmt.Sprintf("original receipt file missing for %d import document(s): %s", len(missingReceiptDocs), strings.Join(missingReceiptDocs, ", ")))
	}

	if len(receiptHashes) == 0 {
		receiptHashes = nil
		_ = stageRoot.RemoveAll("receipts")
	}
	if len(docReceipts) == 0 {
		docReceipts = nil
	}

	manifest := Manifest{
		SchemaVersion:           CurrentManifestSchemaVersion,
		AppVersion:              CurrentAppVersion,
		CreatedAtUTC:            ts.Format(time.RFC3339Nano),
		SQLiteVersion:           insp.sqliteVersion,
		MaxMigrationVersion:     insp.maxMigrationVersion,
		MigrationCount:          insp.migrationCount,
		InputRevision:           insp.inputRevision,
		DatabaseFile:            defaultDBFilename,
		DatabaseSHA256:          dbHash,
		DatabaseSizeBytes:       dbStat.Size(),
		IntegrityCheck:          "ok",
		ForeignKeyRows:          0,
		LedgerEventCount:        insp.ledgerEventCount,
		ImportDocumentCount:     len(insp.importDocuments),
		ReceiptFileCount:        len(receiptHashes),
		ConfigFileCount:         len(configHashes),
		ReceiptFiles:            receiptHashes,
		ConfigFiles:             configHashes,
		DocumentReceipts:        docReceipts,
		MissingReceiptCount:     len(missingReceiptDocs),
		MissingReceiptDocuments: missingReceiptDocs,
		RequiredExternalSecrets: append([]string{}, RequiredExternalSecrets...),
		BundleComplete:          len(missingReceiptDocs) == 0,
	}

	// 4. Write manifest.json first, compute its SHA-256, and include manifest.json in SHA256SUMS (B-10)!
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return Result{}, err
	}
	manifestHash := domain.SHA256Hex(manifestBytes)
	if err := writeFileExclusiveSync(stageRoot, "manifest.json", manifestBytes, 0o640); err != nil {
		return Result{}, fmt.Errorf("write manifest: %w", err)
	}

	checksumLines := buildSHA256SumsV21(manifest, manifestHash)
	if err := writeFileExclusiveSync(stageRoot, "SHA256SUMS", []byte(checksumLines), 0o640); err != nil {
		return Result{}, fmt.Errorf("write SHA256SUMS: %w", err)
	}

	// Recursive fsync of all staged subdirectories & files before verification/publication (N-19).
	if err := syncDirTree(stageRoot, stageDir, ".", fsIOHooks{}); err != nil {
		return Result{}, fmt.Errorf("sync staged backup tree: %w", err)
	}

	// 5. Run full Manifest 2.1 + Scratch-only VerifyBackup on the staged bundle BEFORE publication!
	if _, err := VerifyBackupWithOptions(ctx, stageDir, VerifyOptions{ScratchDir: opts.ScratchDir}); err != nil {
		return Result{}, fmt.Errorf("staged backup failed pre-publish verification: %w", err)
	}

	// Close stageRoot before renaming stageDir -> finalDir (required on Windows!).
	_ = stageRoot.Close()
	stageRoot = nil

	// 6. Atomic No-Replace publish on the same filesystem.
	if err := renameNoReplacePlatform(absBackupRoot, filepath.Base(stageDir), bundleName, true, fsIOHooks{}); err != nil {
		return Result{}, fmt.Errorf("atomic publish backup dir: %w", err)
	}
	published = true

	// Keep live WAL file bounded after backup (logs go to stderr, never stdout).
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

// copyReceiptsForBackup copies all final non-temp regular receipt files into stageDir/receipts/.
func copyReceiptsForBackup(srcRoot *os.Root, absSrc string, stageRoot *os.Root, absStage string) (map[string]string, error) {
	hashes := map[string]string{}
	createdReceiptsRoot := false
	err := fs.WalkDir(srcRoot.FS(), ".", func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p == "." {
			return nil
		}
		info, exists, stErr := statStrictRoot(srcRoot, absSrc, p, fsIOHooks{})
		if stErr != nil {
			return stErr
		}
		if !exists {
			return nil
		}
		if info.IsDir() {
			return nil
		}
		if !isRegularSafeMode(info.Mode()) {
			return domain.ValidationError("UNSAFE_FILESYSTEM_ENTRY", fmt.Sprintf("non-regular file rejected in receipts source: %s", p))
		}
		// Skip internal in-flight upload temp files.
		if strings.HasPrefix(d.Name(), ".") && strings.HasSuffix(d.Name(), ".tmp") {
			return nil
		}
		if !createdReceiptsRoot {
			if err := stageRoot.Mkdir("receipts", 0o750); err != nil && !errors.Is(err, os.ErrExist) {
				return err
			}
			createdReceiptsRoot = true
		}
		h, err := copyFileExclusiveWithHash(srcRoot, absSrc, p, stageRoot, absStage, "receipts/"+p, 0o640, fsIOHooks{})
		if err != nil {
			return err
		}
		hashes[p] = h
		return nil
	})
	return hashes, err
}
