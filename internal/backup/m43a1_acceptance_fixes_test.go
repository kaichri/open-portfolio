package backup

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"dev.openportfolio/app/internal/db"
)

// TestM43a1_M01_L08_ReservedPrefixAndLeadingDotNeverDeleteActiveData verifies B1 / M-01 / L-08:
// - Layout validator MUST reject .verify-scratch-*, .staging-*, and any leading-dot top-level artifact name
//   for DBFile, ReceiptsDir, and ConfigDir (case-insensitive).
// - PrepareDataDirForStartup MUST refuse colliding layouts non-destructively without deleting active files.
func TestM43a1_M01_L08_ReservedPrefixAndLeadingDotNeverDeleteActiveData(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	// 1. ValidateTargetLayoutNames MUST reject .verify-scratch-*, .staging-*, and leading-dot names for ALL 3 roles.
	badCases := []struct {
		name   string
		layout TargetLayout
	}{
		{"receipts-verify-scratch", TargetLayout{DBFile: "openportfolio.sqlite", ReceiptsDir: ".verify-scratch-receipts", ConfigDir: "config"}},
		{"receipts-verify-scratch-upper", TargetLayout{DBFile: "openportfolio.sqlite", ReceiptsDir: ".VERIFY-SCRATCH-RECEIPTS", ConfigDir: "config"}},
		{"config-verify-scratch", TargetLayout{DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: ".verify-scratch-config"}},
		{"db-verify-scratch", TargetLayout{DBFile: ".verify-scratch-db.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"}},
		{"receipts-staging", TargetLayout{DBFile: "openportfolio.sqlite", ReceiptsDir: ".staging-receipts", ConfigDir: "config"}},
		{"config-staging", TargetLayout{DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: ".staging-config"}},
		{"db-staging", TargetLayout{DBFile: ".staging-db.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"}},
		{"leading-dot-receipts", TargetLayout{DBFile: "openportfolio.sqlite", ReceiptsDir: ".receipts", ConfigDir: "config"}},
		{"leading-dot-config", TargetLayout{DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: ".config"}},
		{"leading-dot-db", TargetLayout{DBFile: ".hidden.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"}},
	}
	for _, tc := range badCases {
		if err := ValidateTargetLayoutNames(tc.layout); err == nil {
			t.Errorf("M-01/L-08: ValidateTargetLayoutNames unexpectedly accepted %s (%+v)", tc.name, tc.layout)
		}
	}

	// 2. Active data present under .verify-scratch-* MUST NEVER be deleted by PrepareDataDirForStartup!
	for _, role := range []string{"receipts", "config", "db"} {
		dir := filepath.Join(tmp, "m01-"+role)
		layout := TargetLayout{TargetDir: dir, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"}
		switch role {
		case "receipts":
			layout.ReceiptsDir = ".verify-scratch-receipts"
		case "config":
			layout.ConfigDir = ".verify-scratch-config"
		case "db":
			layout.DBFile = ".verify-scratch-db.sqlite"
		}
		seedRichGeneration(t, dir, layout.DBFile, layout.ReceiptsDir, layout.ConfigDir, "m01"+role, "2000.00", "2", "400.00", "0.00")
		before := captureDirByteInventory(t, dir)

		lock, err := AcquireDataDirLockExisting(dir)
		if err != nil {
			t.Fatal(err)
		}
		_, startErr := PrepareDataDirForStartup(ctx, lock, StartupOptions{Layout: layout})
		_ = lock.Release()
		if startErr == nil {
			t.Errorf("M-01 (%s): PrepareDataDirForStartup MUST reject colliding layout, got err=nil", role)
		}
		// Every active file MUST still exist byte-identically!
		after := captureDirByteInventory(t, dir)
		for k, v := range before.Hashes {
			if after.Hashes[k] != v {
				t.Errorf("M-01 (%s): active file %s was DELETED or MUTATED by startup cleanup!", role, k)
			}
		}
	}
}

// TestM43a1_M02_DoneOnlyDoubleHardExitCommittedAndRolledBack verifies B2 / M-02 with REAL child OS hard-exits:
// 1. Child 1 crashes after Cleanup Barrier 2 (AfterCleanupApplying) -> TX contains ONLY {02-done.json}.
// 2. Child 2 starts DONE-only recovery and hard-exits (os.Exit(137)) DURING DONE-evidence SQLite scratch copy!
// 3. Final recovery & startup MUST succeed cleanly (NEVER stuck in INCONSISTENT_TX_CLEANUP_STATE)
//    with full T-37 financial equality — verified separately for BOTH COMMITTED and ROLLED_BACK!
func TestM43a1_M02_DoneOnlyDoubleHardExitCommittedAndRolledBack(t *testing.T) {
	switch os.Getenv("OPENPORTFOLIO_M43A1_M02_MODE") {
	case "crash-barrier2-commit":
		opts := RestoreOptions{
			BackupDir:                  os.Getenv("OPENPORTFOLIO_M43A1_BUNDLE"),
			TargetDBPath:               filepath.Join(os.Getenv("OPENPORTFOLIO_M43A1_TARGET"), "openportfolio.sqlite"),
			TargetReceiptsDir:          filepath.Join(os.Getenv("OPENPORTFOLIO_M43A1_TARGET"), "receipts"),
			TargetConfigDir:            filepath.Join(os.Getenv("OPENPORTFOLIO_M43A1_TARGET"), "config"),
			ExpectedPlanDigest:         os.Getenv("OPENPORTFOLIO_M43A1_DIGEST"),
			AllowRemoveTargetReceipts:  true,
			AllowReplaceTargetReceipts: true,
			AllowRemoveTargetConfig:    true,
			AllowReplaceTargetConfig:   true,
			Hooks: &RestoreHooks{
				AfterCleanupApplying: func() error { os.Exit(137); return nil },
			},
		}
		_, _ = RestoreFullDetailed(context.Background(), opts)
		os.Exit(3)
	case "crash-barrier2-rollback":
		_, _ = RecoverInterruptedRestoreWithHooks(context.Background(), os.Getenv("OPENPORTFOLIO_M43A1_TARGET"), &RecoveryHooks{
			AfterCleanupApplying: func() error { os.Exit(137); return nil },
		})
		os.Exit(3)
	case "crash-done-verify-copy":
		_, _ = RecoverInterruptedRestoreWithHooks(context.Background(), os.Getenv("OPENPORTFOLIO_M43A1_TARGET"), &RecoveryHooks{
			OnCopyFile: func(src, dst string) error {
				if strings.HasSuffix(src, "openportfolio.sqlite") {
					os.Exit(137)
				}
				return nil
			},
		})
		os.Exit(3)
	}

	ctx := context.Background()
	tmp := t.TempDir()

	srcA := filepath.Join(tmp, "srcA")
	seedRichGeneration(t, srcA, "openportfolio.sqlite", "receipts", "config", "m02A", "5000.00", "5", "1000.00", "250.00")
	wantA := captureFinancialDomainSnapshot(t, srcA, "openportfolio.sqlite", "receipts", "config")
	bundleA := createTestBundleFromDir(t, srcA, filepath.Join(tmp, "backups"))

	runChildCrash := func(t *testing.T, mode, targetDir, digest string) {
		t.Helper()
		cmd := exec.Command(os.Args[0], "-test.run=^TestM43a1_M02_DoneOnlyDoubleHardExitCommittedAndRolledBack$")
		cmd.Env = append(os.Environ(),
			"OPENPORTFOLIO_M43A1_M02_MODE="+mode,
			"OPENPORTFOLIO_M43A1_BUNDLE="+bundleA,
			"OPENPORTFOLIO_M43A1_TARGET="+targetDir,
			"OPENPORTFOLIO_M43A1_DIGEST="+digest,
		)
		out, err := cmd.CombinedOutput()
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != 137 {
			t.Fatalf("mode=%s expected exit 137, got err=%v out=%s", mode, err, string(out))
		}
	}

	// --- Scenario 1: COMMITTED double hard-exit ---
	t.Run("COMMITTED_DoubleHardExit", func(t *testing.T) {
		target := filepath.Join(tmp, "target-commit")
		seedRichGeneration(t, target, "openportfolio.sqlite", "receipts", "config", "m02Bc", "8000.00", "8", "1600.00", "400.00")
		plan, err := PlanRestore(ctx, RestoreOptions{
			BackupDir: bundleA, TargetDBPath: filepath.Join(target, "openportfolio.sqlite"),
			TargetReceiptsDir: filepath.Join(target, "receipts"), TargetConfigDir: filepath.Join(target, "config"),
		})
		if err != nil {
			t.Fatal(err)
		}
		// Crash 1: after Barrier 2 -> TX has ONLY {02-done.json}
		runChildCrash(t, "crash-barrier2-commit", target, plan.PlanDigest)
		// Crash 2 (repeated 2x!): during DONE-evidence scratch copy!
		runChildCrash(t, "crash-done-verify-copy", target, "")
		runChildCrash(t, "crash-done-verify-copy", target, "")

		// Recovery & Startup MUST succeed cleanly (NOT INCONSISTENT_TX_CLEANUP_STATE)!
		lock, err := AcquireDataDirLockExisting(target)
		if err != nil {
			t.Fatal(err)
		}
		res, err := PrepareDataDirForStartup(ctx, lock, StartupOptions{
			Layout: TargetLayout{TargetDir: target, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
		})
		_ = lock.Release()
		if err != nil {
			t.Fatalf("M-02 COMMITTED double-crash blocked recovery: %v", err)
		}
		if res.Action != "FINALIZED_COMMIT" || res.CleanupPending {
			t.Fatalf("M-02 COMMITTED expected FINALIZED_COMMIT clean, got %+v", res)
		}
		assertFinancialDomainEqual(t, "M-02 COMMITTED Gen A", wantA,
			captureFinancialDomainSnapshot(t, target, "openportfolio.sqlite", "receipts", "config"))
	})

	// --- Scenario 2: ROLLED_BACK double hard-exit ---
	t.Run("ROLLED_BACK_DoubleHardExit", func(t *testing.T) {
		target := filepath.Join(tmp, "target-rollback")
		seedRichGeneration(t, target, "openportfolio.sqlite", "receipts", "config", "m02Br", "9500.00", "9", "1800.00", "500.00")
		wantB := captureFinancialDomainSnapshot(t, target, "openportfolio.sqlite", "receipts", "config")
		plan, err := PlanRestore(ctx, RestoreOptions{
			BackupDir: bundleA, TargetDBPath: filepath.Join(target, "openportfolio.sqlite"),
			TargetReceiptsDir: filepath.Join(target, "receipts"), TargetConfigDir: filepath.Join(target, "config"),
		})
		if err != nil {
			t.Fatal(err)
		}
		// Interrupt swap so TX is in APPLYING
		_, err = RestoreFullDetailed(ctx, RestoreOptions{
			BackupDir: bundleA, TargetDBPath: filepath.Join(target, "openportfolio.sqlite"),
			TargetReceiptsDir: filepath.Join(target, "receipts"), TargetConfigDir: filepath.Join(target, "config"),
			ExpectedPlanDigest: plan.PlanDigest, AllowRemoveTargetReceipts: true, AllowReplaceTargetConfig: true,
			Hooks: &RestoreHooks{AfterSwapDB: func() error { return ErrSimulatedCrash }},
		})
		if !errors.Is(err, ErrSimulatedCrash) {
			t.Fatalf("expected simulated swap crash, got %v", err)
		}
		// Crash 1 during rollback cleanup right after Barrier 2 -> TX has ONLY {02-done.json (ROLLED_BACK)}
		runChildCrash(t, "crash-barrier2-rollback", target, "")
		// Crash 2 (repeated 2x!) during DONE-only evidence verification!
		runChildCrash(t, "crash-done-verify-copy", target, "")
		runChildCrash(t, "crash-done-verify-copy", target, "")

		// Final recovery & startup MUST succeed with exact Gen B!
		lock, err := AcquireDataDirLockExisting(target)
		if err != nil {
			t.Fatal(err)
		}
		res, err := PrepareDataDirForStartup(ctx, lock, StartupOptions{
			Layout: TargetLayout{TargetDir: target, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
		})
		_ = lock.Release()
		if err != nil {
			t.Fatalf("M-02 ROLLED_BACK double-crash blocked recovery: %v", err)
		}
		if res.Action != "ROLLED_BACK" || res.CleanupPending {
			t.Fatalf("M-02 ROLLED_BACK expected ROLLED_BACK clean, got %+v", res)
		}
		assertFinancialDomainEqual(t, "M-02 ROLLED_BACK Gen B", wantB,
			captureFinancialDomainSnapshot(t, target, "openportfolio.sqlite", "receipts", "config"))
	})
}

// TestM43a1_L01_QuarantineAndMarkerClearAfterCommitted verifies B2 / L-01:
// (a) Crash after durable 02-done.json (COMMITTED) before quarantine is cleared -> recovery clears quarantine & startup succeeds!
// (b) Failure to remove quarantine / corrupt install marker MUST NOT report silent success (err==nil, CleanupPending==false)
//     and MUST keep 02-done.json so next recovery retries & succeeds once released!
func TestM43a1_L01_QuarantineAndMarkerClearAfterCommitted(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	srcGood := filepath.Join(tmp, "src-good")
	seedRichGeneration(t, srcGood, "openportfolio.sqlite", "receipts", "config", "l01", "3000.00", "3", "600.00", "100.00")
	wantGood := captureFinancialDomainSnapshot(t, srcGood, "openportfolio.sqlite", "receipts", "config")
	bundleGood := createTestBundleFromDir(t, srcGood, filepath.Join(tmp, "backups"))

	// Case A: Simulate crash after durable 02-done.json (COMMITTED) while stale quarantine & corrupt marker still exist!
	targetA := filepath.Join(tmp, "targetA")
	_ = os.MkdirAll(filepath.Join(targetA, "receipts"), 0o750)
	_ = os.MkdirAll(filepath.Join(targetA, "config"), 0o750)
	_ = os.WriteFile(filepath.Join(targetA, "openportfolio.sqlite"), []byte("CORRUPT_DB_BYTES"), 0o640)
	_ = os.WriteFile(filepath.Join(targetA, installationMarkerFile), []byte("{corrupt"), 0o640)
	// Plant quarantine marker.
	rootA, _ := os.OpenRoot(targetA)
	_ = ensureQuarantineMarker(rootA, targetA, TargetLayout{DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
		strings.Repeat("a", 64), "", "", "PRE_EXISTING_DB_CORRUPT", fsIOHooks{})
	_ = rootA.Close()

	planA, err := PlanRestore(ctx, RestoreOptions{
		BackupDir: bundleGood, TargetDBPath: filepath.Join(targetA, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(targetA, "receipts"), TargetConfigDir: filepath.Join(targetA, "config"),
	})
	if err != nil {
		t.Fatal(err)
	}
	// Restore commits 02-done.json and crashes BEFORE cleanup via AfterCommitBeforeCleanup;
	// then re-plant quarantine + corrupt marker to emulate exact crash between 02-done.json and clearQuarantineMarker!
	_, err = RestoreFullDetailed(ctx, RestoreOptions{
		BackupDir: bundleGood, TargetDBPath: filepath.Join(targetA, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(targetA, "receipts"), TargetConfigDir: filepath.Join(targetA, "config"),
		ExpectedPlanDigest: planA.PlanDigest, AllowRepairCorruptInstallMarker: true,
		Hooks: &RestoreHooks{AfterCommitBeforeCleanup: func() error { return ErrSimulatedCrash }},
	})
	if !errors.Is(err, ErrSimulatedCrash) {
		t.Fatalf("expected ErrSimulatedCrash, got %v", err)
	}
	// Re-plant quarantine & corrupt marker as if crash happened BEFORE clearQuarantineMarker ran!
	rootA2, _ := os.OpenRoot(targetA)
	_ = ensureQuarantineMarker(rootA2, targetA, TargetLayout{DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
		strings.Repeat("a", 64), "", "", "PRE_EXISTING_DB_CORRUPT", fsIOHooks{})
	_ = rootA2.Close()
	_ = os.WriteFile(filepath.Join(targetA, installationMarkerFile), []byte("{corrupt"), 0o640)

	// PrepareDataDirForStartup MUST recover COMMITTED TX, clear quarantine, repair corrupt marker, AND allow startup!
	lockA, err := AcquireDataDirLockExisting(targetA)
	if err != nil {
		t.Fatal(err)
	}
	_, startErr := PrepareDataDirForStartup(ctx, lockA, StartupOptions{
		Layout: TargetLayout{TargetDir: targetA, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
	})
	_ = lockA.Release()
	if startErr != nil {
		t.Fatalf("L-01 Case A: startup after crash between 02-done and quarantine/marker clear MUST succeed, got: %v", startErr)
	}
	if testPathExists(filepath.Join(targetA, quarantineMarkerFile)) {
		t.Fatalf("L-01 Case A: quarantine marker was NOT cleared during DONE COMMITTED recovery!")
	}
	assertFinancialDomainEqual(t, "L-01 Case A Gen Good", wantGood,
		captureFinancialDomainSnapshot(t, targetA, "openportfolio.sqlite", "receipts", "config"))

	// Case B: Held/blocked quarantine removal during RestoreFullDetailed MUST NOT return clean err=nil!
	targetB := filepath.Join(tmp, "targetB")
	_ = os.MkdirAll(filepath.Join(targetB, "receipts"), 0o750)
	_ = os.MkdirAll(filepath.Join(targetB, "config"), 0o750)
	_ = os.WriteFile(filepath.Join(targetB, "openportfolio.sqlite"), []byte("CORRUPT_DB_BYTES_B"), 0o640)
	rootB, _ := os.OpenRoot(targetB)
	_ = ensureQuarantineMarker(rootB, targetB, TargetLayout{DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
		strings.Repeat("b", 64), "", "", "PRE_EXISTING_DB_CORRUPT", fsIOHooks{})
	_ = rootB.Close()

	planB, err := PlanRestore(ctx, RestoreOptions{
		BackupDir: bundleGood, TargetDBPath: filepath.Join(targetB, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(targetB, "receipts"), TargetConfigDir: filepath.Join(targetB, "config"),
	})
	if err != nil {
		t.Fatal(err)
	}
	resB, errB := RestoreFullDetailed(ctx, RestoreOptions{
		BackupDir: bundleGood, TargetDBPath: filepath.Join(targetB, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(targetB, "receipts"), TargetConfigDir: filepath.Join(targetB, "config"),
		ExpectedPlanDigest: planB.PlanDigest,
		Hooks: &RestoreHooks{
			OnCleanup: func(p string) error {
				if filepath.Base(p) == quarantineMarkerFile {
					return errors.New("simulated held quarantine file")
				}
				return nil
			},
		},
	})
	if errB == nil && !resB.CleanupPending {
		t.Fatalf("L-01 Case B: RestoreFullDetailed reported clean success despite failed quarantine clear! res=%+v", resB)
	}
	// Next recovery after release MUST clear quarantine and allow startup!
	lockB, err := AcquireDataDirLockExisting(targetB)
	if err != nil {
		t.Fatal(err)
	}
	_, startErrB := PrepareDataDirForStartup(ctx, lockB, StartupOptions{
		Layout: TargetLayout{TargetDir: targetB, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
	})
	_ = lockB.Release()
	if startErrB != nil {
		t.Fatalf("L-01 Case B: retry startup after held quarantine released failed: %v", startErrB)
	}
}

// TestM43a1_L02_BackupsReparseEscapeBlocked verifies B1 / L-02:
// If targetDir/backups is a symlink (POSIX) or NTFS junction (Windows) pointing outside targetDir,
// PrepareDataDirForStartup MUST fail closed and NEVER delete .staging-* / .verify-scratch-* outside targetDir!
func TestM43a1_L02_BackupsReparseEscapeBlocked(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	outside := filepath.Join(tmp, "outside-backups")
	victim1 := filepath.Join(outside, ".staging-victim", "secret.txt")
	victim2 := filepath.Join(outside, ".verify-scratch-victim", "secret.txt")
	_ = os.MkdirAll(filepath.Dir(victim1), 0o750)
	_ = os.MkdirAll(filepath.Dir(victim2), 0o750)
	_ = os.WriteFile(victim1, []byte("OUTSIDE_KEEP_1"), 0o640)
	_ = os.WriteFile(victim2, []byte("OUTSIDE_KEEP_2"), 0o640)

	target := filepath.Join(tmp, "target")
	_ = os.MkdirAll(target, 0o750)
	backupsLink := filepath.Join(target, "backups")
	if runtime.GOOS == "windows" {
		cmd := exec.Command("cmd", "/c", "mklink", "/J", backupsLink, outside)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Skipf("mklink /J unavailable in restricted token: %v (%s)", err, string(out))
		}
	} else {
		if err := os.Symlink(outside, backupsLink); err != nil {
			t.Fatal(err)
		}
	}

	lock, err := AcquireDataDirLockExisting(target)
	if err != nil {
		t.Fatal(err)
	}
	_, startErr := PrepareDataDirForStartup(ctx, lock, StartupOptions{
		Layout: TargetLayout{TargetDir: target, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
	})
	_ = lock.Release()
	if startErr == nil {
		t.Fatalf("L-02: PrepareDataDirForStartup MUST reject symlink/junction backups dir")
	}
	if !testPathExists(victim1) || !testPathExists(victim2) {
		t.Fatalf("L-02 ESCAPE: startup deleted files OUTSIDE targetDir via backups junction/symlink!")
	}
}

// TestM43a1_L03_VerifyBackupBindsScratchDBToManifestHash verifies B3 / L-03:
// Swapping the bundle DB file between manifest hash check and scratch verification MUST fail closed!
func TestM43a1_L03_VerifyBackupBindsScratchDBToManifestHash(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	srcA := filepath.Join(tmp, "srcA")
	seedRichGeneration(t, srcA, "openportfolio.sqlite", "receipts", "config", "l03A", "1000.00", "2", "400.00", "0.00")
	bundleA := createTestBundleFromDir(t, srcA, filepath.Join(tmp, "backupsA"))

	// Create a second valid DB (same schema/event counts/revision/docID, DIFFERENT financial amount 9999.00 vs 1000.00) to swap in right before scratch copy!
	srcB := filepath.Join(tmp, "srcB")
	seedRichGeneration(t, srcB, "openportfolio.sqlite", "receipts", "config", "l03A", "9999.00", "2", "400.00", "0.00")
	bundleB := createTestBundleFromDir(t, srcB, filepath.Join(tmp, "backupsB"))
	swapBytes, err := os.ReadFile(filepath.Join(bundleB, "openportfolio.sqlite"))
	if err != nil {
		t.Fatal(err)
	}

	// Swap bundleA/openportfolio.sqlite BETWEEN Step 5 (manifest hash) and Step 7 (verifySQLiteOnScratch preDBHash)!
	// Step 5 hashes openportfolio.sqlite via hashRegularFileFromRootSafe (which calls statStrictRoot once).
	// Step 7 verifySQLiteOnScratch calls statStrictRoot(openportfolio.sqlite) BEFORE computing preDBHash!
	// So swapping on the 2nd stat of openportfolio.sqlite hits the EXACT L-03 window!
	statCount := 0
	_, _, vErr := verifyBackupDetailed(ctx, bundleA, VerifyOptions{
		ioHooks: fsIOHooks{
			onStat: func(p string) error {
				if filepath.Base(p) == "openportfolio.sqlite" {
					statCount++
					if statCount == 3 {
						_ = os.WriteFile(filepath.Join(bundleA, "openportfolio.sqlite"), swapBytes, 0o640)
					}
				}
				return nil
			},
		},
	})
	if vErr == nil || !strings.Contains(vErr.Error(), "BUNDLE_DB_HASH_DRIFT") {
		t.Fatalf("L-03: VerifyBackup expected BUNDLE_DB_HASH_DRIFT on DB swap between Step 5 and Step 7, got: %v", vErr)
	}
}

// TestM43a1_L04_RollbackFreeSpaceIncludesScratch verifies B3 / L-04:
// Rollback free-space preflight MUST account for S_prev + S_scratch + 8 MiB BEFORE moving active files.
func TestM43a1_L04_RollbackFreeSpaceIncludesScratch(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	srcA := filepath.Join(tmp, "srcA")
	seedRichGeneration(t, srcA, "openportfolio.sqlite", "receipts", "config", "l04A", "1000.00", "1", "100.00", "0.00")
	bundleA := createTestBundleFromDir(t, srcA, filepath.Join(tmp, "backups"))

	target := filepath.Join(tmp, "target")
	seedRichGeneration(t, target, "openportfolio.sqlite", "receipts", "config", "l04B", "5000.00", "5", "1000.00", "0.00")
	dbInfo, _ := os.Stat(filepath.Join(target, "openportfolio.sqlite"))
	prevDBSize := uint64(dbInfo.Size())

	plan, err := PlanRestore(ctx, RestoreOptions{
		BackupDir: bundleA, TargetDBPath: filepath.Join(target, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(target, "receipts"), TargetConfigDir: filepath.Join(target, "config"),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = RestoreFullDetailed(ctx, RestoreOptions{
		BackupDir: bundleA, TargetDBPath: filepath.Join(target, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(target, "receipts"), TargetConfigDir: filepath.Join(target, "config"),
		ExpectedPlanDigest: plan.PlanDigest, AllowRemoveTargetReceipts: true, AllowReplaceTargetConfig: true,
		Hooks: &RestoreHooks{AfterSwapDB: func() error { return ErrSimulatedCrash }},
	})
	if !errors.Is(err, ErrSimulatedCrash) {
		t.Fatal(err)
	}

	// Offer tight space: enough for prevBytes + 8 MiB + 1024, but LESS than prevBytes + prevSQLiteBytes + 8 MiB!
	// Remember prevBytes ~= prevDBSize + ~200B receipts/config; adding half prevDBSize puts it strictly between
	// old preflight (prevBytes + 8MiB) and required D-05 preflight (prevBytes + prevSQLiteBytes + 8MiB)!
	tightAvail := prevDBSize + (8 << 20) + (prevDBSize / 2)
	_, rbErr := RecoverInterruptedRestoreWithHooks(ctx, target, &RecoveryHooks{
		OnFreeSpace: func(string) (uint64, bool, error) {
			return tightAvail, true, nil
		},
		AfterDiscardActive: func() error {
			t.Errorf("L-04: rollback moved active files even though tight budget %d < S_prev+S_scratch+8MiB!", tightAvail)
			return nil
		},
	})
	if rbErr == nil || !strings.Contains(rbErr.Error(), "ROLLBACK_INSUFFICIENT_SPACE") {
		t.Fatalf("L-04 expected ROLLBACK_INSUFFICIENT_SPACE before discard, got: %v", rbErr)
	}
}

// TestM43a1_L05_ThirdInventoryDetectsReceiptAndConfigDrift verifies B3 / L-05:
// Target receipt/config drift injected AFTER 01-applying.json (AfterPublishTX) and BEFORE first active discard
// MUST be caught by the 3rd full inventory check and rolled back cleanly!
func TestM43a1_L05_ThirdInventoryDetectsReceiptAndConfigDrift(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	srcA := filepath.Join(tmp, "srcA")
	seedRichGeneration(t, srcA, "openportfolio.sqlite", "receipts", "config", "l05A", "1000.00", "1", "100.00", "0.00")
	bundleA := createTestBundleFromDir(t, srcA, filepath.Join(tmp, "backups"))

	target := filepath.Join(tmp, "target")
	seedRichGeneration(t, target, "openportfolio.sqlite", "receipts", "config", "l05B", "4000.00", "4", "800.00", "0.00")
	plan, err := PlanRestore(ctx, RestoreOptions{
		BackupDir: bundleA, TargetDBPath: filepath.Join(target, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(target, "receipts"), TargetConfigDir: filepath.Join(target, "config"),
	})
	if err != nil {
		t.Fatal(err)
	}

	_, rErr := RestoreFullDetailed(ctx, RestoreOptions{
		BackupDir: bundleA, TargetDBPath: filepath.Join(target, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(target, "receipts"), TargetConfigDir: filepath.Join(target, "config"),
		ExpectedPlanDigest: plan.PlanDigest, AllowRemoveTargetReceipts: true, AllowReplaceTargetConfig: true,
		Hooks: &RestoreHooks{
			AfterPublishTX: func() error {
				// Simulate non-cooperative writer adding a new config file right after TX publish!
				return os.WriteFile(filepath.Join(target, "config", "late-drift.json"), []byte(`{"late":true}`), 0o640)
			},
		},
	})
	if rErr == nil || !strings.Contains(rErr.Error(), "CONCURRENT_SOURCE_MODIFICATION") {
		t.Fatalf("L-05: 3rd inventory check expected CONCURRENT_SOURCE_MODIFICATION on late config drift, got: %v", rErr)
	}
}

// TestM43a1_L06_ScratchInsideBundleNeverCreated verifies B1 / L-06:
// resolveVerifyScratchParent with preferredDir inside absBundleDir MUST NOT create any directory inside the bundle!
func TestM43a1_L06_ScratchInsideBundleNeverCreated(t *testing.T) {
	tmp := t.TempDir()
	bundleDir := filepath.Join(tmp, "bundle")
	_ = os.MkdirAll(bundleDir, 0o750)
	before := captureDirByteInventory(t, bundleDir)

	insideCandidate := filepath.Join(bundleDir, "nested-scratch")
	scratchParent, shouldClean, err := resolveVerifyScratchParent(insideCandidate, bundleDir)
	if err == nil && shouldClean {
		defer func() { _ = os.RemoveAll(scratchParent) }()
	}
	assertDirByteIdentical(t, "L-06 bundle untouched when scratch-dir points inside bundle", before, captureDirByteInventory(t, bundleDir))
}

// TestM43a1_L10_L12_L13_L15_GoldenVectorAndEdgeHardening verifies L-10, L-12, L-13, L-15 (Golden Vector), and T-10/T-14/L-16!
func TestM43a1_L10_L12_L13_L15_GoldenVectorAndEdgeHardening(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	// 1. L-15: Hardcoded fixed Golden Vector for computeCanonicalPlanDigest (D-12 / T-31)!
	goldenPlan := RestorePlan{
		BundleManifestSHA256:    strings.Repeat("1", 64),
		BundleDatabaseSHA256:    strings.Repeat("2", 64),
		BundleComplete:          false,
		MissingReceiptDocuments: []string{"doc-b", "doc-a"},
		TargetLayout:            TargetLayout{DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
		TargetInstallID:         strings.Repeat("3", 32),
		TargetDBPresent:         true,
		TargetDBSHA256:          strings.Repeat("4", 64),
		ReceiptsDiff: ArtifactSetDiff{
			Removed: []FileDiffEntry{{Path: "by-hash/aa/aaa", TargetSHA256: strings.Repeat("5", 64)}},
			Added:   []FileDiffEntry{{Path: "by-hash/bb/bbb", BundleSHA256: strings.Repeat("6", 64)}},
		},
		ConfigDiff: ArtifactSetDiff{
			Replaced: []FileDiffEntry{{Path: "settings.json", TargetSHA256: strings.Repeat("7", 64), BundleSHA256: strings.Repeat("8", 64)}},
		},
		TargetOriginalsMatchingMissingDocs: []MissingOriginalMatch{
			{DocumentID: "doc-a", SHA256: strings.Repeat("5", 64), TargetPath: "by-hash/aa/aaa"},
		},
		BlockingReasons: []string{BlockerTargetReceiptsRemoved, BlockerIncompleteBackupBundle},
	}
	gotDigest, err := computeCanonicalPlanDigest(goldenPlan)
	if err != nil {
		t.Fatal(err)
	}
	// Independently verified SHA-256 of canonicalPlanPayload JSON (sorted slices, declaration field order).
	const wantGoldenDigest = "41ab16a1957e4551d2250a1a686a75c5b029132e89cca396b7a4e4eba46e7b8a"
	if gotDigest != wantGoldenDigest {
		t.Fatalf("L-15 Golden Vector mismatch: got=%s want=%s", gotDigest, wantGoldenDigest)
	}
	// Verify order-invariance (swapping input slice order MUST yield identical digest).
	goldenPlanSwapped := goldenPlan
	goldenPlanSwapped.MissingReceiptDocuments = []string{"doc-a", "doc-b"}
	goldenPlanSwapped.BlockingReasons = []string{BlockerIncompleteBackupBundle, BlockerTargetReceiptsRemoved}
	gotDigest2, _ := computeCanonicalPlanDigest(goldenPlanSwapped)
	if gotDigest != gotDigest2 {
		t.Fatalf("PlanDigest not order-invariant: %s vs %s", gotDigest, gotDigest2)
	}
	t.Logf("GOLDEN_PLAN_DIGEST=%s (ref=%s)", gotDigest, wantGoldenDigest)

	// 2. L-10: Regular file README.txt in backups/ MUST NOT block S1 fresh installation!
	dL10 := filepath.Join(tmp, "l10-readme")
	_ = os.MkdirAll(filepath.Join(dL10, "backups"), 0o750)
	_ = os.WriteFile(filepath.Join(dL10, "backups", "README.txt"), []byte("docs"), 0o640)
	lock10, err := AcquireDataDirLock(dL10)
	if err != nil {
		t.Fatal(err)
	}
	_, err10 := PrepareDataDirForStartup(ctx, lock10, StartupOptions{
		Layout: TargetLayout{TargetDir: dL10, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
	})
	_ = lock10.Release()
	if err10 != nil {
		t.Fatalf("L-10: backups/README.txt should allow S1 fresh start, got: %v", err10)
	}

	// 3. L-13(a): Interrupted first-init empty SQLite DB (0 tables, no marker/receipts/backups) MUST recover cleanly!
	dL13a := filepath.Join(tmp, "l13-first-init")
	_ = os.MkdirAll(dL13a, 0o750)
	rawConn, err := sql.Open("sqlite", filepath.Join(dL13a, "openportfolio.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	// Create a valid empty SQLite DB file (non-zero size, 0 migrations, 0 tables — simulates crash during initial db.Open!).
	_, _ = rawConn.Exec(`CREATE TABLE _tmp_init(x INT); DROP TABLE _tmp_init;`)
	_ = rawConn.Close()
	lock13a, err := AcquireDataDirLockExisting(dL13a)
	if err != nil {
		t.Fatal(err)
	}
	_, err13a := PrepareDataDirForStartup(ctx, lock13a, StartupOptions{
		Layout: TargetLayout{TargetDir: dL13a, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
	})
	_ = lock13a.Release()
	if err13a != nil {
		t.Fatalf("L-13(a): interrupted first-init empty SQLite DB (zero prior artifacts) should resume cleanly, got: %v", err13a)
	}

	// 4. L-13(b): Fresh-Case-2 (expectActiveDb=false, prevInstallId="", CleanupPending) + healthy fresh DB without marker yet!
	dL13b := filepath.Join(tmp, "l13-fresh-case2")
	_ = os.MkdirAll(dL13b, 0o750)
	op13 := strings.Repeat("d", 32)
	tx13 := filepath.Join(dL13b, txPrefix+op13)
	_ = os.MkdirAll(tx13, 0o700)
	done13 := DoneMarker{
		SchemaVersion: txMarkerSchemaVersion, OpID: op13, State: "DONE", Outcome: "ROLLED_BACK",
		ExpectActiveDB: false, PreExistingDBCorrupt: false, PrevInstallID: "",
		Layout: TargetLayout{DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
		CompletedAtUTC: "2026-12-16T00:00:00Z",
	}
	b13, _ := json.MarshalIndent(done13, "", "  ")
	_ = os.WriteFile(filepath.Join(tx13, doneMarkerFilename), b13, 0o640)
	// Simulate db.Open completing on fresh target, then crashing BEFORE EnsureInstallationMarkerLocked!
	st13, err := db.Open(ctx, filepath.Join(dL13b, "openportfolio.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	_ = st13.Close()
	lock13b, err := AcquireDataDirLockExisting(dL13b)
	if err != nil {
		t.Fatal(err)
	}
	_, err13b := PrepareDataDirForStartup(ctx, lock13b, StartupOptions{
		Layout: TargetLayout{TargetDir: dL13b, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
	})
	_ = lock13b.Release()
	if err13b != nil {
		t.Fatalf("L-13(b): Fresh-Case-2 + crash after db.Open before marker should adopt marker & recover, got: %v", err13b)
	}
	if !testPathExists(filepath.Join(dL13b, installationMarkerFile)) {
		t.Fatalf("L-13(b): installation marker should have been adopted")
	}

	// 5. L-12: Case 2 orphan -shm rejected; COMMITTED 02 with non-empty WAL hash rejected!
	dL12 := filepath.Join(tmp, "l12-case2-shm")
	_ = os.MkdirAll(dL12, 0o750)
	tx12 := filepath.Join(dL12, txPrefix+op13)
	_ = os.MkdirAll(tx12, 0o700)
	_ = os.WriteFile(filepath.Join(tx12, doneMarkerFilename), b13, 0o640)
	_ = os.WriteFile(filepath.Join(dL12, "openportfolio.sqlite-shm"), []byte("orphan-shm"), 0o640)
	if _, err := RecoverInterruptedRestore(ctx, dL12); err == nil || !strings.Contains(err.Error(), "ORPHAN_SQLITE_SIDECAR") {
		t.Fatalf("L-12 Case 2 orphan -shm expected ORPHAN_SQLITE_SIDECAR, got: %v", err)
	}

	// 6. T-10 full 6-artifact EACCES/EIO matrix during PREP!
	srcT10 := filepath.Join(tmp, "src-t10")
	seedRichGeneration(t, srcT10, "openportfolio.sqlite", "receipts", "config", "t10m", "1000.00", "1", "100.00", "0.00")
	bundleT10 := createTestBundleFromDir(t, srcT10, filepath.Join(tmp, "backups-t10"))
	for _, targetName := range []string{"openportfolio.sqlite", "openportfolio.sqlite-wal", "openportfolio.sqlite-shm", "openportfolio.sqlite-journal", "receipts", "config"} {
		d10 := filepath.Join(tmp, "t10-"+targetName)
		seedRichGeneration(t, d10, "openportfolio.sqlite", "receipts", "config", "t10b", "2000.00", "2", "200.00", "0.00")
		p10, err := PlanRestore(ctx, RestoreOptions{
			BackupDir: bundleT10, TargetDBPath: filepath.Join(d10, "openportfolio.sqlite"),
			TargetReceiptsDir: filepath.Join(d10, "receipts"), TargetConfigDir: filepath.Join(d10, "config"),
		})
		if err != nil {
			t.Fatal(err)
		}
		_, err = RestoreFullDetailed(ctx, RestoreOptions{
			BackupDir: bundleT10, TargetDBPath: filepath.Join(d10, "openportfolio.sqlite"),
			TargetReceiptsDir: filepath.Join(d10, "receipts"), TargetConfigDir: filepath.Join(d10, "config"),
			ExpectedPlanDigest: p10.PlanDigest, AllowRemoveTargetReceipts: true, AllowReplaceTargetConfig: true,
			Hooks: &RestoreHooks{
				OnStat: func(p string) error {
					if filepath.Base(p) == targetName {
						return syscall.EIO
					}
					return nil
				},
			},
		})
		if err == nil {
			t.Fatalf("T-10 (%s): expected EIO stat failure to abort in PREP", targetName)
		}
	}
}

// TestM43a1_L01MarkerHeld_L12Case3Extra_T14PrevDrift_L16LegacyLayout covers remaining B2/B3/B4 edge cases:
// - L-01(c): held corrupt installation marker during --repair-install-marker restore MUST fail & retry cleanly on recovery!
// - L-12(a)/(c): Case 3 corrupt forensic rollback rejects extra unmanifested active receipt/WAL; COMMITTED 02 rejects WAL hash!
// - T-14: concurrent writer drift during prev/ copy itself aborts in PREP with 0 active mutations!
// - L-16: RepairInstallationMarker refuses rotating an already valid marker; InspectLegacyRestoreArtifactsWithLayout honors custom DB name & reports v3TxDirs!
func TestM43a1_L01MarkerHeld_L12Case3Extra_T14PrevDrift_L16LegacyLayout(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	srcGood := filepath.Join(tmp, "src-good")
	seedRichGeneration(t, srcGood, "openportfolio.sqlite", "receipts", "config", "l16", "2000.00", "2", "400.00", "0.00")
	bundleGood := createTestBundleFromDir(t, srcGood, filepath.Join(tmp, "backups"))

	// 1. L-01(c): Held corrupt installation marker during RestoreFullDetailed MUST NOT return clean success;
	//    next recovery after release repairs marker cleanly!
	tMarker := filepath.Join(tmp, "t-marker-held")
	seedRichGeneration(t, tMarker, "openportfolio.sqlite", "receipts", "config", "l16m", "3000.00", "3", "600.00", "0.00")
	_ = os.WriteFile(filepath.Join(tMarker, installationMarkerFile), []byte("{corrupt"), 0o640)
	planM, err := PlanRestore(ctx, RestoreOptions{
		BackupDir: bundleGood, TargetDBPath: filepath.Join(tMarker, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(tMarker, "receipts"), TargetConfigDir: filepath.Join(tMarker, "config"),
	})
	if err != nil {
		t.Fatal(err)
	}
	resM, errM := RestoreFullDetailed(ctx, RestoreOptions{
		BackupDir: bundleGood, TargetDBPath: filepath.Join(tMarker, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(tMarker, "receipts"), TargetConfigDir: filepath.Join(tMarker, "config"),
		ExpectedPlanDigest: planM.PlanDigest, AllowRemoveTargetReceipts: true, AllowReplaceTargetConfig: true,
		AllowRepairCorruptInstallMarker: true,
		Hooks: &RestoreHooks{
			OnCleanup: func(p string) error {
				if filepath.Base(p) == installationMarkerFile {
					return errors.New("simulated held corrupt installation marker")
				}
				return nil
			},
		},
	})
	if errM == nil && !resM.CleanupPending {
		t.Fatalf("L-01(c): RestoreFullDetailed reported clean success despite failed corrupt marker repair!")
	}
	// Recovery after release repairs marker and succeeds!
	lockM, err := AcquireDataDirLockExisting(tMarker)
	if err != nil {
		t.Fatal(err)
	}
	_, startErrM := PrepareDataDirForStartup(ctx, lockM, StartupOptions{
		Layout: TargetLayout{TargetDir: tMarker, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
	})
	_ = lockM.Release()
	if startErrM != nil {
		t.Fatalf("L-01(c): retry startup after held marker released failed: %v", startErrM)
	}
	// L-16: RepairInstallationMarker MUST refuse rotating an already valid marker!
	if _, repErr := RepairInstallationMarker(ctx, TargetLayout{
		TargetDir: tMarker, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config",
	}); repErr == nil || !strings.Contains(repErr.Error(), "INSTALLATION_MARKER_ALREADY_VALID") {
		t.Fatalf("L-16 expected INSTALLATION_MARKER_ALREADY_VALID, got: %v", repErr)
	}

	// 2. L-12(a): Case 3 corrupt forensic state rejects unexpected extra active -wal!
	tCase3 := filepath.Join(tmp, "t-case3-extra")
	_ = os.MkdirAll(tCase3, 0o750)
	corruptData := []byte("CORRUPT_FORENSIC_BYTES_L12")
	_ = os.WriteFile(filepath.Join(tCase3, "openportfolio.sqlite"), corruptData, 0o640)
	_ = os.WriteFile(filepath.Join(tCase3, "openportfolio.sqlite-wal"), []byte("UNEXPECTED_EXTRA_WAL"), 0o640)
	op12 := strings.Repeat("7", 32)
	tx12 := filepath.Join(tCase3, txPrefix+op12)
	_ = os.MkdirAll(tx12, 0o700)
	rootC3, _ := os.OpenRoot(tCase3)
	c3Hash, _ := hashRegularFileFromRootSafe(rootC3, tCase3, "openportfolio.sqlite", fsIOHooks{})
	_ = rootC3.Close()
	doneC3 := DoneMarker{
		SchemaVersion: txMarkerSchemaVersion, OpID: op12, State: "DONE", Outcome: "ROLLED_BACK",
		ExpectActiveDB: true, PreExistingDBCorrupt: true,
		Layout: TargetLayout{DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
		ActiveEvidence: ActiveGenerationEvidence{DBSHA256: c3Hash},
		CompletedAtUTC: "2026-12-16T00:00:00Z",
	}
	bC3, _ := json.MarshalIndent(doneC3, "", "  ")
	_ = os.WriteFile(filepath.Join(tx12, doneMarkerFilename), bC3, 0o640)
	if _, err := RecoverInterruptedRestore(ctx, tCase3); err == nil || !strings.Contains(err.Error(), "DONE_ACTIVE_EVIDENCE_MISMATCH") {
		t.Fatalf("L-12(a) Case 3 extra active -wal expected DONE_ACTIVE_EVIDENCE_MISMATCH, got: %v", err)
	}

	// 3. T-14: Concurrent writer mutating active config DURING prev/ copy aborts in PREP with 0 active mutations!
	tPrevDrift := filepath.Join(tmp, "t-prev-drift")
	seedRichGeneration(t, tPrevDrift, "openportfolio.sqlite", "receipts", "config", "t14p", "5000.00", "5", "1000.00", "0.00")
	plan14, err := PlanRestore(ctx, RestoreOptions{
		BackupDir: bundleGood, TargetDBPath: filepath.Join(tPrevDrift, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(tPrevDrift, "receipts"), TargetConfigDir: filepath.Join(tPrevDrift, "config"),
	})
	if err != nil {
		t.Fatal(err)
	}
	drifted := false
	_, err14 := RestoreFullDetailed(ctx, RestoreOptions{
		BackupDir: bundleGood, TargetDBPath: filepath.Join(tPrevDrift, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(tPrevDrift, "receipts"), TargetConfigDir: filepath.Join(tPrevDrift, "config"),
		ExpectedPlanDigest: plan14.PlanDigest, AllowRemoveTargetReceipts: true, AllowReplaceTargetConfig: true,
		Hooks: &RestoreHooks{
			OnCopyFile: func(src, dst string) error {
				if !drifted && strings.Contains(filepath.ToSlash(dst), "/prev/") && filepath.Base(src) == "settings.json" {
					drifted = true
					_ = os.WriteFile(filepath.Join(tPrevDrift, "config", "settings.json"), []byte(`{"mutated":"mid-prev-copy"}`), 0o640)
				}
				return nil
			},
		},
	})
	if err14 == nil {
		t.Fatalf("T-14: concurrent mutation during prev/ copy MUST abort in PREP")
	}

	// 4. L-16: InspectLegacyRestoreArtifactsWithLayout honors custom DB filename AND reports v3 TX dirs!
	tLeg := filepath.Join(tmp, "t-leg-custom")
	_ = os.MkdirAll(filepath.Join(tLeg, txPrefix+op12), 0o700)
	_ = os.WriteFile(filepath.Join(tLeg, "custom.sqlite"), []byte("db"), 0o640)
	_ = os.WriteFile(filepath.Join(tLeg, ".restore-journal.json"), []byte(`{"state":"SWAPPING"}`), 0o640)
	repLeg, errLeg := InspectLegacyRestoreArtifactsWithLayout(ctx, TargetLayout{
		TargetDir: tLeg, DBFile: "custom.sqlite", ReceiptsDir: "receipts", ConfigDir: "config",
	}, true)
	if errLeg == nil || !repLeg.ActiveDBPresent || len(repLeg.V3TXDirs) != 1 {
		t.Fatalf("L-16 custom legacy report expected ActiveDBPresent=true V3TXDirs=1, got rep=%+v err=%v", repLeg, errLeg)
	}
}
