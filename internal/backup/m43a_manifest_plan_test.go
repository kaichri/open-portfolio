package backup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dev.openportfolio/app/internal/db"
)

// TestM43a_T15_LayoutValidationAndCustomDBName verifies B-02 / T-15:
// - Traversal, reserved names (case-insensitive), Windows devices/ADS/trailing, equal dirs, external paths fail closed.
// - Custom database filename (e.g. restored.sqlite) works end-to-end across CreateBackup, PlanRestore, RestoreFull, Startup.
func TestM43a_T15_LayoutValidationAndCustomDBName(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	// Invalid artifact names (case-insensitive reserved, traversal, Windows device/ADS/trailing).
	badNames := []string{
		"", ".", "..", "a/b", `a\b`, "backups", "BACKUPS", "Backups",
		".openportfolio.lock", ".OPENPORTFOLIO.LOCK",
		".openportfolio.installation.json", ".OPENPORTFOLIO.INSTALLATION.JSON",
		".openportfolio.quarantine.json",
		".restore-tx-123", ".RESTORE-PREP-abc",
		"manifest.json", "SHA256SUMS",
		"CON", "nul", "COM1", "lpt9", "file:stream", "trailing.", "trailing ",
	}
	for _, name := range badNames {
		if err := ValidateSingleSegmentArtifactName(name, "dbFile"); err == nil {
			t.Fatalf("expected ValidateSingleSegmentArtifactName(%q) to fail", name)
		}
	}

	// ReceiptsDir == ConfigDir must fail.
	if err := ValidateTargetLayoutNames(TargetLayout{DBFile: "app.sqlite", ReceiptsDir: "same", ConfigDir: "SAME"}); err == nil {
		t.Fatalf("expected equal ReceiptsDir and ConfigDir (case-insensitive) to fail")
	}

	// External receipts/config paths outside targetDir must fail ResolveTargetLayout.
	if _, err := ResolveTargetLayout(
		filepath.Join(tmp, "data", "openportfolio.sqlite"),
		filepath.Join(tmp, "external-receipts"),
		filepath.Join(tmp, "data", "config"),
	); err == nil {
		t.Fatalf("expected external TargetReceiptsDir outside targetDir to fail")
	}
	if _, err := ResolveTargetLayout(
		filepath.Join(tmp, "data", "openportfolio.sqlite"),
		filepath.Join(tmp, "data", "receipts"),
		filepath.Join(tmp, "external-config"),
	); err == nil {
		t.Fatalf("expected external TargetConfigDir outside targetDir to fail")
	}

	// ValidateConfigFilesInLayout rejects external config files (D-04).
	dataDir := filepath.Join(tmp, "cfgcheck")
	_ = os.MkdirAll(filepath.Join(dataDir, "config"), 0o750)
	extCfg := filepath.Join(tmp, "outside.json")
	_ = os.WriteFile(extCfg, []byte(`{"ok":true}`), 0o640)
	if err := ValidateConfigFilesInLayout(TargetLayout{
		TargetDir: dataDir, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config",
	}, []string{extCfg}); err == nil {
		t.Fatalf("expected external config file to fail ValidateConfigFilesInLayout")
	}

	// Custom DB filename restored.sqlite works completely end-to-end!
	srcDir := filepath.Join(tmp, "src-custom")
	seedRichGeneration(t, srcDir, "openportfolio.sqlite", "receipts", "config", "customdb", "2500.00", "5", "1000.00", "200.00")
	wantSnap := captureFinancialDomainSnapshot(t, srcDir, "openportfolio.sqlite", "receipts", "config")
	bundleDir := createTestBundleFromDir(t, srcDir, filepath.Join(tmp, "backups"))

	dstDir := filepath.Join(tmp, "dst-custom")
	if _, err := RestoreFullDetailed(ctx, RestoreOptions{
		BackupDir:         bundleDir,
		TargetDBPath:      filepath.Join(dstDir, "restored.sqlite"),
		TargetReceiptsDir: filepath.Join(dstDir, "receipts"),
		TargetConfigDir:   filepath.Join(dstDir, "config"),
	}); err != nil {
		t.Fatalf("RestoreFullDetailed with restored.sqlite failed: %v", err)
	}
	gotSnap := captureFinancialDomainSnapshot(t, dstDir, "restored.sqlite", "receipts", "config")
	assertFinancialDomainEqual(t, "custom restored.sqlite", wantSnap, gotSnap)

	// Verify startup guard with matching layout passes AND mismatched layout fails closed!
	lock, err := AcquireDataDirLockExisting(dstDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Release() }()
	if _, err := PrepareDataDirForStartup(ctx, lock, StartupOptions{
		Layout: TargetLayout{TargetDir: dstDir, DBFile: "restored.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
	}); err != nil {
		t.Fatalf("PrepareDataDirForStartup with restored.sqlite failed: %v", err)
	}
	if _, err := PrepareDataDirForStartup(ctx, lock, StartupOptions{
		Layout: TargetLayout{TargetDir: dstDir, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
	}); err == nil || !strings.Contains(err.Error(), "INSTALLATION_MARKER_LAYOUT_MISMATCH") {
		t.Fatalf("expected INSTALLATION_MARKER_LAYOUT_MISMATCH on wrong layout, got: %v", err)
	}
}

// TestM43a_T17_T31_PlanRestoreSetDiffDigestAndTOCTOU verifies B-09 / N-09 / D-04 / D-12 / T-17 / T-31:
// - Bypass A (target superset of receipts) blocked without explicit acknowledgement + exact planDigest.
// - Bypass B (incomplete bundle where missing original exists in target at non-standard path) hash-matched & blocked.
// - Disjoint equal-count receipt sets detected as Removed + Added (not hidden by count!).
// - Config remove & replace detected separately.
// - PlanRestore is strictly read-only on target & bundle (creates no targetDir, no lock, 0 mutations).
// - Deterministic canonical PlanDigest; changing installId or target state invalidates old digest (TOCTOU!).
// - Blind override flags without ExpectedPlanDigest rejected.
// - Authorized restore with exact planDigest + acknowledgements produces homogeneous generation with T-37 equality.
func TestM43a_T17_T31_PlanRestoreSetDiffDigestAndTOCTOU(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	// 1. Strictly read-only PlanRestore on non-existent targetDir creates NOTHING.
	genADir := filepath.Join(tmp, "genA")
	seedRichGeneration(t, genADir, "openportfolio.sqlite", "receipts", "config", "genA", "5000.00", "10", "2000.00", "500.00")
	wantA := captureFinancialDomainSnapshot(t, genADir, "openportfolio.sqlite", "receipts", "config")
	bundleA := createTestBundleFromDir(t, genADir, filepath.Join(tmp, "backupsA"))
	bundleABefore := captureDirByteInventory(t, bundleA)

	nonExistentTarget := filepath.Join(tmp, "does-not-exist-yet")
	planFresh, err := PlanRestore(ctx, RestoreOptions{
		BackupDir:         bundleA,
		TargetDBPath:      filepath.Join(nonExistentTarget, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(nonExistentTarget, "receipts"),
		TargetConfigDir:   filepath.Join(nonExistentTarget, "config"),
	})
	if err != nil {
		t.Fatalf("PlanRestore on fresh target failed: %v", err)
	}
	if !planFresh.RestoreAllowed || len(planFresh.BlockingReasons) != 0 {
		t.Fatalf("expected fresh restore allowed, got allowed=%v blockers=%v", planFresh.RestoreAllowed, planFresh.BlockingReasons)
	}
	if _, stErr := os.Stat(nonExistentTarget); !os.IsNotExist(stErr) {
		t.Fatalf("PlanRestore must NOT create non-existent targetDir!")
	}
	assertDirByteIdentical(t, "bundleA after PlanRestore", bundleABefore, captureDirByteInventory(t, bundleA))

	// Golden canonical PlanDigest determinism check: identical call MUST produce identical 64-hex digest.
	planFresh2, err := PlanRestore(ctx, RestoreOptions{
		BackupDir:         bundleA,
		TargetDBPath:      filepath.Join(nonExistentTarget, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(nonExistentTarget, "receipts"),
		TargetConfigDir:   filepath.Join(nonExistentTarget, "config"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if planFresh.PlanDigest != planFresh2.PlanDigest || !ValidateLowerHex64(planFresh.PlanDigest) {
		t.Fatalf("PlanDigest not deterministic 64-hex: %q vs %q", planFresh.PlanDigest, planFresh2.PlanDigest)
	}

	// 2. Bypass A + Equal-count Disjoint Receipts + Config Replace/Remove:
	// Target has Gen B (different receipt + extra config file + modified settings.json).
	targetDir := filepath.Join(tmp, "target")
	seedRichGeneration(t, targetDir, "openportfolio.sqlite", "receipts", "config", "genB", "9000.00", "20", "4000.00", "1000.00")
	// Add extra target-only config file so config has BOTH Replaced (settings.json) and Removed (extra.json)!
	if err := os.WriteFile(filepath.Join(targetDir, "config", "extra.json"), []byte(`{"onlyInTarget":true}`), 0o640); err != nil {
		t.Fatal(err)
	}
	// Persist installation marker so installId is bound into PlanDigest.
	lockT, err := AcquireDataDirLockExisting(targetDir)
	if err != nil {
		t.Fatal(err)
	}
	im1, err := EnsureInstallationMarkerLocked(lockT, TargetLayout{
		TargetDir: lockT.CanonicalDir(), DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config",
	})
	_ = lockT.Release()
	if err != nil {
		t.Fatal(err)
	}

	targetBefore := captureDirByteInventory(t, targetDir)
	planDisjoint, err := PlanRestore(ctx, RestoreOptions{
		BackupDir:         bundleA,
		TargetDBPath:      filepath.Join(targetDir, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(targetDir, "receipts"),
		TargetConfigDir:   filepath.Join(targetDir, "config"),
	})
	if err != nil {
		t.Fatalf("PlanRestore disjoint failed: %v", err)
	}
	assertDirByteIdentical(t, "targetDir read-only during PlanRestore", targetBefore, captureDirByteInventory(t, targetDir))

	if planDisjoint.RestoreAllowed {
		t.Fatalf("Bypass A / disjoint target MUST be blocked by default!")
	}
	if planDisjoint.TargetInstallID != im1.InstallID {
		t.Fatalf("PlanRestore did not bind installId: got=%q want=%q", planDisjoint.TargetInstallID, im1.InstallID)
	}
	if len(planDisjoint.ReceiptsDiff.Removed) != 1 || len(planDisjoint.ReceiptsDiff.Added) != 1 {
		t.Fatalf("expected disjoint equal-count receipts Removed=1 Added=1, got %+v", planDisjoint.ReceiptsDiff)
	}
	if len(planDisjoint.ConfigDiff.Removed) != 1 || len(planDisjoint.ConfigDiff.Replaced) != 1 {
		t.Fatalf("expected config Removed=1 Replaced=1, got %+v", planDisjoint.ConfigDiff)
	}
	blockSet := make(map[string]bool)
	for _, b := range planDisjoint.BlockingReasons {
		blockSet[b] = true
	}
	for _, wantB := range []string{BlockerTargetReceiptsRemoved, BlockerTargetConfigRemoved, BlockerTargetConfigReplaced} {
		if !blockSet[wantB] {
			t.Fatalf("missing blocker %s in %v", wantB, planDisjoint.BlockingReasons)
		}
	}

	// Blind flags WITHOUT ExpectedPlanDigest MUST fail!
	if _, err := RestoreFullDetailed(ctx, RestoreOptions{
		BackupDir:                 bundleA,
		TargetDBPath:              filepath.Join(targetDir, "openportfolio.sqlite"),
		TargetReceiptsDir:         filepath.Join(targetDir, "receipts"),
		TargetConfigDir:           filepath.Join(targetDir, "config"),
		AllowRemoveTargetReceipts: true,
		AllowRemoveTargetConfig:   true,
		AllowReplaceTargetConfig:  true,
	}); err == nil || !strings.Contains(err.Error(), "RESTORE_PLAN_CONFIRMATION_REQUIRED") {
		t.Fatalf("blind flags without ExpectedPlanDigest must fail with RESTORE_PLAN_CONFIRMATION_REQUIRED, got: %v", err)
	}

	// Wrong digest MUST fail!
	if _, err := RestoreFullDetailed(ctx, RestoreOptions{
		BackupDir:                 bundleA,
		TargetDBPath:              filepath.Join(targetDir, "openportfolio.sqlite"),
		TargetReceiptsDir:         filepath.Join(targetDir, "receipts"),
		TargetConfigDir:           filepath.Join(targetDir, "config"),
		ExpectedPlanDigest:        strings.Repeat("a", 64),
		AllowRemoveTargetReceipts: true,
		AllowRemoveTargetConfig:   true,
		AllowReplaceTargetConfig:  true,
	}); err == nil || !strings.Contains(err.Error(), "RESTORE_PLAN_DIGEST_MISMATCH") {
		t.Fatalf("wrong ExpectedPlanDigest must fail with RESTORE_PLAN_DIGEST_MISMATCH, got: %v", err)
	}

	// TOCTOU: mutate targetDir after planning -> old digest MUST be rejected!
	if err := os.WriteFile(filepath.Join(targetDir, "config", "drift.json"), []byte(`{"drift":true}`), 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := RestoreFullDetailed(ctx, RestoreOptions{
		BackupDir:                 bundleA,
		TargetDBPath:              filepath.Join(targetDir, "openportfolio.sqlite"),
		TargetReceiptsDir:         filepath.Join(targetDir, "receipts"),
		TargetConfigDir:           filepath.Join(targetDir, "config"),
		ExpectedPlanDigest:        planDisjoint.PlanDigest,
		AllowRemoveTargetReceipts: true,
		AllowRemoveTargetConfig:   true,
		AllowReplaceTargetConfig:  true,
	}); err == nil || !strings.Contains(err.Error(), "RESTORE_PLAN_DIGEST_MISMATCH") {
		t.Fatalf("TOCTOU target drift must invalidate old planDigest, got: %v", err)
	}
	_ = os.Remove(filepath.Join(targetDir, "config", "drift.json"))

	// Changing installId MUST invalidate old planDigest (D-04)!
	imPath := filepath.Join(targetDir, installationMarkerFile)
	rawIM, _ := os.ReadFile(imPath)
	var imEdit InstallationMarker
	_ = json.Unmarshal(rawIM, &imEdit)
	imEdit.InstallID = strings.Repeat("9", 32)
	newRawIM, _ := json.MarshalIndent(imEdit, "", "  ")
	_ = os.WriteFile(imPath, newRawIM, 0o640)
	if _, err := RestoreFullDetailed(ctx, RestoreOptions{
		BackupDir:                 bundleA,
		TargetDBPath:              filepath.Join(targetDir, "openportfolio.sqlite"),
		TargetReceiptsDir:         filepath.Join(targetDir, "receipts"),
		TargetConfigDir:           filepath.Join(targetDir, "config"),
		ExpectedPlanDigest:        planDisjoint.PlanDigest,
		AllowRemoveTargetReceipts: true,
		AllowRemoveTargetConfig:   true,
		AllowReplaceTargetConfig:  true,
	}); err == nil || !strings.Contains(err.Error(), "RESTORE_PLAN_DIGEST_MISMATCH") {
		t.Fatalf("installId change must invalidate old planDigest, got: %v", err)
	}

	// Re-plan with updated installId and execute authorized restore -> homogeneous Gen A!
	planAuthorized, err := PlanRestore(ctx, RestoreOptions{
		BackupDir:         bundleA,
		TargetDBPath:      filepath.Join(targetDir, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(targetDir, "receipts"),
		TargetConfigDir:   filepath.Join(targetDir, "config"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RestoreFullDetailed(ctx, RestoreOptions{
		BackupDir:                 bundleA,
		TargetDBPath:              filepath.Join(targetDir, "openportfolio.sqlite"),
		TargetReceiptsDir:         filepath.Join(targetDir, "receipts"),
		TargetConfigDir:           filepath.Join(targetDir, "config"),
		ExpectedPlanDigest:        planAuthorized.PlanDigest,
		AllowRemoveTargetReceipts: true,
		AllowRemoveTargetConfig:   true,
		AllowReplaceTargetConfig:  true,
	}); err != nil {
		t.Fatalf("authorized restore failed: %v", err)
	}
	gotA := captureFinancialDomainSnapshot(t, targetDir, "openportfolio.sqlite", "receipts", "config")
	assertFinancialDomainEqual(t, "authorized restore Gen A", wantA, gotA)

	// 3. Bypass B: Incomplete bundle missing doc-missing's original, while target stores that exact original
	// at a NON-STANDARD path (D-12: SHA-256 matched across ALL T_R paths!).
	incSrc := filepath.Join(tmp, "inc-src")
	seedRichGeneration(t, incSrc, "openportfolio.sqlite", "receipts", "config", "inc", "1000.00", "1", "100.00", "0.00")
	missingPayload := []byte("%PDF-1.4\n% missing-original-payload-for-bypass-b\n")
	missingSum := sha256.Sum256(missingPayload)
	missingHex := hex.EncodeToString(missingSum[:])
	incStore, err := db.Open(ctx, filepath.Join(incSrc, "openportfolio.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if err := incStore.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO import_documents (id, batch_id, filename, size_bytes, sha256_hash, parser_version, parse_status, created_at)
			VALUES ('doc-missing-b', 'batch-inc', 'lost.pdf', ?, ?, 'v1', 'PARSED', '2026-01-12T10:00:00Z')
		`, len(missingPayload), missingHex)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_ = incStore.Close()
	bundleInc := createTestBundleFromDirOpts(t, incSrc, filepath.Join(tmp, "backups-inc"), "openportfolio.sqlite", true)

	// Place that exact missing original at a NON-STANDARD path inside targetDir/receipts/legacy-folder/lost-copy.pdf!
	nonStdPath := filepath.Join(targetDir, "receipts", "legacy-folder", "lost-copy.pdf")
	if err := os.MkdirAll(filepath.Dir(nonStdPath), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nonStdPath, missingPayload, 0o640); err != nil {
		t.Fatal(err)
	}
	planBypassB, err := PlanRestore(ctx, RestoreOptions{
		BackupDir:         bundleInc,
		TargetDBPath:      filepath.Join(targetDir, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(targetDir, "receipts"),
		TargetConfigDir:   filepath.Join(targetDir, "config"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(planBypassB.TargetOriginalsMatchingMissingDocs) != 1 ||
		planBypassB.TargetOriginalsMatchingMissingDocs[0].DocumentID != "doc-missing-b" ||
		planBypassB.TargetOriginalsMatchingMissingDocs[0].TargetPath != "legacy-folder/lost-copy.pdf" {
		t.Fatalf("expected hash-matched missing original at non-standard path, got: %+v", planBypassB.TargetOriginalsMatchingMissingDocs)
	}
	// Passing ONLY AllowIncompleteRestore (without AllowRemoveTargetReceipts) MUST still fail!
	if _, err := RestoreFullDetailed(ctx, RestoreOptions{
		BackupDir:             bundleInc,
		TargetDBPath:          filepath.Join(targetDir, "openportfolio.sqlite"),
		TargetReceiptsDir:     filepath.Join(targetDir, "receipts"),
		TargetConfigDir:       filepath.Join(targetDir, "config"),
		ExpectedPlanDigest:    planBypassB.PlanDigest,
		AllowIncompleteRestore: true,
		AllowReplaceTargetConfig: true,
	}); err == nil || !strings.Contains(err.Error(), "RESTORE_BLOCKED_CONFIRMATION_REQUIRED") {
		t.Fatalf("Bypass B: AllowIncompleteRestore alone MUST NOT allow removing target receipts, got: %v", err)
	}
}

// TestM43a_T18_T31_Manifest21AndLegacyRejection verifies B-10 / B-11 / N-10 / D-10 / F-15 / T-18 / T-31:
// - Valid Manifest 2.1 includes manifest.json in SHA256SUMS.
// - Single-file tamper of manifest.json fails hash check BEFORE JSON parsing.
// - Duplicate SHA256SUMS entries, uppercase hex, duplicate JSON keys, case-variant keys, trailing JSON bytes fail closed.
// - Bundle config containing a secret is rejected on VerifyBackup (F-15).
// - Genuine v1.0 and v2.0 bundles are rejected with LEGACY_MANIFEST_V1_UNSUPPORTED / LEGACY_MANIFEST_V2_0_UNSUPPORTED
//   without modifying a single byte of the bundle!
func TestM43a_T18_T31_Manifest21AndLegacyRejection(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	srcDir := filepath.Join(tmp, "src")
	seedRichGeneration(t, srcDir, "openportfolio.sqlite", "receipts", "config", "m21", "1000.00", "2", "300.00", "0.00")
	bundleDir := createTestBundleFromDir(t, srcDir, filepath.Join(tmp, "backups"))

	// 1. Valid 2.1 bundle passes & SHA256SUMS contains manifest.json.
	m, err := VerifyBackup(ctx, bundleDir)
	if err != nil {
		t.Fatalf("VerifyBackup(2.1) failed: %v", err)
	}
	if m.SchemaVersion != CurrentManifestSchemaVersion || !m.BundleComplete {
		t.Fatalf("unexpected manifest: %+v", m)
	}
	sumsRaw, err := os.ReadFile(filepath.Join(bundleDir, "SHA256SUMS"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(sumsRaw), "  manifest.json\n") {
		t.Fatalf("SHA256SUMS must contain manifest.json:\n%s", string(sumsRaw))
	}

	cloneBundle := func(name string) string {
		dst := filepath.Join(tmp, name)
		if err := copyDirPlainForTest(bundleDir, dst); err != nil {
			t.Fatal(err)
		}
		return dst
	}

	// 2. Single-file tamper of manifest.json (even whitespace) fails checksum BEFORE parsing!
	bTamper := cloneBundle("tamper-manifest")
	manBytes, _ := os.ReadFile(filepath.Join(bTamper, "manifest.json"))
	_ = os.WriteFile(filepath.Join(bTamper, "manifest.json"), append(manBytes, ' '), 0o640)
	if _, err := VerifyBackup(ctx, bTamper); err == nil || !strings.Contains(err.Error(), "MANIFEST_CHECKSUM_MISMATCH") {
		t.Fatalf("tampered manifest.json expected MANIFEST_CHECKSUM_MISMATCH, got: %v", err)
	}

	// 3. Uppercase hex in SHA256SUMS rejected.
	bUpper := cloneBundle("upper-hex")
	_ = os.WriteFile(filepath.Join(bUpper, "SHA256SUMS"), []byte(strings.ToUpper(string(sumsRaw))), 0o640)
	if _, err := VerifyBackup(ctx, bUpper); err == nil {
		t.Fatalf("uppercase hex in SHA256SUMS must fail")
	}

	// 4. Duplicate entry in SHA256SUMS rejected.
	bDupSum := cloneBundle("dup-sum")
	lines := strings.Split(strings.TrimSpace(string(sumsRaw)), "\n")
	_ = os.WriteFile(filepath.Join(bDupSum, "SHA256SUMS"), []byte(string(sumsRaw)+lines[0]+"\n"), 0o640)
	if _, err := VerifyBackup(ctx, bDupSum); err == nil {
		t.Fatalf("duplicate SHA256SUMS entry must fail")
	}

	rehashBundle := func(bDir string, newManifest []byte) {
		_ = os.WriteFile(filepath.Join(bDir, "manifest.json"), newManifest, 0o640)
		// Rebuild SHA256SUMS with new manifest hash (and any modified files).
		curSums, _ := os.ReadFile(filepath.Join(bDir, "SHA256SUMS"))
		var out []string
		for _, line := range strings.Split(strings.TrimSpace(string(curSums)), "\n") {
			parts := strings.SplitN(line, "  ", 2)
			data, _ := os.ReadFile(filepath.Join(bDir, filepath.FromSlash(parts[1])))
			s := sha256.Sum256(data)
			out = append(out, hex.EncodeToString(s[:])+"  "+parts[1])
		}
		_ = os.WriteFile(filepath.Join(bDir, "SHA256SUMS"), []byte(strings.Join(out, "\n")+"\n"), 0o640)
	}

	// 5. Duplicate JSON keys in manifest.json rejected even with matching SHA256SUMS.
	bDupKey := cloneBundle("dup-json-key")
	dupMan := strings.Replace(string(manBytes), `"schemaVersion": "2.1",`, `"schemaVersion": "2.1", "schemaVersion": "2.1",`, 1)
	rehashBundle(bDupKey, []byte(dupMan))
	if _, err := VerifyBackup(ctx, bDupKey); err == nil {
		t.Fatalf("duplicate JSON keys in manifest must fail")
	}

	// 6. Case-mismatched JSON key ("BundleComplete") rejected.
	bCaseKey := cloneBundle("case-json-key")
	caseMan := strings.Replace(string(manBytes), `"bundleComplete"`, `"BundleComplete"`, 1)
	rehashBundle(bCaseKey, []byte(caseMan))
	if _, err := VerifyBackup(ctx, bCaseKey); err == nil {
		t.Fatalf("case-mismatched JSON key BundleComplete must fail")
	}

	// 7. Trailing JSON tokens rejected.
	bTrail := cloneBundle("trailing-json")
	rehashBundle(bTrail, append(manBytes, []byte(" {}")...))
	if _, err := VerifyBackup(ctx, bTrail); err == nil {
		t.Fatalf("trailing JSON data must fail")
	}

	// 8. Secret inside bundle config/ rejected during VerifyBackup (F-15)!
	bSecret := cloneBundle("bundle-secret")
	_ = os.WriteFile(filepath.Join(bSecret, "config", "settings.json"), []byte("-----BEGIN PRIVATE KEY-----\nabc\n-----END PRIVATE KEY-----\n"), 0o640)
	rehashBundle(bSecret, manBytes)
	if _, err := VerifyBackup(ctx, bSecret); err == nil || !strings.Contains(err.Error(), "SECRET_CONFIG_FORBIDDEN") {
		t.Fatalf("secret in bundle config expected SECRET_CONFIG_FORBIDDEN, got: %v", err)
	}

	// 9. Genuine v1.0 & v2.0 bundles (without manifest.json in SHA256SUMS!) rejected cleanly & left 100% untouched!
	for _, tc := range []struct {
		ver      string
		wantCode string
	}{
		{"1.0", "LEGACY_MANIFEST_V1_UNSUPPORTED"},
		{"2.0", "LEGACY_MANIFEST_V2_0_UNSUPPORTED"},
	} {
		bLeg := cloneBundle("legacy-" + tc.ver)
		legMan := strings.Replace(string(manBytes), `"schemaVersion": "2.1"`, `"schemaVersion": "`+tc.ver+`"`, 1)
		_ = os.WriteFile(filepath.Join(bLeg, "manifest.json"), []byte(legMan), 0o640)
		// Strip manifest.json from SHA256SUMS like authentic v1.0 / v2.0 bundles!
		var stripped []string
		for _, line := range strings.Split(strings.TrimSpace(string(sumsRaw)), "\n") {
			if !strings.HasSuffix(line, "  manifest.json") {
				stripped = append(stripped, line)
			}
		}
		_ = os.WriteFile(filepath.Join(bLeg, "SHA256SUMS"), []byte(strings.Join(stripped, "\n")+"\n"), 0o640)

		beforeInv := captureDirByteInventory(t, bLeg)
		if _, err := VerifyBackup(ctx, bLeg); err == nil || !strings.Contains(err.Error(), tc.wantCode) {
			t.Fatalf("legacy %s expected %s, got: %v", tc.ver, tc.wantCode, err)
		}
		assertDirByteIdentical(t, "legacy "+tc.ver+" bundle untouched", beforeInv, captureDirByteInventory(t, bLeg))
	}

	// 10. VerifyBackup rejects missing import_documents table (D-06 / B-05).
	bNoTable := cloneBundle("missing-import-docs")
	conn, err := sql.Open("sqlite", filepath.Join(bNoTable, "openportfolio.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = conn.Exec(`PRAGMA foreign_keys = OFF; DROP TABLE import_documents;`)
	_ = conn.Close()
	rehashBundle(bNoTable, manBytes)
	if _, err := VerifyBackup(ctx, bNoTable); err == nil {
		t.Fatalf("bundle missing import_documents table must fail VerifyBackup")
	}
}

func copyDirPlainForTest(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o750)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o640)
	})
}
