package backup

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	"dev.openportfolio/app/internal/domain"
)

const (
	CurrentManifestSchemaVersion = "2.1"
	CurrentAppVersion            = "M4.3a"
)

// VerifyOptions configures Scratch-only bundle verification (B-05, D-12).
type VerifyOptions struct {
	ScratchDir string // Optional writable scratch parent outside bundle/target
	ioHooks    fsIOHooks
}

// ParseRequireAllReceiptsEnv parses OPENPORTFOLIO_BACKUP_REQUIRE_ALL_RECEIPTS uniformly for serve and backup (B-13):
// - unset / empty -> allowIncomplete=false (STRICT default!)
// - "true" (case-insensitive) -> allowIncomplete=false (STRICT)
// - "false" (case-insensitive) -> allowIncomplete=true (explicit historical opt-out)
// - any other value -> fail-closed startup error!
func ParseRequireAllReceiptsEnv(raw string) (allowIncomplete bool, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.EqualFold(trimmed, "true") {
		return false, nil
	}
	if strings.EqualFold(trimmed, "false") {
		return true, nil
	}
	return false, domain.ValidationError("INVALID_BACKUP_POLICY_ENV",
		fmt.Sprintf("invalid OPENPORTFOLIO_BACKUP_REQUIRE_ALL_RECEIPTS value %q: only 'true', 'false', or empty allowed", raw))
}

// decodeStrictJSON validates exact JSON structure:
// - rejects duplicate keys at every object nesting level,
// - rejects unknown fields AND case-insensitive field mismatches (e.g. "BundleComplete" vs "bundleComplete"),
// - rejects trailing non-whitespace tokens after the top-level JSON value (B-10, D-10).
func decodeStrictJSON(raw []byte, dst any) error {
	if len(raw) == 0 {
		return fmt.Errorf("empty JSON payload")
	}
	if len(raw) > maxMarkerJSONBytes {
		return fmt.Errorf("JSON payload exceeds %d byte limit", maxMarkerJSONBytes)
	}
	if err := validateNoDuplicateJSONKeys(raw); err != nil {
		return err
	}
	if err := validateExactJSONFieldCase(raw, reflect.TypeOf(dst)); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return fmt.Errorf("unexpected trailing data after JSON document")
	}
	return nil
}

func validateNoDuplicateJSONKeys(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := walkJSONNoDup(dec); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("unexpected trailing token after JSON value")
	}
	return nil
}

func walkJSONNoDup(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for dec.More() {
			kTok, err := dec.Token()
			if err != nil {
				return err
			}
			key, ok := kTok.(string)
			if !ok {
				return fmt.Errorf("expected string key in JSON object")
			}
			if seen[key] {
				return fmt.Errorf("duplicate JSON key %q", key)
			}
			seen[key] = true
			if err := walkJSONNoDup(dec); err != nil {
				return err
			}
		}
		_, err := dec.Token() // consume '}'
		return err
	case '[':
		for dec.More() {
			if err := walkJSONNoDup(dec); err != nil {
				return err
			}
		}
		_, err := dec.Token() // consume ']'
		return err
	}
	return nil
}

// validateExactJSONFieldCase rejects case-mismatched struct keys (Go's encoding/json matches case-insensitively!).
func validateExactJSONFieldCase(raw []byte, targetType reflect.Type) error {
	for targetType.Kind() == reflect.Ptr {
		targetType = targetType.Elem()
	}
	if targetType.Kind() != reflect.Struct {
		return nil
	}
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		return err
	}
	obj, ok := generic.(map[string]any)
	if !ok {
		return fmt.Errorf("expected top-level JSON object")
	}
	return checkStructKeysExact(obj, targetType)
}

func checkStructKeysExact(obj map[string]any, structType reflect.Type) error {
	allowed := map[string]reflect.Type{}
	for i := 0; i < structType.NumField(); i++ {
		f := structType.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name := f.Name
		if tag != "" {
			if idx := strings.IndexByte(tag, ','); idx >= 0 {
				if tag[:idx] != "" {
					name = tag[:idx]
				}
			} else {
				name = tag
			}
		}
		allowed[name] = f.Type
	}
	for k, v := range obj {
		ft, ok := allowed[k]
		if !ok {
			return fmt.Errorf("unknown or case-mismatched JSON field %q", k)
		}
		for ft.Kind() == reflect.Ptr {
			ft = ft.Elem()
		}
		if ft.Kind() == reflect.Struct {
			if child, ok := v.(map[string]any); ok {
				if err := checkStructKeysExact(child, ft); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func jsonHasTopLevelKey(raw []byte, key string) bool {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return false
	}
	_, ok := m[key]
	return ok
}

// buildSHA256SumsV21 builds the strict Manifest 2.1 SHA256SUMS root covering manifest.json,
// databaseFile, all receipts/*, and all config/* (sorted lexicographically, lowercase hex, LF, B-10).
func buildSHA256SumsV21(m Manifest, manifestSHA256 string) string {
	type entry struct{ path, hash string }
	entries := []entry{
		{"manifest.json", manifestSHA256},
		{m.DatabaseFile, m.DatabaseSHA256},
	}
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

// parseSHA256SumsStrict enforces Manifest 2.1 SHA256SUMS grammar (B-10, D-10):
// - exact `<64 lowercase hex>  <canonical POSIX path>` lines,
// - NO duplicate paths (exact or case-folded),
// - NO uppercase hex, NO self-reference to SHA256SUMS, NO path traversal / Windows device names / control chars.
func parseSHA256SumsStrict(raw []byte) (map[string]string, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("empty SHA256SUMS")
	}
	if bytes.ContainsRune(raw, '\r') {
		return nil, fmt.Errorf("SHA256SUMS must use LF line endings only")
	}
	out := map[string]string{}
	seenFolded := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, 64*1024), maxSHA256SumsBytes)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := sc.Text()
		if line == "" {
			return nil, fmt.Errorf("empty line %d in SHA256SUMS", lineNo)
		}
		if len(line) < 67 || line[64] != ' ' || line[65] != ' ' {
			return nil, fmt.Errorf("malformed SHA256SUMS line %d", lineNo)
		}
		hashHex := line[:64]
		relPath := line[66:]
		if !ValidateLowerHex64(hashHex) {
			return nil, fmt.Errorf("invalid lowercase SHA-256 hex on line %d of SHA256SUMS", lineNo)
		}
		if strings.EqualFold(relPath, "SHA256SUMS") {
			return nil, fmt.Errorf("SHA256SUMS must not self-reference SHA256SUMS")
		}
		cleanRel, err := validateSafeRelativePath(relPath, "SHA256SUMS")
		if err != nil || cleanRel != relPath {
			return nil, fmt.Errorf("invalid path %q on line %d of SHA256SUMS", relPath, lineNo)
		}
		if _, dup := out[cleanRel]; dup {
			return nil, fmt.Errorf("duplicate SHA256SUMS entry %q", cleanRel)
		}
		folded := strings.ToLower(cleanRel)
		if prev, dup := seenFolded[folded]; dup {
			return nil, fmt.Errorf("case-colliding SHA256SUMS entries %q and %q", prev, cleanRel)
		}
		seenFolded[folded] = cleanRel
		out[cleanRel] = hashHex
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("SHA256SUMS contains no entries")
	}
	return out, nil
}

// sniffLegacyManifestVersion performs a strictly read-only, non-authoritative version sniff
// ONLY to produce accurate error codes (LEGACY_MANIFEST_V1_UNSUPPORTED / LEGACY_MANIFEST_V2_0_UNSUPPORTED)
// when manifest.json is missing from SHA256SUMS on genuine pre-2.1 bundles (D-10). Never used for acceptance!
func sniffLegacyManifestVersion(rawManifest []byte) string {
	var probe struct {
		SchemaVersion string `json:"schemaVersion"`
	}
	if err := json.Unmarshal(rawManifest, &probe); err != nil {
		return ""
	}
	return strings.TrimSpace(probe.SchemaVersion)
}

func legacyManifestVersionError(ver string) error {
	switch ver {
	case "1.0":
		return domain.ValidationError("LEGACY_MANIFEST_V1_UNSUPPORTED",
			"backup bundle uses legacy manifest schemaVersion 1.0 which is not directly supported (bundle left untouched)")
	case "2.0":
		return domain.ValidationError("LEGACY_MANIFEST_V2_0_UNSUPPORTED",
			"backup bundle uses legacy manifest schemaVersion 2.0 (missing manifest.json in SHA256SUMS) which is not directly supported (bundle left untouched)")
	default:
		return domain.ValidationError("UNSUPPORTED_MANIFEST_VERSION",
			fmt.Sprintf("unsupported backup manifest schemaVersion %q (require %s)", ver, CurrentManifestSchemaVersion))
	}
}

// VerifyBackupInRoot strictly resolves bundleID inside backupRootDir using OS-level os.OpenRoot,
// rejecting absolute paths, traversal, symlinks/reparse points, and path swaps (K29, B-05, B-10).
func VerifyBackupInRoot(ctx context.Context, backupRootDir, bundleID string) (Manifest, error) {
	return VerifyBackupInRootWithOptions(ctx, backupRootDir, bundleID, VerifyOptions{})
}

func VerifyBackupInRootWithOptions(ctx context.Context, backupRootDir, bundleID string, opts VerifyOptions) (Manifest, error) {
	if strings.TrimSpace(backupRootDir) == "" {
		return Manifest{}, domain.ValidationError("BACKUP_DIR_NOT_CONFIGURED", "backup root directory is not configured")
	}
	if err := ValidateBundleID(bundleID); err != nil {
		return Manifest{}, err
	}
	if err := validateRawPathSegments(backupRootDir, "backupRootDir"); err != nil {
		return Manifest{}, err
	}
	absRoot, err := filepath.Abs(backupRootDir)
	if err != nil {
		return Manifest{}, domain.ValidationError("BACKUP_INVALID", "backup root cannot be resolved")
	}
	if err := validatePathChainSafe(absRoot, true, "BACKUP_INVALID"); err != nil {
		return Manifest{}, err
	}
	root, err := os.OpenRoot(absRoot)
	if err != nil {
		return Manifest{}, domain.NotFoundError("BACKUP_NOT_FOUND", "backup root is unavailable")
	}
	defer root.Close()

	info, exists, err := statStrictRoot(root, absRoot, bundleID, opts.ioHooks)
	if err != nil {
		return Manifest{}, domain.ValidationError("INVALID_BUNDLE_ID", fmt.Sprintf("unsafe backup bundle path: %v", err))
	}
	if !exists {
		return Manifest{}, domain.NotFoundError("BACKUP_NOT_FOUND", "backup bundle not found")
	}
	if !isDirSafeMode(info.Mode()) {
		return Manifest{}, domain.ValidationError("INVALID_BUNDLE_ID", "backup bundle must be a regular directory inside backup root")
	}

	bundleRoot, err := root.OpenRoot(bundleID)
	if err != nil {
		return Manifest{}, domain.ValidationError("BACKUP_INVALID", "unable to open backup bundle safely")
	}
	defer bundleRoot.Close()

	absBundleDir := filepath.Join(absRoot, bundleID)
	m, _, err := verifyBundleRootDetailed(ctx, bundleRoot, absBundleDir, opts)
	return m, err
}

// VerifyBackup validates a local backup directory with os.OpenRoot confinement, Manifest 2.1 strict rules,
// manifest.json-in-SHA256SUMS verification BEFORE metadata parsing, Scratch-only SQLite verification,
// config secret revalidation, and exact bundle file inventory (K13, K29, N-10, B-05, B-10, B-11, F-15).
func VerifyBackup(ctx context.Context, backupDir string) (Manifest, error) {
	return VerifyBackupWithOptions(ctx, backupDir, VerifyOptions{})
}

func VerifyBackupWithOptions(ctx context.Context, backupDir string, opts VerifyOptions) (Manifest, error) {
	m, _, err := verifyBackupDetailed(ctx, backupDir, opts)
	return m, err
}

type verifiedBundleDetails struct {
	Manifest       Manifest
	ManifestSHA256 string
	Inspection     sqliteInspection
}

func verifyBackupDetailed(ctx context.Context, backupDir string, opts VerifyOptions) (Manifest, verifiedBundleDetails, error) {
	if strings.TrimSpace(backupDir) == "" {
		return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("BACKUP_INVALID", "backup directory is required")
	}
	if err := validateRawPathSegments(backupDir, "backupDir"); err != nil {
		return Manifest{}, verifiedBundleDetails{}, err
	}
	absDir, err := filepath.Abs(backupDir)
	if err != nil {
		return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("BACKUP_INVALID", fmt.Sprintf("resolve backup dir: %v", err))
	}
	if err := validatePathChainSafe(absDir, true, "BACKUP_INVALID"); err != nil {
		return Manifest{}, verifiedBundleDetails{}, err
	}
	info, err := os.Lstat(absDir)
	if err != nil {
		return Manifest{}, verifiedBundleDetails{}, domain.NotFoundError("BACKUP_NOT_FOUND", fmt.Sprintf("stat backup dir: %v", err))
	}
	if !isDirSafeMode(info.Mode()) {
		return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("BACKUP_INVALID", "backup path must be a regular non-symlink directory")
	}
	bundleRoot, err := os.OpenRoot(absDir)
	if err != nil {
		return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("BACKUP_INVALID", fmt.Sprintf("open backup bundle root: %v", err))
	}
	defer bundleRoot.Close()

	return verifyBundleRootDetailed(ctx, bundleRoot, absDir, opts)
}

func verifyBundleRootDetailed(ctx context.Context, bundleRoot *os.Root, absBundleDir string, opts VerifyOptions) (Manifest, verifiedBundleDetails, error) {
	// Step 1: Read raw manifest.json and SHA256SUMS safely via os.Root.
	manifestBytes, err := readRegularFileFromRootSafe(bundleRoot, absBundleDir, "manifest.json", maxMarkerJSONBytes)
	if err != nil {
		return Manifest{}, verifiedBundleDetails{}, fmt.Errorf("read manifest: %w", err)
	}
	sumsBytes, sumsErr := readRegularFileFromRootSafe(bundleRoot, absBundleDir, "SHA256SUMS", maxSHA256SumsBytes)
	if sumsErr != nil {
		if ver := sniffLegacyManifestVersion(manifestBytes); ver == "1.0" || ver == "2.0" {
			return Manifest{}, verifiedBundleDetails{}, legacyManifestVersionError(ver)
		}
		return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("MISSING_SHA256SUMS", "missing SHA256SUMS file in backup bundle")
	}

	parsedSums, err := parseSHA256SumsStrict(sumsBytes)
	if err != nil {
		// Still report legacy version clearly if an older bundle had non-2.1 sums.
		if ver := sniffLegacyManifestVersion(manifestBytes); ver == "1.0" || ver == "2.0" {
			return Manifest{}, verifiedBundleDetails{}, legacyManifestVersionError(ver)
		}
		return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("INVALID_SHA256SUMS", fmt.Sprintf("invalid SHA256SUMS: %v", err))
	}

	// Step 2: Verify manifest.json hash in SHA256SUMS BEFORE trusting any metadata field (B-10, D-10)!
	expectedManifestHash, hasManifestInSums := parsedSums["manifest.json"]
	if !hasManifestInSums {
		if ver := sniffLegacyManifestVersion(manifestBytes); ver == "1.0" || ver == "2.0" {
			return Manifest{}, verifiedBundleDetails{}, legacyManifestVersionError(ver)
		}
		return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("MANIFEST_HASH_MISSING",
			"SHA256SUMS must include manifest.json in schemaVersion 2.1")
	}
	actualManifestHash := domain.SHA256Hex(manifestBytes)
	if actualManifestHash != expectedManifestHash {
		return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("MANIFEST_CHECKSUM_MISMATCH",
			"manifest.json checksum disagrees with SHA256SUMS")
	}

	// Step 3: Strict JSON parsing (no duplicate keys, exact case, no unknown fields, no trailing data).
	var m Manifest
	if err := decodeStrictJSON(manifestBytes, &m); err != nil {
		if ver := sniffLegacyManifestVersion(manifestBytes); ver == "1.0" || ver == "2.0" {
			return Manifest{}, verifiedBundleDetails{}, legacyManifestVersionError(ver)
		}
		return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("INVALID_MANIFEST_JSON", fmt.Sprintf("parse manifest: %v", err))
	}

	// Step 4: Strict schemaVersion == "2.1" check (no in-path v1.0/v2.0 compatibility, B-10/B-11!).
	if m.SchemaVersion != CurrentManifestSchemaVersion {
		return Manifest{}, verifiedBundleDetails{}, legacyManifestVersionError(m.SchemaVersion)
	}
	if !jsonHasTopLevelKey(manifestBytes, "bundleComplete") {
		return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("INVALID_MANIFEST", "manifest must explicitly specify bundleComplete")
	}
	if _, err := time.Parse(time.RFC3339Nano, m.CreatedAtUTC); err != nil {
		return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("INVALID_MANIFEST", "manifest createdAtUtc must be valid RFC3339 timestamp")
	}
	if !strings.EqualFold(m.IntegrityCheck, "ok") || m.ForeignKeyRows != 0 {
		return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("INVALID_MANIFEST", "manifest reports failed database integrity")
	}
	if err := ValidateSingleSegmentArtifactName(m.DatabaseFile, "databaseFile"); err != nil {
		return Manifest{}, verifiedBundleDetails{}, err
	}
	if !ValidateLowerHex64(m.DatabaseSHA256) {
		return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("INVALID_MANIFEST", "invalid databaseSha256 in manifest")
	}
	if m.DatabaseSizeBytes <= 0 {
		return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("INVALID_MANIFEST", "databaseSizeBytes must be positive")
	}

	// Step 5: Verify DB, Receipt, and Config hashes & re-validate bundle config against secrets (F-15).
	dbInfo, dbExists, err := statStrictRoot(bundleRoot, absBundleDir, m.DatabaseFile, opts.ioHooks)
	if err != nil || !dbExists || !isRegularSafeMode(dbInfo.Mode()) {
		return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("BACKUP_INVALID", "backup database file missing or unsafe")
	}
	if dbInfo.Size() != m.DatabaseSizeBytes {
		return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("BACKUP_INVALID", "database size disagrees with manifest databaseSizeBytes")
	}
	actualDBHash, err := hashRegularFileFromRootSafe(bundleRoot, absBundleDir, m.DatabaseFile, opts.ioHooks)
	if err != nil {
		return Manifest{}, verifiedBundleDetails{}, fmt.Errorf("hash backup db: %w", err)
	}
	if actualDBHash != m.DatabaseSHA256 {
		return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("CHECKSUM_MISMATCH", "database checksum mismatch")
	}

	expectedFiles := map[string]string{
		"manifest.json": actualManifestHash,
		m.DatabaseFile:  m.DatabaseSHA256,
	}
	seenReceiptFolded := map[string]string{}
	for rel, expected := range m.ReceiptFiles {
		cleanRel, err := validateSafeRelativePath(rel, "receiptFiles")
		if err != nil || cleanRel != rel {
			return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("INVALID_MANIFEST", "invalid receipt path in manifest")
		}
		if !ValidateLowerHex64(expected) {
			return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("INVALID_MANIFEST", "invalid receipt sha256 in manifest")
		}
		folded := strings.ToLower(cleanRel)
		if prev, dup := seenReceiptFolded[folded]; dup {
			return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("INVALID_MANIFEST", fmt.Sprintf("case-colliding receipt entries %q and %q", prev, cleanRel))
		}
		seenReceiptFolded[folded] = cleanRel
		bundleRel := path.Join("receipts", cleanRel)
		actual, err := hashRegularFileFromRootSafe(bundleRoot, absBundleDir, bundleRel, opts.ioHooks)
		if err != nil {
			return Manifest{}, verifiedBundleDetails{}, fmt.Errorf("verify receipt entry %s: %w", cleanRel, err)
		}
		if actual != expected {
			return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("CHECKSUM_MISMATCH", fmt.Sprintf("receipt checksum mismatch for %s", cleanRel))
		}
		expectedFiles[bundleRel] = expected
	}

	seenConfigFolded := map[string]string{}
	for rel, expected := range m.ConfigFiles {
		cleanRel, err := validateSafeRelativePath(rel, "configFiles")
		if err != nil || cleanRel != rel {
			return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("INVALID_MANIFEST", "invalid config path in manifest")
		}
		if !ValidateLowerHex64(expected) {
			return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("INVALID_MANIFEST", "invalid config sha256 in manifest")
		}
		folded := strings.ToLower(cleanRel)
		if prev, dup := seenConfigFolded[folded]; dup {
			return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("INVALID_MANIFEST", fmt.Sprintf("case-colliding config entries %q and %q", prev, cleanRel))
		}
		seenConfigFolded[folded] = cleanRel
		bundleRel := path.Join("config", cleanRel)
		// Re-validate bundle config name + content against secret exclusion rules (F-15)!
		cfgBytes, err := readRegularFileFromRootSafe(bundleRoot, absBundleDir, bundleRel, 10<<20)
		if err != nil {
			return Manifest{}, verifiedBundleDetails{}, fmt.Errorf("read config entry %s: %w", cleanRel, err)
		}
		if err := validateConfigNameAndContentForBackup(path.Base(cleanRel), cfgBytes); err != nil {
			return Manifest{}, verifiedBundleDetails{}, err
		}
		actual := domain.SHA256Hex(cfgBytes)
		if actual != expected {
			return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("CHECKSUM_MISMATCH", fmt.Sprintf("config checksum mismatch for %s", cleanRel))
		}
		expectedFiles[bundleRel] = expected
	}

	// Step 6: Walk the entire bundle via os.Root: reject ANY symlink/junction/non-regular/unexpected file or sidecar!
	seenFiles := map[string]bool{}
	err = fs.WalkDir(bundleRoot.FS(), ".", func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p == "." {
			return nil
		}
		info, exists, stErr := statStrictRoot(bundleRoot, absBundleDir, p, opts.ioHooks)
		if stErr != nil {
			return stErr
		}
		if !exists {
			return fmt.Errorf("bundle entry vanished during walk: %s", p)
		}
		if info.IsDir() {
			if p == "receipts" || strings.HasPrefix(p, "receipts/") || p == "config" || strings.HasPrefix(p, "config/") {
				return nil
			}
			return domain.ValidationError("UNEXPECTED_BUNDLE_DIR", fmt.Sprintf("unexpected directory inside backup bundle: %s", p))
		}
		if !isRegularSafeMode(info.Mode()) {
			return domain.ValidationError("UNSAFE_FILESYSTEM_ENTRY", fmt.Sprintf("non-regular file rejected inside backup bundle: %s", p))
		}
		if p == "SHA256SUMS" {
			seenFiles[p] = true
			return nil
		}
		if _, ok := expectedFiles[p]; !ok {
			return domain.ValidationError("UNEXPECTED_BUNDLE_FILE", fmt.Sprintf("unmanifested file inside backup bundle: %s", p))
		}
		seenFiles[p] = true
		return nil
	})
	if err != nil {
		return Manifest{}, verifiedBundleDetails{}, err
	}
	for expectedPath := range expectedFiles {
		if !seenFiles[expectedPath] {
			return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("MISSING_BUNDLE_FILE", fmt.Sprintf("missing expected bundle file: %s", expectedPath))
		}
	}
	if len(parsedSums) != len(expectedFiles) {
		return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("SHA256SUMS_MISMATCH", "SHA256SUMS entry count disagrees with bundle inventory")
	}
	for relPath, expectedHash := range expectedFiles {
		if parsedSums[relPath] != expectedHash {
			return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("SHA256SUMS_MISMATCH", fmt.Sprintf("SHA256SUMS mismatch for %s", relPath))
		}
	}

	// Step 7: Scratch-only SQLite verification (NEVER opens bundle DB in-place, rejects WAL-header DBs per D-01, full migration checksums per D-06!).
	scratchParent, shouldCleanScratch, err := resolveVerifyScratchParent(opts.ScratchDir, absBundleDir)
	if err != nil {
		return Manifest{}, verifiedBundleDetails{}, err
	}
	if shouldCleanScratch {
		defer func() { _ = os.RemoveAll(scratchParent) }()
	}
	sqRes := verifySQLiteOnScratch(ctx, bundleRoot, absBundleDir, m.DatabaseFile, scratchParent, false, opts.ioHooks)
	if sqRes.Health != SQLiteHealthHealthy {
		if sqRes.Err != nil {
			return Manifest{}, verifiedBundleDetails{}, sqRes.Err
		}
		return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("BACKUP_SQLITE_INVALID", sqRes.Reason)
	}
	// B3 / L-03: Unambiguously bind the ACTUALLY verified scratch SQLite copy to manifest.databaseSha256!
	if sqRes.DBHash != m.DatabaseSHA256 {
		return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("BUNDLE_DB_HASH_DRIFT",
			"verified scratch database SHA-256 disagrees with manifest.databaseSha256 (bundle modified during verification)")
	}
	if sqRes.HadWAL || sqRes.HadJournal {
		return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("BUNDLE_SQLITE_SIDECARS_FORBIDDEN",
			"backup bundle must not contain SQLite sidecars during scratch verification")
	}
	insp := sqRes.Inspection

	// Cross-check ALL SQLite metadata counts & DocumentReceipts grammar (by-hash/<aa>/<sha>) & BundleComplete!
	if m.MaxMigrationVersion != insp.maxMigrationVersion || m.MigrationCount != insp.migrationCount {
		return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("MANIFEST_METADATA_MISMATCH", "manifest migration metadata mismatch")
	}
	if m.InputRevision != insp.inputRevision {
		return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("MANIFEST_METADATA_MISMATCH", "manifest inputRevision mismatch")
	}
	if m.LedgerEventCount != insp.ledgerEventCount {
		return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("MANIFEST_METADATA_MISMATCH", "manifest ledgerEventCount mismatch")
	}
	if m.ImportDocumentCount != len(insp.importDocuments) {
		return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("MANIFEST_METADATA_MISMATCH", "manifest importDocumentCount mismatch")
	}
	if m.ReceiptFileCount != len(m.ReceiptFiles) || m.ConfigFileCount != len(m.ConfigFiles) {
		return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("MANIFEST_METADATA_MISMATCH", "manifest file count mismatch")
	}
	for docID, rel := range m.DocumentReceipts {
		cleanRel, err := validateSafeRelativePath(rel, "documentReceipts")
		if err != nil || cleanRel != rel {
			return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("INVALID_MANIFEST", "invalid document receipt mapping")
		}
		dbDocHash, existsInDB := insp.importDocuments[docID]
		if !existsInDB {
			return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("MANIFEST_METADATA_MISMATCH", fmt.Sprintf("mapped receipt references unknown import document %s", docID))
		}
		// Enforce by-hash/<sha[:2]>/<sha> grammar (D-06).
		if !ValidateLowerHex64(dbDocHash) || cleanRel != path.Join("by-hash", dbDocHash[:2], dbDocHash) {
			return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("INVALID_MANIFEST", fmt.Sprintf("document receipt path for %s violates by-hash grammar", docID))
		}
		receiptHash, ok := m.ReceiptFiles[cleanRel]
		if !ok {
			return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("MANIFEST_METADATA_MISMATCH", fmt.Sprintf("mapped receipt for document %s missing from receiptFiles", docID))
		}
		if dbDocHash != receiptHash {
			return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("MANIFEST_METADATA_MISMATCH", fmt.Sprintf("receipt hash disagrees with import_documents row %s", docID))
		}
	}

	var actualMissing []string
	for docID := range insp.importDocuments {
		if _, ok := m.DocumentReceipts[docID]; !ok {
			actualMissing = append(actualMissing, docID)
		}
	}
	sort.Strings(actualMissing)
	expectedComplete := len(actualMissing) == 0
	if m.BundleComplete != expectedComplete {
		return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("MANIFEST_COMPLETENESS_MISMATCH",
			fmt.Sprintf("manifest bundleComplete=%v disagrees with %d missing original receipt document(s)", m.BundleComplete, len(actualMissing)))
	}
	if m.MissingReceiptCount != len(actualMissing) || len(m.MissingReceiptDocuments) != len(actualMissing) {
		return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("MANIFEST_COMPLETENESS_MISMATCH", "manifest missingReceiptDocuments count disagrees with SQLite import_documents")
	}
	// Require strictly sorted, duplicate-free missingReceiptDocuments in manifest!
	for i := range actualMissing {
		if m.MissingReceiptDocuments[i] != actualMissing[i] {
			return Manifest{}, verifiedBundleDetails{}, domain.ValidationError("MANIFEST_COMPLETENESS_MISMATCH", "manifest missingReceiptDocuments disagrees with sorted SQLite missing documents")
		}
	}

	return m, verifiedBundleDetails{
		Manifest:       m,
		ManifestSHA256: actualManifestHash,
		Inspection:     insp,
	}, nil
}

// validateConfigNameAndContentForBackup checks both filename and content (first 1 MiB) against secret rules (K13, F-15).
func validateConfigNameAndContentForBackup(base string, sample []byte) error {
	baseLower := strings.ToLower(base)
	disallowedExact := []string{".env", ".env.local", ".env.production", "id_rsa", "id_ed25519", "secrets.json", "credentials.json"}
	for _, ex := range disallowedExact {
		if baseLower == ex || strings.HasPrefix(baseLower, ".env.") {
			return domain.ValidationError("SECRET_CONFIG_FORBIDDEN", fmt.Sprintf("secret or credential file %q must not be included in backups", base))
		}
	}
	disallowedSubstr := []string{"secret", "token", "password", "passwd", "credential", "private_key", "privkey"}
	for _, sub := range disallowedSubstr {
		if strings.Contains(baseLower, sub) {
			return domain.ValidationError("SECRET_CONFIG_FORBIDDEN", fmt.Sprintf("file %q appears to contain secrets and is excluded from backups", base))
		}
	}
	disallowedExt := []string{".pem", ".key", ".p12", ".pfx", ".jks"}
	for _, ext := range disallowedExt {
		if strings.HasSuffix(baseLower, ext) {
			return domain.ValidationError("SECRET_CONFIG_FORBIDDEN", fmt.Sprintf("key material file %q must not be included in backups", base))
		}
	}
	if len(sample) > 1<<20 {
		sample = sample[:1<<20]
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
				fmt.Sprintf("config file %q contains forbidden secret material (%s)", base, pat))
		}
	}
	return nil
}
