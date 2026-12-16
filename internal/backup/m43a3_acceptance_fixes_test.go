package backup

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"dev.openportfolio/app/internal/db"
)

type m43a3AliasForm struct {
	name string
	path string
}

func m43a3AliasJoin(base, rel string) string {
	return base + string(os.PathSeparator) + rel
}

// m43a3AliasFormsFor returns unsupported path spellings for absPath. On Windows these are
// exactly the namespace/device/UNC/loopback/drive-relative aliases observed in M-05; on POSIX
// the double-slash namespace forms are included for cross-platform coverage.
func m43a3AliasFormsFor(absPath string) []m43a3AliasForm {
	clean := filepath.Clean(absPath)
	slash := filepath.ToSlash(clean)
	var out []m43a3AliasForm
	if runtime.GOOS == "windows" {
		out = append(out,
			m43a3AliasForm{"ns_question", `\\?\` + clean},
			m43a3AliasForm{"ns_dot", `\\.\` + clean},
			m43a3AliasForm{"forward_ns_question", "//?/" + slash},
			m43a3AliasForm{"forward_ns_dot", "//./" + slash},
			m43a3AliasForm{"mixed_sep_ns_question", `\/?\` + clean},
			m43a3AliasForm{"device_question", `\??\` + clean},
		)
		vol := filepath.VolumeName(clean)
		rest := strings.TrimPrefix(clean, vol)
		if len(vol) == 2 && vol[1] == ':' {
			out = append(out,
				m43a3AliasForm{"unc_loopback", `\\localhost\` + vol + `$` + rest},
				m43a3AliasForm{"unc_loopback_forward", "//localhost/" + vol + "$" + strings.ReplaceAll(rest, `\`, `/`)},
				m43a3AliasForm{"ns_unc_loopback", `\\?\UNC\localhost\` + vol + `$` + rest},
			)
			if trimmed := strings.TrimLeft(rest, `\/`); trimmed != "" && trimmed != rest {
				out = append(out, m43a3AliasForm{"drive_relative", vol + trimmed})
			}
		}
		return out
	}
	rel := strings.TrimPrefix(slash, "/")
	out = append(out,
		m43a3AliasForm{"forward_ns_question", "//?/" + rel},
		m43a3AliasForm{"forward_ns_dot", "//./" + rel},
		m43a3AliasForm{"double_backslash_ns", `\\?\` + clean},
	)
	return out
}

func m43a3InventoryNoLock(t *testing.T, dir string) dirByteInventory {
	t.Helper()
	full := captureDirByteInventory(t, dir)
	out := dirByteInventory{Hashes: make(map[string]string)}
	for _, e := range full.Entries {
		if e == "F:"+lockFilename {
			continue
		}
		out.Entries = append(out.Entries, e)
	}
	for k, v := range full.Hashes {
		if filepath.ToSlash(k) == lockFilename {
			continue
		}
		out.Hashes[k] = v
	}
	return out
}

func m43a3AssertPreservedNoLock(t *testing.T, label, dir string, before dirByteInventory) {
	t.Helper()
	assertDirByteIdentical(t, label, before, m43a3InventoryNoLock(t, dir))
}

func m43a3CopyBundle(t *testing.T, srcBundle, dstBundle string) {
	t.Helper()
	if err := copyDirPlainForTest(srcBundle, dstBundle); err != nil {
		t.Fatalf("copy bundle %s -> %s: %v", srcBundle, dstBundle, err)
	}
}

func TestM43a3_M05_UnsupportedPathAliasesRejectedBeforeNormalization(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	target := filepath.Join(tmp, "src-target")
	seedRichGeneration(t, target, "openportfolio.sqlite", "receipts", "config", "m05", "3000.00", "3", "600.00", "100.00")
	dbPath := filepath.Join(target, "openportfolio.sqlite")
	receipts := filepath.Join(target, "receipts")
	configDir := filepath.Join(target, "config")
	layout, err := ResolveTargetLayout(dbPath, receipts, configDir)
	if err != nil {
		t.Fatal(err)
	}

	// Supported regular local absolute path path still works.
	normalRoot := filepath.Join(tmp, "normal-backups")
	bundleDir := createTestBundleFromDir(t, target, normalRoot)
	if _, err := VerifyBackup(ctx, bundleDir); err != nil {
		t.Fatalf("regular local absolute path backup must remain supported: %v", err)
	}
	bundleBefore := captureDirByteInventory(t, bundleDir)
	targetBefore := captureDirByteInventory(t, target)

	for _, form := range m43a3AliasFormsFor(target) {
		t.Run("LowLevel_"+form.name, func(t *testing.T) {
			if _, err := ResolveTargetLayout(m43a3AliasJoin(form.path, "openportfolio.sqlite"), m43a3AliasJoin(form.path, "receipts"), m43a3AliasJoin(form.path, "config")); err == nil {
				t.Fatalf("M-05: ResolveTargetLayout MUST reject alias path %q", form.path)
			}
			if _, err := ResolveTargetLayoutFromDir(form.path, "openportfolio.sqlite", "receipts", "config"); err == nil {
				t.Fatalf("M-05: ResolveTargetLayoutFromDir MUST reject alias target %q", form.path)
			}
			if err := ValidateConfigFilesInLayout(layout, []string{m43a3AliasJoin(m43a3AliasJoin(form.path, "config"), "settings.json")}); err == nil {
				t.Fatalf("M-05: ValidateConfigFilesInLayout MUST reject alias config path")
			}
			if _, err := ValidateScratchDir(m43a3AliasJoin(form.path, "scratch")); err == nil {
				t.Fatalf("M-05: ValidateScratchDir MUST reject alias scratch path")
			}
			if _, _, err := ValidateBackupDirForLayout(layout, m43a3AliasJoin(form.path, "normal-backups")); err == nil {
				t.Fatalf("M-05: ValidateBackupDirForLayout MUST reject alias backup root")
			}
			if _, _, err := ValidateBackupDirForLayout(layout, m43a3AliasJoin(form.path, ".restore-stage-backups")); err == nil {
				t.Fatalf("M-05: ValidateBackupDirForLayout MUST reject alias reserved backup root")
			}
			if _, err := EnsureTargetDirSafe(m43a3AliasJoin(form.path, "alias-created-target")); err == nil {
				t.Fatalf("M-05: EnsureTargetDirSafe MUST reject alias target")
			}
			if lock, err := AcquireDataDirLock(form.path); err == nil {
				_ = lock.Release()
				t.Fatalf("M-05: AcquireDataDirLock MUST reject alias target")
			}
			if _, err := os.Stat(filepath.Join(target, "alias-created-target")); !os.IsNotExist(err) {
				t.Fatalf("M-05: alias EnsureTargetDirSafe created directory through alias")
			}
		})
	}

	backupRoot := filepath.Dir(bundleDir)
	for _, form := range m43a3AliasFormsFor(filepath.Join(bundleDir, "nested-scratch")) {
		t.Run("AliasScratchInsideBundle_"+form.name, func(t *testing.T) {
			if _, err := VerifyBackupWithOptions(ctx, bundleDir, VerifyOptions{ScratchDir: form.path}); err == nil {
				t.Fatalf("M-05: VerifyBackupWithOptions MUST reject alias scratch inside bundle %q", form.path)
			}
			m43a3AssertPreservedNoLock(t, "M-05 VerifyBackupWithOptions bundle", bundleDir, bundleBefore)
			if _, err := os.Stat(filepath.Join(bundleDir, "nested-scratch")); !os.IsNotExist(err) {
				t.Fatalf("M-05: alias scratch created nested-scratch inside bundle")
			}

			planTarget := filepath.Join(tmp, "plan-alias-target-"+form.name)
			if _, err := PlanRestore(ctx, RestoreOptions{
				BackupDir:    bundleDir,
				TargetDBPath: filepath.Join(planTarget, "openportfolio.sqlite"),
				ScratchDir:   form.path,
			}); err == nil {
				t.Fatalf("M-05: PlanRestore MUST reject alias scratch inside bundle %q", form.path)
			}
			m43a3AssertPreservedNoLock(t, "M-05 PlanRestore bundle", bundleDir, bundleBefore)
			if testPathExists(planTarget) {
				t.Fatalf("M-05: PlanRestore created target directory %s on rejected alias scratch", planTarget)
			}
		})
	}

	for _, form := range m43a3AliasFormsFor(backupRoot) {
		t.Run("AliasBackupRootVerify_"+form.name, func(t *testing.T) {
			if _, err := VerifyBackupInRoot(ctx, form.path, filepath.Base(bundleDir)); err == nil {
				t.Fatalf("M-05: VerifyBackupInRoot MUST reject alias backup root %q", form.path)
			}
			m43a3AssertPreservedNoLock(t, "M-05 VerifyBackupInRoot bundle", bundleDir, bundleBefore)
			if _, err := VerifyBackup(ctx, m43a3AliasJoin(form.path, filepath.Base(bundleDir))); err == nil {
				t.Fatalf("M-05: VerifyBackup MUST reject alias bundle path")
			}
			m43a3AssertPreservedNoLock(t, "M-05 VerifyBackup bundle", bundleDir, bundleBefore)
		})
	}

	// Source DB path alias alone: startup layout resolution must reject it before opening/creating anything.
	for _, form := range m43a3AliasFormsFor(dbPath) {
		if _, err := ResolveTargetLayout(form.path, receipts, configDir); err == nil {
			t.Fatalf("M-05: alias DB path alone %q must be rejected", form.path)
		}
	}

	// No low-level alias attempt may mutate target or bundle.
	m43a3AssertPreservedNoLock(t, "M-05 target unchanged by low-level alias checks", target, targetBefore)
	m43a3AssertPreservedNoLock(t, "M-05 bundle unchanged after alias checks", bundleDir, bundleBefore)
}

func TestM43a3_M05_CreateBackupAndStartupRejectAliasesNonDestructively(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	source := filepath.Join(tmp, "source")
	seedRichGeneration(t, source, "openportfolio.sqlite", "receipts", "config", "m05b", "4000.00", "4", "800.00", "100.00")
	backupRoot := filepath.Join(tmp, "external-backups")
	bundleDir := createTestBundleFromDir(t, source, backupRoot)
	rootBefore := captureDirByteInventory(t, backupRoot)
	bundleBefore := captureDirByteInventory(t, bundleDir)

	store, err := db.Open(ctx, filepath.Join(source, "openportfolio.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	cfgFile := filepath.Join(source, "config", "settings.json")
	receipts := filepath.Join(source, "receipts")
	for _, form := range m43a3AliasFormsFor(source) {
		t.Run("CreateBackupAliases_"+form.name, func(t *testing.T) {
			// Alias BackupRootDir.
			if _, err := CreateBackup(ctx, store, Options{
				BackupRootDir: form.path,
				ReceiptsDir:   receipts,
				ConfigFiles:   []string{cfgFile},
			}); err == nil {
				t.Fatalf("M-05: CreateBackup MUST reject alias BackupRootDir %q", form.path)
			}
			assertDirByteIdentical(t, "M-05 alias BackupRootDir untouched", rootBefore, captureDirByteInventory(t, backupRoot))

			// Alias ReceiptsDir.
			if _, err := CreateBackup(ctx, store, Options{
				BackupRootDir: backupRoot,
				ReceiptsDir:   m43a3AliasJoin(form.path, "receipts"),
				ConfigFiles:   []string{cfgFile},
			}); err == nil {
				t.Fatalf("M-05: CreateBackup MUST reject alias ReceiptsDir")
			}
			assertDirByteIdentical(t, "M-05 alias ReceiptsDir untouched", rootBefore, captureDirByteInventory(t, backupRoot))

			// Alias ConfigFiles.
			if _, err := CreateBackup(ctx, store, Options{
				BackupRootDir: backupRoot,
				ReceiptsDir:   receipts,
				ConfigFiles:   []string{m43a3AliasJoin(m43a3AliasJoin(form.path, "config"), "settings.json")},
			}); err == nil {
				t.Fatalf("M-05: CreateBackup MUST reject alias ConfigFiles")
			}
			assertDirByteIdentical(t, "M-05 alias ConfigFiles untouched", rootBefore, captureDirByteInventory(t, backupRoot))
		})
	}

	for _, form := range m43a3AliasFormsFor(bundleDir) {
		t.Run("CreateBackupAliasScratchInsideBundle_"+form.name, func(t *testing.T) {
			if _, err := CreateBackup(ctx, store, Options{
				BackupRootDir: backupRoot,
				ReceiptsDir:   receipts,
				ConfigFiles:   []string{cfgFile},
				ScratchDir:    m43a3AliasJoin(form.path, "nested-scratch"),
			}); err == nil {
				t.Fatalf("M-05: CreateBackup MUST reject alias ScratchDir inside bundle")
			}
			assertDirByteIdentical(t, "M-05 alias ScratchDir bundle untouched", bundleBefore, captureDirByteInventory(t, bundleDir))
			assertDirByteIdentical(t, "M-05 alias ScratchDir backup root untouched", rootBefore, captureDirByteInventory(t, backupRoot))
		})
	}

	// Startup aliases: reserved backup root with planted real bundle and alias scratch inside bundle.
	reservedName := ".verify-scratch-backups"
	reservedDir := filepath.Join(source, reservedName)
	_ = os.MkdirAll(reservedDir, 0o750)
	m43a3CopyBundle(t, bundleDir, filepath.Join(reservedDir, "bundle"))
	plantedBundle := filepath.Join(reservedDir, "bundle")
	plantedBefore := captureDirByteInventory(t, plantedBundle)

	layout := TargetLayout{TargetDir: source, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"}
	for _, form := range m43a3AliasFormsFor(reservedDir) {
		t.Run("StartupAliasBackupDir_"+form.name, func(t *testing.T) {
			before := m43a3InventoryNoLock(t, source)
			lock, err := AcquireDataDirLockExisting(source)
			if err != nil {
				t.Fatal(err)
			}
			_, startErr := PrepareDataDirForStartup(ctx, lock, StartupOptions{
				Layout:    layout,
				BackupDir: form.path,
			})
			_ = lock.Release()
			if startErr == nil {
				t.Fatalf("M-05: PrepareDataDirForStartup MUST reject alias reserved BackupDir %q", form.path)
			}
			m43a3AssertPreservedNoLock(t, "M-05 alias startup BackupDir preserved target", source, before)
			assertDirByteIdentical(t, "M-05 planted bundle preserved after alias startup", plantedBefore, captureDirByteInventory(t, plantedBundle))
		})
	}

	for _, form := range m43a3AliasFormsFor(bundleDir) {
		t.Run("StartupAliasScratchInsideBundle_"+form.name, func(t *testing.T) {
			before := m43a3InventoryNoLock(t, source)
			lock, err := AcquireDataDirLockExisting(source)
			if err != nil {
				t.Fatal(err)
			}
			_, startErr := PrepareDataDirForStartup(ctx, lock, StartupOptions{
				Layout:     layout,
				BackupDir:  backupRoot,
				ScratchDir: m43a3AliasJoin(form.path, "nested-scratch"),
			})
			_ = lock.Release()
			if startErr == nil {
				t.Fatalf("M-05: PrepareDataDirForStartup MUST reject alias ScratchDir inside bundle")
			}
			m43a3AssertPreservedNoLock(t, "M-05 alias startup ScratchDir target preserved", source, before)
			assertDirByteIdentical(t, "M-05 alias startup ScratchDir bundle preserved", bundleBefore, captureDirByteInventory(t, bundleDir))
		})
	}
}

func TestM43a3_M06_BackupPreservationMatrix(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	source := filepath.Join(tmp, "bundle-source")
	seedRichGeneration(t, source, "openportfolio.sqlite", "receipts", "config", "m06src", "2000.00", "2", "400.00", "0.00")
	baseRoot := filepath.Join(tmp, "base-bundles")
	baseBundle := createTestBundleFromDir(t, source, baseRoot)
	if _, err := VerifyBackup(ctx, baseBundle); err != nil {
		t.Fatalf("fixture bundle must verify: %v", err)
	}

	reservedCases := []struct {
		name          string
		rel           string
		restoreCleans bool
		legacyStage   bool
	}{
		{".verify-scratch-backups", ".verify-scratch-backups", false, false},
		{".restore-prep-backups", ".restore-prep-backups", true, false},
		{".restore-stage-backups", ".restore-stage-backups", true, true},
		{".verify-scratch-0123456789abcdef", ".verify-scratch-0123456789abcdef", false, false},
		{".restore-prep-0123456789abcdef0123456789abcdef", ".restore-prep-0123456789abcdef0123456789abcdef", true, false},
		{".restore-stage-999", ".restore-stage-999", true, true},
	}

	for ci, rc := range reservedCases {
		for _, fresh := range []bool{true, false} {
			state := "Existing"
			if fresh {
				state = "Fresh"
			}
			name := state + "_" + sanitizeTestName(rc.rel)
			t.Run(name, func(t *testing.T) {
				target := filepath.Join(tmp, fmt.Sprintf("m06-matrix-%02d-%s", ci, state))
				if fresh {
					if err := os.MkdirAll(target, 0o750); err != nil {
						t.Fatal(err)
					}
				} else {
					seedRichGeneration(t, target, "openportfolio.sqlite", "receipts", "config", "m06m", "1500.00", "1", "300.00", "0.00")
				}
				planted := filepath.Join(target, rc.rel, "bundle")
				m43a3CopyBundle(t, baseBundle, planted)
				plantedBefore := captureDirByteInventory(t, planted)
				before := m43a3InventoryNoLock(t, target)

				layout := TargetLayout{TargetDir: target, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"}
				customBackupDir := filepath.Join(tmp, "m06-custom-bk-"+sanitizeTestName(name))
				if err := os.MkdirAll(customBackupDir, 0o750); err != nil {
					t.Fatal(err)
				}
				customBackupBefore := captureDirByteInventory(t, customBackupDir)

				// 1. RecoverInterruptedRestoreWithLayout / default / options / locked API.
				if _, err := RecoverInterruptedRestoreWithLayout(ctx, layout, "", nil); err == nil {
					t.Fatalf("M-06: RecoverInterruptedRestoreWithLayout MUST fail closed preserving %s", rc.rel)
				}
				m43a3AssertPreservedNoLock(t, "M-06 recover WithLayout target preserved", target, before)
				if _, err := RecoverInterruptedRestore(ctx, target); err == nil {
					t.Fatalf("M-06: RecoverInterruptedRestore MUST fail closed preserving %s", rc.rel)
				}
				m43a3AssertPreservedNoLock(t, "M-06 recover default target preserved", target, before)
				if _, err := RecoverInterruptedRestoreWithOptions(ctx, RecoveryOptions{Layout: layout, BackupDir: customBackupDir}); err == nil {
					t.Fatalf("M-06: RecoverInterruptedRestoreWithOptions MUST fail closed preserving %s", rc.rel)
				}
				m43a3AssertPreservedNoLock(t, "M-06 recover options target preserved", target, before)
				lock, err := AcquireDataDirLockExisting(target)
				if err != nil {
					t.Fatal(err)
				}
				_, lockedErr := RecoverInterruptedRestoreLocked(ctx, target)
				_ = lock.Release()
				if lockedErr == nil {
					t.Fatalf("M-06: RecoverInterruptedRestoreLocked MUST fail closed preserving %s", rc.rel)
				}
				m43a3AssertPreservedNoLock(t, "M-06 recover locked target preserved", target, before)
				assertDirByteIdentical(t, "M-06 custom backup dir must remain untouched after recover", customBackupBefore, captureDirByteInventory(t, customBackupDir))

				// 2. PrepareDataDirForStartup with default and custom backup roots.
				for _, bk := range []string{"", customBackupDir} {
					lock, err := AcquireDataDirLockExisting(target)
					if err != nil {
						t.Fatal(err)
					}
					_, startErr := PrepareDataDirForStartup(ctx, lock, StartupOptions{Layout: layout, BackupDir: bk})
					_ = lock.Release()
					if startErr == nil {
						t.Fatalf("M-06: PrepareDataDirForStartup(BackupDir=%q) MUST fail closed preserving %s", bk, rc.rel)
					}
					m43a3AssertPreservedNoLock(t, "M-06 startup target preserved", target, before)
					if bk != "" {
						assertDirByteIdentical(t, "M-06 startup custom backup dir untouched", customBackupBefore, captureDirByteInventory(t, customBackupDir))
					}
				}

				// 3. Legacy inspection / cleanup.
				report, legErr := InspectLegacyRestoreArtifacts(ctx, target, true)
				if rc.legacyStage {
					if legErr == nil {
						t.Fatalf("M-06: legacy cleanup MUST fail closed preserving bundle in %s", rc.rel)
					}
					if report.OnlySafeStageDirs {
						t.Fatalf("M-06: bundle-containing legacy stage %s must not be reported onlySafeStageDirs", rc.rel)
					}
				} else {
					_ = legErr // no legacy artifact for non-stage prefixes; read-only no-op
				}
				m43a3AssertPreservedNoLock(t, "M-06 legacy inspection target preserved", target, before)
				if _, optErr := InspectLegacyRestoreArtifactsWithOptions(ctx, LegacyInspectionOptions{
					Layout: layout, BackupDir: customBackupDir, CleanSafeStage: true,
				}); rc.legacyStage && optErr == nil {
					t.Fatalf("M-06: InspectLegacyRestoreArtifactsWithOptions MUST fail closed preserving %s", rc.rel)
				}
				m43a3AssertPreservedNoLock(t, "M-06 legacy options target preserved", target, before)

				// 4. RestoreFullDetailed: prep/stage candidates must reject before cleanup; verify-scratch roots
				//    must never be deleted even if restore proceeds.
				if rc.restoreCleans {
					_, restoreErr := RestoreFullDetailed(ctx, RestoreOptions{
						BackupDir:         baseBundle,
						TargetDBPath:      filepath.Join(target, "openportfolio.sqlite"),
						TargetReceiptsDir: filepath.Join(target, "receipts"),
						TargetConfigDir:   filepath.Join(target, "config"),
					})
					if restoreErr == nil {
						t.Fatalf("M-06: RestoreFullDetailed MUST fail closed before cleanup preserving %s", rc.rel)
					}
					m43a3AssertPreservedNoLock(t, "M-06 restore target preserved", target, before)
				} else {
					// Restore must never delete a planted .verify-scratch-* bundle, regardless of whether
					// restore itself later succeeds or fails on target blockers.
					_, _ = RestoreFullDetailed(ctx, RestoreOptions{
						BackupDir:         baseBundle,
						TargetDBPath:      filepath.Join(target, "openportfolio.sqlite"),
						TargetReceiptsDir: filepath.Join(target, "receipts"),
						TargetConfigDir:   filepath.Join(target, "config"),
					})
					assertDirByteIdentical(t, "M-06 planted verify-scratch bundle preserved across restore", plantedBefore, captureDirByteInventory(t, planted))
					if _, vErr := VerifyBackup(ctx, planted); vErr != nil {
						t.Fatalf("M-06 planted bundle invalid after restore: %v", vErr)
					}
				}
			})
		}
	}

	// Selected restore source inside reserved cleanup candidates must never be deleted before verification.
	sourceProtectionCases := []struct {
		name       string
		sourceRel  string
		relDir     string
		bundleRoot bool
	}{
		{"SourceIsLegacyStageRoot", ".restore-stage-backups", ".restore-stage-backups", true},
		{"SourceIsPrepRoot", ".restore-prep-0123456789abcdef0123456789abcdef", ".restore-prep-0123456789abcdef0123456789abcdef", true},
		{"SourceNestedInLegacyStage", ".restore-stage-999", ".restore-stage-999", false},
		{"SourceNestedInPrep", ".restore-prep-0123456789abcdef0123456789abcdef", ".restore-prep-0123456789abcdef0123456789abcdef", false},
		{"SourceNestedInTransaction", ".restore-tx-0123456789abcdef0123456789abcdef", ".restore-tx-0123456789abcdef0123456789abcdef", false},
	}
	for _, tc := range sourceProtectionCases {
		t.Run(tc.name, func(t *testing.T) {
			target := filepath.Join(tmp, "m06-source-"+tc.name)
			if err := os.MkdirAll(target, 0o750); err != nil {
				t.Fatal(err)
			}
			var sourcePath string
			if tc.bundleRoot {
				sourcePath = filepath.Join(target, tc.relDir)
				m43a3CopyBundle(t, baseBundle, sourcePath)
			} else {
				sourcePath = filepath.Join(target, tc.relDir, "bundle")
				m43a3CopyBundle(t, baseBundle, sourcePath)
			}
			before := m43a3InventoryNoLock(t, target)
			sourceBefore := captureDirByteInventory(t, sourcePath)

			_, err := RestoreFullDetailed(ctx, RestoreOptions{
				BackupDir:         sourcePath,
				TargetDBPath:      filepath.Join(target, "openportfolio.sqlite"),
				TargetReceiptsDir: filepath.Join(target, "receipts"),
				TargetConfigDir:   filepath.Join(target, "config"),
			})
			if err == nil || !strings.Contains(err.Error(), "CLEANUP_ARTIFACT_PROTECTED") {
				t.Fatalf("M-06: RestoreFullDetailed MUST reject source overlapping cleanup candidate with CLEANUP_ARTIFACT_PROTECTED, got: %v", err)
			}
			m43a3AssertPreservedNoLock(t, "M-06 selected restore source target preserved", target, before)
			assertDirByteIdentical(t, "M-06 selected restore source bundle preserved", sourceBefore, captureDirByteInventory(t, sourcePath))
			if _, vErr := VerifyBackup(ctx, sourcePath); vErr != nil {
				t.Fatalf("M-06 selected restore source must remain a valid bundle: %v", vErr)
			}
		})
	}

	// Backup-root staging/verify-scratch cleanup must validate every candidate before deletion and
	// fail closed when it contains bundle evidence or ambiguous content.
	for _, cand := range []string{
		".staging-0000000000000001",
		".staging-backups",
		".verify-scratch-0123456789abcdef",
		".verify-scratch-backups",
	} {
		for _, fresh := range []bool{true, false} {
			state := "Existing"
			if fresh {
				state = "Fresh"
			}
			t.Run("BackupRootTemp_"+state+"_"+sanitizeTestName(cand), func(t *testing.T) {
				target := filepath.Join(tmp, "m06-bk-temp-target-"+sanitizeTestName(cand)+"-"+state)
				if fresh {
					if err := os.MkdirAll(target, 0o750); err != nil {
						t.Fatal(err)
					}
				} else {
					seedRichGeneration(t, target, "openportfolio.sqlite", "receipts", "config", "m06bt", "1000.00", "1", "200.00", "0.00")
				}
				backupDir := filepath.Join(tmp, "m06-bk-temp-root-"+sanitizeTestName(cand)+"-"+state)
				planted := filepath.Join(backupDir, cand, "bundle")
				m43a3CopyBundle(t, baseBundle, planted)
				backupBefore := captureDirByteInventory(t, backupDir)
				targetBefore := m43a3InventoryNoLock(t, target)

				layout := TargetLayout{TargetDir: target, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"}
				lock, err := AcquireDataDirLockExisting(target)
				if err != nil {
					t.Fatal(err)
				}
				_, startErr := PrepareDataDirForStartup(ctx, lock, StartupOptions{Layout: layout, BackupDir: backupDir})
				_ = lock.Release()
				if startErr == nil {
					t.Fatalf("M-06: startup MUST fail closed preserving bundle evidence in backup-root temp %s", cand)
				}
				assertDirByteIdentical(t, "M-06 backup-root temp bundle preserved", backupBefore, captureDirByteInventory(t, backupDir))
				m43a3AssertPreservedNoLock(t, "M-06 backup-root temp target preserved", target, targetBefore)
				if _, vErr := VerifyBackup(ctx, planted); vErr != nil {
					t.Fatalf("M-06 backup-root temp planted bundle invalid: %v", vErr)
				}
			})
		}
	}

	// Positive control: provably internal staging/verify-scratch temps are still cleaned and fresh startup succeeds.
	t.Run("BackupRootTemp_ValidInternalTempsStillCleaned", func(t *testing.T) {
		target := filepath.Join(tmp, "m06-pos-target")
		if err := os.MkdirAll(target, 0o750); err != nil {
			t.Fatal(err)
		}
		backupDir := filepath.Join(tmp, "m06-pos-bk")
		stage := filepath.Join(backupDir, ".staging-123")
		scratch := filepath.Join(backupDir, ".verify-scratch-0123456789abcdef", "verify-0123456789abcdef")
		for _, d := range []string{stage, scratch} {
			if err := os.MkdirAll(d, 0o750); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(stage, "openportfolio.sqlite"), []byte("partial"), 0o640); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(scratch, "openportfolio.sqlite"), []byte("scratch"), 0o640); err != nil {
			t.Fatal(err)
		}
		layout := TargetLayout{TargetDir: target, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"}
		lock, err := AcquireDataDirLockExisting(target)
		if err != nil {
			t.Fatal(err)
		}
		_, startErr := PrepareDataDirForStartup(ctx, lock, StartupOptions{Layout: layout, BackupDir: backupDir})
		_ = lock.Release()
		if startErr != nil {
			t.Fatalf("valid internal temp candidates must be cleaned and startup succeed, got: %v", startErr)
		}
		if testPathExists(filepath.Join(backupDir, ".staging-123")) {
			t.Fatalf("valid .staging-123 temp was not cleaned")
		}
		if testPathExists(filepath.Join(backupDir, ".verify-scratch-0123456789abcdef")) {
			t.Fatalf("valid .verify-scratch temp was not cleaned")
		}
	})

	// Junction/symlink reserved entries must be rejected non-destructively (never traversed/deleted).
	t.Run("ReservedEntryJunctionsPreserveExternalBundles", func(t *testing.T) {
		outside := filepath.Join(tmp, "m06-outside")
		_ = os.MkdirAll(outside, 0o750)
		m43a3CopyBundle(t, baseBundle, filepath.Join(outside, "bundle"))
		outsideBefore := captureDirByteInventory(t, outside)

		for _, linkName := range []string{".restore-stage-999", ".verify-scratch-0123456789abcdef", ".restore-prep-0123456789abcdef0123456789abcdef"} {
			target := filepath.Join(tmp, "m06-link-"+sanitizeTestName(linkName))
			if err := os.MkdirAll(target, 0o750); err != nil {
				t.Fatal(err)
			}
			createDirLinkForTest(t, filepath.Join(target, linkName), outside)
			layout := TargetLayout{TargetDir: target, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"}
			if _, err := RecoverInterruptedRestoreWithLayout(ctx, layout, "", nil); err == nil {
				t.Fatalf("M-06: recovery MUST reject junction reserved entry %s", linkName)
			}
			assertDirByteIdentical(t, "M-06 junction outside preserved after recovery", outsideBefore, captureDirByteInventory(t, outside))
			if _, err := InspectLegacyRestoreArtifacts(ctx, target, true); err == nil && strings.HasPrefix(linkName, ".restore-stage-") {
				t.Fatalf("M-06: legacy inspection MUST reject junction legacy stage %s", linkName)
			}
			assertDirByteIdentical(t, "M-06 junction outside preserved after legacy", outsideBefore, captureDirByteInventory(t, outside))
			lock, err := AcquireDataDirLockExisting(target)
			if err != nil {
				t.Fatal(err)
			}
			_, startErr := PrepareDataDirForStartup(ctx, lock, StartupOptions{Layout: layout})
			_ = lock.Release()
			if startErr == nil {
				t.Fatalf("M-06: startup MUST reject junction reserved entry %s", linkName)
			}
			assertDirByteIdentical(t, "M-06 junction outside preserved after startup", outsideBefore, captureDirByteInventory(t, outside))
		}
	})

	// Interrupted recovery with both valid stale scratch and a bundle-containing reserved root:
	// ALL validation happens before ANY deletion (valid scratch must also remain untouched on fail-closed).
	t.Run("InterruptedRecoveryValidatesAllBeforeAnyDeletion", func(t *testing.T) {
		target := filepath.Join(tmp, "m06-interrupted")
		_ = os.MkdirAll(target, 0o750)
		staleScratch := filepath.Join(target, ".verify-scratch-0123456789abcdef", "verify-0123456789abcdef")
		if err := os.MkdirAll(staleScratch, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(staleScratch, "openportfolio.sqlite"), []byte("stale-scratch"), 0o640); err != nil {
			t.Fatal(err)
		}
		m43a3CopyBundle(t, baseBundle, filepath.Join(target, ".restore-stage-backups", "bundle"))
		before := m43a3InventoryNoLock(t, target)

		layout := TargetLayout{TargetDir: target, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"}
		if _, err := RecoverInterruptedRestoreWithLayout(ctx, layout, "", nil); err == nil {
			t.Fatalf("M-06: recovery must fail closed when any cleanup candidate is protected")
		}
		m43a3AssertPreservedNoLock(t, "M-06 interrupted recovery preserved valid scratch and bundle", target, before)
		if !testPathExists(filepath.Join(staleScratch, "openportfolio.sqlite")) {
			t.Fatalf("M-06: valid stale scratch was deleted even though another candidate failed validation")
		}
	})

	// Positive control: valid stale scratch alone is still cleaned by recovery, active data untouched.
	t.Run("InterruptedRecoveryValidStaleScratchCleaned", func(t *testing.T) {
		target := filepath.Join(tmp, "m06-interrupted-positive")
		seedRichGeneration(t, target, "openportfolio.sqlite", "receipts", "config", "m06ip", "1000.00", "1", "200.00", "0.00")
		staleScratch := filepath.Join(target, ".verify-scratch-0123456789abcdef", "verify-0123456789abcdef")
		if err := os.MkdirAll(staleScratch, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(staleScratch, "openportfolio.sqlite"), []byte("stale-scratch"), 0o640); err != nil {
			t.Fatal(err)
		}
		layout := TargetLayout{TargetDir: target, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"}
		if _, err := RecoverInterruptedRestoreWithLayout(ctx, layout, "", nil); err != nil {
			t.Fatalf("positive valid stale scratch cleanup failed: %v", err)
		}
		if testPathExists(filepath.Join(target, ".verify-scratch-0123456789abcdef")) {
			t.Fatalf("valid stale scratch was not cleaned")
		}
	})
}

func TestM43a3_L22_CreateBackupConfigDirOverlapRejected(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	source := filepath.Join(tmp, "l22-source")
	seedRichGeneration(t, source, "openportfolio.sqlite", "receipts", "config", "l22", "1000.00", "1", "200.00", "0.00")
	store, err := db.Open(ctx, filepath.Join(source, "openportfolio.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	receipts := filepath.Join(source, "receipts")
	cfgFile := filepath.Join(source, "config", "settings.json")

	targetBefore := captureDirByteInventory(t, source)
	for _, badRoot := range []string{
		filepath.Join(source, "config", "sub"),
		filepath.Join(source, "config", "backups"),
		filepath.Join(source, "receipts", "backups"),
		filepath.Join(source, "RECEIPTS"),
		filepath.Join(source, "CONFIG"),
	} {
		t.Run(sanitizeTestName(filepath.Base(badRoot)), func(t *testing.T) {
			if _, err := CreateBackup(ctx, store, Options{
				BackupRootDir: badRoot,
				ReceiptsDir:   receipts,
				ConfigFiles:   []string{cfgFile},
			}); err == nil {
				t.Fatalf("L-22: CreateBackup MUST reject overlap %q", badRoot)
			}
			if _, statErr := os.Lstat(filepath.Join(badRoot, "sub")); statErr == nil {
				t.Fatalf("L-22: rejected backup root %q must not create a backup subdir", badRoot)
			}
			assertDirByteIdentical(t, "L-22 rejected backup root target unchanged", targetBefore, captureDirByteInventory(t, source))
		})
	}

	// Existing valid custom backup root and valid custom config dir layout still work.
	t.Run("ValidCustomConfigAndBackupRootStillWork", func(t *testing.T) {
		customSource := filepath.Join(tmp, "l22-custom-source")
		seedRichGeneration(t, customSource, "openportfolio.sqlite", "receipts", "customcfg", "l22c", "1000.00", "1", "200.00", "0.00")
		cStore, err := db.Open(ctx, filepath.Join(customSource, "openportfolio.sqlite"))
		if err != nil {
			t.Fatal(err)
		}
		defer cStore.Close()
		validRoot := filepath.Join(tmp, "l22-valid-custom-backups")
		res, err := CreateBackup(ctx, cStore, Options{
			BackupRootDir: validRoot,
			ReceiptsDir:   filepath.Join(customSource, "receipts"),
			ConfigFiles:   []string{filepath.Join(customSource, "customcfg", "settings.json")},
		})
		if err != nil {
			t.Fatalf("L-22: valid custom config dir and external backup root must work: %v", err)
		}
		if _, err := VerifyBackup(ctx, res.BackupDir); err != nil {
			t.Fatalf("L-22: created bundle must verify: %v", err)
		}
	})
}

func TestM43a3_B2New01_WalCrashBootstrapHelper(t *testing.T) {
	if os.Getenv("M43A3_WAL_CRASH_HELPER") != "1" {
		return
	}
	dir := os.Getenv("M43A3_WAL_CRASH_DIR")
	if dir == "" {
		os.Exit(3)
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		os.Exit(4)
	}
	dbPath := filepath.Join(dir, "openportfolio.sqlite")
	conn, err := sql.Open("sqlite", dbPath)
	if err != nil {
		os.Exit(5)
	}
	conn.SetMaxOpenConns(1)
	if err := conn.Ping(); err != nil {
		os.Exit(6)
	}
	var mode string
	if err := conn.QueryRow(`PRAGMA journal_mode=WAL`).Scan(&mode); err != nil {
		os.Exit(7)
	}
	if _, err := conn.Exec(`PRAGMA wal_autocheckpoint=0`); err != nil {
		os.Exit(8)
	}
	if _, err := conn.Exec(`CREATE TABLE schema_migrations (
		version     INTEGER PRIMARY KEY,
		name        TEXT NOT NULL,
		checksum    TEXT NOT NULL CHECK (length(checksum) = 64),
		applied_at  TEXT NOT NULL
	) STRICT`); err != nil {
		os.Exit(9)
	}
	// Abrupt crash without close/checkpoint so main DB + WAL + SHM sidecars remain.
	os.Exit(137)
}

func TestM43a3_B2New01_AuthenticWalHardCrashFreshResumeAndExistingFailClosed(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	runWalCrashHelper := func(t *testing.T, dir string) {
		t.Helper()
		cmd := exec.Command(os.Args[0], "-test.run=^TestM43a3_B2New01_WalCrashBootstrapHelper$")
		cmd.Env = append(os.Environ(), "M43A3_WAL_CRASH_HELPER=1", "M43A3_WAL_CRASH_DIR="+dir)
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("WAL crash helper unexpectedly exited 0: %s", string(out))
		}
		dbPath := filepath.Join(dir, "openportfolio.sqlite")
		for _, suffix := range []string{"", "-wal", "-shm"} {
			info, stErr := os.Stat(dbPath + suffix)
			if stErr != nil || info.Size() == 0 {
				t.Fatalf("WAL crash fixture missing non-empty %s: %v (output=%s)", suffix, stErr, string(out))
			}
		}
	}

	t.Run("FreshWalHardCrashResumesCleanly", func(t *testing.T) {
		dir := filepath.Join(tmp, "b2new01-fresh")
		runWalCrashHelper(t, dir)
		targetBefore := m43a3InventoryNoLock(t, dir)

		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		lock, err := AcquireDataDirLockExisting(dir)
		if err != nil {
			t.Fatal(err)
		}
		_, startErr := PrepareDataDirForStartup(cctx, lock, StartupOptions{
			Layout: TargetLayout{TargetDir: dir, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
		})
		_ = lock.Release()
		if cctx.Err() != nil {
			t.Fatalf("B2-NEW-01: startup hung on authentic WAL hard crash fixture")
		}
		if startErr != nil {
			t.Fatalf("B2-NEW-01: fresh WAL hard-crash UNINITIALIZED_BOOTSTRAP must resume, got: %v", startErr)
		}
		// Startup guard itself must not mutate the fresh fixture files (read-only scratch replay).
		m43a3AssertPreservedNoLock(t, "B2-NEW-01 startup pre-open immutability", dir, targetBefore)

		store, err := db.Open(cctx, filepath.Join(dir, "openportfolio.sqlite"))
		if err != nil {
			t.Fatalf("B2-NEW-01: db.Open after WAL crash resume failed: %v", err)
		}
		var count, maxVer int
		if err := store.ReadDB().QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&count, &maxVer); err != nil {
			_ = store.Close()
			t.Fatalf("B2-NEW-01: migrated schema_migrations query failed: %v", err)
		}
		_ = store.Close()
		if count == 0 || maxVer == 0 {
			t.Fatalf("B2-NEW-01: migrations did not complete after WAL crash resume (count=%d max=%d)", count, maxVer)
		}

		// Second startup on completed generation is healthy.
		lock2, err := AcquireDataDirLockExisting(dir)
		if err != nil {
			t.Fatal(err)
		}
		_, startErr2 := PrepareDataDirForStartup(cctx, lock2, StartupOptions{
			Layout: TargetLayout{TargetDir: dir, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
		})
		_ = lock2.Release()
		if startErr2 != nil {
			t.Fatalf("B2-NEW-01: second startup after completed migration failed: %v", startErr2)
		}
	})

	t.Run("ExistingInstallationWalBootstrapStillFailClosed", func(t *testing.T) {
		dir := filepath.Join(tmp, "b2new01-existing")
		seedRichGeneration(t, dir, "openportfolio.sqlite", "receipts", "config", "b2new01", "1000.00", "1", "200.00", "0.00")
		layout := TargetLayout{TargetDir: dir, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"}
		lock, err := AcquireDataDirLockExisting(dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := EnsureInstallationMarkerLocked(lock, layout); err != nil {
			_ = lock.Release()
			t.Fatal(err)
		}
		_ = lock.Release()

		// Replace active DB with authentic WAL-crash bootstrap fixture while keeping marker/receipts/backup bundle.
		for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
			_ = os.Remove(filepath.Join(dir, "openportfolio.sqlite") + suffix)
		}
		runWalCrashHelper(t, dir)
		before := m43a3InventoryNoLock(t, dir)

		lock2, err := AcquireDataDirLockExisting(dir)
		if err != nil {
			t.Fatal(err)
		}
		_, startErr := PrepareDataDirForStartup(ctx, lock2, StartupOptions{Layout: layout})
		_ = lock2.Release()
		if startErr == nil || !strings.Contains(startErr.Error(), "DAMAGED_INSTALLATION_CORRUPT_DB") {
			t.Fatalf("B2-NEW-01: existing installation WAL bootstrap must fail closed with DAMAGED_INSTALLATION_CORRUPT_DB, got: %v", startErr)
		}
		m43a3AssertPreservedNoLock(t, "B2-NEW-01 existing installation preserved", dir, before)
	})
}
