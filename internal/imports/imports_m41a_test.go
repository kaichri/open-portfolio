package imports_test

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"dev.openportfolio/app/internal/account"
	"dev.openportfolio/app/internal/coinbase"
	"dev.openportfolio/app/internal/costbasis"
	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/domain"
	"dev.openportfolio/app/internal/imports"
	"dev.openportfolio/app/internal/ledger"
)

func setupM41aImportEnv(t *testing.T, ext imports.PdfTextExtractor) (*db.Store, *account.Service, *ledger.Service, *costbasis.Service, *imports.Service, account.Account, account.Account) {
	t.Helper()
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "m41a-imports.sqlite"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	accSvc := account.NewService(store)
	ledSvc := ledger.NewService(store)
	cbSvc := costbasis.NewService(store)
	impSvc := imports.NewService(store, accSvc, ledSvc, ext)

	depot, err := accSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Depot", Provider: account.ProviderFlatex, AccountType: account.AccountTypeDepot, Currency: "EUR", CollateralEligible: true,
	})
	if err != nil {
		t.Fatalf("create depot: %v", err)
	}
	cash, err := accSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Cash", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCash, Currency: "EUR", CollateralEligible: true,
	})
	if err != nil {
		t.Fatalf("create cash: %v", err)
	}
	return store, accSvc, ledSvc, cbSvc, impSvc, depot, cash
}

// K03 & K26 / R3: Two independent READY previews of the same file without external ID must commit
// at most ONCE (both serially and concurrently via start barrier).
func TestK03K26R3ImportTOCTOUSerialAndParallel(t *testing.T) {
	ctx := context.Background()
	const csvHeader = "format_marker;external_id;trade_date;value_date;event_type;isin;instrument_name;asset_class;quantity;unit_price;trade_currency;fx_rate_quote_per_eur;gross_amount;fee_amount;tax_amount;net_cash_amount;cash_currency\n"
	csvNoRef := []byte(csvHeader + "PARQET_SYNTHETIC_EXAMPLE_V0;;2025-01-02;2025-01-04;BUY;DE000TEST001;Test;ETF;3;40;EUR;;120;2;0;-122;EUR\n")

	t.Run("serial_two_ready_previews_no_ref", func(t *testing.T) {
		store, _, ledSvc, cbSvc, impSvc, depot, cash := setupM41aImportEnv(t, nil)
		b1, err := impSvc.CreatePreviewBatch(ctx, imports.CreateBatchInput{
			SourceType: imports.SourceParqetSyntheticExample, TargetAccountID: depot.ID, CashAccountID: cash.ID,
			Files: []imports.UploadedFile{{Filename: "p1.csv", ContentType: "text/csv", Content: csvNoRef}},
		})
		if err != nil || b1.Totals.ReadyCount != 1 {
			t.Fatalf("b1 preview err=%v totals=%+v", err, b1.Totals)
		}
		b2, err := impSvc.CreatePreviewBatch(ctx, imports.CreateBatchInput{
			SourceType: imports.SourceParqetSyntheticExample, TargetAccountID: depot.ID, CashAccountID: cash.ID,
			Files: []imports.UploadedFile{{Filename: "p1.csv", ContentType: "text/csv", Content: csvNoRef}},
		})
		if err != nil || b2.Totals.ReadyCount != 1 {
			t.Fatalf("b2 preview err=%v totals=%+v", err, b2.Totals)
		}

		res1, err := impSvc.CommitBatch(ctx, b1.ID, imports.CommitInput{ExpectedVersion: 0}, "key0")
		if err != nil || len(res1.CommittedEventIDs) != 1 {
			t.Fatalf("commit b1 failed: err=%v res=%+v", err, res1)
		}
		// Second independent commit MUST NOT double-book!
		res2, err2 := impSvc.CommitBatch(ctx, b2.ID, imports.CommitInput{ExpectedVersion: 0}, "key1")
		if err2 == nil && len(res2.CommittedEventIDs) > 0 {
			t.Fatalf("K03 FAIL (R3 serial): second independent preview committed %d duplicate event(s)!", len(res2.CommittedEventIDs))
		}

		var evCount int
		_ = store.ReadDB().QueryRow("SELECT COUNT(*) FROM ledger_events WHERE status='POSTED'").Scan(&evCount)
		if evCount != 1 {
			t.Fatalf("K03 FAIL (R3 serial): expected 1 posted event, got %d", evCount)
		}
		pos, _ := cbSvc.ListPositions(ctx, depot.ID)
		bal, _ := ledSvc.GetAccountBalance(ctx, cash.ID)
		if len(pos) != 1 || pos[0].CostBasisEUR != "122.00" || bal.CashByCcy["EUR"] != "-122.00" {
			t.Fatalf("K03 FAIL (R3 serial): unexpected balances pos=%+v cash=%+v", pos, bal.CashByCcy)
		}
	})

	t.Run("parallel_barrier_two_ready_previews_no_ref", func(t *testing.T) {
		store, _, _, _, impSvc, depot, cash := setupM41aImportEnv(t, nil)
		b1, _ := impSvc.CreatePreviewBatch(ctx, imports.CreateBatchInput{
			SourceType: imports.SourceParqetSyntheticExample, TargetAccountID: depot.ID, CashAccountID: cash.ID,
			Files: []imports.UploadedFile{{Filename: "p1.csv", ContentType: "text/csv", Content: csvNoRef}},
		})
		b2, _ := impSvc.CreatePreviewBatch(ctx, imports.CreateBatchInput{
			SourceType: imports.SourceParqetSyntheticExample, TargetAccountID: depot.ID, CashAccountID: cash.ID,
			Files: []imports.UploadedFile{{Filename: "p1.csv", ContentType: "text/csv", Content: csvNoRef}},
		})

		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_, _ = impSvc.CommitBatch(ctx, b1.ID, imports.CommitInput{ExpectedVersion: 0}, "par-key-0")
		}()
		go func() {
			defer wg.Done()
			<-start
			_, _ = impSvc.CommitBatch(ctx, b2.ID, imports.CommitInput{ExpectedVersion: 0}, "par-key-1")
		}()
		close(start)
		wg.Wait()

		var evCount int
		_ = store.ReadDB().QueryRow("SELECT COUNT(*) FROM ledger_events WHERE status='POSTED'").Scan(&evCount)
		if evCount != 1 {
			t.Fatalf("K03 FAIL (R3 parallel): expected 1 posted event under concurrent commits, got %d", evCount)
		}
	})

	t.Run("K26_countercheck_same_external_ref_returns_domain_error", func(t *testing.T) {
		_, _, _, _, impSvc, depot, cash := setupM41aImportEnv(t, nil)
		csvWithRef := []byte(csvHeader + "PARQET_SYNTHETIC_EXAMPLE_V0;REF-X;2025-01-02;2025-01-04;BUY;DE000TEST001;Test;ETF;3;40;EUR;;120;2;0;-122;EUR\n")
		b1, _ := impSvc.CreatePreviewBatch(ctx, imports.CreateBatchInput{
			SourceType: imports.SourceParqetSyntheticExample, TargetAccountID: depot.ID, CashAccountID: cash.ID,
			Files: []imports.UploadedFile{{Filename: "r1.csv", ContentType: "text/csv", Content: csvWithRef}},
		})
		b2, _ := impSvc.CreatePreviewBatch(ctx, imports.CreateBatchInput{
			SourceType: imports.SourceParqetSyntheticExample, TargetAccountID: depot.ID, CashAccountID: cash.ID,
			Files: []imports.UploadedFile{{Filename: "r2.csv", ContentType: "text/csv", Content: append(csvWithRef, '\n')}},
		})
		if _, err := impSvc.CommitBatch(ctx, b1.ID, imports.CommitInput{ExpectedVersion: 0}, "ref-k0"); err != nil {
			t.Fatalf("b1 commit failed: %v", err)
		}
		_, err := impSvc.CommitBatch(ctx, b2.ID, imports.CommitInput{ExpectedVersion: 0}, "ref-k1")
		de, ok := domain.AsDomainError(err)
		if !ok || de.Code != "DUPLICATE_EXTERNAL_REFERENCE" {
			t.Fatalf("K26 FAIL: expected DUPLICATE_EXTERNAL_REFERENCE domain error, got %v", err)
		}
	})
}

// K25: Global cutover policy (target_account_id = NULL) must apply, and BACKUP checklist must be ACTION_REQUIRED without verified backup.
func TestK25GlobalCutoverPolicyAndBackupChecklist(t *testing.T) {
	ctx := context.Background()
	_, _, _, _, impSvc, depot, cash := setupM41aImportEnv(t, nil)

	// Upsert global cutover policy (TargetAccountID = nil)
	if _, err := impSvc.UpsertCutoverPolicy(ctx, imports.UpsertCutoverPolicyInput{
		PolicyKey:        "PARQET_GLOBAL_FLATEX",
		HistoricalSource: imports.SourceParqetSyntheticExample,
		PrimarySource:    imports.SourceFlatexPDF,
		TargetAccountID:  nil,
		CutoverDate:      "2025-01-01",
	}); err != nil {
		t.Fatalf("UpsertCutoverPolicy: %v", err)
	}

	const csvHeader = "format_marker;external_id;trade_date;value_date;event_type;isin;instrument_name;asset_class;quantity;unit_price;trade_currency;fx_rate_quote_per_eur;gross_amount;fee_amount;tax_amount;net_cash_amount;cash_currency\n"
	csvAfter := []byte(csvHeader + "PARQET_SYNTHETIC_EXAMPLE_V0;AFTER-1;2025-02-01;2025-02-03;BUY;DE000TEST001;Test;ETF;3;40;EUR;;120;2;0;-122;EUR\n")
	b, err := impSvc.CreatePreviewBatch(ctx, imports.CreateBatchInput{
		SourceType: imports.SourceParqetSyntheticExample, TargetAccountID: depot.ID, CashAccountID: cash.ID,
		Files: []imports.UploadedFile{{Filename: "after.csv", ContentType: "text/csv", Content: csvAfter}},
	})
	if err != nil {
		t.Fatalf("CreatePreviewBatch: %v", err)
	}
	if b.Totals.ConflictCount != 1 {
		t.Fatalf("K25 FAIL: global cutover policy (target_account_id=NULL) did not flag 2025-02-01 (> 2025-01-01) as CONFLICT_REVIEW; totals=%+v", b.Totals)
	}

	// Migration plan without any verified backup must NOT claim BACKUP=READY
	plan, err := impSvc.GetMigrationPlan(ctx)
	if err != nil {
		t.Fatalf("GetMigrationPlan: %v", err)
	}
	for _, item := range plan.Checklist {
		if item.ID == "BACKUP" && item.Status == "READY" {
			t.Fatalf("K25 FAIL: migration checklist reported BACKUP=READY without any verified backup")
		}
	}
}

// K31: Strict adapter validation (Parqet CSV & Coinbase CSV).
func TestK31StrictAdapterValidation(t *testing.T) {
	const csvHeader = "format_marker;external_id;trade_date;value_date;event_type;isin;instrument_name;asset_class;quantity;unit_price;trade_currency;fx_rate_quote_per_eur;gross_amount;fee_amount;tax_amount;net_cash_amount;cash_currency\n"

	badRows := []struct {
		name string
		row  string
	}{
		{"invalid_date", "PARQET_SYNTHETIC_EXAMPLE_V0;E1;2025-02-31;2025-03-02;BUY;DE000TEST001;Test;ETF;3;40;EUR;;120;2;0;-122;EUR\n"},
		{"unknown_event_type", "PARQET_SYNTHETIC_EXAMPLE_V0;E2;2025-01-02;2025-01-04;BOGUS;DE000TEST001;Test;ETF;3;40;EUR;;120;2;0;-122;EUR\n"},
		{"malformed_fee", "PARQET_SYNTHETIC_EXAMPLE_V0;E3;2025-01-02;2025-01-04;BUY;DE000TEST001;Test;ETF;3;40;EUR;;120;abc;0;-122;EUR\n"},
		{"settlement_mismatch", "PARQET_SYNTHETIC_EXAMPLE_V0;E4;2025-01-02;2025-01-04;BUY;DE000TEST001;Test;ETF;3;40;EUR;;120;2;0;-999;EUR\n"},
		{"missing_fx_foreign_trade", "PARQET_SYNTHETIC_EXAMPLE_V0;E5;2025-01-02;2025-01-04;BUY;US000TEST001;US;EQUITY;3;40;USD;;120;2;0;-122;EUR\n"},
	}
	for _, tc := range badRows {
		recs, _, _ := imports.ParseParqetSyntheticCSV([]byte(csvHeader+tc.row), tc.name+".csv")
		if len(recs) == 0 || recs[0].ItemStatus == "READY" {
			t.Errorf("K31 FAIL (%s): malformed Parqet row became READY (%+v)", tc.name, recs)
		}
	}

	// Coinbase CSV: cancelled status must NOT become TxStatusCompleted, and malformed fee must error!
	cbCancelled := []byte("Timestamp,Transaction Type,Asset,Quantity Transacted,Spot Price at Transaction,Subtotal,Total (inclusive of fees and/or spread),Fees and/or Spread,Status,Notes\n" +
		"2025-01-05T10:00:00Z,Buy,ETH,1,800,800,804,4,cancelled,Cancelled order\n")
	txs, err := coinbase.ParseCoinbaseCSV(cbCancelled, "cancelled.csv")
	if err == nil && len(txs) > 0 && txs[0].Status == coinbase.TxStatusCompleted {
		t.Errorf("K31 FAIL (R12): Coinbase CSV row with status=cancelled was parsed as COMPLETED!")
	}

	cbBadFee := []byte("Timestamp,Transaction Type,Asset,Quantity Transacted,Spot Price at Transaction,Subtotal,Total (inclusive of fees and/or spread),Fees and/or Spread,Status,Notes\n" +
		"2025-01-05T10:00:00Z,Buy,ETH,1,800,800,804,notanumber,completed,Bad fee\n")
	if _, err := coinbase.ParseCoinbaseCSV(cbBadFee, "badfee.csv"); err == nil {
		t.Errorf("K31 FAIL: Coinbase CSV row with malformed fee 'notanumber' silently defaulted to 0 instead of failing")
	}
}

type blockingPdfExtractor struct {
	entered chan struct{}
	release chan struct{}
}

func (b *blockingPdfExtractor) BackendName() string { return "blocking-test-extractor" }
func (b *blockingPdfExtractor) ExtractText(ctx context.Context, _ []byte) (string, error) {
	close(b.entered)
	select {
	case <-b.release:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	return "FLATEX-AT-SYNTHETIC-V1\nWERTPAPIERABRECHNUNG KAUF\nBelegnummer: FLX-BAR-1\nHandelstag: 2025-01-10\nValutatag: 2025-01-12\nISIN: DE000TEST001\nBezeichnung: Test\nAssetklasse: ETF\nMenge: 1\nKurs: 100,00\nHandelswaehrung: EUR\nKurswert: 100,00\nProvision: 2,00\nEndbetrag: -102,00\nAbrechnungswaehrung: EUR\n", nil
}

// K40 / R18: Slow PDF extraction MUST run outside the SQLite single-writer lock so concurrent writes complete immediately.
func TestK40R18PDFExtractionDoesNotBlockConcurrentWriter(t *testing.T) {
	ctx := context.Background()
	ext := &blockingPdfExtractor{
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	_, _, ledSvc, _, impSvc, depot, cash := setupM41aImportEnv(t, ext)

	previewDone := make(chan error, 1)
	go func() {
		_, err := impSvc.CreatePreviewBatch(ctx, imports.CreateBatchInput{
			SourceType: imports.SourceFlatexPDF, TargetAccountID: depot.ID, CashAccountID: cash.ID,
			Files: []imports.UploadedFile{{Filename: "slow.pdf", ContentType: "application/pdf", Content: []byte("%PDF-1.4 dummy")}},
		})
		previewDone <- err
	}()

	// Wait until PDF extractor is actively blocked at barrier
	<-ext.entered

	// A concurrent deposit MUST complete BEFORE we release the PDF extractor barrier!
	depositDone := make(chan error, 1)
	go func() {
		_, _, err := ledSvc.PostEvent(ctx, ledger.PostEventInput{
			EventType: ledger.EventDeposit, TradeDate: "2025-01-10", PrimaryAccountID: cash.ID, SourceType: "MANUAL",
			Legs: []ledger.LegInput{{AccountID: cash.ID, LegRole: ledger.LegCash, Amount: "500.00", Currency: "EUR"}},
		}, "")
		depositDone <- err
	}()

	select {
	case err := <-depositDone:
		if err != nil {
			close(ext.release)
			t.Fatalf("concurrent deposit failed: %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		close(ext.release)
		<-previewDone
		t.Fatalf("K40 FAIL (R18): concurrent deposit blocked >500ms while slow PDF extraction held SQLite single-writer lock")
	}
	close(ext.release)
	if err := <-previewDone; err != nil {
		t.Fatalf("preview failed after release: %v", err)
	}
}

// K03 + K25 extended: cutover policy change between preview and commit MUST reject stale preview;
// two distinct rows in the same document on the same day MUST both commit; replay after lost response returns identical result.
func TestK03K25CommitRevalidationPolicyChangeAndDistinctRows(t *testing.T) {
	ctx := context.Background()

	const csvHeader = "format_marker;external_id;trade_date;value_date;event_type;isin;instrument_name;asset_class;quantity;unit_price;trade_currency;fx_rate_quote_per_eur;gross_amount;fee_amount;tax_amount;net_cash_amount;cash_currency\n"

	t.Run("policy_changed_after_preview_rejects_commit", func(t *testing.T) {
		store, _, _, _, impSvc, depot, cash := setupM41aImportEnv(t, nil)
		csvData := []byte(csvHeader + "PARQET_SYNTHETIC_EXAMPLE_V0;PQ-POL-1;2025-05-10;2025-05-12;BUY;DE000TEST001;Test;ETF;2;50;EUR;;100;1;0;-101;EUR\n")
		b, err := impSvc.CreatePreviewBatch(ctx, imports.CreateBatchInput{
			SourceType: imports.SourceParqetSyntheticExample, TargetAccountID: depot.ID, CashAccountID: cash.ID,
			Files: []imports.UploadedFile{{Filename: "p-pol.csv", ContentType: "text/csv", Content: csvData}},
		})
		if err != nil || b.Totals.ReadyCount != 1 {
			t.Fatalf("preview err=%v totals=%+v", err, b.Totals)
		}
		// Now add a cutover policy that makes 2025-05-10 >= cutoverDate (2025-01-01) -> stale preview!
		if _, err := impSvc.UpsertCutoverPolicy(ctx, imports.UpsertCutoverPolicyInput{
			PolicyKey: "PARQET_TO_FLATEX_GLOBAL", HistoricalSource: imports.SourceParqetSyntheticExample,
			PrimarySource: imports.SourceFlatexPDF, CutoverDate: "2025-01-01",
		}); err != nil {
			t.Fatalf("upsert policy: %v", err)
		}
		if _, err := impSvc.CommitBatch(ctx, b.ID, imports.CommitInput{ExpectedVersion: 0}, "pol-key-1"); err == nil {
			t.Fatalf("K03/K25 FAIL: commit succeeded even though cutover policy changed after preview")
		}
		var evCount int
		_ = store.ReadDB().QueryRow("SELECT COUNT(*) FROM ledger_events").Scan(&evCount)
		if evCount != 0 {
			t.Fatalf("expected 0 committed events after stale-policy rejection, got %d", evCount)
		}
	})

	t.Run("two_distinct_rows_same_day_same_file_and_idempotent_replay", func(t *testing.T) {
		store, _, _, _, impSvc, depot, cash := setupM41aImportEnv(t, nil)
		csvData := []byte(csvHeader +
			"PARQET_SYNTHETIC_EXAMPLE_V0;PQ-D1;2025-02-01;2025-02-03;BUY;DE000TEST001;Test;ETF;2;50;EUR;;100;1;0;-101;EUR\n" +
			"PARQET_SYNTHETIC_EXAMPLE_V0;PQ-D2;2025-02-01;2025-02-03;BUY;DE000TEST001;Test;ETF;3;51;EUR;;153;1;0;-154;EUR\n")
		b, err := impSvc.CreatePreviewBatch(ctx, imports.CreateBatchInput{
			SourceType: imports.SourceParqetSyntheticExample, TargetAccountID: depot.ID, CashAccountID: cash.ID,
			Files: []imports.UploadedFile{{Filename: "p-two.csv", ContentType: "text/csv", Content: csvData}},
		})
		if err != nil || b.Totals.ReadyCount != 2 {
			t.Fatalf("preview err=%v totals=%+v", err, b.Totals)
		}
		res1, err := impSvc.CommitBatch(ctx, b.ID, imports.CommitInput{ExpectedVersion: 0}, "two-key-1")
		if err != nil || len(res1.CommittedEventIDs) != 2 {
			t.Fatalf("commit 1 failed: err=%v res=%+v", err, res1)
		}
		// Replay after lost response with same key MUST return identical event IDs without re-booking
		res2, err := impSvc.CommitBatch(ctx, b.ID, imports.CommitInput{ExpectedVersion: 0}, "two-key-1")
		if err != nil || len(res2.CommittedEventIDs) != 2 || res2.CommittedEventIDs[0] != res1.CommittedEventIDs[0] {
			t.Fatalf("idempotent commit replay failed: err=%v res2=%+v", err, res2)
		}
		var evCount int
		_ = store.ReadDB().QueryRow("SELECT COUNT(*) FROM ledger_events WHERE status='POSTED'").Scan(&evCount)
		if evCount != 2 {
			t.Fatalf("expected exactly 2 posted events, got %d", evCount)
		}
	})
}
