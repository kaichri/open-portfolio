package backup

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"dev.openportfolio/app/internal/account"
	"dev.openportfolio/app/internal/costbasis"
	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/domain"
	"dev.openportfolio/app/internal/ledger"
	"dev.openportfolio/app/internal/money"
)

func ptrStr(s string) *string { return &s }

// TestM42_HelperHardExitRestore runs inside a separate OS child process and triggers abrupt os.Exit(137)
// (simulating SIGKILL / power loss) at the exact restore boundary specified by OPENPORTFOLIO_M42_CRASH_POINT.
func TestM42_HelperHardExitRestore(t *testing.T) {
	if os.Getenv("OPENPORTFOLIO_M42_CRASH_MODE") != "restore" {
		return
	}
	crashFn := func() error {
		os.Exit(137)
		return nil
	}
	hooks := &RestoreHooks{}
	switch os.Getenv("OPENPORTFOLIO_M42_CRASH_POINT") {
	case "AfterStageVerified":
		hooks.AfterStageVerified = crashFn
	case "AfterJournalPrepared":
		hooks.AfterJournalPrepared = crashFn
	case "AfterMovePrevDB":
		hooks.AfterMovePrevDB = crashFn
	case "AfterMovePrevWAL":
		hooks.AfterMovePrevWAL = crashFn
	case "AfterMovePrevSHM":
		hooks.AfterMovePrevSHM = crashFn
	case "AfterMovePrevJournal":
		hooks.AfterMovePrevJournal = crashFn
	case "AfterMovePrevReceipts":
		hooks.AfterMovePrevReceipts = crashFn
	case "AfterMovePrevConfig":
		hooks.AfterMovePrevConfig = crashFn
	case "AfterJournalSwapping":
		hooks.AfterJournalSwapping = crashFn
	case "AfterSwapDB":
		hooks.AfterSwapDB = crashFn
	case "AfterSwapReceipts":
		hooks.AfterSwapReceipts = crashFn
	case "AfterSwapConfig":
		hooks.AfterSwapConfig = crashFn
	case "BeforeCommit":
		hooks.BeforeCommit = crashFn
	case "AfterCommitBeforeCleanup":
		hooks.AfterCommitBeforeCleanup = crashFn
	default:
		os.Exit(2)
	}

	_, _ = RestoreFull(context.Background(), RestoreOptions{
		BackupDir:         os.Getenv("OPENPORTFOLIO_M42_BACKUP_DIR"),
		TargetDBPath:      os.Getenv("OPENPORTFOLIO_M42_TARGET_DB"),
		TargetReceiptsDir: os.Getenv("OPENPORTFOLIO_M42_TARGET_RECEIPTS"),
		TargetConfigDir:   os.Getenv("OPENPORTFOLIO_M42_TARGET_CONFIG"),
		Hooks:             hooks,
	})
	os.Exit(3)
}

// TestM42_HelperHardExitRecovery runs inside a separate OS child process and triggers abrupt os.Exit(137)
// DURING RecoverInterruptedRestoreWithHooks itself to verify idempotent multi-crash recovery.
func TestM42_HelperHardExitRecovery(t *testing.T) {
	if os.Getenv("OPENPORTFOLIO_M42_CRASH_MODE") != "recovery" {
		return
	}
	crashFn := func() error {
		os.Exit(137)
		return nil
	}
	hooks := &RecoveryHooks{}
	switch os.Getenv("OPENPORTFOLIO_M42_CRASH_POINT") {
	case "BeforeTransitionRollingBack":
		hooks.BeforeTransitionRollingBack = crashFn
	case "AfterRestoreDB":
		hooks.AfterRestoreDB = crashFn
	case "AfterRestoreWAL":
		hooks.AfterRestoreWAL = crashFn
	case "AfterRestoreReceipts":
		hooks.AfterRestoreReceipts = crashFn
	case "AfterRestoreConfig":
		hooks.AfterRestoreConfig = crashFn
	case "BeforeCleanup":
		hooks.BeforeCleanup = crashFn
	default:
		os.Exit(2)
	}

	_, _ = RecoverInterruptedRestoreWithHooks(context.Background(), os.Getenv("OPENPORTFOLIO_M42_TARGET_DIR"), hooks)
	os.Exit(3)
}

func runHardExitRestoreChild(t *testing.T, backupDir, targetDB, targetReceipts, targetConfig, crashPoint string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestM42_HelperHardExitRestore$")
	cmd.Env = append(os.Environ(),
		"OPENPORTFOLIO_M42_CRASH_MODE=restore",
		"OPENPORTFOLIO_M42_BACKUP_DIR="+backupDir,
		"OPENPORTFOLIO_M42_TARGET_DB="+targetDB,
		"OPENPORTFOLIO_M42_TARGET_RECEIPTS="+targetReceipts,
		"OPENPORTFOLIO_M42_TARGET_CONFIG="+targetConfig,
		"OPENPORTFOLIO_M42_CRASH_POINT="+crashPoint,
	)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected child process hard-exit 137 at restore:%s, got exit 0; out=%s", crashPoint, string(out))
	}
	exitErr, ok := err.(*exec.ExitError)
	if !ok || exitErr.ExitCode() != 137 {
		t.Fatalf("expected exit code 137 at restore:%s, got err=%v out=%s", crashPoint, err, string(out))
	}
}

func runHardExitRecoveryChild(t *testing.T, targetDir, crashPoint string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestM42_HelperHardExitRecovery$")
	cmd.Env = append(os.Environ(),
		"OPENPORTFOLIO_M42_CRASH_MODE=recovery",
		"OPENPORTFOLIO_M42_TARGET_DIR="+targetDir,
		"OPENPORTFOLIO_M42_CRASH_POINT="+crashPoint,
	)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected child process hard-exit 137 at recovery:%s, got exit 0; out=%s", crashPoint, string(out))
	}
	exitErr, ok := err.(*exec.ExitError)
	if !ok || exitErr.ExitCode() != 137 {
		t.Fatalf("expected exit code 137 at recovery:%s, got err=%v out=%s", crashPoint, err, string(out))
	}
}

type richGenerationExpectation struct {
	eventCount    int
	cashEUR       string
	posQty        string
	posCostBasis  string
	receiptRel    string
	receiptSHA256 string
	configRel     string
	configSHA256  string
	cashAccountID string
	depotAcctID   string
}

// buildBackupGenerationA creates a valid verified backup bundle ("Generation A": 1 deposit of 400.00 EUR,
// its own receipt and config) to restore onto an active Generation B target.
func buildBackupGenerationA(t *testing.T) (backupDir string, exp richGenerationExpectation) {
	t.Helper()
	ctx := context.Background()
	srcRoot := t.TempDir()
	srcDB := filepath.Join(srcRoot, "src.sqlite")
	srcReceipts := filepath.Join(srcRoot, "receipts")
	srcCfg := filepath.Join(srcRoot, "genA.conf")
	backupRoot := filepath.Join(srcRoot, "backups")

	store, err := db.Open(ctx, srcDB)
	if err != nil {
		t.Fatalf("open genA db: %v", err)
	}
	defer store.Close()

	acctSvc := account.NewService(store)
	cashAcct, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "GenA Cash", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCash, Currency: "EUR",
	})
	if err != nil {
		t.Fatal(err)
	}
	ledgerSvc := ledger.NewService(store)
	if _, _, err := ledgerSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventDeposit, TradeDate: "2026-01-10", BookingDate: "2026-01-10",
		PrimaryAccountID: cashAcct.ID, SourceType: "MANUAL", Notes: ptrStr("GenA Deposit"),
		Legs: []ledger.LegInput{{AccountID: cashAcct.ID, LegRole: ledger.LegCash, Amount: "400.00", Currency: "EUR"}},
	}, ""); err != nil {
		t.Fatal(err)
	}

	recBytes := []byte("%PDF-1.4 GEN-A-BACKUP-RECEIPT\n")
	recHash := domain.SHA256Hex(recBytes)
	recRel := filepath.Join("by-hash", recHash[:2], recHash)
	if err := os.MkdirAll(filepath.Dir(filepath.Join(srcReceipts, recRel)), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcReceipts, recRel), recBytes, 0o640); err != nil {
		t.Fatal(err)
	}

	cfgBytes := []byte("generation=A\ntimezone=Europe/Vienna\n")
	cfgHash := domain.SHA256Hex(cfgBytes)
	if err := os.WriteFile(srcCfg, cfgBytes, 0o640); err != nil {
		t.Fatal(err)
	}

	res, err := CreateBackup(ctx, store, Options{
		BackupRootDir:            backupRoot,
		ReceiptsDir:              srcReceipts,
		ConfigFiles:              []string{srcCfg},
		RequireAllImportReceipts: true,
	})
	if err != nil {
		t.Fatalf("CreateBackup genA: %v", err)
	}
	if !res.Manifest.BundleComplete {
		t.Fatalf("expected genA backup to be BundleComplete=true")
	}

	return res.BackupDir, richGenerationExpectation{
		eventCount:    1,
		cashEUR:       "400.00",
		receiptRel:    recRel,
		receiptSHA256: recHash,
		configRel:     "genA.conf",
		configSHA256:  cfgHash,
		cashAccountID: cashAcct.ID,
	}
}

// seedActiveGenerationBWithUncheckpointedWAL builds an active target directory ("Generation B") with:
// - 1 checkpointed base BUY event (10 units @ 150.00 EUR = 1500.00 EUR FIFO cost basis, cash -1500.00 EUR)
// - 2 UNCHECKPOINTED WAL-ONLY committed DEPOSIT events (+1000.00 EUR and +2500.00 EUR) sitting ONLY in -wal!
//   Total: 3 ledger events, net cash = +2000.00 EUR, 10 units with 1500.00 EUR cost basis.
// - Plus active -shm and -journal sidecar presence (optional synthetic -journal marker tested where requested),
//   original receipt file, and active config file.
func seedActiveGenerationBWithUncheckpointedWAL(t *testing.T, targetDir string, withShmAndJournal bool) richGenerationExpectation {
	t.Helper()
	ctx := context.Background()
	targetDB := filepath.Join(targetDir, "openportfolio.sqlite")
	targetReceipts := filepath.Join(targetDir, "receipts")
	targetConfig := filepath.Join(targetDir, "config")

	tmpLiveDir := t.TempDir()
	liveDB := filepath.Join(tmpLiveDir, "live.sqlite")
	store, err := db.Open(ctx, liveDB)
	if err != nil {
		t.Fatalf("open live genB db: %v", err)
	}
	defer store.Close()

	acctSvc := account.NewService(store)
	cashAcct, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "GenB Cash", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCash, Currency: "EUR",
	})
	if err != nil {
		t.Fatal(err)
	}
	depotAcct, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "GenB Depot", Provider: account.ProviderFlatex, AccountType: account.AccountTypeDepot, Currency: "EUR", CollateralEligible: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	inst, err := acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{
		Name: "GenB Global ETF", AssetClass: account.AssetClassETF, ISIN: ptrStr("IE00M4200001"), QuantityScale: 6,
	})
	if err != nil {
		t.Fatal(err)
	}

	ledgerSvc := ledger.NewService(store)
	// Base event 1 (checkpointed into main DB): BUY 10 units @ 150.00 EUR = 1500.00 EUR.
	if _, _, err := ledgerSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventBuy, TradeDate: "2026-05-01", BookingDate: "2026-05-01",
		PrimaryAccountID: depotAcct.ID, SourceType: "MANUAL", Notes: ptrStr("GenB Base Buy"),
		Legs: []ledger.LegInput{
			{AccountID: depotAcct.ID, InstrumentID: &inst.ID, LegRole: ledger.LegPosition, Quantity: ptrStr("10.000000"), Amount: "1500.00", Currency: "EUR"},
			{AccountID: cashAcct.ID, LegRole: ledger.LegCash, Amount: "-1500.00", Currency: "EUR"},
		},
	}, ""); err != nil {
		t.Fatalf("post genB base buy: %v", err)
	}

	// Checkpoint base state cleanly, then disable autocheckpoint so the next 2 events live ONLY in -wal!
	if _, err := store.WriteDB().ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatalf("checkpoint base genB: %v", err)
	}
	if _, err := store.WriteDB().ExecContext(ctx, "PRAGMA wal_autocheckpoint(0)"); err != nil {
		t.Fatalf("disable autocheckpoint: %v", err)
	}

	// Uncheckpointed WAL events 2 & 3 (+1000.00 EUR and +2500.00 EUR => net cash = 2000.00 EUR).
	for _, dep := range []struct{ date, amt, note string }{
		{"2026-06-01", "1000.00", "GenB WAL Deposit 1"},
		{"2026-06-02", "2500.00", "GenB WAL Deposit 2"},
	} {
		if _, _, err := ledgerSvc.PostEvent(ctx, ledger.PostEventInput{
			EventType: ledger.EventDeposit, TradeDate: dep.date, BookingDate: dep.date,
			PrimaryAccountID: cashAcct.ID, SourceType: "MANUAL", Notes: ptrStr(dep.note),
			Legs: []ledger.LegInput{{AccountID: cashAcct.ID, LegRole: ledger.LegCash, Amount: dep.amt, Currency: "EUR"}},
		}, ""); err != nil {
			t.Fatalf("post genB wal deposit: %v", err)
		}
	}

	walInfo, err := os.Stat(liveDB + "-wal")
	if err != nil || walInfo.Size() == 0 {
		t.Fatalf("expected non-empty live WAL file, err=%v info=%v", err, walInfo)
	}

	if _, err := copyFileWithHash(liveDB, targetDB); err != nil {
		t.Fatal(err)
	}
	if _, err := copyFileWithHash(liveDB+"-wal", targetDB+"-wal"); err != nil {
		t.Fatal(err)
	}
	if withShmAndJournal {
		if fileExists(liveDB + "-shm") {
			_, _ = copyFileWithHash(liveDB+"-shm", targetDB+"-shm")
		} else {
			_ = os.WriteFile(targetDB+"-shm", make([]byte, 32), 0o640)
		}
		// Add a harmless zero-byte rollback-journal placeholder only when explicitly testing SHM/journal rename boundaries.
		_ = os.WriteFile(targetDB+"-journal", []byte{}, 0o640)
	}

	recBytes := []byte("%PDF-1.4 GEN-B-ACTIVE-RECEIPT-INTACT\n")
	recHash := domain.SHA256Hex(recBytes)
	recRel := filepath.Join("by-hash", recHash[:2], recHash)
	if err := os.MkdirAll(filepath.Dir(filepath.Join(targetReceipts, recRel)), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(targetReceipts, recRel), recBytes, 0o640); err != nil {
		t.Fatal(err)
	}

	cfgBytes := []byte("generation=B\ntimezone=Europe/Vienna\n")
	cfgHash := domain.SHA256Hex(cfgBytes)
	if err := os.MkdirAll(targetConfig, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(targetConfig, "genB.conf"), cfgBytes, 0o640); err != nil {
		t.Fatal(err)
	}

	return richGenerationExpectation{
		eventCount:    3,
		cashEUR:       "2000.00",
		posQty:        "10.000000000000",
		posCostBasis:  "1500.00",
		receiptRel:    recRel,
		receiptSHA256: recHash,
		configRel:     "genB.conf",
		configSHA256:  cfgHash,
		cashAccountID: cashAcct.ID,
		depotAcctID:   depotAcct.ID,
	}
}

func assertGenerationFinancialIntegrity(t *testing.T, targetDir string, exp richGenerationExpectation) {
	t.Helper()
	ctx := context.Background()
	targetDB := filepath.Join(targetDir, "openportfolio.sqlite")
	targetReceipts := filepath.Join(targetDir, "receipts")
	targetConfig := filepath.Join(targetDir, "config")

	// 1. Verify no leftover restore journal / prevDir / stageDir after completed recovery.
	if fileExists(filepath.Join(targetDir, restoreJournalFilename)) {
		t.Fatalf("leftover restore journal still present in %s", targetDir)
	}

	// 2. Open SQLite and run explicit PRAGMA integrity_check & PRAGMA foreign_key_check.
	store, err := db.Open(ctx, targetDB)
	if err != nil {
		t.Fatalf("db.Open recovered DB: %v", err)
	}
	defer store.Close()

	var integrity string
	if err := store.ReadDB().QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil || !strings.EqualFold(integrity, "ok") {
		t.Fatalf("PRAGMA integrity_check failed: integrity=%q err=%v", integrity, err)
	}
	fkRows, err := store.ReadDB().QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		t.Fatalf("PRAGMA foreign_key_check query failed: %v", err)
	}
	fkCount := 0
	for fkRows.Next() {
		fkCount++
	}
	_ = fkRows.Close()
	if fkCount != 0 {
		t.Fatalf("PRAGMA foreign_key_check reported %d violations", fkCount)
	}

	// 3. Exact ledger event count.
	var evCount int
	if err := store.ReadDB().QueryRowContext(ctx, "SELECT COUNT(*) FROM ledger_events").Scan(&evCount); err != nil {
		t.Fatal(err)
	}
	if evCount != exp.eventCount {
		t.Fatalf("ledger_events count = %d, want %d", evCount, exp.eventCount)
	}

	// 4. Exact cash balance computed with exact decimal arithmetic over ledger_legs.
	cRows, err := store.ReadDB().QueryContext(ctx, `
		SELECT amount FROM ledger_legs WHERE account_id = ? AND leg_role = 'CASH' AND currency = 'EUR'
	`, exp.cashAccountID)
	if err != nil {
		t.Fatalf("query cash legs: %v", err)
	}
	cashSum := money.Zero()
	for cRows.Next() {
		var amt string
		if err := cRows.Scan(&amt); err != nil {
			_ = cRows.Close()
			t.Fatal(err)
		}
		d, err := money.Parse(amt)
		if err != nil {
			_ = cRows.Close()
			t.Fatal(err)
		}
		cashSum, err = cashSum.Add(d)
		if err != nil {
			_ = cRows.Close()
			t.Fatal(err)
		}
	}
	_ = cRows.Close()
	gotCash, err := cashSum.FormatAmount2()
	if err != nil {
		t.Fatal(err)
	}
	if gotCash != exp.cashEUR {
		t.Fatalf("cash balance = %s EUR, want %s EUR", gotCash, exp.cashEUR)
	}

	// 5. Exact position quantity & FIFO cost basis via costbasis.Service (when depotAcctID set).
	if exp.depotAcctID != "" {
		cbSvc := costbasis.NewService(store)
		positions, err := cbSvc.ListPositionsAsOf(ctx, exp.depotAcctID, "2026-06-30")
		if err != nil {
			t.Fatalf("ListPositionsAsOf: %v", err)
		}
		if len(positions) != 1 {
			t.Fatalf("expected 1 open position, got %d", len(positions))
		}
		if positions[0].Quantity != exp.posQty || positions[0].CostBasisEUR != exp.posCostBasis {
			t.Fatalf("position mismatch: got qty=%s costBasis=%s, want qty=%s costBasis=%s",
				positions[0].Quantity, positions[0].CostBasisEUR, exp.posQty, exp.posCostBasis)
		}
	}

	// 6. Exact original receipt SHA-256.
	if exp.receiptRel != "" {
		h, err := streamFileSHA256(filepath.Join(targetReceipts, exp.receiptRel))
		if err != nil || h != exp.receiptSHA256 {
			t.Fatalf("receipt %s mismatch: hash=%q want=%q err=%v", exp.receiptRel, h, exp.receiptSHA256, err)
		}
	}

	// 7. Exact config SHA-256.
	if exp.configRel != "" {
		h, err := streamFileSHA256(filepath.Join(targetConfig, exp.configRel))
		if err != nil || h != exp.configSHA256 {
			t.Fatalf("config %s mismatch: hash=%q want=%q err=%v", exp.configRel, h, exp.configSHA256, err)
		}
	}
}

// TestM42_N01_N02_RealHardExitAtEveryRestoreBoundary spawns real OS child processes (os.Exit(137))
// at ALL 14 single-step boundaries of RestoreFull against a real uncheckpointed SQLite WAL database
// and verifies complete financial integrity (events, cash, positions, FIFO cost basis, receipts, config,
// integrity_check, foreign_key_check) after RecoverInterruptedRestore.
func TestM42_N01_N02_RealHardExitAtEveryRestoreBoundary(t *testing.T) {
	ctx := context.Background()
	backupGenADir, expA := buildBackupGenerationA(t)

	cases := []struct {
		crashPoint        string
		expectCommitted   bool
		withShmAndJournal bool
	}{
		{"AfterStageVerified", false, false},
		{"AfterJournalPrepared", false, false},     // N-01 Critical: after journal write, before first rename!
		{"AfterMovePrevDB", false, false},          // N-02 High: between DB move and WAL move!
		{"AfterMovePrevWAL", false, true},          // Between WAL move and SHM move
		{"AfterMovePrevSHM", false, true},          // Between SHM move and journal move
		{"AfterMovePrevJournal", false, true},      // Between journal move and receipts move
		{"AfterMovePrevReceipts", false, false},    // Between receipts move and config move
		{"AfterMovePrevConfig", false, false},      // After all prev artifacts moved, before SWAPPING_NEW
		{"AfterJournalSwapping", false, false},     // After SWAPPING_NEW journal, before staged DB swap
		{"AfterSwapDB", false, false},              // After staged DB swap
		{"AfterSwapReceipts", false, false},        // After staged receipts swap
		{"AfterSwapConfig", false, false},          // After staged config swap
		{"BeforeCommit", false, false},             // After post-swap verify, right before COMMITTED
		{"AfterCommitBeforeCleanup", true, false},  // After COMMITTED, before cleanup -> MUST finalize Gen A!
	}

	for _, tc := range cases {
		t.Run(tc.crashPoint, func(t *testing.T) {
			targetDir := t.TempDir()
			expB := seedActiveGenerationBWithUncheckpointedWAL(t, targetDir, tc.withShmAndJournal)
			targetDB := filepath.Join(targetDir, "openportfolio.sqlite")
			targetReceipts := filepath.Join(targetDir, "receipts")
			targetConfig := filepath.Join(targetDir, "config")

			// Real abrupt child-process termination (os.Exit(137))!
			runHardExitRestoreChild(t, backupGenADir, targetDB, targetReceipts, targetConfig, tc.crashPoint)

			// Recover interrupted restore cleanly!
			action, err := RecoverInterruptedRestore(ctx, targetDir)
			if err != nil {
				t.Fatalf("RecoverInterruptedRestore after %s failed: %v", tc.crashPoint, err)
			}
			if tc.expectCommitted {
				if action != "FINALIZED_COMMIT" {
					t.Fatalf("expected FINALIZED_COMMIT after %s, got %s", tc.crashPoint, action)
				}
				assertGenerationFinancialIntegrity(t, targetDir, expA)
			} else {
				if tc.crashPoint == "AfterStageVerified" {
					if action != "CLEANED_STAGE" {
						t.Fatalf("expected CLEANED_STAGE after %s, got %s", tc.crashPoint, action)
					}
				} else if action != "ROLLED_BACK" {
					t.Fatalf("expected ROLLED_BACK after %s, got %s", tc.crashPoint, action)
				}
				// Verify 100% of Generation B (including BOTH uncheckpointed WAL transactions!) survived intact!
				assertGenerationFinancialIntegrity(t, targetDir, expB)
			}

			// Idempotency: re-running recovery on already-recovered target MUST be a clean no-op!
			action2, err := RecoverInterruptedRestore(ctx, targetDir)
			if err != nil || action2 != "NONE" {
				t.Fatalf("expected idempotent NONE on second recovery, got action=%q err=%v", action2, err)
			}
		})
	}
}

// TestM42_RealHardExitDuringRecoveryAndRepeatedRecoveryCrashes verifies that abrupt crashes
// DURING recovery itself (including repeated sequential recovery crashes!) remain 100% idempotent
// and preserve all committed WAL transactions, positions, cost basis, receipts, and config.
func TestM42_RealHardExitDuringRecoveryAndRepeatedRecoveryCrashes(t *testing.T) {
	ctx := context.Background()
	backupGenADir, _ := buildBackupGenerationA(t)

	t.Run("RepeatedCrashesDuringRollingBack", func(t *testing.T) {
		targetDir := t.TempDir()
		expB := seedActiveGenerationBWithUncheckpointedWAL(t, targetDir, false)
		targetDB := filepath.Join(targetDir, "openportfolio.sqlite")
		targetReceipts := filepath.Join(targetDir, "receipts")
		targetConfig := filepath.Join(targetDir, "config")

		// Crash #1: Restore dies hard after swapping staged DB & receipts (State == SWAPPING_NEW).
		runHardExitRestoreChild(t, backupGenADir, targetDB, targetReceipts, targetConfig, "AfterSwapReceipts")
		// Crash #2: Recovery #1 dies hard BEFORE transitioning journal to ROLLING_BACK.
		runHardExitRecoveryChild(t, targetDir, "BeforeTransitionRollingBack")
		// Crash #3: Recovery #2 transitions to ROLLING_BACK, restores DB, then dies hard BEFORE restoring WAL!
		runHardExitRecoveryChild(t, targetDir, "AfterRestoreDB")
		// Crash #4: Recovery #3 restores WAL, then dies hard BEFORE restoring receipts!
		runHardExitRecoveryChild(t, targetDir, "AfterRestoreWAL")
		// Crash #5: Recovery #4 restores receipts & config, verifies DB, then dies hard BEFORE cleanup!
		runHardExitRecoveryChild(t, targetDir, "BeforeCleanup")

		// Final recovery MUST finish cleanly and preserve 100% of Generation B!
		action, err := RecoverInterruptedRestore(ctx, targetDir)
		if err != nil || action != "ROLLED_BACK" {
			t.Fatalf("final recovery after 5 sequential crashes failed: action=%q err=%v", action, err)
		}
		assertGenerationFinancialIntegrity(t, targetDir, expB)
	})

	t.Run("RepeatedCrashesDuringPreparingPrevRecovery", func(t *testing.T) {
		targetDir := t.TempDir()
		expB := seedActiveGenerationBWithUncheckpointedWAL(t, targetDir, false)
		targetDB := filepath.Join(targetDir, "openportfolio.sqlite")
		targetReceipts := filepath.Join(targetDir, "receipts")
		targetConfig := filepath.Join(targetDir, "config")

		// Crash #1: Restore dies hard after moving DB + WAL + receipts to prevDir (State == PREPARING_PREV).
		runHardExitRestoreChild(t, backupGenADir, targetDB, targetReceipts, targetConfig, "AfterMovePrevReceipts")
		// Crash #2: Recovery #1 restores DB, then dies hard BEFORE restoring WAL!
		runHardExitRecoveryChild(t, targetDir, "AfterRestoreDB")
		// Crash #3: Recovery #2 restores WAL & receipts, verifies DB, then dies hard BEFORE cleanup!
		runHardExitRecoveryChild(t, targetDir, "BeforeCleanup")

		action, err := RecoverInterruptedRestore(ctx, targetDir)
		if err != nil || action != "ROLLED_BACK" {
			t.Fatalf("final PREPARING_PREV recovery failed: action=%q err=%v", action, err)
		}
		assertGenerationFinancialIntegrity(t, targetDir, expB)
	})

	t.Run("CrashDuringCommittedCleanupRecovery", func(t *testing.T) {
		targetDir := t.TempDir()
		backupGenADirLocal, expA := buildBackupGenerationA(t)
		_ = seedActiveGenerationBWithUncheckpointedWAL(t, targetDir, false)
		targetDB := filepath.Join(targetDir, "openportfolio.sqlite")
		targetReceipts := filepath.Join(targetDir, "receipts")
		targetConfig := filepath.Join(targetDir, "config")

		// Crash #1: Restore commits Gen A, dies before cleanup.
		runHardExitRestoreChild(t, backupGenADirLocal, targetDB, targetReceipts, targetConfig, "AfterCommitBeforeCleanup")
		// Crash #2: Recovery verifies Gen A, dies right before cleanup.
		runHardExitRecoveryChild(t, targetDir, "BeforeCleanup")

		action, err := RecoverInterruptedRestore(ctx, targetDir)
		if err != nil || action != "FINALIZED_COMMIT" {
			t.Fatalf("expected FINALIZED_COMMIT after repeated post-commit crash, got action=%q err=%v", action, err)
		}
		assertGenerationFinancialIntegrity(t, targetDir, expA)
	})
}

// TestM42_FailClosedOnMissingIncompleteOrAmbiguousPreviousGeneration verifies that recovery
// refuses to delete active/recoverable files when filesystem state is inconsistent or PrevDir is damaged.
func TestM42_FailClosedOnMissingIncompleteOrAmbiguousPreviousGeneration(t *testing.T) {
	ctx := context.Background()
	backupGenADir, _ := buildBackupGenerationA(t)

	t.Run("LegacySwappingJournalEmptyPrevDirPreservesActiveGen", func(t *testing.T) {
		// Exact legacy N-01 journal scenario (pre-M4.2 journal with State="SWAPPING" & empty PrevDir).
		targetDir := t.TempDir()
		expB := seedActiveGenerationBWithUncheckpointedWAL(t, targetDir, false)
		prevDir := filepath.Join(targetDir, ".restore-prev-legacy")
		stageDir := filepath.Join(targetDir, ".restore-stage-legacy")
		_ = os.MkdirAll(prevDir, 0o750)
		_ = os.MkdirAll(stageDir, 0o750)
		j := restoreJournal{
			ID:                "legacy-n01",
			State:             "SWAPPING",
			TargetDir:         targetDir,
			TargetDBPath:      filepath.Join(targetDir, "openportfolio.sqlite"),
			TargetReceiptsDir: filepath.Join(targetDir, "receipts"),
			TargetConfigDir:   filepath.Join(targetDir, "config"),
			PrevDir:           prevDir,
			StageDir:          stageDir,
			HadPrevDB:         true,
			HadPrevWAL:        true,
			HadPrevReceipts:   true,
			HadPrevConfig:     true,
			CreatedAtUTC:      "2026-12-15T10:00:00Z",
		}
		jb, _ := json.MarshalIndent(j, "", "  ")
		_ = os.WriteFile(filepath.Join(targetDir, restoreJournalFilename), jb, 0o640)

		action, err := RecoverInterruptedRestore(ctx, targetDir)
		if err != nil || action != "ROLLED_BACK" {
			t.Fatalf("legacy N-01 recovery failed: action=%q err=%v", action, err)
		}
		assertGenerationFinancialIntegrity(t, targetDir, expB)
	})

	t.Run("SwappingNewWithMissingPrevWALFailsClosedWithoutDeletingActive", func(t *testing.T) {
		targetDir := t.TempDir()
		_ = seedActiveGenerationBWithUncheckpointedWAL(t, targetDir, false)
		targetDB := filepath.Join(targetDir, "openportfolio.sqlite")
		targetReceipts := filepath.Join(targetDir, "receipts")
		targetConfig := filepath.Join(targetDir, "config")

		runHardExitRestoreChild(t, backupGenADir, targetDB, targetReceipts, targetConfig, "AfterSwapDB")

		// Corrupt/delete prevDir's WAL file to simulate damaged previous generation.
		raw, err := os.ReadFile(filepath.Join(targetDir, restoreJournalFilename))
		if err != nil {
			t.Fatal(err)
		}
		var j restoreJournal
		if err := json.Unmarshal(raw, &j); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(j.PrevDir, "openportfolio.sqlite-wal")); err != nil {
			t.Fatal(err)
		}

		// Recovery MUST FAIL CLOSED and MUST NOT delete active DB, PrevDir, StageDir, or journal!
		if _, err := RecoverInterruptedRestore(ctx, targetDir); err == nil {
			t.Fatalf("expected fail-closed error when prevWAL is missing in SWAPPING_NEW")
		}
		if !fileExists(targetDB) || !fileExists(j.PrevDir) || !fileExists(filepath.Join(targetDir, restoreJournalFilename)) {
			t.Fatalf("fail-closed violation: recovery deleted files despite incomplete prevDir!")
		}
	})

	t.Run("PreparingPrevWithBothActiveAndPrevDBFailsClosed", func(t *testing.T) {
		targetDir := t.TempDir()
		_ = seedActiveGenerationBWithUncheckpointedWAL(t, targetDir, false)
		targetDB := filepath.Join(targetDir, "openportfolio.sqlite")
		prevDir := filepath.Join(targetDir, ".restore-prev-ambig")
		stageDir := filepath.Join(targetDir, ".restore-stage-ambig")
		_ = os.MkdirAll(prevDir, 0o750)
		_ = os.MkdirAll(stageDir, 0o750)
		// Place duplicate DB copy in BOTH active path AND prevDir -> ambiguous!
		if _, err := copyFileWithHash(targetDB, filepath.Join(prevDir, "openportfolio.sqlite")); err != nil {
			t.Fatal(err)
		}
		j := restoreJournal{
			ID:           "ambig-prep",
			State:        "PREPARING_PREV",
			TargetDir:    targetDir,
			TargetDBPath: targetDB,
			PrevDir:      prevDir,
			StageDir:     stageDir,
			HadPrevDB:    true,
			HadPrevWAL:   true,
		}
		jb, _ := json.MarshalIndent(j, "", "  ")
		_ = os.WriteFile(filepath.Join(targetDir, restoreJournalFilename), jb, 0o640)

		if _, err := RecoverInterruptedRestore(ctx, targetDir); err == nil {
			t.Fatalf("expected fail-closed error on ambiguous PREPARING_PREV duplicate DB")
		}
		// Both copies and journal MUST remain untouched for operator inspection!
		if !fileExists(targetDB) || !fileExists(filepath.Join(prevDir, "openportfolio.sqlite")) || !fileExists(filepath.Join(targetDir, restoreJournalFilename)) {
			t.Fatalf("fail-closed violation: files deleted on ambiguous PREPARING_PREV state")
		}
	})

	t.Run("CorruptJournalFailsClosedWithoutDeletingAnything", func(t *testing.T) {
		targetDir := t.TempDir()
		_ = seedActiveGenerationBWithUncheckpointedWAL(t, targetDir, false)
		_ = os.WriteFile(filepath.Join(targetDir, restoreJournalFilename), []byte("{corrupt json"), 0o640)

		if _, err := RecoverInterruptedRestore(ctx, targetDir); err == nil {
			t.Fatalf("expected fail-closed error on corrupt restore journal")
		}
		if !fileExists(filepath.Join(targetDir, "openportfolio.sqlite")) || !fileExists(filepath.Join(targetDir, "openportfolio.sqlite-wal")) {
			t.Fatalf("fail-closed violation: active DB/WAL deleted on corrupt journal")
		}
	})
}

// TestM42_RenameFsyncAndCleanupErrorHandling verifies clean rollback on Rename/Fsync errors
// and safe post-commit recovery on Cleanup errors.
func TestM42_RenameFsyncAndCleanupErrorHandling(t *testing.T) {
	ctx := context.Background()
	backupGenADir, expA := buildBackupGenerationA(t)

	t.Run("RenameErrorDuringSwapRollsBackToIntactGenB", func(t *testing.T) {
		targetDir := t.TempDir()
		expB := seedActiveGenerationBWithUncheckpointedWAL(t, targetDir, false)
		_, err := RestoreFull(ctx, RestoreOptions{
			BackupDir:         backupGenADir,
			TargetDBPath:      filepath.Join(targetDir, "openportfolio.sqlite"),
			TargetReceiptsDir: filepath.Join(targetDir, "receipts"),
			TargetConfigDir:   filepath.Join(targetDir, "config"),
			Hooks: &RestoreHooks{
				OnRename: func(src, dst string) error {
					if strings.HasSuffix(dst, string(filepath.Separator)+"receipts") && strings.Contains(src, ".restore-stage-") {
						return errors.New("injected rename EIO on receipts swap")
					}
					return nil
				},
			},
		})
		if err == nil {
			t.Fatalf("expected injected rename error")
		}
		assertGenerationFinancialIntegrity(t, targetDir, expB)
	})

	t.Run("FsyncErrorDuringPrevPreserveRollsBackToIntactGenB", func(t *testing.T) {
		targetDir := t.TempDir()
		expB := seedActiveGenerationBWithUncheckpointedWAL(t, targetDir, false)
		syncCalls := 0
		_, err := RestoreFull(ctx, RestoreOptions{
			BackupDir:         backupGenADir,
			TargetDBPath:      filepath.Join(targetDir, "openportfolio.sqlite"),
			TargetReceiptsDir: filepath.Join(targetDir, "receipts"),
			TargetConfigDir:   filepath.Join(targetDir, "config"),
			Hooks: &RestoreHooks{
				OnSyncDir: func(dir string) error {
					syncCalls++
					// Fail after DB has already been moved into prevDir (mid-PREPARING_PREV fsync failure).
					if syncCalls == 3 {
						return fmt.Errorf("injected fsync EIO on %s", dir)
					}
					return nil
				},
			},
		})
		if err == nil {
			t.Fatalf("expected injected fsync error")
		}
		assertGenerationFinancialIntegrity(t, targetDir, expB)
	})

	t.Run("CleanupErrorAfterCommitPreservesCommittedGenAAndRecoversCleanly", func(t *testing.T) {
		targetDir := t.TempDir()
		_ = seedActiveGenerationBWithUncheckpointedWAL(t, targetDir, false)
		_, err := RestoreFull(ctx, RestoreOptions{
			BackupDir:         backupGenADir,
			TargetDBPath:      filepath.Join(targetDir, "openportfolio.sqlite"),
			TargetReceiptsDir: filepath.Join(targetDir, "receipts"),
			TargetConfigDir:   filepath.Join(targetDir, "config"),
			Hooks: &RestoreHooks{
				OnCleanup: func(p string) error {
					return errors.New("injected post-commit cleanup EBUSY")
				},
			},
		})
		if err == nil {
			t.Fatalf("expected injected cleanup error")
		}
		// Journal MUST still be COMMITTED and subsequent recovery MUST finalize Gen A cleanly!
		action, recErr := RecoverInterruptedRestore(ctx, targetDir)
		if recErr != nil || action != "FINALIZED_COMMIT" {
			t.Fatalf("expected FINALIZED_COMMIT after post-commit cleanup error, got action=%q err=%v", action, recErr)
		}
		assertGenerationFinancialIntegrity(t, targetDir, expA)
	})
}

// TestM42_N04_BackupCompletenessRulesAndLegacyHandling verifies N-04 across complete, incomplete (legacy),
// strict fail-closed, and tampered-completeness manifests.
func TestM42_N04_BackupCompletenessRulesAndLegacyHandling(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "openportfolio.sqlite")
	receiptsDir := filepath.Join(tmpDir, "receipts")
	backupRoot := filepath.Join(tmpDir, "backups")
	_ = os.MkdirAll(receiptsDir, 0o750)

	store, err := db.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	acctSvc := account.NewService(store)
	depot, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Depot N04", Provider: account.ProviderFlatex, AccountType: account.AccountTypeDepot, Currency: "EUR",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Seed 1 present receipt document + 1 legacy missing receipt document.
	presentBytes := []byte("%PDF-1.4 present synthetic receipt\n")
	presentSHA := domain.SHA256Hex(presentBytes)
	presentRel := filepath.Join("by-hash", presentSHA[:2], presentSHA)
	if err := os.MkdirAll(filepath.Dir(filepath.Join(receiptsDir, presentRel)), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(receiptsDir, presentRel), presentBytes, 0o640); err != nil {
		t.Fatal(err)
	}
	missingSHA := strings.Repeat("a", 64)

	err = store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO import_batches (id, source_type, target_account_id, status, created_at, updated_at)
			VALUES ('batch-n04', 'FLATEX_PDF', ?, 'COMMITTED', '2026-06-01T10:00:00Z', '2026-06-01T10:00:00Z')
		`, depot.ID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO import_documents (id, batch_id, filename, size_bytes, sha256_hash, parser_version, parse_status, created_at)
			VALUES ('doc-n04-present', 'batch-n04', 'present.pdf', ?, ?, 'v1', 'PARSED', '2026-06-01T10:00:00Z')
		`, len(presentBytes), presentSHA); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO import_documents (id, batch_id, filename, size_bytes, sha256_hash, parser_version, parse_status, created_at)
			VALUES ('doc-n04-missing', 'batch-n04', 'missing.pdf', 1234, ?, 'v1', 'PARSED', '2026-06-01T10:00:00Z')
		`, missingSHA)
		return err
	})
	if err != nil {
		t.Fatalf("seed import_documents: %v", err)
	}

	// 1. Default production CreateBackup MUST NOT falsely mark BundleComplete=true when any original receipt is missing!
	resIncomplete, err := CreateBackup(ctx, store, Options{
		BackupRootDir: backupRoot,
		ReceiptsDir:   receiptsDir,
	})
	if err != nil {
		t.Fatalf("CreateBackup with legacy missing receipt failed unexpectedly: %v", err)
	}
	if resIncomplete.Manifest.BundleComplete {
		t.Fatalf("N-04 FALSE COMPLETENESS: expected BundleComplete=false when doc-n04-missing lacks original file")
	}
	if resIncomplete.Manifest.MissingReceiptCount != 1 || len(resIncomplete.Manifest.MissingReceiptDocuments) != 1 || resIncomplete.Manifest.MissingReceiptDocuments[0] != "doc-n04-missing" {
		t.Fatalf("unexpected MissingReceiptDocuments: count=%d list=%v", resIncomplete.Manifest.MissingReceiptCount, resIncomplete.Manifest.MissingReceiptDocuments)
	}
	// JSON serialization MUST explicitly emit "bundleComplete": false (never omitted!).
	manifestRaw, err := os.ReadFile(filepath.Join(resIncomplete.BackupDir, "manifest.json"))
	if err != nil || !strings.Contains(string(manifestRaw), `"bundleComplete": false`) {
		t.Fatalf("manifest.json must explicitly serialize \"bundleComplete\": false; got: %s", string(manifestRaw))
	}

	// 2. VerifyBackup on the incomplete legacy bundle succeeds cryptographically while surfacing BundleComplete=false transparently!
	vm, err := VerifyBackup(ctx, resIncomplete.BackupDir)
	if err != nil {
		t.Fatalf("VerifyBackup on valid legacy incomplete bundle failed: %v", err)
	}
	if vm.BundleComplete || vm.MissingReceiptCount != 1 {
		t.Fatalf("VerifyBackup must preserve BundleComplete=false and MissingReceiptCount=1, got %+v", vm)
	}

	// 3. Tampering manifest.json to falsely claim bundleComplete=true MUST FAIL VerifyBackup!
	tampered := strings.Replace(string(manifestRaw), `"bundleComplete": false`, `"bundleComplete": true`, 1)
	if err := os.WriteFile(filepath.Join(resIncomplete.BackupDir, "manifest.json"), []byte(tampered), 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyBackup(ctx, resIncomplete.BackupDir); err == nil {
		t.Fatalf("VerifyBackup accepted tampered manifest claiming bundleComplete=true despite missing receipt!")
	}

	// 4. Strict RequireAllImportReceipts=true MUST fail closed with MISSING_ORIGINAL_RECEIPT!
	if _, err := CreateBackup(ctx, store, Options{
		BackupRootDir:            backupRoot,
		ReceiptsDir:              receiptsDir,
		RequireAllImportReceipts: true,
	}); err == nil {
		t.Fatalf("expected MISSING_ORIGINAL_RECEIPT error when RequireAllImportReceipts=true")
	}

	// 5. Once the missing receipt exists on disk, CreateBackup reports BundleComplete=true with 0 missing!
	missingBytes := []byte("%PDF-1.4 recovered missing receipt\n")
	realSHA := domain.SHA256Hex(missingBytes)
	realRel := filepath.Join("by-hash", realSHA[:2], realSHA)
	_ = os.MkdirAll(filepath.Dir(filepath.Join(receiptsDir, realRel)), 0o750)
	_ = os.WriteFile(filepath.Join(receiptsDir, realRel), missingBytes, 0o640)
	_ = store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE import_documents SET sha256_hash = ? WHERE id = 'doc-n04-missing'`, realSHA)
		return err
	})
	resComplete, err := CreateBackup(ctx, store, Options{
		BackupRootDir: backupRoot,
		ReceiptsDir:   receiptsDir,
	})
	if err != nil {
		t.Fatalf("CreateBackup complete failed: %v", err)
	}
	if !resComplete.Manifest.BundleComplete || resComplete.Manifest.MissingReceiptCount != 0 || len(resComplete.Manifest.MissingReceiptDocuments) != 0 {
		t.Fatalf("expected complete backup with 0 missing receipts, got %+v", resComplete.Manifest)
	}
}
