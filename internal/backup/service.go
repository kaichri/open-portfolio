package backup

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/domain"
	"github.com/google/uuid"
	_ "modernc.org/sqlite"
)

const (
	CurrentManifestSchemaVersion = "2.0"
	CurrentAppVersion            = "M4.2"
	restoreJournalFilename       = ".restore-journal.json"
)

// ErrSimulatedCrash may be returned by RestoreHooks in crash-recovery tests to simulate
// an abrupt process termination (SIGKILL / power loss) without executing in-process rollback.
var ErrSimulatedCrash = errors.New("simulated abrupt process crash during restore")

// RequiredExternalSecrets lists secrets that are intentionally excluded from backups
// and must be provided separately by the operator when restoring to a new host.
var RequiredExternalSecrets = []string{
	"OPENPORTFOLIO_AUTH_TOKEN",
}

type Options struct {
	BackupRootDir            string
	ReceiptsDir              string   // Original uploaded Flatex PDFs & Parqet/Coinbase CSVs
	ConfigFiles              []string // Explicit non-secret configuration files
	RequireAllImportReceipts bool     // If true, every import_documents row must have its original file in ReceiptsDir
	Timestamp                time.Time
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
	ReceiptFiles            map[string]string `json:"receiptFiles,omitempty"`     // relative path under receipts/ -> sha256
	ConfigFiles             map[string]string `json:"configFiles,omitempty"`      // relative path under config/ -> sha256
	DocumentReceipts        map[string]string `json:"documentReceipts,omitempty"`        // import_documents.id -> relative path under receipts/
	MissingReceiptCount     int               `json:"missingReceiptCount,omitempty"`     // count of import_documents rows lacking an original receipt file
	MissingReceiptDocuments []string          `json:"missingReceiptDocuments,omitempty"` // sorted import_documents.id values lacking an original receipt file
	RequiredExternalSecrets []string          `json:"requiredExternalSecrets,omitempty"`
	BundleComplete          bool              `json:"bundleComplete"`
}

type Result struct {
	BundleID  string   `json:"bundleId"`
	BackupDir string   `json:"backupDir"`
	Manifest  Manifest `json:"manifest"`
}

// RestoreHooks allows tests to inject failures or abrupt process crashes (os.Exit / ErrSimulatedCrash)
// at every switch boundary of RestoreFull. Must be nil in production.
type RestoreHooks struct {
	AfterStageVerified       func() error
	AfterJournalPrepared     func() error
	AfterMovePrevDB          func() error
	AfterMovePrevWAL         func() error
	AfterMovePrevSHM         func() error
	AfterMovePrevJournal     func() error
	AfterMovePrevReceipts    func() error
	AfterMovePrevConfig      func() error
	AfterMovePrevious        func() error
	AfterJournalSwapping     func() error
	AfterSwapDB              func() error
	AfterSwapReceipts        func() error
	AfterSwapConfig          func() error
	BeforeCommit             func() error
	AfterCommitBeforeCleanup func() error
	OnRename                 func(src, dst string) error
	OnSyncDir                func(dir string) error
	OnCleanup                func(path string) error
}

// RecoveryHooks allows tests to inject crashes (os.Exit / ErrSimulatedCrash) or I/O errors
// during RecoverInterruptedRestore itself to verify idempotent crash-safe recovery.
type RecoveryHooks struct {
	BeforeTransitionRollingBack func() error
	AfterRestoreDB              func() error
	AfterRestoreWAL             func() error
	AfterRestoreSHM             func() error
	AfterRestoreJournal         func() error
	AfterRestoreReceipts        func() error
	AfterRestoreConfig          func() error
	BeforeCleanup               func() error
	OnRename                    func(src, dst string) error
	OnSyncDir                   func(dir string) error
	OnCleanup                   func(path string) error
}

// RestoreOptions configures a full offline generation restore (SQLite DB + original receipts + non-secret config).
// Note on guarantees: replacing multiple filesystem entries (SQLite DB, receipts directory, config directory)
// is not a single OS-level atomic syscall. Generation consistency is guaranteed by exclusive OS file locking,
// same-filesystem staging, pre- and post-swap verification, ordered journal phases
// (PREPARING_PREV -> SWAPPING_NEW -> ROLLING_BACK / COMMITTED), non-destructive per-artifact recovery that
// never deletes an intact active artifact without a verified replacement in PrevDir, preservation of the complete
// previous generation (including uncheckpointed WAL/SHM/journal sidecars), directory fsyncs, and post-recovery
// SQLite integrity/foreign-key verification before cleanup.
type RestoreOptions struct {
	BackupDir         string
	TargetDBPath      string
	TargetReceiptsDir string        // Defaults to <dir(TargetDBPath)>/receipts
	TargetConfigDir   string        // Defaults to <dir(TargetDBPath)>/config
	Hooks             *RestoreHooks // Test-only fault/crash injection hooks
}

type restoreJournal struct {
	ID                string `json:"id"`
	State             string `json:"state"` // PREPARING_PREV | SWAPPING_NEW | ROLLING_BACK | COMMITTED (legacy: SWAPPING)
	TargetDir         string `json:"targetDir"`
	TargetDBPath      string `json:"targetDbPath"`
	TargetReceiptsDir string `json:"targetReceiptsDir"`
	TargetConfigDir   string `json:"targetConfigDir"`
	StageDir          string `json:"stageDir"`
	PrevDir           string `json:"prevDir"`
	HadPrevDB         bool   `json:"hadPrevDb"`
	HadPrevWAL        bool   `json:"hadPrevWal"`
	HadPrevSHM        bool   `json:"hadPrevShm"`
	HadPrevJournal    bool   `json:"hadPrevJournal"`
	HadPrevReceipts   bool   `json:"hadPrevReceipts"`
	HadPrevConfig     bool   `json:"hadPrevConfig"`
	HasNewReceipts    bool   `json:"hasNewReceipts"`
	HasNewConfig      bool   `json:"hasNewConfig"`
	ExpectedDBSHA256  string `json:"expectedDbSha256"`
	PrevDBSHA256      string `json:"prevDbSha256,omitempty"`
	CreatedAtUTC      string `json:"createdAtUtc"`
}

type sqliteInspection struct {
	sqliteVersion       string
	maxMigrationVersion int
	migrationCount      int
	inputRevision       int64
	ledgerEventCount    int
	importDocuments     map[string]string // docID -> sha256_hash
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

// validateConfigFileForBackup enforces K13 secret exclusion and fail-closed config file checks:
// missing files, symlinks, non-regular files, secret filenames, and files containing secret keys are rejected.
func validateConfigFileForBackup(cfgPath string) error {
	info, err := os.Lstat(cfgPath)
	if err != nil {
		return domain.ValidationError("MISSING_CONFIG_FILE", fmt.Sprintf("configured backup file is missing or unreadable: %s", filepath.Base(cfgPath)))
	}
	if info.Mode()&fs.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return domain.ValidationError("INVALID_CONFIG_FILE", fmt.Sprintf("configured backup file must be a regular non-symlink file: %s", filepath.Base(cfgPath)))
	}
	baseLower := strings.ToLower(filepath.Base(cfgPath))
	disallowedExact := []string{".env", ".env.local", ".env.production", "id_rsa", "id_ed25519", "secrets.json", "credentials.json"}
	for _, ex := range disallowedExact {
		if baseLower == ex || strings.HasPrefix(baseLower, ".env.") {
			return domain.ValidationError("SECRET_CONFIG_FORBIDDEN", fmt.Sprintf("secret or credential file %q must not be included in backups", filepath.Base(cfgPath)))
		}
	}
	disallowedSubstr := []string{"secret", "token", "password", "passwd", "credential", "private_key", "privkey"}
	for _, sub := range disallowedSubstr {
		if strings.Contains(baseLower, sub) {
			return domain.ValidationError("SECRET_CONFIG_FORBIDDEN", fmt.Sprintf("file %q appears to contain secrets and is excluded from backups", filepath.Base(cfgPath)))
		}
	}
	disallowedExt := []string{".pem", ".key", ".p12", ".pfx", ".jks"}
	for _, ext := range disallowedExt {
		if strings.HasSuffix(baseLower, ext) {
			return domain.ValidationError("SECRET_CONFIG_FORBIDDEN", fmt.Sprintf("key material file %q must not be included in backups", filepath.Base(cfgPath)))
		}
	}

	// Scan file content (up to 1 MiB) for embedded secret tokens or private key blocks.
	f, err := os.Open(cfgPath)
	if err != nil {
		return err
	}
	defer f.Close()
	sample, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		return err
	}
	upper := strings.ToUpper(string(sample))
	secretPatterns := []string{
		"OPENPORTFOLIO_AUTH_TOKEN=",
		"COINBASE_API_PRIVATE_KEY",
		"BEGIN PRIVATE KEY",
		"BEGIN RSA PRIVATE KEY",
		"BEGIN EC PRIVATE KEY",
		"BEGIN OPENSSH PRIVATE KEY",
	}
	for _, pat := range secretPatterns {
		if strings.Contains(upper, pat) {
			return domain.ValidationError("SECRET_CONFIG_FORBIDDEN",
				fmt.Sprintf("config file %q contains forbidden secret material (%s)", filepath.Base(cfgPath), pat))
		}
	}
	return nil
}

// CreateBackup performs a consistent, WAL-safe, atomically published backup bundle:
// 1. Pre-validates explicit config files (fail-closed on missing files or secrets)
// 2. Under store.WithWriterLock: executes VACUUM INTO staging SQLite file and copies ReceiptsDir consistently
// 3. Runs PRAGMA integrity_check, PRAGMA foreign_key_check, schema inspection, and receipt hash cross-checks
// 4. Writes manifest.json (v2.0) and complete SHA256SUMS covering every bundle file
// 5. Runs full VerifyBackup completeness check on the staged bundle BEFORE atomic os.Rename publication
// Previous valid backups remain untouched if any step fails.
func CreateBackup(ctx context.Context, store *db.Store, opts Options) (Result, error) {
	if strings.TrimSpace(opts.BackupRootDir) == "" {
		return Result{}, domain.ValidationError("BACKUP_DIR_NOT_CONFIGURED", "backup root directory is required")
	}
	// Pre-validate explicit config files BEFORE creating staging directories or acquiring writer lock.
	seenCfgNames := map[string]bool{}
	for _, cfg := range opts.ConfigFiles {
		if err := validateConfigFileForBackup(cfg); err != nil {
			return Result{}, err
		}
		base := filepath.Base(cfg)
		if seenCfgNames[base] {
			return Result{}, domain.ValidationError("DUPLICATE_CONFIG_FILENAME", fmt.Sprintf("duplicate config filename %q", base))
		}
		seenCfgNames[base] = true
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
	published := false
	defer func() {
		if !published {
			_ = os.RemoveAll(stageDir)
		}
	}()

	tempDBPath := filepath.Join(stageDir, "openportfolio.sqlite")
	escapedPath := strings.ReplaceAll(filepath.ToSlash(tempDBPath), "'", "''")

	var receiptHashes map[string]string
	// 1. Capture SQLite snapshot and original receipts under the writer lock so no concurrent import/booking
	// can create a mismatch between committed import_documents rows and copied receipt files (K13).
	if err := store.WithWriterLock(ctx, func(writeDB *sql.DB) error {
		if _, err := writeDB.ExecContext(ctx, fmt.Sprintf("VACUUM INTO '%s'", escapedPath)); err != nil {
			return fmt.Errorf("VACUUM INTO failed: %w", err)
		}
		if opts.ReceiptsDir != "" {
			st, statErr := os.Lstat(opts.ReceiptsDir)
			if statErr == nil {
				if st.Mode()&fs.ModeSymlink != 0 || !st.IsDir() {
					return domain.ValidationError("INVALID_RECEIPTS_DIR", "receipts path must be a regular directory")
				}
				var copyErr error
				receiptHashes, copyErr = copyDirWithHashes(opts.ReceiptsDir, filepath.Join(stageDir, "receipts"))
				if copyErr != nil {
					return fmt.Errorf("copy receipts: %w", copyErr)
				}
			} else if !errors.Is(statErr, os.ErrNotExist) {
				return fmt.Errorf("stat receipts dir: %w", statErr)
			}
		}
		return nil
	}); err != nil {
		return Result{}, err
	}

	// 2. Strictly verify standalone SQLite copy (integrity_check, foreign_key_check, schema metadata).
	insp, err := inspectAndVerifySQLiteFile(ctx, tempDBPath)
	if err != nil {
		return Result{}, fmt.Errorf("backup verification failed: %w", err)
	}

	dbStat, err := os.Stat(tempDBPath)
	if err != nil {
		return Result{}, fmt.Errorf("stat backup db: %w", err)
	}
	dbHash, err := streamFileSHA256(tempDBPath)
	if err != nil {
		return Result{}, fmt.Errorf("hash backup db: %w", err)
	}

	// 3. Cross-check ALL import_documents rows in SQLite against content-addressed receipts (by-hash/<sha[:2]>/<sha>).
	// N-04: NEVER report BundleComplete=true when any import_documents row lacks its original receipt file.
	docReceipts := map[string]string{}
	var missingReceiptDocs []string
	for docID, docSHA := range insp.importDocuments {
		if len(docSHA) != 64 {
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
	if len(missingReceiptDocs) > 0 && opts.RequireAllImportReceipts {
		return Result{}, domain.ValidationError("MISSING_ORIGINAL_RECEIPT",
			fmt.Sprintf("original receipt file missing for %d import document(s), starting with %s", len(missingReceiptDocs), missingReceiptDocs[0]))
	}

	// 4. Copy explicitly configured non-secret config files with streaming SHA-256 hashes.
	var configHashes map[string]string
	if len(opts.ConfigFiles) > 0 {
		configHashes = map[string]string{}
		cfgDestDir := filepath.Join(stageDir, "config")
		if err := os.MkdirAll(cfgDestDir, 0o750); err != nil {
			return Result{}, err
		}
		for _, cfg := range opts.ConfigFiles {
			base := filepath.Base(cfg)
			hash, err := copyFileWithHash(cfg, filepath.Join(cfgDestDir, base))
			if err != nil {
				return Result{}, fmt.Errorf("copy config %s: %w", base, err)
			}
			configHashes[base] = hash
		}
	}

	// Only omit empty maps cleanly; keep counts explicit.
	if len(receiptHashes) == 0 {
		receiptHashes = nil
		_ = os.RemoveAll(filepath.Join(stageDir, "receipts"))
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
		DatabaseFile:            "openportfolio.sqlite",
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

	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return Result{}, err
	}
	if err := writeFileSync(filepath.Join(stageDir, "manifest.json"), manifestBytes, 0o640); err != nil {
		return Result{}, fmt.Errorf("write manifest: %w", err)
	}

	checksumLines := buildSHA256Sums(manifest)
	if err := writeFileSync(filepath.Join(stageDir, "SHA256SUMS"), []byte(checksumLines), 0o640); err != nil {
		return Result{}, fmt.Errorf("write SHA256SUMS: %w", err)
	}

	// 5. Run full completeness & integrity verification on the staged bundle BEFORE publication!
	if _, err := VerifyBackup(ctx, stageDir); err != nil {
		return Result{}, fmt.Errorf("staged backup failed pre-publish verification: %w", err)
	}

	// 6. Atomic publish on the same filesystem.
	if err := os.Rename(stageDir, finalDir); err != nil {
		return Result{}, fmt.Errorf("atomic publish backup dir: %w", err)
	}
	_ = syncDir(filepath.Dir(finalDir), fsIOHooks{})
	published = true

	// Keep live WAL file bounded after backup and log any busy state (K43).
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

// VerifyBackup validates a local backup directory with full os.OpenRoot confinement,
// streaming SHA-256 verification of DB/receipts/config, completeness check against unexpected files,
// SHA256SUMS verification, schema compatibility check, and SQLite integrity & FK checks (K13/K29).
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
	manifestBytes, err := readRegularFileFromRoot(bundleRoot, "manifest.json", 8<<20)
	if err != nil {
		return Manifest{}, fmt.Errorf("read manifest: %w", err)
	}
	var m Manifest
	if err := json.Unmarshal(manifestBytes, &m); err != nil {
		return Manifest{}, fmt.Errorf("parse manifest: %w", err)
	}
	if m.SchemaVersion != "1.0" && m.SchemaVersion != CurrentManifestSchemaVersion {
		return Manifest{}, fmt.Errorf("unsupported backup manifest schemaVersion %q", m.SchemaVersion)
	}
	if !strings.EqualFold(m.IntegrityCheck, "ok") || m.ForeignKeyRows != 0 {
		return Manifest{}, fmt.Errorf("manifest reports failed database integrity")
	}

	dbFile, err := validateRelativeBundlePath(m.DatabaseFile)
	if err != nil || strings.Contains(dbFile, "/") {
		return Manifest{}, fmt.Errorf("invalid databaseFile in manifest")
	}
	if len(m.DatabaseSHA256) != 64 {
		return Manifest{}, fmt.Errorf("invalid databaseSha256 in manifest")
	}

	actualHash, err := hashRegularFileFromRoot(bundleRoot, dbFile)
	if err != nil {
		return Manifest{}, fmt.Errorf("hash backup db: %w", err)
	}
	if actualHash != m.DatabaseSHA256 {
		return Manifest{}, fmt.Errorf("database checksum mismatch")
	}

	insp, err := inspectAndVerifySQLiteFile(ctx, filepath.Join(absBundleDir, dbFile))
	if err != nil {
		return Manifest{}, err
	}

	// Schema compatibility check: reject backup created by a newer incompatible schema version.
	maxSupported, err := db.MaxSupportedMigrationVersion()
	if err != nil {
		return Manifest{}, fmt.Errorf("read supported migrations: %w", err)
	}
	if insp.maxMigrationVersion > maxSupported {
		return Manifest{}, fmt.Errorf("backup schema migration version %d exceeds supported version %d", insp.maxMigrationVersion, maxSupported)
	}
	if m.SchemaVersion == CurrentManifestSchemaVersion {
		if m.MaxMigrationVersion != insp.maxMigrationVersion || m.MigrationCount != insp.migrationCount {
			return Manifest{}, fmt.Errorf("manifest migration metadata mismatch")
		}
		if m.InputRevision != insp.inputRevision {
			return Manifest{}, fmt.Errorf("manifest inputRevision mismatch")
		}
		if m.LedgerEventCount != insp.ledgerEventCount {
			return Manifest{}, fmt.Errorf("manifest ledgerEventCount mismatch")
		}
		if m.ImportDocumentCount != len(insp.importDocuments) {
			return Manifest{}, fmt.Errorf("manifest importDocumentCount mismatch")
		}
		if m.ReceiptFileCount != len(m.ReceiptFiles) || m.ConfigFileCount != len(m.ConfigFiles) {
			return Manifest{}, fmt.Errorf("manifest file count mismatch")
		}
	}

	// Track every expected file in the bundle for strict completeness verification (K13).
	expectedFiles := map[string]string{
		dbFile: m.DatabaseSHA256,
	}
	allowedNonHashFiles := map[string]bool{
		"manifest.json": true,
		"SHA256SUMS":    true,
	}

	for rel, expected := range m.ReceiptFiles {
		cleanRel, err := validateRelativeBundlePath(rel)
		if err != nil || cleanRel != rel {
			return Manifest{}, fmt.Errorf("invalid receipt path in manifest")
		}
		bundleRel := path.Join("receipts", cleanRel)
		actual, err := hashRegularFileFromRoot(bundleRoot, bundleRel)
		if err != nil {
			return Manifest{}, fmt.Errorf("verify receipt entry: %w", err)
		}
		if actual != expected {
			return Manifest{}, fmt.Errorf("receipt checksum mismatch")
		}
		expectedFiles[bundleRel] = expected
	}

	for rel, expected := range m.ConfigFiles {
		cleanRel, err := validateRelativeBundlePath(rel)
		if err != nil || cleanRel != rel {
			return Manifest{}, fmt.Errorf("invalid config path in manifest")
		}
		bundleRel := path.Join("config", cleanRel)
		actual, err := hashRegularFileFromRoot(bundleRoot, bundleRel)
		if err != nil {
			return Manifest{}, fmt.Errorf("verify config entry: %w", err)
		}
		if actual != expected {
			return Manifest{}, fmt.Errorf("config checksum mismatch")
		}
		expectedFiles[bundleRel] = expected
	}

	// Cross-check DocumentReceipts against both ReceiptFiles and SQLite import_documents.sha256_hash.
	for docID, rel := range m.DocumentReceipts {
		cleanRel, err := validateRelativeBundlePath(rel)
		if err != nil || cleanRel != rel {
			return Manifest{}, fmt.Errorf("invalid document receipt mapping")
		}
		receiptHash, ok := m.ReceiptFiles[cleanRel]
		if !ok {
			return Manifest{}, fmt.Errorf("mapped receipt for document %s missing from manifest receiptFiles", docID)
		}
		dbDocHash, existsInDB := insp.importDocuments[docID]
		if !existsInDB {
			return Manifest{}, fmt.Errorf("mapped receipt references unknown import document %s", docID)
		}
		if dbDocHash != receiptHash {
			return Manifest{}, fmt.Errorf("receipt hash disagrees with import_documents row %s", docID)
		}
	}

	// N-04: Cross-check BundleComplete and MissingReceiptDocuments against actual import_documents in SQLite.
	if m.SchemaVersion == CurrentManifestSchemaVersion {
		var actualMissing []string
		for docID := range insp.importDocuments {
			if _, ok := m.DocumentReceipts[docID]; !ok {
				actualMissing = append(actualMissing, docID)
			}
		}
		sort.Strings(actualMissing)
		expectedComplete := len(actualMissing) == 0
		if m.BundleComplete != expectedComplete {
			return Manifest{}, fmt.Errorf("manifest bundleComplete=%v disagrees with %d missing original receipt document(s)", m.BundleComplete, len(actualMissing))
		}
		if m.MissingReceiptCount != len(actualMissing) || len(m.MissingReceiptDocuments) != len(actualMissing) {
			return Manifest{}, fmt.Errorf("manifest missingReceiptDocuments count (%d/%d) disagrees with actual missing receipts (%d)", m.MissingReceiptCount, len(m.MissingReceiptDocuments), len(actualMissing))
		}
		manifestMissing := append([]string{}, m.MissingReceiptDocuments...)
		sort.Strings(manifestMissing)
		for i := range actualMissing {
			if manifestMissing[i] != actualMissing[i] {
				return Manifest{}, fmt.Errorf("manifest missingReceiptDocuments disagrees with SQLite import_documents")
			}
		}
	}

	// K13 Completeness Check: Walk the entire bundle via os.Root and reject any symlink or unexpected extra file!
	seenFiles := map[string]bool{}
	err = fs.WalkDir(bundleRoot.FS(), ".", func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p == "." {
			return nil
		}
		info, lErr := bundleRoot.Lstat(p)
		if lErr != nil {
			return lErr
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("symlink rejected inside backup bundle: %s", p)
		}
		if info.IsDir() {
			// Only receipts(/...) and config(/...) subdirectories are permitted.
			if p == "receipts" || strings.HasPrefix(p, "receipts/") || p == "config" || strings.HasPrefix(p, "config/") {
				return nil
			}
			return fmt.Errorf("unexpected directory inside backup bundle: %s", p)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("non-regular file rejected inside backup bundle: %s", p)
		}
		if allowedNonHashFiles[p] {
			seenFiles[p] = true
			return nil
		}
		if _, ok := expectedFiles[p]; !ok {
			return fmt.Errorf("UNEXPECTED_BUNDLE_FILE: unmanifested file inside backup bundle: %s", p)
		}
		seenFiles[p] = true
		return nil
	})
	if err != nil {
		return Manifest{}, err
	}
	for expectedPath := range expectedFiles {
		if !seenFiles[expectedPath] {
			return Manifest{}, fmt.Errorf("missing expected bundle file: %s", expectedPath)
		}
	}

	// Verify SHA256SUMS file matches manifest entries cleanly (detects tampered/truncated SHA256SUMS).
	if sumsBytes, err := readRegularFileFromRoot(bundleRoot, "SHA256SUMS", 4<<20); err == nil {
		parsedSums, err := parseSHA256Sums(sumsBytes)
		if err != nil {
			return Manifest{}, fmt.Errorf("invalid SHA256SUMS: %w", err)
		}
		if parsedSums[dbFile] != m.DatabaseSHA256 {
			return Manifest{}, fmt.Errorf("SHA256SUMS database hash mismatch")
		}
		if m.SchemaVersion == CurrentManifestSchemaVersion {
			if len(parsedSums) != len(expectedFiles) {
				return Manifest{}, fmt.Errorf("SHA256SUMS entry count mismatch")
			}
			for relPath, expectedHash := range expectedFiles {
				if parsedSums[relPath] != expectedHash {
					return Manifest{}, fmt.Errorf("SHA256SUMS mismatch for %s", relPath)
				}
			}
		}
	} else if m.SchemaVersion == CurrentManifestSchemaVersion {
		return Manifest{}, fmt.Errorf("missing SHA256SUMS file in v2.0 backup bundle")
	}

	return m, nil
}

// RestoreBackup restores a complete verified backup generation (DB + original receipts + non-secret config)
// into the directory containing targetDBPath (defaulting receipts to <dir>/receipts and config to <dir>/config).
func RestoreBackup(ctx context.Context, backupDir, targetDBPath string) (Manifest, error) {
	absTarget, err := filepath.Abs(targetDBPath)
	if err != nil {
		return Manifest{}, err
	}
	baseDir := filepath.Dir(absTarget)
	return RestoreFull(ctx, RestoreOptions{
		BackupDir:         backupDir,
		TargetDBPath:      absTarget,
		TargetReceiptsDir: filepath.Join(baseDir, "receipts"),
		TargetConfigDir:   filepath.Join(baseDir, "config"),
	})
}

// RestoreFull executes the offline, lock-protected, journaled, crash-recoverable generation restore:
// 1. Acquires exclusive OS lock on targetDir (refuses restore against active server / concurrent restore).
// 2. Refuses to start if an unresolved .restore-journal.json exists (forces explicit recovery first).
// 3. Verifies backup bundle completely BEFORE writing a single byte to target.
// 4. Stages complete new generation (DB + receipts + config) on the same filesystem and verifies the staged copy.
// 5. Writes fsynced .restore-journal.json (SWAPPING), moves entire previous generation (incl. DB, WAL, SHM, receipts, config)
//    into .restore-prev-<id>/ (never deleting WAL/SHM before post-swap verification!).
// 6. Moves staged DB, receipts, and config into active target paths and runs full post-swap verification.
// 7. Writes COMMITTED to .restore-journal.json and removes .restore-prev-<id>/, .restore-stage-<id>/, and journal.
// Any failure before COMMITTED triggers complete rollback restoring the intact previous generation (DB + WAL/SHM + receipts + config).
func RestoreFull(ctx context.Context, opts RestoreOptions) (Manifest, error) {
	if strings.TrimSpace(opts.BackupDir) == "" || strings.TrimSpace(opts.TargetDBPath) == "" {
		return Manifest{}, domain.ValidationError("INVALID_RESTORE_OPTIONS", "backupDir and targetDbPath are required")
	}
	absTargetDB, err := filepath.Abs(opts.TargetDBPath)
	if err != nil {
		return Manifest{}, err
	}
	targetDir := filepath.Dir(absTargetDB)
	targetReceipts := opts.TargetReceiptsDir
	if strings.TrimSpace(targetReceipts) == "" {
		targetReceipts = filepath.Join(targetDir, "receipts")
	} else {
		targetReceipts, err = filepath.Abs(targetReceipts)
		if err != nil {
			return Manifest{}, err
		}
	}
	targetConfig := opts.TargetConfigDir
	if strings.TrimSpace(targetConfig) == "" {
		targetConfig = filepath.Join(targetDir, "config")
	} else {
		targetConfig, err = filepath.Abs(targetConfig)
		if err != nil {
			return Manifest{}, err
		}
	}

	if err := os.MkdirAll(targetDir, 0o750); err != nil {
		return Manifest{}, fmt.Errorf("create target dir: %w", err)
	}

	// Phase 1: Exclusive OS lock prevents restoring into a live running server or concurrent restore.
	lock, err := AcquireDataDirLock(targetDir)
	if err != nil {
		return Manifest{}, err
	}
	defer func() { _ = lock.Release() }()

	// Refuse to overwrite an unrecovered interrupted restore journal.
	journalPath := filepath.Join(targetDir, restoreJournalFilename)
	if _, err := os.Stat(journalPath); err == nil {
		return Manifest{}, domain.ConflictError("RESTORE_RECOVERY_REQUIRED",
			"an interrupted restore journal exists in target directory; run RecoverInterruptedRestore first")
	}

	// Phase 2: Full bundle verification BEFORE touching target.
	manifest, err := VerifyBackup(ctx, opts.BackupDir)
	if err != nil {
		return Manifest{}, fmt.Errorf("refusing restore of invalid backup: %w", err)
	}

	// Phase 3: Isolated same-filesystem staging + complete verification of staged copy.
	opID := uuid.NewString()[:12]
	stageDir := filepath.Join(targetDir, ".restore-stage-"+opID)
	prevDir := filepath.Join(targetDir, ".restore-prev-"+opID)
	if err := os.MkdirAll(stageDir, 0o750); err != nil {
		return Manifest{}, fmt.Errorf("create restore stage dir: %w", err)
	}

	stagedDB := filepath.Join(stageDir, "openportfolio.sqlite")
	stagedReceipts := filepath.Join(stageDir, "receipts")
	stagedConfig := filepath.Join(stageDir, "config")

	cleanupStageOnPreSwapFail := true
	defer func() {
		if cleanupStageOnPreSwapFail {
			_ = os.RemoveAll(stageDir)
		}
	}()

	srcDB := filepath.Join(opts.BackupDir, manifest.DatabaseFile)
	gotDBHash, err := copyFileWithHash(srcDB, stagedDB)
	if err != nil {
		return Manifest{}, fmt.Errorf("stage restore db: %w", err)
	}
	if gotDBHash != manifest.DatabaseSHA256 {
		return Manifest{}, fmt.Errorf("staged db checksum mismatch")
	}
	if _, err := inspectAndVerifySQLiteFile(ctx, stagedDB); err != nil {
		return Manifest{}, fmt.Errorf("staged db verification failed: %w", err)
	}

	hasNewReceipts := len(manifest.ReceiptFiles) > 0
	if hasNewReceipts {
		if err := os.MkdirAll(stagedReceipts, 0o750); err != nil {
			return Manifest{}, err
		}
		for rel, expectedHash := range manifest.ReceiptFiles {
			src := filepath.Join(opts.BackupDir, "receipts", filepath.FromSlash(rel))
			dst := filepath.Join(stagedReceipts, filepath.FromSlash(rel))
			h, err := copyFileWithHash(src, dst)
			if err != nil {
				return Manifest{}, fmt.Errorf("stage receipt %s: %w", rel, err)
			}
			if h != expectedHash {
				return Manifest{}, fmt.Errorf("staged receipt checksum mismatch for %s", rel)
			}
		}
	}

	hasNewConfig := len(manifest.ConfigFiles) > 0
	if hasNewConfig {
		if err := os.MkdirAll(stagedConfig, 0o750); err != nil {
			return Manifest{}, err
		}
		for rel, expectedHash := range manifest.ConfigFiles {
			src := filepath.Join(opts.BackupDir, "config", filepath.FromSlash(rel))
			dst := filepath.Join(stagedConfig, filepath.FromSlash(rel))
			h, err := copyFileWithHash(src, dst)
			if err != nil {
				return Manifest{}, fmt.Errorf("stage config %s: %w", rel, err)
			}
			if h != expectedHash {
				return Manifest{}, fmt.Errorf("staged config checksum mismatch for %s", rel)
			}
		}
	}

	if err := runRestoreHook(opts.Hooks, func(h *RestoreHooks) func() error { return h.AfterStageVerified }); err != nil {
		if errors.Is(err, ErrSimulatedCrash) {
			cleanupStageOnPreSwapFail = false
		}
		return Manifest{}, err
	}

	// Phase 4: Record durable recovery journal (PREPARING_PREV) BEFORE mutating any active target path.
	// N-01/N-02 guarantee: PREPARING_PREV means ZERO staged files have been moved to active paths yet, so
	// recovery NEVER deletes an intact active artifact and preserves uncheckpointed WAL/SHM/journal sidecars.
	ioH := ioHooksFromRestore(opts.Hooks)
	hadPrevDB := fileExists(absTargetDB)
	var prevDBSHA string
	if hadPrevDB {
		h, err := streamFileSHA256(absTargetDB)
		if err != nil {
			return Manifest{}, fmt.Errorf("hash previous db before restore: %w", err)
		}
		prevDBSHA = h
	}
	j := restoreJournal{
		ID:                opID,
		State:             "PREPARING_PREV",
		TargetDir:         targetDir,
		TargetDBPath:      absTargetDB,
		TargetReceiptsDir: targetReceipts,
		TargetConfigDir:   targetConfig,
		StageDir:          stageDir,
		PrevDir:           prevDir,
		HadPrevDB:         hadPrevDB,
		HadPrevWAL:        fileExists(absTargetDB + "-wal"),
		HadPrevSHM:        fileExists(absTargetDB + "-shm"),
		HadPrevJournal:    fileExists(absTargetDB + "-journal"),
		HadPrevReceipts:   fileExists(targetReceipts),
		HadPrevConfig:     fileExists(targetConfig),
		HasNewReceipts:    hasNewReceipts,
		HasNewConfig:      hasNewConfig,
		ExpectedDBSHA256:  manifest.DatabaseSHA256,
		PrevDBSHA256:      prevDBSHA,
		CreatedAtUTC:      time.Now().UTC().Format(time.RFC3339Nano),
	}
	if err := os.MkdirAll(prevDir, 0o750); err != nil {
		return Manifest{}, fmt.Errorf("create previous generation dir: %w", err)
	}
	if err := syncDir(targetDir, ioH); err != nil {
		_ = os.RemoveAll(prevDir)
		return Manifest{}, fmt.Errorf("sync target dir after creating prevDir: %w", err)
	}
	if err := writeJournalAtomic(journalPath, j, ioH); err != nil {
		_ = os.RemoveAll(prevDir)
		return Manifest{}, fmt.Errorf("write restore journal: %w", err)
	}
	cleanupStageOnPreSwapFail = false // Journal now owns stageDir + prevDir!

	handleSwapError := func(stepErr error) (Manifest, error) {
		if errors.Is(stepErr, ErrSimulatedCrash) {
			// Leave exact on-disk crash state untouched for RecoverInterruptedRestore testing!
			return Manifest{}, stepErr
		}
		if rbErr := rollbackFromJournal(ctx, j, journalPath, nil); rbErr != nil {
			return Manifest{}, fmt.Errorf("%w (rollback error: %v)", stepErr, rbErr)
		}
		return Manifest{}, stepErr
	}

	if err := runRestoreHook(opts.Hooks, func(h *RestoreHooks) func() error { return h.AfterJournalPrepared }); err != nil {
		return handleSwapError(err)
	}

	// Phase 5: Preserve ENTIRE previous generation (DB + WAL + SHM + journal + receipts + config) into prevDir.
	if err := moveIfPresentSync(absTargetDB, filepath.Join(prevDir, "openportfolio.sqlite"), ioH); err != nil {
		return handleSwapError(fmt.Errorf("preserve previous db: %w", err))
	}
	if err := runRestoreHook(opts.Hooks, func(h *RestoreHooks) func() error { return h.AfterMovePrevDB }); err != nil {
		return handleSwapError(err)
	}
	if err := moveIfPresentSync(absTargetDB+"-wal", filepath.Join(prevDir, "openportfolio.sqlite-wal"), ioH); err != nil {
		return handleSwapError(fmt.Errorf("preserve previous wal: %w", err))
	}
	if err := runRestoreHook(opts.Hooks, func(h *RestoreHooks) func() error { return h.AfterMovePrevWAL }); err != nil {
		return handleSwapError(err)
	}
	if err := moveIfPresentSync(absTargetDB+"-shm", filepath.Join(prevDir, "openportfolio.sqlite-shm"), ioH); err != nil {
		return handleSwapError(fmt.Errorf("preserve previous shm: %w", err))
	}
	if err := runRestoreHook(opts.Hooks, func(h *RestoreHooks) func() error { return h.AfterMovePrevSHM }); err != nil {
		return handleSwapError(err)
	}
	if err := moveIfPresentSync(absTargetDB+"-journal", filepath.Join(prevDir, "openportfolio.sqlite-journal"), ioH); err != nil {
		return handleSwapError(fmt.Errorf("preserve previous journal: %w", err))
	}
	if err := runRestoreHook(opts.Hooks, func(h *RestoreHooks) func() error { return h.AfterMovePrevJournal }); err != nil {
		return handleSwapError(err)
	}
	if err := moveIfPresentSync(targetReceipts, filepath.Join(prevDir, "receipts"), ioH); err != nil {
		return handleSwapError(fmt.Errorf("preserve previous receipts: %w", err))
	}
	if err := runRestoreHook(opts.Hooks, func(h *RestoreHooks) func() error { return h.AfterMovePrevReceipts }); err != nil {
		return handleSwapError(err)
	}
	if err := moveIfPresentSync(targetConfig, filepath.Join(prevDir, "config"), ioH); err != nil {
		return handleSwapError(fmt.Errorf("preserve previous config: %w", err))
	}
	if err := runRestoreHook(opts.Hooks, func(h *RestoreHooks) func() error { return h.AfterMovePrevConfig }); err != nil {
		return handleSwapError(err)
	}
	if err := verifyPrevDirComplete(j); err != nil {
		return handleSwapError(fmt.Errorf("verify preserved previous generation: %w", err))
	}
	if err := syncDir(prevDir, ioH); err != nil {
		return handleSwapError(fmt.Errorf("sync prevDir: %w", err))
	}
	if err := syncDir(targetDir, ioH); err != nil {
		return handleSwapError(fmt.Errorf("sync targetDir after preserving previous generation: %w", err))
	}

	if err := runRestoreHook(opts.Hooks, func(h *RestoreHooks) func() error { return h.AfterMovePrevious }); err != nil {
		return handleSwapError(err)
	}

	// Phase 5.5: Previous generation is 100% preserved & synced in prevDir -> advance journal to SWAPPING_NEW.
	j.State = "SWAPPING_NEW"
	if err := writeJournalAtomic(journalPath, j, ioH); err != nil {
		return handleSwapError(fmt.Errorf("advance restore journal to SWAPPING_NEW: %w", err))
	}
	if err := runRestoreHook(opts.Hooks, func(h *RestoreHooks) func() error { return h.AfterJournalSwapping }); err != nil {
		return handleSwapError(err)
	}

	// Phase 6: Move verified staged generation into active target paths.
	if err := renameSync(stagedDB, absTargetDB, ioH); err != nil {
		return handleSwapError(fmt.Errorf("swap restored db: %w", err))
	}
	if err := runRestoreHook(opts.Hooks, func(h *RestoreHooks) func() error { return h.AfterSwapDB }); err != nil {
		return handleSwapError(err)
	}

	if hasNewReceipts {
		if err := os.MkdirAll(filepath.Dir(targetReceipts), 0o750); err != nil {
			return handleSwapError(err)
		}
		if err := renameSync(stagedReceipts, targetReceipts, ioH); err != nil {
			return handleSwapError(fmt.Errorf("swap restored receipts: %w", err))
		}
	}
	if err := runRestoreHook(opts.Hooks, func(h *RestoreHooks) func() error { return h.AfterSwapReceipts }); err != nil {
		return handleSwapError(err)
	}

	if hasNewConfig {
		if err := os.MkdirAll(filepath.Dir(targetConfig), 0o750); err != nil {
			return handleSwapError(err)
		}
		if err := renameSync(stagedConfig, targetConfig, ioH); err != nil {
			return handleSwapError(fmt.Errorf("swap restored config: %w", err))
		}
	}
	if err := runRestoreHook(opts.Hooks, func(h *RestoreHooks) func() error { return h.AfterSwapConfig }); err != nil {
		return handleSwapError(err)
	}

	// Post-swap verification of the active target generation BEFORE committing!
	if err := verifyActiveTargetGeneration(ctx, absTargetDB, targetReceipts, targetConfig, manifest); err != nil {
		return handleSwapError(fmt.Errorf("post-swap verification failed: %w", err))
	}

	if err := runRestoreHook(opts.Hooks, func(h *RestoreHooks) func() error { return h.BeforeCommit }); err != nil {
		return handleSwapError(err)
	}

	// Phase 7: Mark journal COMMITTED, then remove previous generation, staging dir, and journal.
	j.State = "COMMITTED"
	if err := writeJournalAtomic(journalPath, j, ioH); err != nil {
		return handleSwapError(fmt.Errorf("commit restore journal: %w", err))
	}

	if err := runRestoreHook(opts.Hooks, func(h *RestoreHooks) func() error { return h.AfterCommitBeforeCleanup }); err != nil {
		// Commit already succeeded: do NOT roll back on post-commit crash!
		return manifest, err
	}

	if err := cleanupRestoreArtifacts(j.PrevDir, j.StageDir, journalPath, targetDir, ioH); err != nil {
		// Commit already succeeded; return cleanup error without rolling back so recovery can finalize cleanup.
		return manifest, err
	}
	return manifest, nil
}

// RecoverInterruptedRestore inspects targetDir for a leftover .restore-journal.json (or orphaned .restore-stage-* dirs)
// after an abrupt crash and either:
// - Safely rolls back to the intact previous generation (DB + WAL/SHM/journal + receipts + config) without ever
//   deleting an active artifact that lacks a verified replacement in PrevDir, OR
// - Finalizes cleanup of .restore-prev-* and journal if State == "COMMITTED" and active DB passes integrity & SHA-256 checks.
// Returns recoveredAction: "NONE" | "CLEANED_STAGE" | "ROLLED_BACK" | "FINALIZED_COMMIT".
func RecoverInterruptedRestore(ctx context.Context, targetDir string) (string, error) {
	return RecoverInterruptedRestoreWithHooks(ctx, targetDir, nil)
}

// RecoverInterruptedRestoreWithHooks is identical to RecoverInterruptedRestore with optional test-only RecoveryHooks.
func RecoverInterruptedRestoreWithHooks(ctx context.Context, targetDir string, hooks *RecoveryHooks) (string, error) {
	absDir, err := filepath.Abs(targetDir)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(absDir); errors.Is(err, os.ErrNotExist) {
		return "NONE", nil
	}
	lock, err := AcquireDataDirLock(absDir)
	if err != nil {
		return "", err
	}
	defer func() { _ = lock.Release() }()
	return RecoverInterruptedRestoreLockedWithHooks(ctx, absDir, hooks)
}

// RecoverInterruptedRestoreLocked performs crash recovery when the caller already holds DataDirLock.
func RecoverInterruptedRestoreLocked(ctx context.Context, targetDir string) (string, error) {
	return RecoverInterruptedRestoreLockedWithHooks(ctx, targetDir, nil)
}

// RecoverInterruptedRestoreLockedWithHooks performs crash recovery under an existing DataDirLock with optional test hooks.
func RecoverInterruptedRestoreLockedWithHooks(ctx context.Context, targetDir string, hooks *RecoveryHooks) (string, error) {
	absDir, err := filepath.Abs(targetDir)
	if err != nil {
		return "", err
	}
	journalPath := filepath.Join(absDir, restoreJournalFilename)
	raw, err := os.ReadFile(journalPath)
	if errors.Is(err, os.ErrNotExist) {
		// Clean up any orphaned pre-journal staging directories safely. Never touch .restore-prev-* without a journal!
		entries, _ := os.ReadDir(absDir)
		cleaned := false
		for _, e := range entries {
			if e.IsDir() && strings.HasPrefix(e.Name(), ".restore-stage-") {
				_ = os.RemoveAll(filepath.Join(absDir, e.Name()))
				cleaned = true
			}
		}
		if cleaned {
			return "CLEANED_STAGE", nil
		}
		return "NONE", nil
	}
	if err != nil {
		return "", fmt.Errorf("read restore journal: %w", err)
	}

	var j restoreJournal
	if err := json.Unmarshal(raw, &j); err != nil {
		return "", fmt.Errorf("corrupt restore journal (fail-closed, no files deleted): %w", err)
	}

	ioH := ioHooksFromRecovery(hooks)

	if j.State == "COMMITTED" {
		// Verify active DB integrity AND expected checksum before deleting previous generation!
		if j.ExpectedDBSHA256 != "" {
			gotHash, err := streamFileSHA256(j.TargetDBPath)
			if err != nil {
				return "", fmt.Errorf("committed restore target db unreadable (fail-closed): %w", err)
			}
			if gotHash != j.ExpectedDBSHA256 {
				return "", fmt.Errorf("committed restore target db checksum mismatch (fail-closed)")
			}
		}
		if _, err := inspectAndVerifySQLiteFile(ctx, j.TargetDBPath); err != nil {
			return "", fmt.Errorf("committed restore target failed verification (fail-closed): %w", err)
		}
		if err := runRecoveryHook(hooks, func(h *RecoveryHooks) func() error { return h.BeforeCleanup }); err != nil {
			return "", err
		}
		if err := cleanupRestoreArtifacts(j.PrevDir, j.StageDir, journalPath, absDir, ioH); err != nil {
			return "", err
		}
		return "FINALIZED_COMMIT", nil
	}

	switch j.State {
	case "PREPARING_PREV", "SWAPPING_NEW", "ROLLING_BACK", "ROLLING_BACK_VERIFIED", "SWAPPING":
		if err := rollbackFromJournal(ctx, j, journalPath, hooks); err != nil {
			return "", err
		}
		return "ROLLED_BACK", nil
	default:
		return "", fmt.Errorf("unknown restore journal state %q (fail-closed, no files deleted)", j.State)
	}
}

type restoreArtifactSpec struct {
	name      string
	hadPrev   bool
	hasNew    bool
	active    string
	prev      string
	stage     string
	afterHook func(*RecoveryHooks) func() error
}

func artifactSpecs(j restoreJournal) []restoreArtifactSpec {
	specs := []restoreArtifactSpec{
		{
			name:      "db",
			hadPrev:   j.HadPrevDB,
			hasNew:    true,
			active:    j.TargetDBPath,
			prev:      filepath.Join(j.PrevDir, "openportfolio.sqlite"),
			stage:     filepath.Join(j.StageDir, "openportfolio.sqlite"),
			afterHook: func(h *RecoveryHooks) func() error { return h.AfterRestoreDB },
		},
		{
			name:      "wal",
			hadPrev:   j.HadPrevWAL,
			hasNew:    false,
			active:    j.TargetDBPath + "-wal",
			prev:      filepath.Join(j.PrevDir, "openportfolio.sqlite-wal"),
			afterHook: func(h *RecoveryHooks) func() error { return h.AfterRestoreWAL },
		},
		{
			name:      "shm",
			hadPrev:   j.HadPrevSHM,
			hasNew:    false,
			active:    j.TargetDBPath + "-shm",
			prev:      filepath.Join(j.PrevDir, "openportfolio.sqlite-shm"),
			afterHook: func(h *RecoveryHooks) func() error { return h.AfterRestoreSHM },
		},
		{
			name:      "journal",
			hadPrev:   j.HadPrevJournal,
			hasNew:    false,
			active:    j.TargetDBPath + "-journal",
			prev:      filepath.Join(j.PrevDir, "openportfolio.sqlite-journal"),
			afterHook: func(h *RecoveryHooks) func() error { return h.AfterRestoreJournal },
		},
	}
	if j.TargetReceiptsDir != "" {
		specs = append(specs, restoreArtifactSpec{
			name:      "receipts",
			hadPrev:   j.HadPrevReceipts,
			hasNew:    j.HasNewReceipts,
			active:    j.TargetReceiptsDir,
			prev:      filepath.Join(j.PrevDir, "receipts"),
			stage:     filepath.Join(j.StageDir, "receipts"),
			afterHook: func(h *RecoveryHooks) func() error { return h.AfterRestoreReceipts },
		})
	}
	if j.TargetConfigDir != "" {
		specs = append(specs, restoreArtifactSpec{
			name:      "config",
			hadPrev:   j.HadPrevConfig,
			hasNew:    j.HasNewConfig,
			active:    j.TargetConfigDir,
			prev:      filepath.Join(j.PrevDir, "config"),
			stage:     filepath.Join(j.StageDir, "config"),
			afterHook: func(h *RecoveryHooks) func() error { return h.AfterRestoreConfig },
		})
	}
	return specs
}

func verifyPrevDirComplete(j restoreJournal) error {
	for _, sp := range artifactSpecs(j) {
		if sp.hadPrev && !fileExists(sp.prev) {
			return fmt.Errorf("previous generation artifact %s missing from prevDir %s", sp.name, j.PrevDir)
		}
	}
	return nil
}

// rollbackFromJournal implements non-destructive, idempotent, fail-closed recovery for PREPARING_PREV,
// SWAPPING_NEW, ROLLING_BACK, and legacy SWAPPING journals (N-01, N-02).
// INVARIANT: An intact active artifact is NEVER removed unless a verified previous copy exists in PrevDir
// (or !hadPrev and the file was placed from StageDir). Destructive cleanup runs ONLY after full verification.
func rollbackFromJournal(ctx context.Context, j restoreJournal, journalPath string, hooks *RecoveryHooks) error {
	ioH := ioHooksFromRecovery(hooks)
	specs := artifactSpecs(j)

	switch j.State {
	case "PREPARING_PREV":
		// ZERO staged files have been moved to active paths.
		// Never delete any active artifact! Move back ONLY artifacts that were moved to PrevDir.
		for _, sp := range specs {
			inPrev := fileExists(sp.prev)
			inActive := fileExists(sp.active)
			switch {
			case inPrev && inActive:
				return fmt.Errorf("ambiguous PREPARING_PREV state for %s: both active and prevDir copies exist (fail-closed)", sp.name)
			case inPrev && !inActive:
				if err := renameSync(sp.prev, sp.active, ioH); err != nil {
					return fmt.Errorf("rollback %s from prevDir: %w", sp.name, err)
				}
				if err := runRecoveryHook(hooks, sp.afterHook); err != nil {
					return err
				}
			case !inPrev && inActive:
				// Intact previous artifact never left active path -> leave untouched!
			case !inPrev && !inActive && sp.hadPrev:
				return fmt.Errorf("missing previous artifact %s in both active path and prevDir (fail-closed)", sp.name)
			}
		}

	case "SWAPPING_NEW":
		// Every HadPrev* artifact MUST exist in PrevDir before we begin replacing active staged files.
		// Fail closed without deleting anything if PrevDir is incomplete or corrupted!
		if err := verifyPrevDirComplete(j); err != nil {
			return fmt.Errorf("cannot roll back SWAPPING_NEW (fail-closed, no files deleted): %w", err)
		}
		if err := runRecoveryHook(hooks, func(h *RecoveryHooks) func() error { return h.BeforeTransitionRollingBack }); err != nil {
			return err
		}
		j.State = "ROLLING_BACK"
		if err := writeJournalAtomic(journalPath, j, ioH); err != nil {
			return fmt.Errorf("transition restore journal to ROLLING_BACK: %w", err)
		}
		if err := executeRollingBack(j, specs, hooks, ioH); err != nil {
			return err
		}

	case "ROLLING_BACK":
		if err := executeRollingBack(j, specs, hooks, ioH); err != nil {
			return err
		}

	case "ROLLING_BACK_VERIFIED":
		// All previous artifacts were already restored and verified (SQLite may have cleanly
		// checkpointed & removed -wal/-shm during verification). Re-verify DB & finish cleanup.

	case "SWAPPING":
		// Legacy pre-M4.2 journal compatibility: apply strict non-destructive per-artifact rules!
		// NEVER delete an active artifact unless its replacement actually exists in PrevDir (or !hadPrev & staged moved).
		for _, sp := range specs {
			inPrev := fileExists(sp.prev)
			inActive := fileExists(sp.active)
			if sp.hadPrev {
				switch {
				case inPrev && !inActive:
					if err := renameSync(sp.prev, sp.active, ioH); err != nil {
						return fmt.Errorf("legacy rollback %s: %w", sp.name, err)
					}
					if err := runRecoveryHook(hooks, sp.afterHook); err != nil {
						return err
					}
				case inPrev && inActive:
					// PrevDir has the preserved previous copy -> safe to replace active staged copy.
					if err := os.RemoveAll(sp.active); err != nil {
						return fmt.Errorf("remove staged %s during legacy rollback: %w", sp.name, err)
					}
					if err := renameSync(sp.prev, sp.active, ioH); err != nil {
						return fmt.Errorf("legacy rollback %s: %w", sp.name, err)
					}
					if err := runRecoveryHook(hooks, sp.afterHook); err != nil {
						return err
					}
				case !inPrev && inActive:
					// Active path still holds the intact previous artifact (N-01 / N-02 crash before move):
					// leave completely UNTOUCHED!
					if sp.name == "db" && j.ExpectedDBSHA256 != "" && j.PrevDBSHA256 != "" && j.PrevDBSHA256 != j.ExpectedDBSHA256 {
						if h, err := streamFileSHA256(sp.active); err == nil && h == j.ExpectedDBSHA256 {
							return fmt.Errorf("legacy SWAPPING ambiguous state: active DB matches new staged hash while prevDB is missing (fail-closed)")
						}
					}
				case !inPrev && !inActive:
					return fmt.Errorf("legacy rollback missing previous artifact %s (fail-closed)", sp.name)
				}
			} else if sp.hasNew && inActive && (sp.stage == "" || !fileExists(sp.stage)) {
				if err := os.RemoveAll(sp.active); err != nil {
					return fmt.Errorf("remove staged %s (no prev): %w", sp.name, err)
				}
			}
		}

	default:
		return fmt.Errorf("unsupported rollback journal state %q (fail-closed)", j.State)
	}

	// Post-rollback verification BEFORE any destructive cleanup of PrevDir / StageDir / journal!
	if j.HadPrevDB {
		if !fileExists(j.TargetDBPath) {
			return fmt.Errorf("post-rollback verification failed: active DB missing (fail-closed)")
		}
		if err := verifyRecoveredActiveSQLite(ctx, j.TargetDBPath); err != nil {
			return fmt.Errorf("post-rollback SQLite verification failed (fail-closed): %w", err)
		}
	}
	if j.HadPrevReceipts && j.TargetReceiptsDir != "" && !fileExists(j.TargetReceiptsDir) {
		return fmt.Errorf("post-rollback verification failed: active receipts dir missing (fail-closed)")
	}
	if j.HadPrevConfig && j.TargetConfigDir != "" && !fileExists(j.TargetConfigDir) {
		return fmt.Errorf("post-rollback verification failed: active config dir missing (fail-closed)")
	}

	// Persist ROLLING_BACK_VERIFIED before cleanup so a crash right before/during cleanup
	// resumes idempotently even after SQLite cleanly checkpointed & removed -wal during verification.
	if j.State != "ROLLING_BACK_VERIFIED" {
		j.State = "ROLLING_BACK_VERIFIED"
		if err := writeJournalAtomic(journalPath, j, ioH); err != nil {
			return fmt.Errorf("persist ROLLING_BACK_VERIFIED journal: %w", err)
		}
	}

	if err := runRecoveryHook(hooks, func(h *RecoveryHooks) func() error { return h.BeforeCleanup }); err != nil {
		return err
	}

	return cleanupRestoreArtifacts(j.PrevDir, j.StageDir, journalPath, j.TargetDir, ioH)
}

func executeRollingBack(j restoreJournal, specs []restoreArtifactSpec, hooks *RecoveryHooks, ioH fsIOHooks) error {
	for _, sp := range specs {
		inPrev := fileExists(sp.prev)
		inActive := fileExists(sp.active)
		if sp.hadPrev {
			switch {
			case inPrev:
				// Verified previous copy is intact in PrevDir -> safe to remove any staged active copy and move prev back.
				if inActive {
					if err := os.RemoveAll(sp.active); err != nil {
						return fmt.Errorf("remove staged %s before restoring previous copy: %w", sp.name, err)
					}
				}
				if err := renameSync(sp.prev, sp.active, ioH); err != nil {
					return fmt.Errorf("restore previous %s: %w", sp.name, err)
				}
				if err := runRecoveryHook(hooks, sp.afterHook); err != nil {
					return err
				}
			case !inPrev && inActive:
				// Already restored by an earlier interrupted ROLLING_BACK attempt (idempotent resume!).
				// Guard against missing prevDB when activeDB is still the new staged DB.
				if sp.name == "db" && j.ExpectedDBSHA256 != "" && j.PrevDBSHA256 != "" && j.PrevDBSHA256 != j.ExpectedDBSHA256 {
					if h, err := streamFileSHA256(sp.active); err == nil && h == j.ExpectedDBSHA256 {
						return fmt.Errorf("ROLLING_BACK fail-closed: prevDB missing while activeDB still matches staged backup hash")
					}
				}
			default:
				return fmt.Errorf("ROLLING_BACK fail-closed: previous artifact %s missing from both active path and prevDir", sp.name)
			}
		} else {
			// Target previously had NO copy of this artifact (e.g., fresh empty target restore):
			// clean up any staged copy placed during SWAPPING_NEW.
			if inActive && (sp.hasNew || !j.HadPrevDB) {
				if err := os.RemoveAll(sp.active); err != nil {
					return fmt.Errorf("cleanup staged %s (no previous artifact): %w", sp.name, err)
				}
				if err := syncDir(filepath.Dir(sp.active), ioH); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// verifyRecoveredActiveSQLite verifies an exclusively locked restored/rolled-back active SQLite DB.
// Unlike inspectAndVerifySQLiteFile (mode=ro), it opens mode=rwc=rw so SQLite can cleanly replay
// any preserved uncheckpointed -wal sidecar before executing PRAGMA integrity_check and foreign_key_check!
func verifyRecoveredActiveSQLite(ctx context.Context, dbPath string) error {
	uriPath := filepath.ToSlash(dbPath)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	u := url.URL{Scheme: "file", Path: uriPath}
	q := u.Query()
	q.Add("mode", "rw")
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "busy_timeout(5000)")
	u.RawQuery = q.Encode()

	conn, err := sql.Open("sqlite", u.String())
	if err != nil {
		return fmt.Errorf("open recovered db: %w", err)
	}
	defer conn.Close()

	var integrity string
	if err := conn.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil {
		return fmt.Errorf("recovered PRAGMA integrity_check query failed: %w", err)
	}
	if !strings.EqualFold(integrity, "ok") {
		return fmt.Errorf("recovered PRAGMA integrity_check failed: %s", integrity)
	}

	fkRows, err := conn.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return fmt.Errorf("recovered PRAGMA foreign_key_check query failed: %w", err)
	}
	fkViolations := 0
	for fkRows.Next() {
		fkViolations++
	}
	if err := fkRows.Err(); err != nil {
		_ = fkRows.Close()
		return err
	}
	_ = fkRows.Close()
	if fkViolations > 0 {
		return fmt.Errorf("recovered PRAGMA foreign_key_check reported %d violation(s)", fkViolations)
	}
	return nil
}

func verifyActiveTargetGeneration(ctx context.Context, targetDB, targetReceipts, targetConfig string, m Manifest) error {
	dbHash, err := streamFileSHA256(targetDB)
	if err != nil {
		return fmt.Errorf("hash restored db: %w", err)
	}
	if dbHash != m.DatabaseSHA256 {
		return fmt.Errorf("restored db checksum mismatch")
	}
	if _, err := inspectAndVerifySQLiteFile(ctx, targetDB); err != nil {
		return err
	}
	for rel, expected := range m.ReceiptFiles {
		h, err := streamFileSHA256(filepath.Join(targetReceipts, filepath.FromSlash(rel)))
		if err != nil {
			return fmt.Errorf("hash restored receipt %s: %w", rel, err)
		}
		if h != expected {
			return fmt.Errorf("restored receipt checksum mismatch for %s", rel)
		}
	}
	for rel, expected := range m.ConfigFiles {
		h, err := streamFileSHA256(filepath.Join(targetConfig, filepath.FromSlash(rel)))
		if err != nil {
			return fmt.Errorf("hash restored config %s: %w", rel, err)
		}
		if h != expected {
			return fmt.Errorf("restored config checksum mismatch for %s", rel)
		}
	}
	return nil
}

func inspectAndVerifySQLiteFile(ctx context.Context, dbPath string) (sqliteInspection, error) {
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
		return sqliteInspection{}, fmt.Errorf("open verification db: %w", err)
	}
	defer conn.Close()

	var integrity string
	if err := conn.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil {
		return sqliteInspection{}, fmt.Errorf("PRAGMA integrity_check query failed: %w", err)
	}
	if !strings.EqualFold(integrity, "ok") {
		return sqliteInspection{}, fmt.Errorf("PRAGMA integrity_check failed: %s", integrity)
	}

	fkRows, err := conn.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return sqliteInspection{}, fmt.Errorf("PRAGMA foreign_key_check query failed: %w", err)
	}
	fkViolations := 0
	for fkRows.Next() {
		fkViolations++
	}
	if err := fkRows.Err(); err != nil {
		fkRows.Close()
		return sqliteInspection{}, err
	}
	fkRows.Close()
	if fkViolations > 0 {
		return sqliteInspection{}, fmt.Errorf("PRAGMA foreign_key_check reported %d violation(s)", fkViolations)
	}

	out := sqliteInspection{
		importDocuments: map[string]string{},
	}
	_ = conn.QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&out.sqliteVersion)
	if err := conn.QueryRowContext(ctx, "SELECT COUNT(*), COALESCE(MAX(version), 0) FROM schema_migrations").Scan(&out.migrationCount, &out.maxMigrationVersion); err != nil {
		return sqliteInspection{}, fmt.Errorf("verify schema_migrations table: %w", err)
	}
	if out.migrationCount == 0 {
		return sqliteInspection{}, fmt.Errorf("backup database contains zero applied schema migrations")
	}
	_ = conn.QueryRowContext(ctx, "SELECT input_revision FROM domain_state WHERE id = 1").Scan(&out.inputRevision)
	_ = conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM ledger_events").Scan(&out.ledgerEventCount)

	docRows, err := conn.QueryContext(ctx, "SELECT id, sha256_hash FROM import_documents")
	if err == nil {
		for docRows.Next() {
			var id, sha string
			if err := docRows.Scan(&id, &sha); err == nil {
				out.importDocuments[id] = sha
			}
		}
		_ = docRows.Close()
	}

	return out, nil
}

func buildSHA256Sums(m Manifest) string {
	type entry struct{ path, hash string }
	entries := []entry{{m.DatabaseFile, m.DatabaseSHA256}}
	for rel, h := range m.ReceiptFiles {
		entries = append(entries, entry{path.Join("receipts", rel), h})
	}
	for rel, h := range m.ConfigFiles {
		entries = append(entries, entry{path.Join("config", rel), h})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].path < entries[j].path })
	var sb strings.Builder
	for _, e := range entries {
		sb.WriteString(e.hash)
		sb.WriteString("  ")
		sb.WriteString(e.path)
		sb.WriteByte('\n')
	}
	return sb.String()
}

func parseSHA256Sums(raw []byte) (map[string]string, error) {
	out := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(string(raw)))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "  ", 2)
		if len(parts) != 2 || len(parts[0]) != 64 || strings.TrimSpace(parts[1]) == "" {
			return nil, fmt.Errorf("malformed SHA256SUMS line")
		}
		rel, err := validateRelativeBundlePath(strings.TrimSpace(parts[1]))
		if err != nil {
			return nil, err
		}
		out[rel] = parts[0]
	}
	return out, sc.Err()
}

type fsIOHooks struct {
	onRename  func(src, dst string) error
	onSyncDir func(dir string) error
	onCleanup func(path string) error
}

func ioHooksFromRestore(h *RestoreHooks) fsIOHooks {
	if h == nil {
		return fsIOHooks{}
	}
	return fsIOHooks{onRename: h.OnRename, onSyncDir: h.OnSyncDir, onCleanup: h.OnCleanup}
}

func ioHooksFromRecovery(h *RecoveryHooks) fsIOHooks {
	if h == nil {
		return fsIOHooks{}
	}
	return fsIOHooks{onRename: h.OnRename, onSyncDir: h.OnSyncDir, onCleanup: h.OnCleanup}
}

func runRestoreHook(hooks *RestoreHooks, sel func(*RestoreHooks) func() error) error {
	if hooks == nil {
		return nil
	}
	fn := sel(hooks)
	if fn == nil {
		return nil
	}
	return fn()
}

func runRecoveryHook(hooks *RecoveryHooks, sel func(*RecoveryHooks) func() error) error {
	if hooks == nil {
		return nil
	}
	fn := sel(hooks)
	if fn == nil {
		return nil
	}
	return fn()
}

func syncDir(dir string, ioH fsIOHooks) error {
	if dir == "" {
		return nil
	}
	if ioH.onSyncDir != nil {
		if err := ioH.onSyncDir(dir); err != nil {
			return err
		}
	}
	if runtime.GOOS == "windows" {
		// Windows directory handles do not support FlushFileBuffers/Sync.
		return nil
	}
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	syncErr := f.Sync()
	closeErr := f.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

func renameSync(src, dst string, ioH fsIOHooks) error {
	if ioH.onRename != nil {
		if err := ioH.onRename(src, dst); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return err
	}
	if err := os.Rename(src, dst); err != nil {
		return err
	}
	if err := syncDir(filepath.Dir(dst), ioH); err != nil {
		return err
	}
	if filepath.Dir(src) != filepath.Dir(dst) {
		if err := syncDir(filepath.Dir(src), ioH); err != nil {
			return err
		}
	}
	return nil
}

func moveIfPresentSync(src, dst string, ioH fsIOHooks) error {
	if !fileExists(src) {
		return nil
	}
	return renameSync(src, dst, ioH)
}

func cleanupRestoreArtifacts(prevDir, stageDir, journalPath, targetDir string, ioH fsIOHooks) error {
	removePath := func(p string, all bool) error {
		if p == "" {
			return nil
		}
		if ioH.onCleanup != nil {
			if err := ioH.onCleanup(p); err != nil {
				return err
			}
		}
		if all {
			return os.RemoveAll(p)
		}
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := removePath(prevDir, true); err != nil {
		return fmt.Errorf("cleanup prevDir: %w", err)
	}
	if err := removePath(stageDir, true); err != nil {
		return fmt.Errorf("cleanup stageDir: %w", err)
	}
	if err := removePath(journalPath, false); err != nil {
		return fmt.Errorf("cleanup restore journal: %w", err)
	}
	if err := syncDir(targetDir, ioH); err != nil {
		return fmt.Errorf("sync targetDir after cleanup: %w", err)
	}
	return nil
}

func writeJournalAtomic(journalPath string, j restoreJournal, ioH fsIOHooks) error {
	b, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return err
	}
	tmpPath := journalPath + ".tmp"
	if err := writeFileSync(tmpPath, b, 0o640); err != nil {
		return err
	}
	// Windows os.Rename may fail if destination exists; overwrite cleanly.
	if err := os.Rename(tmpPath, journalPath); err != nil {
		_ = os.Remove(journalPath)
		if err2 := os.Rename(tmpPath, journalPath); err2 != nil {
			_ = os.Remove(tmpPath)
			return err2
		}
	}
	return syncDir(filepath.Dir(journalPath), ioH)
}

func writeFileSync(dst string, data []byte, perm fs.FileMode) error {
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(dst)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(dst)
		return err
	}
	return f.Close()
}

func fileExists(p string) bool {
	if p == "" {
		return false
	}
	_, err := os.Lstat(p)
	return err == nil
}

func moveIfPresent(src, dst string) error {
	if !fileExists(src) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return err
	}
	return os.Rename(src, dst)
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
		if rel == "." {
			return nil
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dstDir, rel), 0o750)
		}
		// Skip internal temp files if a concurrent upload hasn't renamed yet.
		if strings.HasPrefix(d.Name(), ".") && strings.HasSuffix(d.Name(), ".tmp") {
			return nil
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
