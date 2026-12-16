package backup

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode"

	"dev.openportfolio/app/internal/domain"
)

const (
	lockFilename             = ".openportfolio.lock"
	installationMarkerFile   = ".openportfolio.installation.json"
	quarantineMarkerFile     = ".openportfolio.quarantine.json"
	defaultDBFilename        = "openportfolio.sqlite"
	defaultReceiptsDirName   = "receipts"
	defaultConfigDirName     = "config"
	defaultBackupsDirName    = "backups"
	txPrefix                 = ".restore-tx-"
	prepPrefix               = ".restore-prep-"
	legacyStagePrefix        = ".restore-stage-"
	legacyPrevPrefix         = ".restore-prev-"
	backupStagePrefix        = ".staging-"
	verifyScratchPrefix      = ".verify-scratch-"
	applyingMarkerFilename   = "01-applying.json"
	doneMarkerFilename       = "02-done.json"
	maxMarkerJSONBytes       = 8 << 20 // 8 MiB
	maxSHA256SumsBytes       = 4 << 20 // 4 MiB
)

// TargetLayout binds all restore, recovery, and startup operations to a single canonical targetDir
// with direct single-segment child artifact names (B-02, D-04).
type TargetLayout struct {
	TargetDir   string `json:"-"`
	DBFile      string `json:"dbFile"`
	ReceiptsDir string `json:"receiptsDir"`
	ConfigDir   string `json:"configDir"`
}

// Equal reports exact byte-for-byte equality of layout artifact names.
func (l TargetLayout) Equal(other TargetLayout) bool {
	return l.DBFile == other.DBFile && l.ReceiptsDir == other.ReceiptsDir && l.ConfigDir == other.ConfigDir
}

// DBPath returns the full path of the active SQLite DB inside TargetDir.
func (l TargetLayout) DBPath() string { return filepath.Join(l.TargetDir, l.DBFile) }

// WALFile returns the single-segment WAL sidecar filename.
func (l TargetLayout) WALFile() string { return l.DBFile + "-wal" }

// SHMFile returns the single-segment derived SHM sidecar filename.
func (l TargetLayout) SHMFile() string { return l.DBFile + "-shm" }

// JournalFile returns the single-segment rollback journal sidecar filename.
func (l TargetLayout) JournalFile() string { return l.DBFile + "-journal" }

// ReceiptsPath returns the full path of the active receipts directory inside TargetDir.
func (l TargetLayout) ReceiptsPath() string { return filepath.Join(l.TargetDir, l.ReceiptsDir) }

// ConfigPath returns the full path of the active config directory inside TargetDir.
func (l TargetLayout) ConfigPath() string { return filepath.Join(l.TargetDir, l.ConfigDir) }

// DefaultTargetLayout constructs the canonical default TargetLayout for targetDir.
func DefaultTargetLayout(targetDir string) (TargetLayout, error) {
	return ResolveTargetLayoutFromDir(targetDir, defaultDBFilename, defaultReceiptsDirName, defaultConfigDirName)
}

// ResolveTargetLayoutFromDir validates targetDir and direct single-segment artifact names.
func ResolveTargetLayoutFromDir(targetDir, dbFile, receiptsDir, configDir string) (TargetLayout, error) {
	if strings.TrimSpace(targetDir) == "" {
		return TargetLayout{}, domain.ValidationError("INVALID_TARGET_DIR", "target directory is required")
	}
	if strings.TrimSpace(dbFile) == "" {
		dbFile = defaultDBFilename
	}
	if strings.TrimSpace(receiptsDir) == "" {
		receiptsDir = defaultReceiptsDirName
	}
	if strings.TrimSpace(configDir) == "" {
		configDir = defaultConfigDirName
	}
	canonDir, err := canonicalizeExistingOrParentDir(targetDir)
	if err != nil {
		return TargetLayout{}, err
	}
	layout := TargetLayout{
		TargetDir:   canonDir,
		DBFile:      dbFile,
		ReceiptsDir: receiptsDir,
		ConfigDir:   configDir,
	}
	if err := ValidateTargetLayoutNames(layout); err != nil {
		return TargetLayout{}, err
	}
	return layout, nil
}

// ResolveTargetLayout validates full target paths and enforces that DB, receipts, and config
// are direct single-segment children inside the canonical targetDir (B-02: rejects external paths).
func ResolveTargetLayout(targetDBPath, targetReceiptsDir, targetConfigDir string) (TargetLayout, error) {
	if strings.TrimSpace(targetDBPath) == "" {
		return TargetLayout{}, domain.ValidationError("INVALID_RESTORE_OPTIONS", "targetDbPath is required")
	}
	absDB, err := filepath.Abs(targetDBPath)
	if err != nil {
		return TargetLayout{}, domain.ValidationError("INVALID_TARGET_PATH", "cannot resolve targetDbPath")
	}
	rawTargetDir := filepath.Dir(absDB)
	dbFile := filepath.Base(absDB)

	canonDir, err := canonicalizeExistingOrParentDir(rawTargetDir)
	if err != nil {
		return TargetLayout{}, err
	}

	resolveChild := func(rawPath, defaultName, field string) (string, error) {
		if strings.TrimSpace(rawPath) == "" {
			return defaultName, nil
		}
		absP, err := filepath.Abs(rawPath)
		if err != nil {
			return "", domain.ValidationError("INVALID_TARGET_PATH", fmt.Sprintf("cannot resolve %s", field))
		}
		parentCanon, err := canonicalizeExistingOrParentDir(filepath.Dir(absP))
		if err != nil {
			return "", err
		}
		if !sameCanonicalDirPath(parentCanon, canonDir) {
			return "", domain.ValidationError("EXTERNAL_TARGET_PATH_UNSUPPORTED",
				fmt.Sprintf("%s must be a direct child of target directory", field))
		}
		return filepath.Base(absP), nil
	}

	recName, err := resolveChild(targetReceiptsDir, defaultReceiptsDirName, "targetReceiptsDir")
	if err != nil {
		return TargetLayout{}, err
	}
	cfgName, err := resolveChild(targetConfigDir, defaultConfigDirName, "targetConfigDir")
	if err != nil {
		return TargetLayout{}, err
	}

	layout := TargetLayout{
		TargetDir:   canonDir,
		DBFile:      dbFile,
		ReceiptsDir: recName,
		ConfigDir:   cfgName,
	}
	if err := ValidateTargetLayoutNames(layout); err != nil {
		return TargetLayout{}, err
	}
	return layout, nil
}

// ValidateTargetLayoutNames validates DBFile, ReceiptsDir, and ConfigDir against strict
// single-segment grammar, case-insensitive reserved names, Windows device names, ADS,
// trailing dots/spaces, and case-folded collisions among all active artifacts (B-02, D-07).
func ValidateTargetLayoutNames(l TargetLayout) error {
	if err := ValidateSingleSegmentArtifactName(l.DBFile, "dbFile"); err != nil {
		return err
	}
	if err := ValidateSingleSegmentArtifactName(l.ReceiptsDir, "receiptsDir"); err != nil {
		return err
	}
	if err := ValidateSingleSegmentArtifactName(l.ConfigDir, "configDir"); err != nil {
		return err
	}
	// Check case-folded uniqueness across all 6 active artifact names.
	names := []struct {
		label string
		val   string
	}{
		{"dbFile", l.DBFile},
		{"walFile", l.WALFile()},
		{"shmFile", l.SHMFile()},
		{"journalFile", l.JournalFile()},
		{"receiptsDir", l.ReceiptsDir},
		{"configDir", l.ConfigDir},
	}
	seen := make(map[string]string, len(names))
	for _, item := range names {
		if err := ValidateSingleSegmentArtifactName(item.val, item.label); err != nil {
			return err
		}
		folded := strings.ToLower(item.val)
		if prev, dup := seen[folded]; dup {
			return domain.ValidationError("TARGET_LAYOUT_NAME_COLLISION",
				fmt.Sprintf("target layout names collide (case-insensitive): %s and %s", prev, item.label))
		}
		seen[folded] = item.label
	}
	return nil
}

var reservedWindowsDevices = map[string]bool{
	"con": true, "prn": true, "aux": true, "nul": true,
	"com1": true, "com2": true, "com3": true, "com4": true, "com5": true,
	"com6": true, "com7": true, "com8": true, "com9": true,
	"lpt1": true, "lpt2": true, "lpt3": true, "lpt4": true, "lpt5": true,
	"lpt6": true, "lpt7": true, "lpt8": true, "lpt9": true,
}

var reservedTargetNamesLower = map[string]bool{
	strings.ToLower(lockFilename):           true,
	strings.ToLower(installationMarkerFile): true,
	strings.ToLower(quarantineMarkerFile):   true,
	strings.ToLower(defaultBackupsDirName):  true,
	"manifest.json":                         true,
	"sha256sums":                            true,
	".restore-journal.json":                 true,
	".restore-journal.json.tmp":             true,
	".restore-journal.done.json":            true,
}

// reservedTargetPrefixesLower defines ALL internal temporary/recovery/marker/scratch prefixes
// centrally so authorized active layout artifacts can NEVER collide with cleanup targets (B1, M-01, L-08).
var reservedTargetPrefixesLower = []string{
	".restore-",
	".openportfolio.",
	strings.ToLower(verifyScratchPrefix),
	strings.ToLower(backupStagePrefix),
}

// IsReservedTargetName reports whether name collides (case-insensitively) with any internal
// OpenPortfolio reserved name or reserved temporary/recovery/scratch prefix (M-01, L-08).
func IsReservedTargetName(name string) bool {
	lower := strings.ToLower(name)
	if reservedTargetNamesLower[lower] {
		return true
	}
	for _, pfx := range reservedTargetPrefixesLower {
		if strings.HasPrefix(lower, pfx) {
			return true
		}
	}
	return false
}

// isActiveLayoutEntry reports whether name (case-insensitively) matches ANY active artifact in layout.
// Used as defense-in-depth before any cleanup candidate is ever removed (B1, M-01).
func isActiveLayoutEntry(name string, l TargetLayout) bool {
	lower := strings.ToLower(name)
	for _, active := range []string{
		l.DBFile,
		l.WALFile(),
		l.SHMFile(),
		l.JournalFile(),
		l.ReceiptsDir,
		l.ConfigDir,
	} {
		if active != "" && strings.ToLower(active) == lower {
			return true
		}
	}
	return false
}

// ValidateSingleSegmentArtifactName enforces strict single-segment path safety for both
// TargetLayout artifact names and Manifest databaseFile (B-02, D-07, D-10, M-01, L-08).
// Top-level active artifacts MUST NOT start with '.' and MUST NOT collide with reserved names/prefixes.
func ValidateSingleSegmentArtifactName(name, field string) error {
	if err := validatePathSegmentCommon(name, field); err != nil {
		return err
	}
	if strings.HasPrefix(name, ".") {
		return domain.ValidationError("RESERVED_ARTIFACT_NAME",
			fmt.Sprintf("%s must not start with a leading dot (%q)", field, name))
	}
	if IsReservedTargetName(name) {
		return domain.ValidationError("RESERVED_ARTIFACT_NAME",
			fmt.Sprintf("%s uses reserved name %q", field, name))
	}
	return nil
}

// validatePathSegmentCommon checks a single filename/directory segment for separators,
// traversal, control characters, trailing dot/space, ADS colons, and Windows device names.
func validatePathSegmentCommon(seg, field string) error {
	if seg == "" || seg == "." || seg == ".." {
		return domain.ValidationError("INVALID_ARTIFACT_NAME", fmt.Sprintf("%s must be a non-empty valid segment", field))
	}
	if len(seg) > 255 {
		return domain.ValidationError("INVALID_ARTIFACT_NAME", fmt.Sprintf("%s exceeds maximum segment length", field))
	}
	if strings.ContainsAny(seg, `/\:`) {
		return domain.ValidationError("INVALID_ARTIFACT_NAME", fmt.Sprintf("%s must not contain path separators or colons", field))
	}
	if strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") || strings.HasPrefix(seg, " ") {
		return domain.ValidationError("INVALID_ARTIFACT_NAME", fmt.Sprintf("%s must not have leading space or trailing dot/space", field))
	}
	for _, r := range seg {
		if r == 0 || r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			return domain.ValidationError("INVALID_ARTIFACT_NAME", fmt.Sprintf("%s contains control character", field))
		}
	}
	// Check Windows reserved device names (with or without extension, e.g. "NUL" or "NUL.txt").
	base := strings.ToLower(seg)
	if dot := strings.IndexByte(base, '.'); dot >= 0 {
		base = base[:dot]
	}
	if reservedWindowsDevices[base] {
		return domain.ValidationError("INVALID_ARTIFACT_NAME", fmt.Sprintf("%s uses reserved Windows device name %q", field, seg))
	}
	return nil
}

// validateSafeRelativePath validates a normalized multi-segment POSIX relative path (for bundle receipts/config)
// rejecting empty segments, "." / "..", backslashes, drive/ADS colons, control chars, trailing dots/spaces,
// and Windows device names on every segment (D-10).
func validateSafeRelativePath(rel, field string) (string, error) {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.HasSuffix(rel, "/") || strings.ContainsRune(rel, '\\') || strings.ContainsRune(rel, 0) {
		return "", domain.ValidationError("INVALID_RELATIVE_PATH", fmt.Sprintf("invalid %s path", field))
	}
	parts := strings.Split(rel, "/")
	for _, seg := range parts {
		if err := validatePathSegmentCommon(seg, field); err != nil {
			return "", err
		}
	}
	cleaned := path.Clean(rel)
	if cleaned != rel {
		return "", domain.ValidationError("INVALID_RELATIVE_PATH", fmt.Sprintf("non-canonical %s path", field))
	}
	return cleaned, nil
}

// ValidateOpID checks that opID is exactly 32 lowercase hex characters (128-bit crypto/rand, B-15).
func ValidateOpID(opID string) error {
	if len(opID) != 32 {
		return domain.ValidationError("INVALID_OP_ID", "opId must be 32 lowercase hex characters")
	}
	for i := 0; i < len(opID); i++ {
		c := opID[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return domain.ValidationError("INVALID_OP_ID", "opId must be lowercase hex")
		}
	}
	return nil
}

// ValidateLowerHex64 validates a 64-character lowercase SHA-256 hex digest.
func ValidateLowerHex64(h string) bool {
	if len(h) != 64 {
		return false
	}
	for i := 0; i < 64; i++ {
		c := h[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func newOpID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate opId: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

func newNonce() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate nonce: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// ValidateConfigFilesInLayout enforces D-04/B-15: OPENPORTFOLIO_CONFIG_FILES must reside strictly
// inside <canonicalTargetDir>/<configDir> (regular non-symlink non-secret files).
func ValidateConfigFilesInLayout(layout TargetLayout, configFiles []string) error {
	if len(configFiles) == 0 {
		return nil
	}
	cfgDir := layout.ConfigPath()
	seenFolded := map[string]bool{}
	for _, raw := range configFiles {
		absCfg, err := filepath.Abs(raw)
		if err != nil {
			return domain.ValidationError("INVALID_CONFIG_FILE", "cannot resolve config file path")
		}
		parentCanon, err := canonicalizeExistingOrParentDir(filepath.Dir(absCfg))
		if err != nil {
			return err
		}
		cfgDirCanon, err := canonicalizeExistingOrParentDir(cfgDir)
		if err != nil {
			return err
		}
		if !sameCanonicalDirPath(parentCanon, cfgDirCanon) {
			return domain.ValidationError("EXTERNAL_CONFIG_PATH_UNSUPPORTED",
				fmt.Sprintf("config file %q must reside directly inside %s", filepath.Base(absCfg), layout.ConfigDir))
		}
		base := filepath.Base(absCfg)
		if err := validatePathSegmentCommon(base, "configFile"); err != nil {
			return err
		}
		if err := validateConfigFileForBackup(absCfg); err != nil {
			return err
		}
		folded := strings.ToLower(base)
		if seenFolded[folded] {
			return domain.ValidationError("DUPLICATE_CONFIG_FILENAME", fmt.Sprintf("duplicate config filename %q", base))
		}
		seenFolded[folded] = true
	}
	return nil
}

// canonicalizeExistingOrParentDir resolves abs path and validates that neither the directory
// nor any existing path component traversed is a symlink or Windows reparse point/junction.
func canonicalizeExistingOrParentDir(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", domain.ValidationError("INVALID_TARGET_DIR", "cannot resolve target directory")
	}
	abs = filepath.Clean(abs)
	// Walk from existing ancestor down to abs checking for symlinks/reparse points.
	st, err := os.Lstat(abs)
	if err == nil {
		unsafe, uErr := isReparseOrUnsafePath(abs)
		if uErr != nil {
			return "", domain.ValidationError("UNSAFE_TARGET_DIR", fmt.Sprintf("cannot inspect target directory: %v", uErr))
		}
		if unsafe || !st.IsDir() {
			return "", domain.ValidationError("UNSAFE_TARGET_DIR", "target directory must be a regular non-symlink directory")
		}
		eval, err := filepath.EvalSymlinks(abs)
		if err != nil {
			return "", domain.ValidationError("UNSAFE_TARGET_DIR", fmt.Sprintf("cannot canonicalize target directory: %v", err))
		}
		return filepath.Clean(eval), nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", domain.ValidationError("UNSAFE_TARGET_DIR", fmt.Sprintf("stat target directory: %v", err))
	}
	// Directory does not exist yet: canonicalize nearest existing ancestor and re-append clean relative tail.
	var tail []string
	cur := abs
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", domain.ValidationError("INVALID_TARGET_DIR", "target directory root does not exist")
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		st, err := os.Lstat(cur)
		if err == nil {
			unsafe, uErr := isReparseOrUnsafePath(cur)
			if uErr != nil || unsafe || !st.IsDir() {
				return "", domain.ValidationError("UNSAFE_TARGET_DIR", "target ancestor must be a regular non-symlink directory")
			}
			eval, err := filepath.EvalSymlinks(cur)
			if err != nil {
				return "", domain.ValidationError("UNSAFE_TARGET_DIR", fmt.Sprintf("cannot canonicalize ancestor: %v", err))
			}
			parts := append([]string{filepath.Clean(eval)}, tail...)
			return filepath.Join(parts...), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", domain.ValidationError("UNSAFE_TARGET_DIR", fmt.Sprintf("stat ancestor: %v", err))
		}
	}
}

// EnsureTargetDirSafe creates targetDir safely for mutating entrypoints (serve, backup, restore)
// after checking ancestor non-symlink/reparse safety (D-07). Never called by read-only PlanRestore.
func EnsureTargetDirSafe(targetDir string) (string, error) {
	canon, err := canonicalizeExistingOrParentDir(targetDir)
	if err != nil {
		return "", err
	}
	if st, err := os.Lstat(canon); err == nil {
		unsafe, uErr := isReparseOrUnsafePath(canon)
		if uErr != nil || unsafe || !st.IsDir() {
			return "", domain.ValidationError("UNSAFE_TARGET_DIR", "target directory must be a regular non-symlink directory")
		}
		return canon, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("stat targetDir: %w", err)
	}
	if err := os.MkdirAll(canon, 0o750); err != nil {
		return "", fmt.Errorf("create targetDir: %w", err)
	}
	return canonicalizeExistingOrParentDir(canon)
}

func isRegularSafeMode(m fs.FileMode) bool {
	return m.IsRegular() && m&(fs.ModeSymlink|fs.ModeIrregular|fs.ModeDevice|fs.ModeNamedPipe|fs.ModeSocket) == 0
}

func isDirSafeMode(m fs.FileMode) bool {
	return m.IsDir() && m&(fs.ModeSymlink|fs.ModeIrregular|fs.ModeDevice|fs.ModeNamedPipe|fs.ModeSocket) == 0
}
