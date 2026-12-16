package backup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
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

func testPathExists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func testFileSHA256(p string) (string, error) {
	f, err := os.Open(p)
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

func testCopyFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func testAuthorizedRestoreOpts(t *testing.T, ctx context.Context, backupDir, targetDB, targetReceipts, targetConfig string) RestoreOptions {
	t.Helper()
	opts := RestoreOptions{
		BackupDir:                  backupDir,
		TargetDBPath:               targetDB,
		TargetReceiptsDir:          targetReceipts,
		TargetConfigDir:            targetConfig,
		AllowIncompleteRestore:     true,
		AllowRemoveTargetReceipts:  true,
		AllowReplaceTargetReceipts: true,
		AllowRemoveTargetConfig:    true,
		AllowReplaceTargetConfig:   true,
	}
	plan, err := PlanRestore(ctx, opts)
	if err != nil {
		t.Fatalf("PlanRestore: %v", err)
	}
	opts.ExpectedPlanDigest = plan.PlanDigest
	return opts
}

// TestM42_HelperHardExitRestore runs inside a separate OS child process and triggers abrupt os.Exit(137)
// (simulating SIGKILL / power loss) at the exact Option C' restore boundary specified by OPENPORTFOLIO_M42_CRASH_POINT.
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
	case "AfterPrepMkdir":
		hooks.AfterPrepMkdir = crashFn
	case "AfterPrepNew":
		hooks.AfterPrepNew = crashFn
	case "AfterPrepPrevDB":
		hooks.AfterPrepPrevDB = crashFn
	case "AfterPrepPrevWAL":
		hooks.AfterPrepPrevWAL = crashFn
	case "AfterPrepPrev":
		hooks.AfterPrepPrev = crashFn
	case "AfterPrepApplyingWritten":
		hooks.AfterPrepApplyingWritten = crashFn
	case "AfterPublishTX":
		hooks.AfterPublishTX = crashFn
	case "AfterDiscardDB":
		hooks.AfterDiscardDB = crashFn
	case "AfterDiscardWAL":
		hooks.AfterDiscardWAL = crashFn
	case "AfterDiscardReceipts":
		hooks.AfterDiscardReceipts = crashFn
	case "AfterDiscardConfig":
		hooks.AfterDiscardConfig = crashFn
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
	case "AfterCleanupSubdirs":
		hooks.AfterCleanupSubdirs = crashFn
	case "AfterCleanupApplying":
		hooks.AfterCleanupApplying = crashFn
	case "AfterCleanupDone":
		hooks.AfterCleanupDone = crashFn
	default:
		os.Exit(2)
	}

	opts := RestoreOptions{
		BackupDir:                  os.Getenv("OPENPORTFOLIO_M42_BACKUP_DIR"),
		TargetDBPath:               os.Getenv("OPENPORTFOLIO_M42_TARGET_DB"),
		TargetReceiptsDir:          os.Getenv("OPENPORTFOLIO_M42_TARGET_RECEIPTS"),
		TargetConfigDir:            os.Getenv("OPENPORTFOLIO_M42_TARGET_CONFIG"),
		AllowIncompleteRestore:     true,
		AllowRemoveTargetReceipts:  true,
		AllowReplaceTargetReceipts: true,
		AllowRemoveTargetConfig:    true,
		AllowReplaceTargetConfig:   true,
		ExpectedPlanDigest:         os.Getenv("OPENPORTFOLIO_M42_PLAN_DIGEST"),
		Hooks:                      hooks,
	}
	_, _ = RestoreFull(context.Background(), opts)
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
	case "AfterPrevValidated":
		hooks.AfterPrevValidated = crashFn
	case "AfterResidueCleanup":
		hooks.AfterResidueCleanup = crashFn
	case "AfterDiscardActive":
		hooks.AfterDiscardActive = crashFn
	case "AfterRestoreDB":
		hooks.AfterRestoreDB = crashFn
	case "AfterRestoreWAL":
		hooks.AfterRestoreWAL = crashFn
	case "AfterRestoreReceipts":
		hooks.AfterRestoreReceipts = crashFn
	case "AfterRestoreConfig":
		hooks.AfterRestoreConfig = crashFn
	case "AfterPostVerify":
		hooks.AfterPostVerify = crashFn
	case "BeforeCleanup":
		hooks.BeforeCleanup = crashFn
	case "AfterCleanupSubdirs":
		hooks.AfterCleanupSubdirs = crashFn
	case "AfterCleanupApplying":
		hooks.AfterCleanupApplying = crashFn
	case "AfterCleanupDone":
		hooks.AfterCleanupDone = crashFn
	default:
		os.Exit(2)
	}

	_, _ = RecoverInterruptedRestoreWithHooks(context.Background(), os.Getenv("OPENPORTFOLIO_M42_TARGET_DIR"), hooks)
	os.Exit(3)
}

func runHardExitRestoreChild(t *testing.T, backupDir, targetDB, targetReceipts, targetConfig, crashPoint string) {
	t.Helper()
	plan, err := PlanRestore(context.Background(), RestoreOptions{
		BackupDir:                  backupDir,
		TargetDBPath:               targetDB,
		TargetReceiptsDir:          targetReceipts,
		TargetConfigDir:            targetConfig,
		AllowIncompleteRestore:     true,
		AllowRemoveTargetReceipts:  true,
		AllowReplaceTargetReceipts: true,
		AllowRemoveTargetConfig:    true,
		AllowReplaceTargetConfig:   true,
	})
	if err != nil {
		t.Fatalf("PlanRestore before child crash %s: %v", crashPoint, err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestM42_HelperHardExitRestore$")
	cmd.Env = append(os.Environ(),
		"OPENPORTFOLIO_M42_CRASH_MODE=restore",
		"OPENPORTFOLIO_M42_BACKUP_DIR="+backupDir,
		"OPENPORTFOLIO_M42_TARGET_DB="+targetDB,
		"OPENPORTFOLIO_M42_TARGET_RECEIPTS="+targetReceipts,
		"OPENPORTFOLIO_M42_TARGET_CONFIG="+targetConfig,
		"OPENPORTFOLIO_M42_PLAN_DIGEST="+plan.PlanDigest,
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
	eventIDs      []string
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

func buildBackupGenerationA(t *testing.T) (backupDir string, exp richGenerationExpectation) {
	t.Helper()
	ctx := context.Background()
	srcRoot := t.TempDir()
	srcDB := filepath.Join(srcRoot, "src.sqlite")
	srcReceipts := filepath.Join(srcRoot, "receipts")
	srcCfg := filepath.Join(srcRoot, "config", "genA.conf")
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
	evA, _, err := ledgerSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventDeposit, TradeDate: "2026-01-10", BookingDate: "2026-01-10",
		PrimaryAccountID: cashAcct.ID, SourceType: "MANUAL", Notes: ptrStr("GenA Deposit"),
		Legs: []ledger.LegInput{{AccountID: cashAcct.ID, LegRole: ledger.LegCash, Amount: "400.00", Currency: "EUR"}},
	}, "")
	if err != nil {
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
	if err := os.MkdirAll(filepath.Dir(srcCfg), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srcCfg, cfgBytes, 0o640); err != nil {
		t.Fatal(err)
	}

	res, err := CreateBackup(ctx, store, Options{
		BackupRootDir: backupRoot,
		ReceiptsDir:   srcReceipts,
		ConfigFiles:   []string{srcCfg},
	})
	if err != nil {
		t.Fatalf("CreateBackup genA: %v", err)
	}
	if !res.Manifest.BundleComplete || res.Manifest.SchemaVersion != CurrentManifestSchemaVersion {
		t.Fatalf("expected genA backup v2.1 BundleComplete=true, got %+v", res.Manifest)
	}

	return res.BackupDir, richGenerationExpectation{
		eventCount:    1,
		eventIDs:      []string{evA.ID},
		cashEUR:       "400.00",
		receiptRel:    recRel,
		receiptSHA256: recHash,
		configRel:     "genA.conf",
		configSHA256:  cfgHash,
		cashAccountID: cashAcct.ID,
	}
}

func seedActiveGenerationBWithUncheckpointedWAL(t *testing.T, targetDir string, withShm bool) richGenerationExpectation {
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
	ev1, _, err := ledgerSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventBuy, TradeDate: "2026-05-01", BookingDate: "2026-05-01",
		PrimaryAccountID: depotAcct.ID, SourceType: "MANUAL", Notes: ptrStr("GenB Base Buy"),
		Legs: []ledger.LegInput{
			{AccountID: depotAcct.ID, InstrumentID: &inst.ID, LegRole: ledger.LegPosition, Quantity: ptrStr("10.000000"), Amount: "1500.00", Currency: "EUR"},
			{AccountID: cashAcct.ID, LegRole: ledger.LegCash, Amount: "-1500.00", Currency: "EUR"},
		},
	}, "")
	if err != nil {
		t.Fatalf("post genB base buy: %v", err)
	}

	if _, err := store.WriteDB().ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatalf("checkpoint base genB: %v", err)
	}
	if _, err := store.WriteDB().ExecContext(ctx, "PRAGMA wal_autocheckpoint(0)"); err != nil {
		t.Fatalf("disable autocheckpoint: %v", err)
	}

	evIDs := []string{ev1.ID}
	for _, dep := range []struct{ date, amt, note string }{
		{"2026-06-01", "1000.00", "GenB WAL Deposit 1"},
		{"2026-06-02", "2500.00", "GenB WAL Deposit 2"},
	} {
		ev, _, err := ledgerSvc.PostEvent(ctx, ledger.PostEventInput{
			EventType: ledger.EventDeposit, TradeDate: dep.date, BookingDate: dep.date,
			PrimaryAccountID: cashAcct.ID, SourceType: "MANUAL", Notes: ptrStr(dep.note),
			Legs: []ledger.LegInput{{AccountID: cashAcct.ID, LegRole: ledger.LegCash, Amount: dep.amt, Currency: "EUR"}},
		}, "")
		if err != nil {
			t.Fatalf("post genB wal deposit: %v", err)
		}
		evIDs = append(evIDs, ev.ID)
	}

	walInfo, err := os.Stat(liveDB + "-wal")
	if err != nil || walInfo.Size() == 0 {
		t.Fatalf("expected non-empty live WAL file, err=%v info=%v", err, walInfo)
	}

	if err := testCopyFile(liveDB, targetDB); err != nil {
		t.Fatal(err)
	}
	if err := testCopyFile(liveDB+"-wal", targetDB+"-wal"); err != nil {
		t.Fatal(err)
	}
	if withShm {
		if testPathExists(liveDB + "-shm") {
			_ = testCopyFile(liveDB+"-shm", targetDB+"-shm")
		} else {
			_ = os.WriteFile(targetDB+"-shm", make([]byte, 32), 0o640)
		}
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
		eventIDs:      evIDs,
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

	// 1. Verify no leftover .restore-tx-* or .restore-prep-* after completed recovery.
	entries, _ := os.ReadDir(targetDir)
	for _, e := range entries {
		if strings.HasPrefix(strings.ToLower(e.Name()), ".restore-") {
			t.Fatalf("leftover restore artifact %q still present in %s", e.Name(), targetDir)
		}
	}

	// 2. Open SQLite and run PRAGMA integrity_check & PRAGMA foreign_key_check.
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

	// 3. Exact ledger event count & exact event IDs (T-37).
	evRows, err := store.ReadDB().QueryContext(ctx, "SELECT id FROM ledger_events ORDER BY id ASC")
	if err != nil {
		t.Fatal(err)
	}
	gotIDs := map[string]bool{}
	for evRows.Next() {
		var id string
		if err := evRows.Scan(&id); err != nil {
			_ = evRows.Close()
			t.Fatal(err)
		}
		gotIDs[id] = true
	}
	_ = evRows.Close()
	if len(gotIDs) != exp.eventCount {
		t.Fatalf("ledger_events count = %d, want %d", len(gotIDs), exp.eventCount)
	}
	for _, wantID := range exp.eventIDs {
		if !gotIDs[wantID] {
			t.Fatalf("missing expected ledger_event id %s", wantID)
		}
	}

	// 4. Exact cash balance computed with exact decimal arithmetic.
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

	// 5. Exact position quantity & FIFO cost basis.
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

	// 6. Exact original receipt SHA-256 (and no mixed extra receipt from the other generation!).
	if exp.receiptRel != "" {
		h, err := testFileSHA256(filepath.Join(targetReceipts, exp.receiptRel))
		if err != nil || h != exp.receiptSHA256 {
			t.Fatalf("receipt %s mismatch: hash=%q want=%q err=%v", exp.receiptRel, h, exp.receiptSHA256, err)
		}
	}

	// 7. Exact config SHA-256.
	if exp.configRel != "" {
		h, err := testFileSHA256(filepath.Join(targetConfig, exp.configRel))
		if err != nil || h != exp.configSHA256 {
			t.Fatalf("config %s mismatch: hash=%q want=%q err=%v", exp.configRel, h, exp.configSHA256, err)
		}
	}
}

// TestM42_N01_N02_RealHardExitAtEveryRestoreBoundary spawns real OS child processes (os.Exit(137))
// at ALL Option C' Prep, TX, Discard, Swap, Commit, and Cleanup boundaries against a real
// uncheckpointed SQLite WAL database and verifies 100% financial integrity after recovery.
func TestM42_N01_N02_RealHardExitAtEveryRestoreBoundary(t *testing.T) {
	ctx := context.Background()
	backupGenADir, expA := buildBackupGenerationA(t)

	cases := []struct {
		crashPoint      string
		expectCommitted bool
		expectAction    string
		withShm         bool
	}{
		{"AfterPrepMkdir", false, "CLEANED_STAGE", false},
		{"AfterPrepNew", false, "CLEANED_STAGE", false},
		{"AfterPrepPrevDB", false, "CLEANED_STAGE", false},
		{"AfterPrepPrevWAL", false, "CLEANED_STAGE", true},
		{"AfterPrepPrev", false, "CLEANED_STAGE", false},
		{"AfterPrepApplyingWritten", false, "CLEANED_STAGE", false},
		{"AfterPublishTX", false, "ROLLED_BACK", false},
		{"AfterDiscardDB", false, "ROLLED_BACK", false},
		{"AfterDiscardWAL", false, "ROLLED_BACK", true},
		{"AfterDiscardReceipts", false, "ROLLED_BACK", false},
		{"AfterDiscardConfig", false, "ROLLED_BACK", false},
		{"AfterSwapDB", false, "ROLLED_BACK", false},
		{"AfterSwapReceipts", false, "ROLLED_BACK", false},
		{"AfterSwapConfig", false, "ROLLED_BACK", false},
		{"BeforeCommit", false, "ROLLED_BACK", false},
		{"AfterCommitBeforeCleanup", true, "FINALIZED_COMMIT", false},
		{"AfterCleanupSubdirs", true, "FINALIZED_COMMIT", false},
		{"AfterCleanupApplying", true, "FINALIZED_COMMIT", false},
		{"AfterCleanupDone", true, "CLEANED_EMPTY_TX", false},
	}

	for _, tc := range cases {
		t.Run(tc.crashPoint, func(t *testing.T) {
			targetDir := t.TempDir()
			expB := seedActiveGenerationBWithUncheckpointedWAL(t, targetDir, tc.withShm)
			targetDB := filepath.Join(targetDir, "openportfolio.sqlite")
			targetReceipts := filepath.Join(targetDir, "receipts")
			targetConfig := filepath.Join(targetDir, "config")

			runHardExitRestoreChild(t, backupGenADir, targetDB, targetReceipts, targetConfig, tc.crashPoint)

			action, err := RecoverInterruptedRestore(ctx, targetDir)
			if err != nil {
				t.Fatalf("RecoverInterruptedRestore after %s failed: %v", tc.crashPoint, err)
			}
			if action != tc.expectAction {
				t.Fatalf("expected action %q after %s, got %q", tc.expectAction, tc.crashPoint, action)
			}
			if tc.expectCommitted {
				assertGenerationFinancialIntegrity(t, targetDir, expA)
			} else {
				assertGenerationFinancialIntegrity(t, targetDir, expB)
			}

			action2, err := RecoverInterruptedRestore(ctx, targetDir)
			if err != nil || action2 != "NONE" {
				t.Fatalf("expected idempotent NONE on second recovery, got action=%q err=%v", action2, err)
			}
		})
	}
}

// TestM42_RealHardExitDuringRecoveryAndRepeatedRecoveryCrashes verifies repeated abrupt crashes
// DURING recovery itself (including the exact N-07 AfterPostVerify window!) remain 100% idempotent.
func TestM42_RealHardExitDuringRecoveryAndRepeatedRecoveryCrashes(t *testing.T) {
	ctx := context.Background()
	backupGenADir, _ := buildBackupGenerationA(t)

	t.Run("RepeatedCrashesDuringDirectRollbackIncludingN07AfterPostVerify", func(t *testing.T) {
		targetDir := t.TempDir()
		expB := seedActiveGenerationBWithUncheckpointedWAL(t, targetDir, false)
		targetDB := filepath.Join(targetDir, "openportfolio.sqlite")
		targetReceipts := filepath.Join(targetDir, "receipts")
		targetConfig := filepath.Join(targetDir, "config")

		runHardExitRestoreChild(t, backupGenADir, targetDB, targetReceipts, targetConfig, "AfterSwapReceipts")
		runHardExitRecoveryChild(t, targetDir, "AfterPrevValidated")
		runHardExitRecoveryChild(t, targetDir, "AfterDiscardActive")
		runHardExitRecoveryChild(t, targetDir, "AfterRestoreDB")
		runHardExitRecoveryChild(t, targetDir, "AfterRestoreWAL")
		// Exact N-07 window: hard-exit AFTER post-rollback SQLite verification and BEFORE 02-done.json!
		runHardExitRecoveryChild(t, targetDir, "AfterPostVerify")
		// Verify active WAL is STILL intact on disk (never consumed by scratch verification!).
		if !testPathExists(targetDB + "-wal") {
			t.Fatalf("N-07 VIOLATION: active -wal was consumed/deleted by verification before 02-done.json!")
		}
		runHardExitRecoveryChild(t, targetDir, "BeforeCleanup")
		runHardExitRecoveryChild(t, targetDir, "AfterCleanupSubdirs")
		runHardExitRecoveryChild(t, targetDir, "AfterCleanupApplying")

		action, err := RecoverInterruptedRestore(ctx, targetDir)
		if err != nil || action != "ROLLED_BACK" {
			t.Fatalf("final recovery after 9 sequential hard-exit crashes failed: action=%q err=%v", action, err)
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

		runHardExitRestoreChild(t, backupGenADirLocal, targetDB, targetReceipts, targetConfig, "AfterCommitBeforeCleanup")
		runHardExitRecoveryChild(t, targetDir, "BeforeCleanup")
		runHardExitRecoveryChild(t, targetDir, "AfterCleanupSubdirs")
		runHardExitRecoveryChild(t, targetDir, "AfterCleanupApplying")

		action, err := RecoverInterruptedRestore(ctx, targetDir)
		if err != nil || action != "FINALIZED_COMMIT" {
			t.Fatalf("expected FINALIZED_COMMIT after repeated post-commit crash, got action=%q err=%v", action, err)
		}
		assertGenerationFinancialIntegrity(t, targetDir, expA)
	})
}

// TestM42_FailClosedOnMissingIncompleteOrAmbiguousPreviousGeneration verifies fail-closed protection
// on damaged prev/, corrupt markers, missing markers, and legacy restore journals (D-09).
func TestM42_FailClosedOnMissingIncompleteOrAmbiguousPreviousGeneration(t *testing.T) {
	ctx := context.Background()
	backupGenADir, _ := buildBackupGenerationA(t)

	t.Run("LegacySwappingJournalFailsClosedPreservingAllFiles", func(t *testing.T) {
		targetDir := t.TempDir()
		_ = seedActiveGenerationBWithUncheckpointedWAL(t, targetDir, false)
		prevDir := filepath.Join(targetDir, ".restore-prev-legacy")
		_ = os.MkdirAll(prevDir, 0o750)
		_ = os.WriteFile(filepath.Join(targetDir, ".restore-journal.json"), []byte(`{"id":"legacy","state":"SWAPPING"}`), 0o640)

		if _, err := RecoverInterruptedRestore(ctx, targetDir); err == nil || !strings.Contains(err.Error(), "LEGACY_RESTORE_ARTIFACTS_DETECTED") {
			t.Fatalf("expected D-09 LEGACY_RESTORE_ARTIFACTS_DETECTED fail-closed, got: %v", err)
		}
		// Zero files deleted!
		if !testPathExists(filepath.Join(targetDir, "openportfolio.sqlite")) ||
			!testPathExists(filepath.Join(targetDir, "openportfolio.sqlite-wal")) ||
			!testPathExists(filepath.Join(targetDir, ".restore-journal.json")) ||
			!testPathExists(prevDir) {
			t.Fatalf("D-09 violation: legacy fail-closed deleted files!")
		}
	})

	t.Run("ApplyingWithMissingPrevWALFailsClosedWithoutDeletingActive", func(t *testing.T) {
		targetDir := t.TempDir()
		_ = seedActiveGenerationBWithUncheckpointedWAL(t, targetDir, false)
		targetDB := filepath.Join(targetDir, "openportfolio.sqlite")
		runHardExitRestoreChild(t, backupGenADir, targetDB, filepath.Join(targetDir, "receipts"), filepath.Join(targetDir, "config"), "AfterSwapDB")

		entries, _ := os.ReadDir(targetDir)
		var txDir string
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), txPrefix) {
				txDir = filepath.Join(targetDir, e.Name())
			}
		}
		if txDir == "" {
			t.Fatalf("expected .restore-tx-* dir")
		}
		if err := os.Remove(filepath.Join(txDir, "prev", "openportfolio.sqlite-wal")); err != nil {
			t.Fatal(err)
		}
		if _, err := RecoverInterruptedRestore(ctx, targetDir); err == nil {
			t.Fatalf("expected fail-closed error when prev/WAL is missing")
		}
		if !testPathExists(targetDB) || !testPathExists(filepath.Join(txDir, applyingMarkerFilename)) {
			t.Fatalf("fail-closed violation: recovery deleted files despite damaged prev/")
		}
	})

	t.Run("CorruptApplyingMarkerFailsClosedWithoutDeletingAnything", func(t *testing.T) {
		targetDir := t.TempDir()
		_ = seedActiveGenerationBWithUncheckpointedWAL(t, targetDir, false)
		txDir := filepath.Join(targetDir, txPrefix+"0123456789abcdef0123456789abcdef")
		_ = os.MkdirAll(txDir, 0o700)
		_ = os.WriteFile(filepath.Join(txDir, applyingMarkerFilename), []byte("{corrupt json"), 0o640)

		if _, err := RecoverInterruptedRestore(ctx, targetDir); err == nil {
			t.Fatalf("expected fail-closed error on corrupt 01-applying.json")
		}
		if !testPathExists(filepath.Join(targetDir, "openportfolio.sqlite")) || !testPathExists(filepath.Join(targetDir, "openportfolio.sqlite-wal")) {
			t.Fatalf("fail-closed violation: active DB/WAL deleted on corrupt marker")
		}
	})
}

// TestM42_RenameFsyncAndCleanupErrorHandling verifies clean rollback on Rename/Fsync errors
// and non-blocking CleanupPending on post-commit Cleanup errors (N-17).
func TestM42_RenameFsyncAndCleanupErrorHandling(t *testing.T) {
	ctx := context.Background()
	backupGenADir, expA := buildBackupGenerationA(t)

	t.Run("RenameErrorDuringSwapRollsBackToIntactGenB", func(t *testing.T) {
		targetDir := t.TempDir()
		expB := seedActiveGenerationBWithUncheckpointedWAL(t, targetDir, false)
		opts := testAuthorizedRestoreOpts(t, ctx, backupGenADir,
			filepath.Join(targetDir, "openportfolio.sqlite"),
			filepath.Join(targetDir, "receipts"),
			filepath.Join(targetDir, "config"),
		)
		opts.Hooks = &RestoreHooks{
			OnRename: func(src, dst string) error {
				if strings.HasSuffix(dst, string(filepath.Separator)+"receipts") && strings.Contains(src, string(filepath.Separator)+"new"+string(filepath.Separator)) {
					return errors.New("injected rename EIO on receipts swap")
				}
				return nil
			},
		}
		if _, err := RestoreFull(ctx, opts); err == nil {
			t.Fatalf("expected injected rename error")
		}
		assertGenerationFinancialIntegrity(t, targetDir, expB)
	})

	t.Run("FsyncErrorDuringSwapRollsBackToIntactGenB", func(t *testing.T) {
		targetDir := t.TempDir()
		expB := seedActiveGenerationBWithUncheckpointedWAL(t, targetDir, false)
		opts := testAuthorizedRestoreOpts(t, ctx, backupGenADir,
			filepath.Join(targetDir, "openportfolio.sqlite"),
			filepath.Join(targetDir, "receipts"),
			filepath.Join(targetDir, "config"),
		)
		inApply := false
		opts.Hooks = &RestoreHooks{
			AfterPublishTX: func() error {
				inApply = true
				return nil
			},
			OnSyncDir: func(dir string) error {
				if inApply {
					return fmt.Errorf("injected fsync EIO during swap on %s", dir)
				}
				return nil
			},
		}
		if _, err := RestoreFull(ctx, opts); err == nil {
			t.Fatalf("expected injected fsync error")
		}
		assertGenerationFinancialIntegrity(t, targetDir, expB)
	})

	t.Run("CleanupErrorAfterCommitReturnsCleanupPendingAndRecoversCleanly", func(t *testing.T) {
		targetDir := t.TempDir()
		_ = seedActiveGenerationBWithUncheckpointedWAL(t, targetDir, false)
		opts := testAuthorizedRestoreOpts(t, ctx, backupGenADir,
			filepath.Join(targetDir, "openportfolio.sqlite"),
			filepath.Join(targetDir, "receipts"),
			filepath.Join(targetDir, "config"),
		)
		opts.Hooks = &RestoreHooks{
			OnCleanup: func(p string) error {
				return errors.New("injected post-commit cleanup EBUSY")
			},
		}
		res, err := RestoreFullDetailed(ctx, opts)
		if err != nil {
			t.Fatalf("N-17: post-commit cleanup error must NOT fail committed restore, got: %v", err)
		}
		if !res.CleanupPending {
			t.Fatalf("expected CleanupPending=true on post-commit cleanup error")
		}
		action, recErr := RecoverInterruptedRestore(ctx, targetDir)
		if recErr != nil || action != "FINALIZED_COMMIT" {
			t.Fatalf("expected FINALIZED_COMMIT after post-commit cleanup error, got action=%q err=%v", action, recErr)
		}
		assertGenerationFinancialIntegrity(t, targetDir, expA)
	})
}

// TestM42_N04_BackupCompletenessRulesAndLegacyHandling verifies strict default (B-13),
// explicit opt-out AllowIncompleteReceipts=true, Manifest 2.1 tampering rejection, and complete backup.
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

	// 1. B-13: Default zero-value Options{} is STRICT and MUST fail closed with MISSING_ORIGINAL_RECEIPT!
	if _, err := CreateBackup(ctx, store, Options{
		BackupRootDir: backupRoot,
		ReceiptsDir:   receiptsDir,
	}); err == nil || !strings.Contains(err.Error(), "MISSING_ORIGINAL_RECEIPT") {
		t.Fatalf("B-13: expected default CreateBackup to fail with MISSING_ORIGINAL_RECEIPT, got: %v", err)
	}

	// 2. Explicit opt-out AllowIncompleteReceipts=true creates transparent incomplete 2.1 bundle!
	resIncomplete, err := CreateBackup(ctx, store, Options{
		BackupRootDir:           backupRoot,
		ReceiptsDir:             receiptsDir,
		AllowIncompleteReceipts: true,
	})
	if err != nil {
		t.Fatalf("CreateBackup opt-out failed: %v", err)
	}
	if resIncomplete.Manifest.BundleComplete || resIncomplete.Manifest.MissingReceiptCount != 1 || resIncomplete.Manifest.MissingReceiptDocuments[0] != "doc-n04-missing" {
		t.Fatalf("unexpected incomplete manifest: %+v", resIncomplete.Manifest)
	}
	manifestRaw, err := os.ReadFile(filepath.Join(resIncomplete.BackupDir, "manifest.json"))
	if err != nil || !strings.Contains(string(manifestRaw), `"bundleComplete": false`) {
		t.Fatalf("manifest.json must explicitly serialize \"bundleComplete\": false")
	}

	// 3. VerifyBackup accepts validly marked incomplete 2.1 bundle.
	vm, err := VerifyBackup(ctx, resIncomplete.BackupDir)
	if err != nil || vm.BundleComplete || vm.MissingReceiptCount != 1 {
		t.Fatalf("VerifyBackup must accept and preserve incomplete flags, got err=%v vm=%+v", err, vm)
	}

	// 4. Tampering manifest.json MUST FAIL VerifyBackup (caught by BOTH SHA256SUMS manifest hash AND SQLite cross-check!).
	tampered := strings.Replace(string(manifestRaw), `"bundleComplete": false`, `"bundleComplete": true`, 1)
	if err := os.WriteFile(filepath.Join(resIncomplete.BackupDir, "manifest.json"), []byte(tampered), 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyBackup(ctx, resIncomplete.BackupDir); err == nil {
		t.Fatalf("VerifyBackup accepted tampered manifest!")
	}

	// 5. Once missing receipt exists on disk, default STRICT CreateBackup succeeds with BundleComplete=true!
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
	if err != nil || !resComplete.Manifest.BundleComplete || resComplete.Manifest.MissingReceiptCount != 0 {
		t.Fatalf("expected complete backup with 0 missing receipts, got err=%v m=%+v", err, resComplete.Manifest)
	}
}
