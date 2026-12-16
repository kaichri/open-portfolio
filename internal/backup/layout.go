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
	"runtime"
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
	if err := validateRawPathSegments(targetDBPath, "dbFile"); err != nil {
		return TargetLayout{}, err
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
		if err := validateRawPathSegments(rawPath, field); err != nil {
			return "", err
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
	return hasReservedInternalPrefix(name)
}

// hasReservedInternalPrefix reports whether name starts (case-insensitively) with any
// internal OpenPortfolio temporary, recovery, marker, staging, or scratch prefix (M-01, M-03, L-08).
func hasReservedInternalPrefix(name string) bool {
	lower := strings.ToLower(name)
	for _, pfx := range reservedTargetPrefixesLower {
		if strings.HasPrefix(lower, pfx) {
			return true
		}
	}
	return false
}

// IsReservedBackupSegment reports whether seg is forbidden as a backup-root path segment
// inside targetDir (rejects leading dots, all internal prefixes, manifest.json, SHA256SUMS,
// while allowing normal names such as "backups" or "custom-backups", M-03).
func IsReservedBackupSegment(seg string) bool {
	if strings.HasPrefix(seg, ".") {
		return true
	}
	lower := strings.ToLower(seg)
	if lower == strings.ToLower(defaultBackupsDirName) {
		return false
	}
	return reservedTargetNamesLower[lower] || hasReservedInternalPrefix(seg)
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
		if err := validateRawPathSegments(raw, "configFile"); err != nil {
			return err
		}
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
// nor ANY existing ancestor path component from the filesystem root down to dir is a symlink,
// Windows junction, or other reparse point/irregular entry (B1, M-04, L-17).
func canonicalizeExistingOrParentDir(dir string) (string, error) {
	return canonicalizeExistingOrParentDirWithCode(dir, "UNSAFE_TARGET_DIR")
}

// validateRawPathSegments checks all path segments after the volume root against Windows/POSIX
// naming semantics (trailing dot/space, ADS colons, control chars, Windows device names) BEFORE
// filepath.Abs / Win32 GetFullPathNameW (which otherwise silently strips trailing dots/spaces) (M-03).
// Unsupported namespace/device/UNC spellings are rejected first, before any normalization (M-05).
func validateRawPathSegments(rawPath, field string) error {
	if strings.TrimSpace(rawPath) == "" {
		return domain.ValidationError("INVALID_TARGET_PATH", fmt.Sprintf("%s is required", field))
	}
	if err := validateExternalPathForm(rawPath, field); err != nil {
		return err
	}
	rawRest := strings.TrimPrefix(rawPath, filepath.VolumeName(rawPath))
	for _, seg := range strings.FieldsFunc(rawRest, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == "." || seg == ".." {
			continue
		}
		if err := validatePathSegmentCommon(seg, field); err != nil {
			return err
		}
	}
	abs, err := filepath.Abs(rawPath)
	if err != nil {
		return domain.ValidationError("INVALID_TARGET_PATH", fmt.Sprintf("cannot resolve %s", field))
	}
	if runtime.GOOS == "windows" {
		vol := filepath.VolumeName(abs)
		if len(vol) != 2 || vol[1] != ':' || !isASCIIAlpha(vol[0]) || strings.HasPrefix(abs, `\\`) || strings.HasPrefix(abs, `\?\`) || strings.HasPrefix(abs, `\.\`) {
			return domain.ValidationError("UNSUPPORTED_PATH_FORM",
				fmt.Sprintf("%s must resolve to a regular local drive path", field))
		}
	}
	if strings.HasPrefix(abs, "//") || strings.HasPrefix(abs, `\\`) {
		return domain.ValidationError("UNSUPPORTED_PATH_FORM",
			fmt.Sprintf("%s must not use a UNC or namespace path form", field))
	}
	vol := filepath.VolumeName(abs)
	rest := strings.TrimPrefix(abs, vol)
	parts := strings.FieldsFunc(rest, func(r rune) bool { return r == '/' || r == '\\' })
	for _, seg := range parts {
		if err := validatePathSegmentCommon(seg, field); err != nil {
			return err
		}
	}
	return nil
}

func isPathSeparatorChar(c byte) bool {
	return c == '/' || c == '\\'
}

func isASCIIAlpha(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// validateExternalPathForm is the single public-boundary policy for external path inputs (CLI, HTTP,
// direct Go API). Supported are regular local absolute paths (and relative paths resolved against the
// process working directory). Multi-separator UNC/namespace/device spellings (\\?\, \\.\, //?/, //./,
// \\server\share, //server/share, \\?\UNC\..., \??\, mixed-slash variants) and Windows drive-relative
// paths (C:foo) are rejected BEFORE filepath.Abs/filepath.Clean can normalize or strip them (M-05).
func validateExternalPathForm(rawPath, field string) error {
	s := strings.TrimSpace(rawPath)
	if strings.ContainsRune(s, 0) {
		return domain.ValidationError("INVALID_TARGET_PATH", fmt.Sprintf("%s contains NUL character", field))
	}
	norm := strings.ReplaceAll(s, "/", `\`)
	if strings.HasPrefix(norm, `\\`) {
		return domain.ValidationError("UNSUPPORTED_PATH_FORM",
			fmt.Sprintf("%s must not use UNC, extended-length, or device namespace paths", field))
	}
	if runtime.GOOS == "windows" {
		if strings.HasPrefix(norm, `\?\`) || strings.HasPrefix(norm, `\.\`) || strings.HasPrefix(norm, `\??\`) {
			return domain.ValidationError("UNSUPPORTED_PATH_FORM",
				fmt.Sprintf("%s must not use Windows namespace or device paths", field))
		}
		if len(s) >= 2 && isASCIIAlpha(s[0]) && s[1] == ':' && (len(s) == 2 || !isPathSeparatorChar(s[2])) {
			return domain.ValidationError("UNSUPPORTED_PATH_FORM",
				fmt.Sprintf("%s must not be a drive-relative Windows path", field))
		}
	}
	return nil
}

// validatePathChainSafe walks EVERY existing path component top-down from the filesystem root
// down to absPath, rejecting any symlink, Windows junction/reparse point, or non-directory ancestor
// BEFORE any directory creation, enumeration, or cleanup (B1, M-04, L-17).
func validatePathChainSafe(absPath string, requireLeafDir bool, errCode string) error {
	clean := filepath.Clean(absPath)
	var chain []string
	cur := clean
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		chain = append(chain, cur)
		cur = parent
	}
	// Walk top-down (closest to root first) so an ancestor symlink/junction is ALWAYS caught
	// even when deeper components do not exist yet!
	for i := len(chain) - 1; i >= 0; i-- {
		p := chain[i]
		info, err := os.Lstat(p)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				break
			}
			return domain.ValidationError(errCode, fmt.Sprintf("cannot inspect path component %q: %v", filepath.Base(p), err))
		}
		unsafe, uErr := isReparseOrUnsafePath(p)
		if uErr != nil {
			return domain.ValidationError(errCode, fmt.Sprintf("cannot inspect path component %q: %v", filepath.Base(p), uErr))
		}
		if unsafe {
			return domain.ValidationError(errCode, fmt.Sprintf("symlink, junction, or reparse point rejected in path component %q", filepath.Base(p)))
		}
		if i > 0 {
			if !isDirSafeMode(info.Mode()) {
				return domain.ValidationError(errCode, fmt.Sprintf("path ancestor %q must be a regular directory", filepath.Base(p)))
			}
		} else if requireLeafDir && !isDirSafeMode(info.Mode()) {
			return domain.ValidationError(errCode, fmt.Sprintf("path %q must be a regular non-symlink directory", filepath.Base(p)))
		}
	}
	return nil
}

func canonicalizeExistingOrParentDirWithCode(dir, errCode string) (string, error) {
	if err := validateRawPathSegments(dir, "directory"); err != nil {
		return "", err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", domain.ValidationError("INVALID_TARGET_DIR", "cannot resolve directory path")
	}
	abs = filepath.Clean(abs)
	if err := validatePathChainSafe(abs, true, errCode); err != nil {
		return "", err
	}
	if _, err := os.Lstat(abs); err == nil {
		eval, err := filepath.EvalSymlinks(abs)
		if err != nil {
			return "", domain.ValidationError(errCode, fmt.Sprintf("cannot canonicalize directory: %v", err))
		}
		return filepath.Clean(eval), nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", domain.ValidationError(errCode, fmt.Sprintf("stat directory: %v", err))
	}
	// Directory does not exist yet: canonicalize nearest existing ancestor and re-append clean relative tail.
	var tail []string
	cur := abs
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", domain.ValidationError("INVALID_TARGET_DIR", "directory root does not exist")
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if _, err := os.Lstat(cur); err == nil {
			eval, err := filepath.EvalSymlinks(cur)
			if err != nil {
				return "", domain.ValidationError(errCode, fmt.Sprintf("cannot canonicalize ancestor: %v", err))
			}
			parts := append([]string{filepath.Clean(eval)}, tail...)
			return filepath.Join(parts...), nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", domain.ValidationError(errCode, fmt.Sprintf("stat ancestor: %v", err))
		}
	}
}

// relPathIfInsideDir returns (relativePath, true) iff candidate is strictly nested inside dir.
func relPathIfInsideDir(candidate, dir string) (string, bool) {
	cClean := filepath.Clean(candidate)
	dClean := filepath.Clean(dir)
	if sameCanonicalDirPath(cClean, dClean) {
		return "", false
	}
	if strings.HasSuffix(dClean, string(filepath.Separator)) {
		if len(cClean) <= len(dClean) || !sameCanonicalDirPath(cClean[:len(dClean)], dClean) {
			return "", false
		}
		return cClean[len(dClean):], true
	}
	if len(cClean) <= len(dClean)+1 {
		return "", false
	}
	if cClean[len(dClean)] != filepath.Separator || !sameCanonicalDirPath(cClean[:len(dClean)], dClean) {
		return "", false
	}
	return cClean[len(dClean)+1:], true
}

// validateAndCanonicalizeLayout enforces complete TargetLayout validation (non-empty TargetDir,
// full ancestor reparse/symlink chain check, and strict artifact name validation) for ALL direct
// Go API calls accepting a TargetLayout (F4, L-21a, B1).
func validateAndCanonicalizeLayout(layout TargetLayout) (TargetLayout, error) {
	if strings.TrimSpace(layout.TargetDir) == "" {
		return TargetLayout{}, domain.ValidationError("INVALID_TARGET_DIR", "target directory is required")
	}
	if err := ValidateTargetLayoutNames(layout); err != nil {
		return TargetLayout{}, err
	}
	canonDir, err := canonicalizeExistingOrParentDir(layout.TargetDir)
	if err != nil {
		return TargetLayout{}, err
	}
	layout.TargetDir = canonDir
	return layout, nil
}

// ValidateBackupDirForLayout centrally validates a configured backup root against TargetLayout (B1, M-03, M-04):
// - Validates layout names and canonical targetDir chain.
// - Validates every existing ancestor and leaf of backupDir against symlinks/junctions/reparse points.
// - Rejects any overlap with targetDir itself (equal or parent of targetDir) or any active layout entry.
// - Rejects reserved internal prefixes (.verify-scratch-*, .restore-*, .openportfolio.*, .staging-*,
//   leading dots, manifest.json, SHA256SUMS, case-insensitive) and invalid Windows segment names inside targetDir.
// Returns (canonicalBackupDir, topSegmentInsideTargetDirOrEmpty, err) without creating or mutating any path!
func ValidateBackupDirForLayout(layout TargetLayout, rawBackupDir string) (canonBackupDir string, topSegInTarget string, err error) {
	layout, err = validateAndCanonicalizeLayout(layout)
	if err != nil {
		return "", "", err
	}
	if strings.TrimSpace(rawBackupDir) == "" {
		rawBackupDir = filepath.Join(layout.TargetDir, defaultBackupsDirName)
	}
	canonBk, err := canonicalizeExistingOrParentDirWithCode(rawBackupDir, "UNSAFE_FILESYSTEM_ENTRY")
	if err != nil {
		return "", "", err
	}
	if sameCanonicalDirPath(canonBk, layout.TargetDir) {
		return "", "", domain.ValidationError("BACKUP_DIR_OVERLAPS_TARGET_LAYOUT",
			"backup directory must not equal target data directory")
	}
	if _, targetInsideBackup := relPathIfInsideDir(layout.TargetDir, canonBk); targetInsideBackup {
		return "", "", domain.ValidationError("BACKUP_DIR_OVERLAPS_TARGET_LAYOUT",
			"backup directory must not be an ancestor of target data directory")
	}
	if rel, inside := relPathIfInsideDir(canonBk, layout.TargetDir); inside {
		segs := strings.FieldsFunc(rel, func(r rune) bool { return r == '/' || r == '\\' })
		if len(segs) == 0 {
			return "", "", domain.ValidationError("BACKUP_DIR_OVERLAPS_TARGET_LAYOUT", "invalid backup directory inside target directory")
		}
		topSeg := segs[0]
		if isActiveLayoutEntry(topSeg, layout) {
			return "", "", domain.ValidationError("BACKUP_DIR_OVERLAPS_TARGET_LAYOUT",
				fmt.Sprintf("backup directory %q overlaps active target layout entry %q", rawBackupDir, topSeg))
		}
		for i, seg := range segs {
			if err := validatePathSegmentCommon(seg, "backupDir"); err != nil {
				return "", "", err
			}
			if i == 0 {
				if IsReservedBackupSegment(seg) {
					return "", "", domain.ValidationError("RESERVED_ARTIFACT_NAME",
						fmt.Sprintf("backup directory inside target directory uses reserved name or prefix %q", seg))
				}
			} else if strings.HasPrefix(seg, ".") || hasReservedInternalPrefix(seg) {
				return "", "", domain.ValidationError("RESERVED_ARTIFACT_NAME",
					fmt.Sprintf("backup directory inside target directory uses reserved nested segment %q", seg))
			}
		}
		return canonBk, topSeg, nil
	}
	return canonBk, "", nil
}

// resolveLayoutForBackupCreate derives the effective TargetLayout for CreateBackup so the central
// ValidateBackupDirForLayout policy (case-insensitive active names, config-dir containment, reserved
// prefixes, ancestor links) applies uniformly to direct Go API and HTTP callers (L-22).
func resolveLayoutForBackupCreate(dbPath, receiptsDir string, configFiles []string) (TargetLayout, error) {
	layout, err := ResolveTargetLayout(dbPath, receiptsDir, "")
	if err != nil {
		return TargetLayout{}, err
	}
	cfgName := layout.ConfigDir
	cfgDirSeen := false
	for _, raw := range configFiles {
		if err := validateRawPathSegments(raw, "configFile"); err != nil {
			return TargetLayout{}, err
		}
		absCfg, err := filepath.Abs(raw)
		if err != nil {
			return TargetLayout{}, domain.ValidationError("INVALID_CONFIG_FILE", "cannot resolve config file path")
		}
		parentCanon, err := canonicalizeExistingOrParentDirWithCode(filepath.Dir(absCfg), "INVALID_CONFIG_FILE")
		if err != nil {
			return TargetLayout{}, err
		}
		if sameCanonicalDirPath(parentCanon, layout.TargetDir) {
			// Legacy/direct config files at target root remain supported; file containment is checked separately.
			continue
		}
		rel, inside := relPathIfInsideDir(parentCanon, layout.TargetDir)
		if !inside || strings.ContainsAny(rel, `/\`) {
			return TargetLayout{}, domain.ValidationError("EXTERNAL_CONFIG_PATH_UNSUPPORTED",
				"config file must reside inside target directory or a direct child config directory")
		}
		if !cfgDirSeen {
			cfgName = rel
			cfgDirSeen = true
		} else if !strings.EqualFold(cfgName, rel) {
			return TargetLayout{}, domain.ValidationError("EXTERNAL_CONFIG_PATH_UNSUPPORTED",
				"config files must reside in a single config directory")
		}
	}
	layout.ConfigDir = cfgName
	if err := ValidateTargetLayoutNames(layout); err != nil {
		return TargetLayout{}, err
	}
	return layout, nil
}

// ValidateScratchDir validates a scratch directory candidate against full ancestor reparse/symlink safety,
// Windows segment grammar, and non-overlap with forbidden directories (bundle, TX, receipts, config) (L-06, L-17).
func ValidateScratchDir(rawScratchDir string, forbiddenDirs ...string) (string, error) {
	if strings.TrimSpace(rawScratchDir) == "" {
		return "", domain.ValidationError("INVALID_SCRATCH_DIR", "scratch directory is empty")
	}
	canonScratch, err := canonicalizeExistingOrParentDirWithCode(rawScratchDir, "UNSAFE_FILESYSTEM_ENTRY")
	if err != nil {
		return "", err
	}
	for _, f := range forbiddenDirs {
		if strings.TrimSpace(f) == "" {
			continue
		}
		if isPathInsideOrEqualDir(canonScratch, f) {
			return "", domain.ValidationError("INVALID_SCRATCH_DIR",
				fmt.Sprintf("scratch directory must not reside inside protected directory %q", filepath.Base(f)))
		}
	}
	return canonScratch, nil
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
