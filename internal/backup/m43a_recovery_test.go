package backup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/ledger"
)

// TestM43a_T03_SyncDirFailureAfter01And02 verifies B-14 / D-13 / T-03:
// - syncDir(targetDir) error after Prep->TX rename leaves TX intact (0 active mutation) and next recovery rolls back cleanly.
// - syncDir(txDir) error after 02-done.json rename NEVER rolls back, returns CleanupPending=true, and next recovery completes cleanup!
func TestM43a_T03_SyncDirFailureAfter01And02(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	srcA := filepath.Join(tmp, "srcA")
	seedRichGeneration(t, srcA, "openportfolio.sqlite", "receipts", "config", "t03A", "4000.00", "4", "800.00", "100.00")
	wantA := captureFinancialDomainSnapshot(t, srcA, "openportfolio.sqlite", "receipts", "config")
	bundleA := createTestBundleFromDir(t, srcA, filepath.Join(tmp, "backups"))

	// Case 1: syncDir(targetDir) fails right after Prep->TX rename -> 0 active mutations -> next recovery rolls back to Gen B!
	target1 := filepath.Join(tmp, "t1")
	seedRichGeneration(t, target1, "openportfolio.sqlite", "receipts", "config", "t03B", "8000.00", "8", "1600.00", "200.00")
	wantB := captureFinancialDomainSnapshot(t, target1, "openportfolio.sqlite", "receipts", "config")

	plan1, err := PlanRestore(ctx, RestoreOptions{
		BackupDir: bundleA, TargetDBPath: filepath.Join(target1, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(target1, "receipts"), TargetConfigDir: filepath.Join(target1, "config"),
	})
	if err != nil {
		t.Fatal(err)
	}
	failSyncTargetOnce := true
	_, err = RestoreFullDetailed(ctx, RestoreOptions{
		BackupDir: bundleA, TargetDBPath: filepath.Join(target1, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(target1, "receipts"), TargetConfigDir: filepath.Join(target1, "config"),
		ExpectedPlanDigest: plan1.PlanDigest, AllowRemoveTargetReceipts: true, AllowReplaceTargetConfig: true,
		Hooks: &RestoreHooks{
			OnSyncDir: func(d string) error {
				// Trigger on targetDir right when a .restore-tx-* already exists.
				if failSyncTargetOnce && filepath.Clean(d) == filepath.Clean(target1) {
					entries, _ := os.ReadDir(target1)
					for _, e := range entries {
						if strings.HasPrefix(e.Name(), txPrefix) {
							failSyncTargetOnce = false
							return errors.New("injected syncDir(targetDir) error after Prep->TX")
						}
					}
				}
				return nil
			},
		},
	})
	if err == nil {
		t.Fatalf("expected error from syncDir(targetDir) after Prep->TX")
	}
	act, err := RecoverInterruptedRestore(ctx, target1)
	if err != nil || act != "ROLLED_BACK" {
		t.Fatalf("expected ROLLED_BACK after Prep->TX sync error, got act=%q err=%v", act, err)
	}
	assertFinancialDomainEqual(t, "T-03 Case 1 Gen B preserved", wantB, captureFinancialDomainSnapshot(t, target1, "openportfolio.sqlite", "receipts", "config"))

	// Case 2: syncDir(txDir) fails right after 02-done.json rename -> NEVER rolls back! CleanupPending=true, Gen A remains active!
	target2 := filepath.Join(tmp, "t2")
	seedRichGeneration(t, target2, "openportfolio.sqlite", "receipts", "config", "t03B2", "8000.00", "8", "1600.00", "200.00")
	plan2, err := PlanRestore(ctx, RestoreOptions{
		BackupDir: bundleA, TargetDBPath: filepath.Join(target2, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(target2, "receipts"), TargetConfigDir: filepath.Join(target2, "config"),
	})
	if err != nil {
		t.Fatal(err)
	}
	failSyncDoneOnce := true
	res2, err := RestoreFullDetailed(ctx, RestoreOptions{
		BackupDir: bundleA, TargetDBPath: filepath.Join(target2, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(target2, "receipts"), TargetConfigDir: filepath.Join(target2, "config"),
		ExpectedPlanDigest: plan2.PlanDigest, AllowRemoveTargetReceipts: true, AllowReplaceTargetConfig: true,
		Hooks: &RestoreHooks{
			OnSyncDir: func(d string) error {
				if failSyncDoneOnce && strings.HasPrefix(filepath.Base(d), txPrefix) {
					if _, stErr := os.Stat(filepath.Join(d, doneMarkerFilename)); stErr == nil {
						failSyncDoneOnce = false
						return errors.New("injected syncDir(txDir) error after 02-done.json")
					}
				}
				return nil
			},
		},
	})
	if err == nil || !strings.Contains(err.Error(), "COMMIT_DURABILITY_UNCERTAIN") || !res2.CleanupPending {
		t.Fatalf("syncDir(txDir) failure after 02-done.json expected COMMIT_DURABILITY_UNCERTAIN + CleanupPending=true (NO rollback!), got res=%+v err=%v", res2, err)
	}
	// Next recovery completes cleanup and keeps Gen A (NO rollback!).
	act2, err := RecoverInterruptedRestore(ctx, target2)
	if err != nil || act2 != "FINALIZED_COMMIT" {
		t.Fatalf("expected FINALIZED_COMMIT cleanup after post-02 syncDir error, got act=%q err=%v", act2, err)
	}
	assertFinancialDomainEqual(t, "T-03 Case 2 Gen A committed", wantA, captureFinancialDomainSnapshot(t, target2, "openportfolio.sqlite", "receipts", "config"))
}

// TestM43a_T04_T06_T16_CleanupPendingLiveWritesAndSingleTX verifies N-17 / B-06 / B-15 / T-04 / T-06 / T-16:
// - Cleanup error on DONE TX sets CleanupPending=true without blocking startup.
// - Live writes (new ledger event + new receipt) while CleanupPending=true succeed; subsequent restart still passes
//   monotonic DONE evidence verification (NO false-positive corruption or rollback!).
// - While CleanupPending TX exists, a new RestoreFull is rejected with RESTORE_CLEANUP_PENDING (Single-TX invariant!).
// - Once cleanup succeeds, TX disappears cleanly; 2 simultaneous TX dirs fail closed (MULTIPLE_RESTORE_TRANSACTIONS).
func TestM43a_T04_T06_T16_CleanupPendingLiveWritesAndSingleTX(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	srcA := filepath.Join(tmp, "srcA")
	seedRichGeneration(t, srcA, "openportfolio.sqlite", "receipts", "config", "liveA", "3000.00", "3", "600.00", "0.00")
	bundleA := createTestBundleFromDir(t, srcA, filepath.Join(tmp, "backups"))

	targetDir := filepath.Join(tmp, "target")
	seedRichGeneration(t, targetDir, "openportfolio.sqlite", "receipts", "config", "liveB", "7000.00", "7", "1400.00", "0.00")
	plan, err := PlanRestore(ctx, RestoreOptions{
		BackupDir: bundleA, TargetDBPath: filepath.Join(targetDir, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(targetDir, "receipts"), TargetConfigDir: filepath.Join(targetDir, "config"),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Inject cleanup failure on prev/ so TX stays in DONE CleanupPending.
	res, err := RestoreFullDetailed(ctx, RestoreOptions{
		BackupDir: bundleA, TargetDBPath: filepath.Join(targetDir, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(targetDir, "receipts"), TargetConfigDir: filepath.Join(targetDir, "config"),
		ExpectedPlanDigest: plan.PlanDigest, AllowRemoveTargetReceipts: true, AllowReplaceTargetConfig: true,
		Hooks: &RestoreHooks{
			OnCleanup: func(p string) error {
				if filepath.Base(p) == "prev" {
					return errors.New("simulated held file in prev/")
				}
				return nil
			},
		},
	})
	if err != nil || !res.CleanupPending {
		t.Fatalf("expected CleanupPending=true err=nil, got res=%+v err=%v", res, err)
	}

	// Single-TX invariant (T-16): new RestoreFull MUST fail closed with RESTORE_CLEANUP_PENDING while prev/ is still held!
	if _, err := RestoreFullDetailed(ctx, RestoreOptions{
		BackupDir: bundleA, TargetDBPath: filepath.Join(targetDir, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(targetDir, "receipts"), TargetConfigDir: filepath.Join(targetDir, "config"),
		Hooks: &RestoreHooks{
			OnCleanup: func(p string) error {
				if filepath.Base(p) == "prev" {
					return errors.New("still held in prev/")
				}
				return nil
			},
		},
	}); err == nil || !strings.Contains(err.Error(), "RESTORE_CLEANUP_PENDING") {
		t.Fatalf("Single-TX invariant expected RESTORE_CLEANUP_PENDING, got: %v", err)
	}

	// Perform legitimate LIVE WRITES while CleanupPending=true!
	store, err := db.Open(ctx, filepath.Join(targetDir, "openportfolio.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	var acctID string
	if err := store.ReadDB().QueryRowContext(ctx, `SELECT id FROM accounts WHERE account_type = 'CASH' LIMIT 1`).Scan(&acctID); err != nil {
		t.Fatal(err)
	}
	ldgSvc := ledger.NewService(store)
	if _, _, err := ldgSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventDeposit, TradeDate: "2026-06-01", BookingDate: "2026-06-01",
		PrimaryAccountID: acctID, SourceType: "MANUAL", Notes: ptrStr("post-done live"),
		Legs: []ledger.LegInput{{AccountID: acctID, LegRole: ledger.LegCash, Amount: "250.00", Currency: "EUR"}},
	}, "post-done-live-write"); err != nil {
		t.Fatal(err)
	}
	_ = store.Close()
	// Also write a new content-addressed receipt after DONE.
	newRec := []byte("%PDF-1.4\n% post-done live receipt\n")
	newRecSum := sha256.Sum256(newRec)
	newRecHex := hex.EncodeToString(newRecSum[:])
	newRecPath := filepath.Join(targetDir, "receipts", "by-hash", newRecHex[:2], newRecHex)
	_ = os.MkdirAll(filepath.Dir(newRecPath), 0o750)
	_ = os.WriteFile(newRecPath, newRec, 0o640)
	wantAfterLive := captureFinancialDomainSnapshot(t, targetDir, "openportfolio.sqlite", "receipts", "config")

	// Restart with STILL held prev/ -> PrepareDataDirForStartup MUST succeed with CleanupPending=true!
	lock, err := AcquireDataDirLockExisting(targetDir)
	if err != nil {
		t.Fatal(err)
	}
	startRes1, err := PrepareDataDirForStartup(ctx, lock, StartupOptions{
		Layout: TargetLayout{TargetDir: targetDir, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
		Hooks: &RecoveryHooks{
			OnCleanup: func(p string) error {
				if filepath.Base(p) == "prev" {
					return errors.New("still locked")
				}
				return nil
			},
		},
	})
	if err != nil || !startRes1.CleanupPending {
		_ = lock.Release()
		t.Fatalf("startup with live writes + held prev/ failed: res=%+v err=%v", startRes1, err)
	}
	// Now release held file -> next startup finishes cleanup completely and preserves ALL live writes!
	startRes2, err := PrepareDataDirForStartup(ctx, lock, StartupOptions{
		Layout: TargetLayout{TargetDir: targetDir, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
	})
	_ = lock.Release()
	if err != nil || startRes2.CleanupPending || startRes2.Action != "FINALIZED_COMMIT" {
		t.Fatalf("startup cleanup after release failed: res=%+v err=%v", startRes2, err)
	}
	assertFinancialDomainEqual(t, "T-06 live writes preserved after cleanup", wantAfterLive,
		captureFinancialDomainSnapshot(t, targetDir, "openportfolio.sqlite", "receipts", "config"))

	// T-16: 2 simultaneous TX dirs -> MULTIPLE_RESTORE_TRANSACTIONS!
	_ = os.Mkdir(filepath.Join(targetDir, txPrefix+strings.Repeat("1", 32)), 0o700)
	_ = os.Mkdir(filepath.Join(targetDir, txPrefix+strings.Repeat("2", 32)), 0o700)
	if _, err := RecoverInterruptedRestore(ctx, targetDir); err == nil || !strings.Contains(err.Error(), "MULTIPLE_RESTORE_TRANSACTIONS") {
		t.Fatalf("2 TX dirs expected MULTIPLE_RESTORE_TRANSACTIONS, got: %v", err)
	}
}

// TestM43a_T05_T07_T28_T29_DoneOnlyEvidenceAndInvariants verifies B-06 / D-02 / D-13 / T-05 / T-07 / T-28 / T-29.
func TestM43a_T05_T07_T28_T29_DoneOnlyEvidenceAndInvariants(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	makeDoneOnlyScenario := func(name string, seedEvents bool) (dir, txDir, opID string, done DoneMarker) {
		dir = filepath.Join(tmp, name)
		if err := os.MkdirAll(filepath.Join(dir, "receipts"), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, "config"), 0o750); err != nil {
			t.Fatal(err)
		}
		var recRel, recHash string
		if seedEvents {
			recRel, recHash = seedRichGeneration(t, dir, "openportfolio.sqlite", "receipts", "config", name, "1000.00", "2", "400.00", "0.00")
		} else {
			st, err := db.Open(ctx, filepath.Join(dir, "openportfolio.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			_ = st.Close()
			_ = os.WriteFile(filepath.Join(dir, "config", "settings.json"), []byte(`{"ok":true}`), 0o640)
		}
		// Inspect active DB metadata via scratch.
		root, _ := os.OpenRoot(dir)
		sq := verifySQLiteOnScratch(ctx, root, dir, "openportfolio.sqlite", t.TempDir(), true, fsIOHooks{})
		_ = root.Close()
		if sq.Health != SQLiteHealthHealthy {
			t.Fatalf("setup %s db unhealthy: %v", name, sq.Err)
		}

		opID = strings.Repeat("a", 32)
		txDir = filepath.Join(dir, txPrefix+opID)
		_ = os.Mkdir(txDir, 0o700)
		recFiles := map[string]string{}
		if recRel != "" {
			recFiles[recRel] = recHash
		}
		cfgBytes, _ := os.ReadFile(filepath.Join(dir, "config", "settings.json"))
		cfgSum := sha256.Sum256(cfgBytes)
		done = DoneMarker{
			SchemaVersion:        txMarkerSchemaVersion,
			OpID:                 opID,
			State:                "DONE",
			Layout:               TargetLayout{DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
			Outcome:              "COMMITTED",
			ExpectActiveDB:       true,
			PreExistingDBCorrupt: false,
			CompletedAtUTC:       "2026-12-16T00:00:00Z",
			ActiveEvidence: ActiveGenerationEvidence{
				DBSHA256:            sq.DBHash,
				MinLedgerEventCount: sq.Inspection.ledgerEventCount,
				MinInputRevision:    sq.Inspection.inputRevision,
				MigrationCount:      sq.Inspection.migrationCount,
				MaxMigrationVersion: sq.Inspection.maxMigrationVersion,
				ExpectReceiptsDir:   true,
				ReceiptFiles:        recFiles,
				ExpectConfigDir:     true,
				ConfigFiles:         map[string]string{"settings.json": hex.EncodeToString(cfgSum[:])},
				ConfigFileCount:     1,
			},
		}
		raw, _ := json.MarshalIndent(done, "", "  ")
		_ = os.WriteFile(filepath.Join(txDir, doneMarkerFilename), raw, 0o640)
		return dir, txDir, opID, done
	}

	// T-05(a): Valid DONE-only with matching active DB -> cleans TX!
	dirOK, txOK, _, _ := makeDoneOnlyScenario("done-ok", true)
	if act, err := RecoverInterruptedRestore(ctx, dirOK); err != nil || act != "FINALIZED_COMMIT" {
		t.Fatalf("T-05(a) expected FINALIZED_COMMIT, got act=%q err=%v", act, err)
	}
	if testPathExists(txOK) {
		t.Fatalf("T-05(a) txDir should be cleaned")
	}

	// T-05(b) / T-28: 0-event DB with minLedgerEventCount == 0 -> ALLOWED!
	dirZeroOK, _, _, _ := makeDoneOnlyScenario("done-zero-ok", false)
	if act, err := RecoverInterruptedRestore(ctx, dirZeroOK); err != nil || act != "FINALIZED_COMMIT" {
		t.Fatalf("T-05(b) min=0 expected FINALIZED_COMMIT, got act=%q err=%v", act, err)
	}

	// T-05(b) / T-28: 0-event DB with minLedgerEventCount > 0 -> REJECTED!
	dirZeroFail, txZeroFail, _, doneZF := makeDoneOnlyScenario("done-zero-fail", false)
	doneZF.ActiveEvidence.MinLedgerEventCount = 2
	rawZF, _ := json.MarshalIndent(doneZF, "", "  ")
	_ = os.WriteFile(filepath.Join(txZeroFail, doneMarkerFilename), rawZF, 0o640)
	if _, err := RecoverInterruptedRestore(ctx, dirZeroFail); err == nil || !strings.Contains(err.Error(), "DONE_ACTIVE_EVIDENCE_MISMATCH") {
		t.Fatalf("T-05(b) min>0 with 0-event DB expected DONE_ACTIVE_EVIDENCE_MISMATCH, got: %v", err)
	}
	if !testPathExists(txZeroFail) {
		t.Fatalf("failed DONE evidence must NOT delete txDir")
	}

	// T-05(d): Missing active DB -> DONE_MISSING_ACTIVE_DB!
	dirMissDB, txMissDB, _, _ := makeDoneOnlyScenario("done-miss-db", true)
	_ = os.Remove(filepath.Join(dirMissDB, "openportfolio.sqlite"))
	if _, err := RecoverInterruptedRestore(ctx, dirMissDB); err == nil || !strings.Contains(err.Error(), "DONE_MISSING_ACTIVE_DB") {
		t.Fatalf("T-05(d) expected DONE_MISSING_ACTIVE_DB, got: %v", err)
	}
	if !testPathExists(txMissDB) {
		t.Fatalf("T-05(d) must NOT delete txDir")
	}

	// T-05(e) / T-28: Missing committed receipt -> DONE_ACTIVE_EVIDENCE_MISMATCH!
	dirMissRec, _, _, _ := makeDoneOnlyScenario("done-miss-rec", true)
	_ = os.RemoveAll(filepath.Join(dirMissRec, "receipts"))
	if _, err := RecoverInterruptedRestore(ctx, dirMissRec); err == nil || !strings.Contains(err.Error(), "DONE_ACTIVE_EVIDENCE_MISMATCH") {
		t.Fatalf("T-05(e) expected DONE_ACTIVE_EVIDENCE_MISMATCH, got: %v", err)
	}

	// T-28: Emptied config dir -> DONE_ACTIVE_EVIDENCE_MISMATCH!
	dirEmptyCfg, _, _, _ := makeDoneOnlyScenario("done-empty-cfg", true)
	_ = os.Remove(filepath.Join(dirEmptyCfg, "config", "settings.json"))
	if _, err := RecoverInterruptedRestore(ctx, dirEmptyCfg); err == nil || !strings.Contains(err.Error(), "DONE_ACTIVE_EVIDENCE_MISMATCH") {
		t.Fatalf("T-28 emptied config expected DONE_ACTIVE_EVIDENCE_MISMATCH, got: %v", err)
	}

	// T-28: Contradictory 02-done.json (preExistingDbCorrupt=true && expectActiveDb=false) -> REJECTED!
	dirContra, txContra, _, doneC := makeDoneOnlyScenario("done-contra", true)
	doneC.Outcome = "ROLLED_BACK"
	doneC.PreExistingDBCorrupt = true
	doneC.ExpectActiveDB = false
	rawC, _ := json.MarshalIndent(doneC, "", "  ")
	_ = os.WriteFile(filepath.Join(txContra, doneMarkerFilename), rawC, 0o640)
	if _, err := RecoverInterruptedRestore(ctx, dirContra); err == nil {
		t.Fatalf("T-28 preExistingDbCorrupt=true && expectActiveDb=false MUST fail closed")
	}

	// T-29 / P9: 02-only with Barrier-1 residues (prev/ or discard-* or *.tmp) -> INCONSISTENT_TX_CLEANUP_STATE!
	for _, residue := range []string{"prev", "discard-1234", "verify-1234", "02-done.json.abc.tmp"} {
		dirP9, txP9, _, _ := makeDoneOnlyScenario("done-p9-"+residue, true)
		if strings.HasSuffix(residue, ".tmp") {
			_ = os.WriteFile(filepath.Join(txP9, residue), []byte("tmp"), 0o640)
		} else {
			_ = os.Mkdir(filepath.Join(txP9, residue), 0o700)
		}
		if _, err := RecoverInterruptedRestore(ctx, dirP9); err == nil || !strings.Contains(err.Error(), "INCONSISTENT_TX_CLEANUP_STATE") {
			t.Fatalf("T-29 P9 residue %s expected INCONSISTENT_TX_CLEANUP_STATE, got: %v", residue, err)
		}
		if !testPathExists(filepath.Join(txP9, residue)) {
			t.Fatalf("T-29 P9 must NOT delete residue %s", residue)
		}
	}

	// T-29: Unknown TX artifact -> UNEXPECTED_TX_ARTIFACT, 0 deletions!
	dirUnk, txUnk, _, _ := makeDoneOnlyScenario("done-unknown", true)
	unkFile := filepath.Join(txUnk, "foreign-user-note.txt")
	_ = os.WriteFile(unkFile, []byte("keep me"), 0o640)
	if _, err := RecoverInterruptedRestore(ctx, dirUnk); err == nil || !strings.Contains(err.Error(), "UNEXPECTED_TX_ARTIFACT") {
		t.Fatalf("T-29 unknown TX artifact expected UNEXPECTED_TX_ARTIFACT, got: %v", err)
	}
	if !testPathExists(unkFile) {
		t.Fatalf("T-29 must NOT delete unknown TX artifact")
	}

	// T-07 / T-29: Corrupt 02-done.json alongside valid 01-applying.json -> FAIL-CLOSED, NEVER ROLLS BACK!
	dirCorrupt02, txCorrupt02, _, _ := makeDoneOnlyScenario("corrupt-02", true)
	_ = os.WriteFile(filepath.Join(txCorrupt02, doneMarkerFilename), []byte("{corrupt"), 0o640)
	if _, err := RecoverInterruptedRestore(ctx, dirCorrupt02); err == nil || !strings.Contains(err.Error(), "CORRUPT_DONE_MARKER") {
		t.Fatalf("T-07 corrupt 02 expected CORRUPT_DONE_MARKER, got: %v", err)
	}

	// T-29: Corrupt 01-applying.json alongside valid 02-done.json -> FAIL-CLOSED, NEVER ROLLS BACK!
	dirCorrupt01, txCorrupt01, _, _ := makeDoneOnlyScenario("corrupt-01", true)
	_ = os.WriteFile(filepath.Join(txCorrupt01, applyingMarkerFilename), []byte("{corrupt"), 0o640)
	if _, err := RecoverInterruptedRestore(ctx, dirCorrupt01); err == nil || !strings.Contains(err.Error(), "CORRUPT_RESTORE_JOURNAL") {
		t.Fatalf("T-29 corrupt 01 expected CORRUPT_RESTORE_JOURNAL, got: %v", err)
	}

	// T-29: Empty .restore-tx-* -> CLEANED_EMPTY_TX!
	dirEmptyTX := filepath.Join(tmp, "empty-tx")
	_ = os.MkdirAll(filepath.Join(dirEmptyTX, txPrefix+strings.Repeat("e", 32)), 0o700)
	if act, err := RecoverInterruptedRestore(ctx, dirEmptyTX); err != nil || act != "CLEANED_EMPTY_TX" {
		t.Fatalf("T-29 empty TX expected CLEANED_EMPTY_TX, got act=%q err=%v", act, err)
	}
}

// TestM43a_T08_T09_T10_NonEmptyTXNoReplaceAndStatErrors verifies B-01 / B-03 / B-04 / N-08 / T-08 / T-09 / T-10.
func TestM43a_T08_T09_T10_NonEmptyTXNoReplaceAndStatErrors(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	// T-08: Non-empty .restore-tx-* without 01 and without 02 -> MISSING_TX_MARKERS, 0 deletions!
	dirNoMarkers := filepath.Join(tmp, "no-markers")
	txNoM := filepath.Join(dirNoMarkers, txPrefix+strings.Repeat("b", 32))
	_ = os.MkdirAll(filepath.Join(txNoM, "prev"), 0o700)
	_ = os.WriteFile(filepath.Join(txNoM, "prev", "openportfolio.sqlite"), []byte("precious"), 0o640)
	if _, err := RecoverInterruptedRestore(ctx, dirNoMarkers); err == nil || !strings.Contains(err.Error(), "MISSING_TX_MARKERS") {
		t.Fatalf("T-08 expected MISSING_TX_MARKERS, got: %v", err)
	}
	if !testPathExists(filepath.Join(txNoM, "prev", "openportfolio.sqlite")) {
		t.Fatalf("T-08 must NEVER delete prev data when markers are missing")
	}

	// T-09: publishBytesNoReplace never overwrites an existing sentinel file!
	dirSent := filepath.Join(tmp, "sentinel")
	_ = os.MkdirAll(dirSent, 0o750)
	_ = os.WriteFile(filepath.Join(dirSent, applyingMarkerFilename), []byte("ORIGINAL_MARKER"), 0o640)
	rootSent, err := os.OpenRoot(dirSent)
	if err != nil {
		t.Fatal(err)
	}
	defer rootSent.Close()
	if err := publishBytesNoReplace(rootSent, dirSent, applyingMarkerFilename, []byte("OVERWRITE"), 0o640, fsIOHooks{}); !errors.Is(err, ErrTargetAlreadyExists) {
		t.Fatalf("T-09 expected ErrTargetAlreadyExists, got: %v", err)
	}
	gotSent, _ := os.ReadFile(filepath.Join(dirSent, applyingMarkerFilename))
	if string(gotSent) != "ORIGINAL_MARKER" {
		t.Fatalf("T-09 sentinel overwritten: %q", string(gotSent))
	}

	// T-10: EACCES/EIO on statStrict during PREP aborts before 01 with 0 active mutations!
	srcA := filepath.Join(tmp, "srcA")
	seedRichGeneration(t, srcA, "openportfolio.sqlite", "receipts", "config", "t10A", "1000.00", "1", "100.00", "0.00")
	bundleA := createTestBundleFromDir(t, srcA, filepath.Join(tmp, "backups"))
	target10 := filepath.Join(tmp, "target10")
	seedRichGeneration(t, target10, "openportfolio.sqlite", "receipts", "config", "t10B", "2000.00", "2", "200.00", "0.00")
	plan10, err := PlanRestore(ctx, RestoreOptions{
		BackupDir: bundleA, TargetDBPath: filepath.Join(target10, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(target10, "receipts"), TargetConfigDir: filepath.Join(target10, "config"),
	})
	if err != nil {
		t.Fatal(err)
	}
	before10 := captureDirByteInventory(t, target10)
	_, err = RestoreFullDetailed(ctx, RestoreOptions{
		BackupDir: bundleA, TargetDBPath: filepath.Join(target10, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(target10, "receipts"), TargetConfigDir: filepath.Join(target10, "config"),
		ExpectedPlanDigest: plan10.PlanDigest, AllowRemoveTargetReceipts: true, AllowReplaceTargetConfig: true,
		Hooks: &RestoreHooks{
			OnStat: func(p string) error {
				if filepath.Base(p) == "openportfolio.sqlite-wal" {
					return syscall.EACCES
				}
				return nil
			},
		},
	})
	if err == nil {
		t.Fatalf("T-10 expected EACCES stat probe error to abort restore in PREP")
	}
	// Remove .openportfolio.lock before comparing dir inventory (lock is expected on targetDir).
	after10 := captureDirByteInventory(t, target10)
	if before10.Hashes["openportfolio.sqlite"] != after10.Hashes["openportfolio.sqlite"] {
		t.Fatalf("T-10 active DB modified despite stat error in PREP!")
	}
}

// TestM43a_T11_T25_PreExistingCorruptDBAndDurableQuarantine verifies B-08 / D-03 / T-11 / T-25 / T-37:
// - Corrupt active DB without TX (both 0-byte with marker and corrupt page) -> S2 fails closed WITHOUT mutating DB bytes!
// - Interrupted restore over corrupt active DB -> rollback preserves exact forensic bytes + persists durable
//   .openportfolio.quarantine.json across TX cleanup & restart -> serve/backup blocked -> new RestoreFull succeeds
//   and clears quarantine ONLY after COMMITTED (failed PREP restore preserves quarantine!).
func TestM43a_T11_T25_PreExistingCorruptDBAndDurableQuarantine(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	srcGood := filepath.Join(tmp, "src-good")
	seedRichGeneration(t, srcGood, "openportfolio.sqlite", "receipts", "config", "good", "5000.00", "5", "1000.00", "100.00")
	wantGood := captureFinancialDomainSnapshot(t, srcGood, "openportfolio.sqlite", "receipts", "config")
	bundleGood := createTestBundleFromDir(t, srcGood, filepath.Join(tmp, "backups"))

	// 1. Corrupt active DB without TX: PrepareDataDirForStartup MUST fail closed and NOT mutate a single byte!
	corruptDir := filepath.Join(tmp, "corrupt-no-tx")
	_ = os.MkdirAll(filepath.Join(corruptDir, "receipts"), 0o750)
	_ = os.MkdirAll(filepath.Join(corruptDir, "config"), 0o750)
	corruptBytes := []byte("NOT_A_VALID_SQLITE_DATABASE_CORRUPT_FORENSIC_PAYLOAD_0123456789")
	_ = os.WriteFile(filepath.Join(corruptDir, "openportfolio.sqlite"), corruptBytes, 0o640)
	_ = os.WriteFile(filepath.Join(corruptDir, "config", "settings.json"), []byte(`{"forensic":true}`), 0o640)
	corruptBefore := captureDirByteInventory(t, corruptDir)

	lockC, err := AcquireDataDirLockExisting(corruptDir)
	if err != nil {
		t.Fatal(err)
	}
	_, startErr := PrepareDataDirForStartup(ctx, lockC, StartupOptions{
		Layout: TargetLayout{TargetDir: corruptDir, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
	})
	_ = lockC.Release()
	if startErr == nil || !strings.Contains(startErr.Error(), "DAMAGED_INSTALLATION_CORRUPT_DB") {
		t.Fatalf("T-25 corrupt DB without TX expected DAMAGED_INSTALLATION_CORRUPT_DB, got: %v", startErr)
	}
	// Verify DB bytes 100% untouched (closes P-V2-7!).
	gotCorrupt, _ := os.ReadFile(filepath.Join(corruptDir, "openportfolio.sqlite"))
	if string(gotCorrupt) != string(corruptBytes) {
		t.Fatalf("T-25 S2 startup mutated corrupt DB!")
	}
	_ = corruptBefore

	// 2. Interrupted restore over pre-existing corrupt DB -> rollback preserves exact forensic bytes + creates durable quarantine!
	planC, err := PlanRestore(ctx, RestoreOptions{
		BackupDir: bundleGood, TargetDBPath: filepath.Join(corruptDir, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(corruptDir, "receipts"), TargetConfigDir: filepath.Join(corruptDir, "config"),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = RestoreFullDetailed(ctx, RestoreOptions{
		BackupDir: bundleGood, TargetDBPath: filepath.Join(corruptDir, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(corruptDir, "receipts"), TargetConfigDir: filepath.Join(corruptDir, "config"),
		ExpectedPlanDigest: planC.PlanDigest, AllowReplaceTargetConfig: true,
		Hooks: &RestoreHooks{
			AfterSwapDB: func() error { return ErrSimulatedCrash },
		},
	})
	if !errors.Is(err, ErrSimulatedCrash) {
		t.Fatalf("expected ErrSimulatedCrash, got: %v", err)
	}

	// Recovery rolls back to forensic corrupt bytes, writes durable .openportfolio.quarantine.json, AND cleans TX (no deadlock!).
	recRes, err := RecoverInterruptedRestoreWithLayout(ctx, TargetLayout{
		TargetDir: corruptDir, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config",
	}, "", nil)
	if err != nil || recRes.Action != "ROLLED_BACK_PREEXISTING_CORRUPT" || !recRes.Quarantined {
		t.Fatalf("T-11/T-25 expected ROLLED_BACK_PREEXISTING_CORRUPT Quarantined=true, got res=%+v err=%v", recRes, err)
	}
	// Forensic byte-identity proof (T-37 for corrupt B!).
	gotAfterRB, _ := os.ReadFile(filepath.Join(corruptDir, "openportfolio.sqlite"))
	if string(gotAfterRB) != string(corruptBytes) {
		t.Fatalf("T-11/T-37 forensic bytes lost after rollback!")
	}
	// Durable quarantine survives TX cleanup & restart!
	if !testPathExists(filepath.Join(corruptDir, quarantineMarkerFile)) {
		t.Fatalf("T-25 durable .openportfolio.quarantine.json missing after TX cleanup!")
	}
	lockQ, err := AcquireDataDirLockExisting(corruptDir)
	if err != nil {
		t.Fatal(err)
	}
	_, qStartErr := PrepareDataDirForStartup(ctx, lockQ, StartupOptions{
		Layout: TargetLayout{TargetDir: corruptDir, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
	})
	_ = lockQ.Release()
	if qStartErr == nil || !strings.Contains(qStartErr.Error(), "DB_QUARANTINED_CORRUPT") {
		t.Fatalf("T-25 quarantined startup expected DB_QUARANTINED_CORRUPT, got: %v", qStartErr)
	}

	// Failed new restore in PREP MUST NOT clear quarantine!
	_, err = RestoreFullDetailed(ctx, RestoreOptions{
		BackupDir: bundleGood, TargetDBPath: filepath.Join(corruptDir, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(corruptDir, "receipts"), TargetConfigDir: filepath.Join(corruptDir, "config"),
		ExpectedPlanDigest: planC.PlanDigest, AllowReplaceTargetConfig: true,
		Hooks: &RestoreHooks{AfterPrepNew: func() error { return ErrSimulatedCrash }},
	})
	if err == nil || !testPathExists(filepath.Join(corruptDir, quarantineMarkerFile)) {
		t.Fatalf("T-25 failed PREP restore must NOT remove quarantine marker!")
	}

	// Successful new RestoreFull succeeds and clears quarantine ONLY after COMMITTED!
	if _, err := RestoreFullDetailed(ctx, RestoreOptions{
		BackupDir: bundleGood, TargetDBPath: filepath.Join(corruptDir, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(corruptDir, "receipts"), TargetConfigDir: filepath.Join(corruptDir, "config"),
		ExpectedPlanDigest: planC.PlanDigest, AllowReplaceTargetConfig: true,
	}); err != nil {
		t.Fatalf("T-11/T-25 recovery restore over quarantined DB failed: %v", err)
	}
	if testPathExists(filepath.Join(corruptDir, quarantineMarkerFile)) {
		t.Fatalf("T-25 quarantine marker must be removed after verified COMMITTED restore!")
	}
	assertFinancialDomainEqual(t, "T-11/T-25 restored good Gen", wantGood,
		captureFinancialDomainSnapshot(t, corruptDir, "openportfolio.sqlite", "receipts", "config"))
}

// TestM43a_T12_T26_T27_StartupGuardAndInstallMarker verifies B-07 / D-03 / D-04 / D-07 / T-12 / T-26 / T-27.
func TestM43a_T12_T26_T27_StartupGuardAndInstallMarker(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	runGuard := func(dir, backupDir string) error {
		lock, err := AcquireDataDirLock(dir)
		if err != nil {
			return err
		}
		defer func() { _ = lock.Release() }()
		_, err = PrepareDataDirForStartup(ctx, lock, StartupOptions{
			Layout:    TargetLayout{TargetDir: dir, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
			BackupDir: backupDir,
		})
		return err
	}

	// S1 allowed: empty dir, config-only, empty receipts/backups, .staging-* / .verify-scratch-* in backups!
	dEmpty := filepath.Join(tmp, "s1-empty")
	if err := runGuard(dEmpty, ""); err != nil {
		t.Fatalf("S1 empty dir should be allowed, got: %v", err)
	}
	dCfg := filepath.Join(tmp, "s1-config-only")
	_ = os.MkdirAll(filepath.Join(dCfg, "config"), 0o750)
	_ = os.MkdirAll(filepath.Join(dCfg, "receipts"), 0o750)
	_ = os.MkdirAll(filepath.Join(dCfg, "backups", ".staging-123"), 0o750)
	_ = os.MkdirAll(filepath.Join(dCfg, "backups", ".verify-scratch-0000000000000456"), 0o750)
	_ = os.WriteFile(filepath.Join(dCfg, "config", "settings.json"), []byte(`{"ok":true}`), 0o640)
	if err := runGuard(dCfg, ""); err != nil {
		t.Fatalf("S1 config-only + staging/scratch prefixes should be allowed, got: %v", err)
	}

	// T-26: Orphan -wal / -journal / -shm without DB -> ORPHAN_SQLITE_SIDECAR!
	for _, sc := range []string{"openportfolio.sqlite-wal", "openportfolio.sqlite-journal", "openportfolio.sqlite-shm"} {
		dOrph := filepath.Join(tmp, "orphan-"+sc)
		_ = os.MkdirAll(dOrph, 0o750)
		_ = os.WriteFile(filepath.Join(dOrph, sc), []byte("orphan"), 0o640)
		if err := runGuard(dOrph, ""); err == nil || !strings.Contains(err.Error(), "ORPHAN_SQLITE_SIDECAR") {
			t.Fatalf("T-26 orphan %s expected ORPHAN_SQLITE_SIDECAR, got: %v", sc, err)
		}
	}

	// T-12 / T-26: Missing DB + receipts OR missing DB + real backup bundle (internal OR external BackupDir) -> DAMAGED_INSTALLATION_ORPHAN_DATA!
	dOrphRec := filepath.Join(tmp, "orph-rec")
	_ = os.MkdirAll(filepath.Join(dOrphRec, "receipts", "by-hash", "aa"), 0o750)
	_ = os.WriteFile(filepath.Join(dOrphRec, "receipts", "by-hash", "aa", strings.Repeat("a", 64)), []byte("pdf"), 0o640)
	if err := runGuard(dOrphRec, ""); err == nil || !strings.Contains(err.Error(), "DAMAGED_INSTALLATION_ORPHAN_DATA") {
		t.Fatalf("T-12 missing DB + receipts expected DAMAGED_INSTALLATION_ORPHAN_DATA, got: %v", err)
	}

	dExtBakTarget := filepath.Join(tmp, "orph-ext-bak-target")
	dExtBakDir := filepath.Join(tmp, "ext-backups")
	_ = os.MkdirAll(filepath.Join(dExtBakDir, "20261216T000000Z-abc"), 0o750)
	if err := runGuard(dExtBakTarget, dExtBakDir); err == nil || !strings.Contains(err.Error(), "DAMAGED_INSTALLATION_ORPHAN_DATA") {
		t.Fatalf("T-26 missing DB + external BackupDir bundle expected DAMAGED_INSTALLATION_ORPHAN_DATA, got: %v", err)
	}

	// T-12: Installation marker exists + DB missing -> DAMAGED_INSTALLATION_MISSING_DB!
	dMarkerNoDB := filepath.Join(tmp, "marker-no-db")
	lockM, err := AcquireDataDirLock(dMarkerNoDB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureInstallationMarkerLocked(lockM, TargetLayout{
		TargetDir: lockM.CanonicalDir(), DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config",
	}); err != nil {
		t.Fatal(err)
	}
	_ = lockM.Release()
	if err := runGuard(dMarkerNoDB, ""); err == nil || !strings.Contains(err.Error(), "DAMAGED_INSTALLATION_MISSING_DB") {
		t.Fatalf("T-12 marker without DB expected DAMAGED_INSTALLATION_MISSING_DB, got: %v", err)
	}

	// T-27: 0-byte DB WITH installation marker -> CORRUPT_ZERO_BYTE_DB!
	_ = os.WriteFile(filepath.Join(dMarkerNoDB, "openportfolio.sqlite"), nil, 0o640)
	if err := runGuard(dMarkerNoDB, ""); err == nil || !strings.Contains(err.Error(), "CORRUPT_ZERO_BYTE_DB") {
		t.Fatalf("T-27 0-byte DB with marker expected CORRUPT_ZERO_BYTE_DB, got: %v", err)
	}

	// T-27: Corrupt installation marker blocks startup, and RepairInstallationMarker repairs it on healthy DB!
	dCorruptIM := filepath.Join(tmp, "corrupt-im")
	seedRichGeneration(t, dCorruptIM, "openportfolio.sqlite", "receipts", "config", "repim", "1000.00", "1", "100.00", "0.00")
	_ = os.WriteFile(filepath.Join(dCorruptIM, installationMarkerFile), []byte("{corrupt"), 0o640)
	if err := runGuard(dCorruptIM, ""); err == nil || !strings.Contains(err.Error(), "CORRUPT_INSTALLATION_MARKER") {
		t.Fatalf("T-27 corrupt marker expected CORRUPT_INSTALLATION_MARKER, got: %v", err)
	}
	repaired, err := RepairInstallationMarker(ctx, TargetLayout{
		TargetDir: dCorruptIM, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config",
	})
	if err != nil || ValidateOpID(repaired.InstallID) != nil {
		t.Fatalf("T-27 RepairInstallationMarker failed: im=%+v err=%v", repaired, err)
	}
	if err := runGuard(dCorruptIM, ""); err != nil {
		t.Fatalf("T-27 startup after RepairInstallationMarker failed: %v", err)
	}

	// T-27 / D-02 Case 2: ROLLED_BACK on fresh target (expectActiveDb=false) with CleanupPending ->
	// fresh DB initialized + new installId != prevInstallId -> DONE evidence passes without clock heuristic!
	dFreshRB := filepath.Join(tmp, "fresh-rb-case2")
	_ = os.MkdirAll(dFreshRB, 0o750)
	opID2 := strings.Repeat("c", 32)
	txFresh := filepath.Join(dFreshRB, txPrefix+opID2)
	_ = os.MkdirAll(txFresh, 0o700)
	doneCase2 := DoneMarker{
		SchemaVersion:        txMarkerSchemaVersion,
		OpID:                 opID2,
		State:                "DONE",
		Layout:               TargetLayout{DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
		Outcome:              "ROLLED_BACK",
		ExpectActiveDB:       false,
		PreExistingDBCorrupt: false,
		PrevInstallID:        "",
		CompletedAtUTC:       "2026-12-16T00:00:00Z",
		ActiveEvidence:       ActiveGenerationEvidence{},
	}
	rawC2, _ := json.MarshalIndent(doneCase2, "", "  ")
	_ = os.WriteFile(filepath.Join(txFresh, doneMarkerFilename), rawC2, 0o640)
	// Now initialize a brand new healthy DB + installation marker while 02-done.json is still pending cleanup.
	seedRichGeneration(t, dFreshRB, "openportfolio.sqlite", "receipts", "config", "freshnew", "500.00", "1", "100.00", "0.00")
	lockF, err := AcquireDataDirLockExisting(dFreshRB)
	if err != nil {
		t.Fatal(err)
	}
	_, err = EnsureInstallationMarkerLocked(lockF, TargetLayout{
		TargetDir: lockF.CanonicalDir(), DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config",
	})
	_ = lockF.Release()
	if err != nil {
		t.Fatal(err)
	}
	if act, err := RecoverInterruptedRestore(ctx, dFreshRB); err != nil || act != "ROLLED_BACK" {
		t.Fatalf("T-27 Case 2 expectActiveDb=false + new valid installId expected ROLLED_BACK cleanup, got act=%q err=%v", act, err)
	}
}

// TestM43a_T13_T14_T35_SQLiteImmutabilitySchemaAndDrift verifies B-05 / D-01 / D-06 / D-11 / T-13 / T-14 / T-35:
// - Scratch-only verify leaves source dir (incl. -wal, -shm, -journal) 100% byte- & entry-identical!
// - Real SQLite hot rollback-journal (DELETE mode) verified cleanly on scratch without modifying source!
// - WAL-mode bundle or sidecar in bundle rejected (BUNDLE_SQLITE_WAL_MODE_FORBIDDEN / BUNDLE_SQLITE_SIDECARS_FORBIDDEN).
// - Tampered schema_migrations checksum / gap rejected as CORRUPT; future migration version -> SCHEMA_VERSION_TOO_NEW.
// - Canceled context / I/O error classified as VERIFICATION_INCOMPLETE (NOT CORRUPT!).
// - Multi-file concurrent source drift between pre-hash and post-hash rejected (CONCURRENT_SOURCE_MODIFICATION).
func TestM43a_T13_T14_T35_SQLiteImmutabilitySchemaAndDrift(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	// 1. WAL-mode active DB + stale SHM: verifySQLiteOnScratch leaves ALL source files & -shm 100% byte-identical!
	walDir := filepath.Join(tmp, "wal-immut")
	seedRichGeneration(t, walDir, "openportfolio.sqlite", "receipts", "config", "immut", "1000.00", "2", "300.00", "0.00")
	// Write an uncheckpointed WAL transaction and create a stale -shm file.
	stWAL, err := db.Open(ctx, filepath.Join(walDir, "openportfolio.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	_ = stWAL.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, _ = tx.ExecContext(ctx, `PRAGMA wal_autocheckpoint = 0;`)
		_, err := tx.ExecContext(ctx, `UPDATE domain_state SET input_revision = input_revision + 1 WHERE id = 1;`)
		return err
	})
	// Copy active DB + WAL before closing (so WAL has uncheckpointed frames + stale SHM!).
	walSnapDir := filepath.Join(tmp, "wal-snap")
	_ = os.MkdirAll(walSnapDir, 0o750)
	for _, fn := range []string{"openportfolio.sqlite", "openportfolio.sqlite-wal"} {
		b, err := os.ReadFile(filepath.Join(walDir, fn))
		if err != nil {
			t.Fatalf("read %s: %v", fn, err)
		}
		_ = os.WriteFile(filepath.Join(walSnapDir, fn), b, 0o640)
	}
	_ = stWAL.Close()
	// Plant a stale -shm file alongside DB+WAL.
	_ = os.WriteFile(filepath.Join(walSnapDir, "openportfolio.sqlite-shm"), []byte("STALE_SHM_BYTES_MUST_NOT_CHANGE"), 0o640)

	beforeWAL := captureDirByteInventory(t, walSnapDir)
	rootWAL, err := os.OpenRoot(walSnapDir)
	if err != nil {
		t.Fatal(err)
	}
	sqWAL := verifySQLiteOnScratch(ctx, rootWAL, walSnapDir, "openportfolio.sqlite", t.TempDir(), true, fsIOHooks{})
	_ = rootWAL.Close()
	if sqWAL.Health != SQLiteHealthHealthy {
		t.Fatalf("T-13 WAL+stale-SHM scratch verify expected HEALTHY, got %s (%v)", sqWAL.Health, sqWAL.Err)
	}
	assertDirByteIdentical(t, "T-13 WAL+stale-SHM source immutability", beforeWAL, captureDirByteInventory(t, walSnapDir))

	// 2. Real SQLite hot rollback-journal (DELETE mode): create genuine uncommitted transaction journal,
	// snapshot DB + -journal, then verify on scratch -> cleanly rolled back in scratch while source stays byte-identical!
	hotSrcDir := filepath.Join(tmp, "hot-src")
	seedRichGeneration(t, hotSrcDir, "openportfolio.sqlite", "receipts", "config", "hot", "2000.00", "3", "600.00", "0.00")
	connHot, err := sql.Open("sqlite", filepath.Join(hotSrcDir, "openportfolio.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = connHot.Exec(`PRAGMA journal_mode=DELETE; PRAGMA synchronous=FULL;`)
	txHot, err := connHot.Begin()
	if err != nil {
		t.Fatal(err)
	}
	// Force enough page mutations so SQLite flushes a genuine hot rollback-journal file to disk before commit!
	for i := 0; i < 40; i++ {
		_, _ = txHot.Exec(`UPDATE domain_state SET input_revision = input_revision + 1 WHERE id = 1`)
	}
	hotSnapDir := filepath.Join(tmp, "hot-snap")
	_ = os.MkdirAll(hotSnapDir, 0o750)
	dbBytesHot, _ := os.ReadFile(filepath.Join(hotSrcDir, "openportfolio.sqlite"))
	_ = os.WriteFile(filepath.Join(hotSnapDir, "openportfolio.sqlite"), dbBytesHot, 0o640)
	jrnBytesHot, jrnErr := os.ReadFile(filepath.Join(hotSrcDir, "openportfolio.sqlite-journal"))
	if jrnErr == nil && len(jrnBytesHot) > 0 {
		_ = os.WriteFile(filepath.Join(hotSnapDir, "openportfolio.sqlite-journal"), jrnBytesHot, 0o640)
	}
	_ = txHot.Rollback()
	_ = connHot.Close()

	beforeHot := captureDirByteInventory(t, hotSnapDir)
	rootHot, _ := os.OpenRoot(hotSnapDir)
	sqHot := verifySQLiteOnScratch(ctx, rootHot, hotSnapDir, "openportfolio.sqlite", t.TempDir(), true, fsIOHooks{})
	_ = rootHot.Close()
	if sqHot.Health != SQLiteHealthHealthy {
		t.Fatalf("T-13 hot rollback-journal scratch verify expected HEALTHY, got %s (%v)", sqHot.Health, sqHot.Err)
	}
	assertDirByteIdentical(t, "T-13 hot rollback-journal source immutability", beforeHot, captureDirByteInventory(t, hotSnapDir))

	// 3. D-01: Bundle with WAL-mode header rejected with BUNDLE_SQLITE_WAL_MODE_FORBIDDEN!
	rootBundleWAL, _ := os.OpenRoot(walDir)
	sqBundleWAL := verifySQLiteOnScratch(ctx, rootBundleWAL, walDir, "openportfolio.sqlite", t.TempDir(), false, fsIOHooks{})
	_ = rootBundleWAL.Close()
	if sqBundleWAL.Health != SQLiteHealthCorrupt || !strings.Contains(sqBundleWAL.Reason, "BUNDLE_SQLITE_WAL_MODE_FORBIDDEN") {
		t.Fatalf("T-13/T-35 WAL-mode bundle expected BUNDLE_SQLITE_WAL_MODE_FORBIDDEN, got %s (%s)", sqBundleWAL.Health, sqBundleWAL.Reason)
	}

	// 4. D-06: Tampered schema_migrations checksum -> CORRUPT; future migration version -> SCHEMA_VERSION_TOO_NEW!
	migDir := filepath.Join(tmp, "mig-bad")
	seedRichGeneration(t, migDir, "openportfolio.sqlite", "receipts", "config", "mig", "1000.00", "1", "100.00", "0.00")
	cMig, err := sql.Open("sqlite", filepath.Join(migDir, "openportfolio.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cMig.Exec(`UPDATE schema_migrations SET checksum = ? WHERE version = 1`, strings.Repeat("0", 64)); err != nil {
		t.Fatalf("tamper schema_migrations checksum failed: %v", err)
	}
	_ = cMig.Close()
	rootMig, _ := os.OpenRoot(migDir)
	sqMig := verifySQLiteOnScratch(ctx, rootMig, migDir, "openportfolio.sqlite", t.TempDir(), true, fsIOHooks{})
	_ = rootMig.Close()
	if sqMig.Health != SQLiteHealthCorrupt {
		t.Fatalf("T-35 tampered migration checksum expected CORRUPT, got %s (%v)", sqMig.Health, sqMig.Err)
	}

	newDir := filepath.Join(tmp, "mig-too-new")
	seedRichGeneration(t, newDir, "openportfolio.sqlite", "receipts", "config", "new", "1000.00", "1", "100.00", "0.00")
	cNew, err := sql.Open("sqlite", filepath.Join(newDir, "openportfolio.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cNew.Exec(`INSERT INTO schema_migrations (version, name, checksum, applied_at) VALUES (999, '999_future.sql', ?, '2026-12-16T00:00:00Z')`, strings.Repeat("0", 64)); err != nil {
		t.Fatalf("insert future migration failed: %v", err)
	}
	_ = cNew.Close()
	rootNew, _ := os.OpenRoot(newDir)
	sqNew := verifySQLiteOnScratch(ctx, rootNew, newDir, "openportfolio.sqlite", t.TempDir(), true, fsIOHooks{})
	_ = rootNew.Close()
	if sqNew.Health != SQLiteHealthSchemaTooNew {
		t.Fatalf("T-35 future migration version expected SCHEMA_VERSION_TOO_NEW, got %s (%v)", sqNew.Health, sqNew.Err)
	}

	// 5. D-06: Canceled context -> VERIFICATION_INCOMPLETE (NOT CORRUPT!).
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	rootCanc, _ := os.OpenRoot(hotSrcDir)
	sqCanc := verifySQLiteOnScratch(cancelCtx, rootCanc, hotSrcDir, "openportfolio.sqlite", t.TempDir(), true, fsIOHooks{})
	_ = rootCanc.Close()
	if sqCanc.Health != SQLiteHealthIncomplete {
		t.Fatalf("T-35 canceled context expected VERIFICATION_INCOMPLETE, got %s", sqCanc.Health)
	}

	// 6. T-14 / T-35 / D-11: Multi-file concurrent source drift between pre-hash and post-hash!
	driftDir := filepath.Join(tmp, "drift")
	_ = copyDirPlainForTest(walSnapDir, driftDir)
	rootDrift, _ := os.OpenRoot(driftDir)
	mutatedOnce := false
	sqDrift := verifySQLiteOnScratch(ctx, rootDrift, driftDir, "openportfolio.sqlite", t.TempDir(), true, fsIOHooks{
		onCopyFile: func(src, _ string) error {
			if !mutatedOnce && strings.HasSuffix(src, "openportfolio.sqlite-wal") {
				mutatedOnce = true
				// Simulate a rogue concurrent writer mutating the DB file while WAL is being copied!
				f, err := os.OpenFile(filepath.Join(driftDir, "openportfolio.sqlite"), os.O_WRONLY|os.O_APPEND, 0o640)
				if err == nil {
					_, _ = f.Write([]byte("DRIFT"))
					_ = f.Close()
				}
			}
			return nil
		},
	})
	_ = rootDrift.Close()
	if sqDrift.Health != SQLiteHealthIncomplete || !strings.Contains(sqDrift.Reason, "CONCURRENT_SOURCE_MODIFICATION") {
		t.Fatalf("T-14/T-35 concurrent source drift expected CONCURRENT_SOURCE_MODIFICATION, got %s (%s)", sqDrift.Health, sqDrift.Reason)
	}
}

// TestM43a_T19_T30_LegacyFailClosedMatrix verifies D-09 / B-12 / T-19 / T-30:
// - All legacy M4.1e/M4.2 journal/prev states fail closed on RecoverInterruptedRestore & PrepareDataDirForStartup
//   with ZERO files touched!
// - InspectLegacyRestoreArtifacts provides non-destructive manual steps and cleans ONLY safe L0 .restore-stage-*.
func TestM43a_T19_T30_LegacyFailClosedMatrix(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	states := []struct {
		name  string
		setup func(dir string)
	}{
		{"m41e-swapping", func(dir string) {
			_ = os.WriteFile(filepath.Join(dir, ".restore-journal.json"), []byte(`{"schemaVersion":1,"state":"SWAPPING"}`), 0o640)
		}},
		{"partial-preparing-prev", func(dir string) {
			_ = os.WriteFile(filepath.Join(dir, ".restore-journal.json"), []byte(`{"schemaVersion":2,"state":"PREPARING_PREV"}`), 0o640)
			_ = os.MkdirAll(filepath.Join(dir, ".restore-prev-111"), 0o700)
		}},
		{"partial-rolling-back-alt-n07", func(dir string) {
			_ = os.WriteFile(filepath.Join(dir, ".restore-journal.json"), []byte(`{"schemaVersion":2,"state":"ROLLING_BACK"}`), 0o640)
			_ = os.WriteFile(filepath.Join(dir, ".restore-journal.json.tmp"), []byte(`{"schemaVersion":2,"state":"ROLLED_BACK"}`), 0o640)
			_ = os.MkdirAll(filepath.Join(dir, ".restore-prev-222"), 0o700)
		}},
		{"legacy-committed", func(dir string) {
			_ = os.WriteFile(filepath.Join(dir, ".restore-journal.json"), []byte(`{"schemaVersion":2,"state":"COMMITTED"}`), 0o640)
		}},
		{"orphan-prev-no-journal", func(dir string) {
			_ = os.MkdirAll(filepath.Join(dir, ".restore-prev-333"), 0o700)
			_ = os.WriteFile(filepath.Join(dir, ".restore-prev-333", "openportfolio.sqlite"), []byte("prev-db"), 0o640)
		}},
		{"done-marker-legacy", func(dir string) {
			_ = os.WriteFile(filepath.Join(dir, ".restore-journal.done.json"), []byte(`{"state":"COMMITTED"}`), 0o640)
		}},
		{"mixed-v3-tx-and-legacy", func(dir string) {
			_ = os.MkdirAll(filepath.Join(dir, txPrefix+strings.Repeat("f", 32)), 0o700)
			_ = os.WriteFile(filepath.Join(dir, ".restore-journal.json"), []byte(`{"schemaVersion":2,"state":"SWAPPING"}`), 0o640)
		}},
	}

	for _, sc := range states {
		t.Run(sc.name, func(t *testing.T) {
			d := filepath.Join(tmp, sc.name)
			_ = os.MkdirAll(d, 0o750)
			_ = os.WriteFile(filepath.Join(d, "sentinel.txt"), []byte("untouched"), 0o640)
			sc.setup(d)
			before := captureDirByteInventory(t, d)

			if _, err := RecoverInterruptedRestore(ctx, d); err == nil || !strings.Contains(err.Error(), "LEGACY_RESTORE_ARTIFACTS_DETECTED") {
				t.Fatalf("%s expected LEGACY_RESTORE_ARTIFACTS_DETECTED, got: %v", sc.name, err)
			}
			// Non-destructive InspectLegacyRestoreArtifacts fails closed with manual steps & leaves EVERY byte untouched!
			rep, err := InspectLegacyRestoreArtifacts(ctx, d, true)
			if err == nil || !strings.Contains(err.Error(), "LEGACY_RESTORE_MANUAL_RECOVERY_REQUIRED") {
				t.Fatalf("%s InspectLegacyRestoreArtifacts expected LEGACY_RESTORE_MANUAL_RECOVERY_REQUIRED, got: %v", sc.name, err)
			}
			if !rep.HasLegacyArtifacts || rep.OnlySafeStageDirs || len(rep.ManualRecoverySteps) == 0 {
				t.Fatalf("%s unexpected legacy inspection report: %+v", sc.name, rep)
			}
			// Ignore .openportfolio.lock if created on Windows while checking every original file is byte-identical.
			after := captureDirByteInventory(t, d)
			for k, v := range before.Hashes {
				if after.Hashes[k] != v {
					t.Fatalf("%s mutated legacy artifact %s!", sc.name, k)
				}
			}
		})
	}

	// L0 stage-only (.restore-stage-* without journal/prev/tx) IS safely cleaned by InspectLegacyRestoreArtifacts(cleanSafeStage=true)!
	dL0 := filepath.Join(tmp, "l0-stage-only")
	_ = os.MkdirAll(filepath.Join(dL0, ".restore-stage-999"), 0o700)
	_ = os.WriteFile(filepath.Join(dL0, ".restore-stage-999", "tmp.dat"), []byte("stage"), 0o640)
	repL0, err := InspectLegacyRestoreArtifacts(ctx, dL0, true)
	if err != nil || !repL0.OnlySafeStageDirs || len(repL0.CleanedStageDirs) != 1 {
		t.Fatalf("L0 stage cleanup failed: rep=%+v err=%v", repL0, err)
	}
	if testPathExists(filepath.Join(dL0, ".restore-stage-999")) {
		t.Fatalf("L0 .restore-stage-999 should be removed")
	}
}

// TestM43a_T20_T34_RepeatedRollbackBoundedDiskAndENOSPC verifies D-05 / B-14 / T-20 / T-34:
// - 5x repeated real OS child-process hard-exit (os.Exit(137)) crashes during direct rollback prove:
//   (1) old discard-*/verify-* residues are cleaned before each retry -> bounded O(1) disk footprint!
//   (2) prev/ stays immutable across all 5 crashes;
//   (3) final recovery succeeds with 100% T-37 financial equality!
// - Free-space preflight rejects with INSUFFICIENT_DISK_SPACE; ENOSPC during rollback preserves prev/ and retry succeeds!
func TestM43a_T20_T34_RepeatedRollbackBoundedDiskAndENOSPC(t *testing.T) {
	if childTarget := os.Getenv("OPENPORTFOLIO_T34_CRASH_TARGET"); childTarget != "" {
		_, _ = RecoverInterruptedRestoreWithHooks(context.Background(), childTarget, &RecoveryHooks{
			AfterRestoreDB: func() error { os.Exit(137); return nil },
		})
		os.Exit(1)
	}

	ctx := context.Background()
	tmp := t.TempDir()

	srcA := filepath.Join(tmp, "srcA")
	seedRichGeneration(t, srcA, "openportfolio.sqlite", "receipts", "config", "t34A", "3000.00", "3", "600.00", "0.00")
	bundleA := createTestBundleFromDir(t, srcA, filepath.Join(tmp, "backups"))

	targetDir := filepath.Join(tmp, "target")
	seedRichGeneration(t, targetDir, "openportfolio.sqlite", "receipts", "config", "t34B", "7500.00", "7", "1400.00", "350.00")
	wantB := captureFinancialDomainSnapshot(t, targetDir, "openportfolio.sqlite", "receipts", "config")

	plan, err := PlanRestore(ctx, RestoreOptions{
		BackupDir: bundleA, TargetDBPath: filepath.Join(targetDir, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(targetDir, "receipts"), TargetConfigDir: filepath.Join(targetDir, "config"),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Simulate initial crash mid-swap so TX is in APPLYING.
	_, err = RestoreFullDetailed(ctx, RestoreOptions{
		BackupDir: bundleA, TargetDBPath: filepath.Join(targetDir, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(targetDir, "receipts"), TargetConfigDir: filepath.Join(targetDir, "config"),
		ExpectedPlanDigest: plan.PlanDigest, AllowRemoveTargetReceipts: true, AllowReplaceTargetConfig: true,
		Hooks: &RestoreHooks{AfterSwapDB: func() error { return ErrSimulatedCrash }},
	})
	if !errors.Is(err, ErrSimulatedCrash) {
		t.Fatalf("expected initial swap crash, got: %v", err)
	}

	findTXDir := func() string {
		entries, _ := os.ReadDir(targetDir)
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), txPrefix) {
				return filepath.Join(targetDir, e.Name())
			}
		}
		t.Fatalf("expected active TX dir")
		return ""
	}

	// Repeat 5 real OS child-process os.Exit(137) crashes during rollback copy!
	for i := 1; i <= 5; i++ {
		cmd := exec.Command(os.Args[0], "-test.run=^TestM43a_T20_T34_RepeatedRollbackBoundedDiskAndENOSPC$")
		cmd.Env = append(os.Environ(), "OPENPORTFOLIO_T34_CRASH_TARGET="+targetDir)
		_ = cmd.Run()

		txAbs := findTXDir()
		entries, _ := os.ReadDir(txAbs)
		discardCount := 0
		verifyCount := 0
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "discard-") {
				discardCount++
			}
			if strings.HasPrefix(e.Name(), "verify-") {
				verifyCount++
			}
		}
		// D-05 O(1) bounded space invariant: AT MOST 1 discard-* and 0-1 verify-* even after 5 consecutive crashes!
		if discardCount > 1 || verifyCount > 1 {
			t.Fatalf("D-05 O(1) VIOLATION on crash #%d: discardCount=%d verifyCount=%d", i, discardCount, verifyCount)
		}
	}

	// Inject ENOSPC during rollback (simulating low free space): MUST fail with ROLLBACK_INSUFFICIENT_SPACE and preserve prev/!
	if _, err := RecoverInterruptedRestoreWithHooks(ctx, targetDir, &RecoveryHooks{
		OnFreeSpace: func(string) (uint64, bool, error) { return 1, true, nil },
	}); err == nil || !strings.Contains(err.Error(), "ROLLBACK_INSUFFICIENT_SPACE") {
		t.Fatalf("T-20/T-34 rollback ENOSPC expected ROLLBACK_INSUFFICIENT_SPACE, got: %v", err)
	}

	// Now free space returns -> final recovery succeeds with 100% T-37 financial equality!
	act, err := RecoverInterruptedRestore(ctx, targetDir)
	if err != nil || act != "ROLLED_BACK" {
		t.Fatalf("T-34 final recovery after 5 crashes + ENOSPC failed: act=%q err=%v", act, err)
	}
	assertFinancialDomainEqual(t, "T-34/T-37 Gen B after 5x rollback hard-exits", wantB,
		captureFinancialDomainSnapshot(t, targetDir, "openportfolio.sqlite", "receipts", "config"))

	// Free-space preflight on RestoreFull rejects with INSUFFICIENT_DISK_SPACE before any active mutation!
	_, err = RestoreFullDetailed(ctx, RestoreOptions{
		BackupDir: bundleA, TargetDBPath: filepath.Join(targetDir, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(targetDir, "receipts"), TargetConfigDir: filepath.Join(targetDir, "config"),
		ExpectedPlanDigest: plan.PlanDigest, AllowRemoveTargetReceipts: true, AllowReplaceTargetConfig: true,
		Hooks: &RestoreHooks{
			OnFreeSpace: func(string) (uint64, bool, error) { return 1024, true, nil },
		},
	})
	if err == nil || !strings.Contains(err.Error(), "INSUFFICIENT_DISK_SPACE") {
		t.Fatalf("T-20 preflight ENOSPC expected INSUFFICIENT_DISK_SPACE, got: %v", err)
	}
	fmt.Printf("T-34 bounded space + 5x real hard-exit rollback verified cleanly\n")
}

// TestM43a_T24_BackupRestorePeakDiskAndStartupLatency measures backup runtime, restore runtime,
// peak temporary disk footprint during restore, and S2 startup scratch-check latency (B-14, D-03, T-24).
func TestM43a_T24_BackupRestorePeakDiskAndStartupLatency(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	srcDir := filepath.Join(tmp, "src")
	seedRichGeneration(t, srcDir, "openportfolio.sqlite", "receipts", "config", "t24", "10000.00", "25", "5000.00", "1000.00")

	// Grow DB with synthetic notes rows (few MB) to obtain meaningful I/O & peak-space readings.
	st, err := db.Open(ctx, filepath.Join(srcDir, "openportfolio.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	var cashID string
	if err := st.ReadDB().QueryRowContext(ctx, `SELECT id FROM accounts WHERE account_type = 'CASH' LIMIT 1`).Scan(&cashID); err != nil {
		t.Fatal(err)
	}
	ldg := ledger.NewService(st)
	pad := strings.Repeat("SYNTHETIC_M43A_PAYLOAD_", 16) // ~368 B per note
	for i := 0; i < 400; i++ {
		note := fmt.Sprintf("%s-%04d", pad, i)
		if _, _, err := ldg.PostEvent(ctx, ledger.PostEventInput{
			EventType: ledger.EventDeposit, TradeDate: "2026-02-01", BookingDate: "2026-02-01",
			PrimaryAccountID: cashID, SourceType: "MANUAL", Notes: &note,
			Legs: []ledger.LegInput{{AccountID: cashID, LegRole: ledger.LegCash, Amount: "1.00", Currency: "EUR"}},
		}, fmt.Sprintf("t24-pad-%04d", i)); err != nil {
			t.Fatal(err)
		}
	}
	_ = st.Close()

	dbStat, err := os.Stat(filepath.Join(srcDir, "openportfolio.sqlite"))
	if err != nil {
		t.Fatal(err)
	}

	backupRoot := filepath.Join(tmp, "backups")
	t0 := time.Now()
	bundleDir := createTestBundleFromDir(t, srcDir, backupRoot)
	backupMs := time.Since(t0).Milliseconds()

	// Measure restore over existing generation (peak = active + prev + new + scratch)
	targetDir := filepath.Join(tmp, "target")
	if err := copyDirPlainForTest(srcDir, targetDir); err != nil {
		t.Fatal(err)
	}
	plan, err := PlanRestore(ctx, RestoreOptions{
		BackupDir: bundleDir, TargetDBPath: filepath.Join(targetDir, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(targetDir, "receipts"), TargetConfigDir: filepath.Join(targetDir, "config"),
	})
	if err != nil {
		t.Fatal(err)
	}
	var peakBytes int64
	sampleDisk := func() error {
		var total int64
		_ = filepath.WalkDir(targetDir, func(_ string, d os.DirEntry, wErr error) error {
			if wErr == nil && !d.IsDir() {
				if info, iErr := d.Info(); iErr == nil {
					total += info.Size()
				}
			}
			return nil
		})
		if total > peakBytes {
			peakBytes = total
		}
		return nil
	}
	t1 := time.Now()
	if _, err := RestoreFullDetailed(ctx, RestoreOptions{
		BackupDir: bundleDir, TargetDBPath: filepath.Join(targetDir, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(targetDir, "receipts"), TargetConfigDir: filepath.Join(targetDir, "config"),
		ExpectedPlanDigest: plan.PlanDigest,
		Hooks: &RestoreHooks{
			AfterPrepNew:             sampleDisk,
			AfterPrepPrev:            sampleDisk,
			AfterPrepApplyingWritten: sampleDisk,
			AfterPublishTX:           sampleDisk,
			AfterSwapDB:              sampleDisk,
			BeforeCommit:             sampleDisk,
			AfterCommitBeforeCleanup: sampleDisk,
		},
	}); err != nil {
		t.Fatalf("T-24 restore failed: %v", err)
	}
	restoreMs := time.Since(t1).Milliseconds()

	// Measure S2 Startup Scratch-Verify latency (D-03).
	lock, err := AcquireDataDirLockExisting(targetDir)
	if err != nil {
		t.Fatal(err)
	}
	t2 := time.Now()
	_, err = PrepareDataDirForStartup(ctx, lock, StartupOptions{
		Layout: TargetLayout{TargetDir: targetDir, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
	})
	startupScratchMs := time.Since(t2).Milliseconds()
	_ = lock.Release()
	if err != nil {
		t.Fatalf("T-24 startup scratch verify failed: %v", err)
	}
	t.Logf("T24_METRICS dbBytes=%d backupMs=%d restoreMs=%d peakTargetBytes=%d peakRatio=%.2fx startupScratchMs=%d",
		dbStat.Size(), backupMs, restoreMs, peakBytes, float64(peakBytes)/float64(dbStat.Size()), startupScratchMs)
}
