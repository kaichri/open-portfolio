package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"dev.openportfolio/app/internal/account"
	"dev.openportfolio/app/internal/api"
	"dev.openportfolio/app/internal/backup"
	"dev.openportfolio/app/internal/costbasis"
	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/domain"
	"dev.openportfolio/app/internal/imports"
	"dev.openportfolio/app/internal/ledger"
)

func openTestEnv(t *testing.T, authToken string) (*db.Store, *api.Server, *httptest.Server, string) {
	t.Helper()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "openportfolio.sqlite")
	store, err := db.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("open sqlite store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	srv, err := api.NewServer(store, api.Config{
		Environment: "development",
		AuthToken:   authToken,
		BackupDir:   filepath.Join(dir, "backups"),
		ReceiptsDir: filepath.Join(dir, "receipts"),
		Timezone:    "Europe/Vienna",
	}, imports.NewAutoPdfExtractor())
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return store, srv, ts, dir
}

func TestSQLitePragmasAndMigrationIntegrity(t *testing.T) {
	store, _, _, _ := openTestEnv(t, "")
	ctx := context.Background()

	var jm string
	if err := store.WriteDB().QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&jm); err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(jm, "wal") {
		t.Fatalf("expected WAL journal_mode, got %s", jm)
	}

	var fk, syncMode, busy int
	if err := store.WriteDB().QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fk); err != nil || fk != 1 {
		t.Fatalf("expected write foreign_keys=1, got %d (%v)", fk, err)
	}
	if err := store.WriteDB().QueryRowContext(ctx, "PRAGMA synchronous").Scan(&syncMode); err != nil || syncMode != 2 {
		t.Fatalf("expected write synchronous=FULL(2), got %d (%v)", syncMode, err)
	}
	if err := store.WriteDB().QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busy); err != nil || busy < 5000 {
		t.Fatalf("expected write busy_timeout>=5000, got %d (%v)", busy, err)
	}

	// Verify read pool also enforces foreign_keys=1 and busy_timeout on fresh connections.
	var rfk, rbusy int
	if err := store.ReadDB().QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&rfk); err != nil || rfk != 1 {
		t.Fatalf("expected read foreign_keys=1, got %d (%v)", rfk, err)
	}
	if err := store.ReadDB().QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&rbusy); err != nil || rbusy < 5000 {
		t.Fatalf("expected read busy_timeout>=5000, got %d (%v)", rbusy, err)
	}

	// Verify reopening runs migrations idempotently with checksum check.
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("idempotent migrate failed: %v", err)
	}
}

func TestAllM0GoldenCasesEndToEnd(t *testing.T) {
	// Cross-check golden cases JSON exists and has all 10 cases.
	rawGC, err := os.ReadFile(filepath.Join("..", "..", "docs", "contracts", "m0-golden-cases.json"))
	if err != nil {
		t.Fatalf("read m0-golden-cases.json: %v", err)
	}
	var gcDoc struct {
		Cases []struct {
			ID string `json:"id"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(rawGC, &gcDoc); err != nil {
		t.Fatalf("unmarshal golden cases: %v", err)
	}
	if len(gcDoc.Cases) != 10 {
		t.Fatalf("expected 10 golden cases in m0-golden-cases.json, got %d", len(gcDoc.Cases))
	}

	store, _, _, _ := openTestEnv(t, "")
	ctx := context.Background()
	acctSvc := account.NewService(store)
	ledgerSvc := ledger.NewService(store)
	cbSvc := costbasis.NewService(store)
	impSvc := imports.NewService(store, acctSvc, ledgerSvc, imports.NewAutoPdfExtractor())

	// Create Flatex & Coinbase accounts (synthetic only).
	flatexDepot, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Depot Synthetisch", Provider: account.ProviderFlatex, AccountType: account.AccountTypeDepot, Currency: "EUR", CollateralEligible: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	flatexCash, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Cash Synthetisch", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCash, Currency: "EUR", CollateralEligible: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	flatexCredit, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Wertpapierkredit Synthetisch", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCreditFacility, Currency: "EUR", CollateralEligible: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	coinbaseCrypto, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Coinbase Crypto Synthetisch", Provider: account.ProviderCoinbase, AccountType: account.AccountTypeCrypto, Currency: "EUR", CollateralEligible: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	coinbaseCash, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Coinbase EUR Cash Synthetisch", Provider: account.ProviderCoinbase, AccountType: account.AccountTypeCash, Currency: "EUR", CollateralEligible: false,
	})
	if err != nil {
		t.Fatal(err)
	}

	// --- GC-01: Flatex EUR ETF Buy ---
	gc01PDF := imports.BuildSyntheticPDF([]string{
		"FLATEX-AT-SYNTHETIC-V1",
		"WERTPAPIERABRECHNUNG KAUF",
		"Belegnummer: FLX-SYN-2026-0001",
		"Handelstag: 2026-01-15",
		"Valutatag: 2026-01-17",
		"ISIN: IE00B4L5Y983",
		"Bezeichnung: Synthetic World UCITS ETF",
		"Assetklasse: ETF",
		"Menge: 10",
		"Kurs: 100,00",
		"Handelswaehrung: EUR",
		"Kurswert: 1.000,00",
		"Provision: 5,90",
		"Fremdspesen: 0,00",
		"Steuer: 0,00",
		"Endbetrag: -1.005,90",
		"Abrechnungswaehrung: EUR",
	})

	batch1, err := impSvc.CreatePreviewBatch(ctx, imports.CreateBatchInput{
		SourceType:      imports.SourceFlatexPDF,
		TargetAccountID: flatexDepot.ID,
		CashAccountID:   flatexCash.ID,
		Files:           []imports.UploadedFile{{Filename: "gc01-buy.pdf", ContentType: "application/pdf", Content: gc01PDF}},
	})
	if err != nil {
		t.Fatalf("GC-01 preview failed: %v", err)
	}
	if batch1.Totals.ReadyCount != 1 || batch1.Totals.NetCashReadyEUR != "-1005.90" {
		t.Fatalf("GC-01 preview mismatch: %+v", batch1.Totals)
	}
	// Verify preview did NOT mutate ledger.
	if acts, _ := ledgerSvc.ListActivities(ctx, flatexDepot.ID, 10); len(acts) != 0 {
		t.Fatalf("preview must not mutate ledger, found %d activities", len(acts))
	}

	commit1, err := impSvc.CommitBatch(ctx, batch1.ID, imports.CommitInput{ExpectedVersion: batch1.Version}, "idem-gc01-1")
	if err != nil {
		t.Fatalf("GC-01 commit failed: %v", err)
	}
	if len(commit1.CommittedEventIDs) != 1 {
		t.Fatalf("expected 1 committed event, got %d", len(commit1.CommittedEventIDs))
	}
	gc01EventID := commit1.CommittedEventIDs[0]

	positions, err := cbSvc.ListPositions(ctx, flatexDepot.ID)
	if err != nil || len(positions) != 1 {
		t.Fatalf("GC-01 expected 1 position, got %d (%v)", len(positions), err)
	}
	if positions[0].Quantity != "10.000000000000" || positions[0].CostBasisEUR != "1005.90" || positions[0].AverageUnitCost != "100.59000000" {
		t.Fatalf("GC-01 FIFO mismatch: %+v", positions[0])
	}

	// --- GC-02: Flatex Partial Sell (4 @ 120.00, fee 5.90, net 474.10) ---
	gc02PDF := imports.BuildSyntheticPDF([]string{
		"FLATEX-AT-SYNTHETIC-V1",
		"WERTPAPIERABRECHNUNG VERKAUF",
		"Belegnummer: FLX-SYN-2026-0002",
		"Handelstag: 2026-03-10",
		"Valutatag: 2026-03-12",
		"ISIN: IE00B4L5Y983",
		"Bezeichnung: Synthetic World UCITS ETF",
		"Assetklasse: ETF",
		"Menge: 4",
		"Kurs: 120,00",
		"Handelswaehrung: EUR",
		"Kurswert: 480,00",
		"Provision: 5,90",
		"Fremdspesen: 0,00",
		"Steuer: 0,00",
		"Endbetrag: 474,10",
		"Abrechnungswaehrung: EUR",
	})
	batch2, err := impSvc.CreatePreviewBatch(ctx, imports.CreateBatchInput{
		SourceType:      imports.SourceFlatexPDF,
		TargetAccountID: flatexDepot.ID,
		CashAccountID:   flatexCash.ID,
		Files:           []imports.UploadedFile{{Filename: "gc02-sell.pdf", ContentType: "application/pdf", Content: gc02PDF}},
	})
	if err != nil {
		t.Fatalf("GC-02 preview failed: %v", err)
	}
	if _, err := impSvc.CommitBatch(ctx, batch2.ID, imports.CommitInput{ExpectedVersion: batch2.Version}, "idem-gc02-1"); err != nil {
		t.Fatalf("GC-02 commit failed: %v", err)
	}
	positions, _ = cbSvc.ListPositions(ctx, flatexDepot.ID)
	if positions[0].Quantity != "6.000000000000" || positions[0].CostBasisEUR != "603.54" || positions[0].RealizedPnLEUR != "71.74" {
		t.Fatalf("GC-02 FIFO partial sell mismatch: %+v", positions[0])
	}

	// --- GC-03: Flatex USD Dividend with FX, Quellensteuer, KESt ---
	gc03PDF := imports.BuildSyntheticPDF([]string{
		"FLATEX-AT-SYNTHETIC-V1",
		"ERTRAGSMITTEILUNG DIVIDENDE",
		"Belegnummer: FLX-SYN-2026-0003",
		"Ex-Tag: 2026-04-02",
		"Zahltag: 2026-04-04",
		"ISIN: US0000000001",
		"Bezeichnung: Synthetic US Corp",
		"Assetklasse: EQUITY",
		"Bruttobetrag: 110,00",
		"Originalwaehrung: USD",
		"Devisenkurs: 1,1000",
		"Quellensteuer: 15,00",
		"KESt: 12,50",
		"Gebuehren: 0,00",
		"Endbetrag: 72,50",
		"Abrechnungswaehrung: EUR",
	})
	batch3, err := impSvc.CreatePreviewBatch(ctx, imports.CreateBatchInput{
		SourceType:      imports.SourceFlatexPDF,
		TargetAccountID: flatexDepot.ID,
		CashAccountID:   flatexCash.ID,
		Files:           []imports.UploadedFile{{Filename: "gc03-div.pdf", ContentType: "application/pdf", Content: gc03PDF}},
	})
	if err != nil {
		t.Fatalf("GC-03 preview failed: %v", err)
	}
	if _, err := impSvc.CommitBatch(ctx, batch3.ID, imports.CommitInput{ExpectedVersion: batch3.Version}, "idem-gc03-1"); err != nil {
		t.Fatalf("GC-03 commit failed: %v", err)
	}

	// --- GC-05: Fees & Taxes reconciliation without double counting ---
	costs, err := ledgerSvc.GetCostSummary(ctx, flatexDepot.ID)
	if err != nil {
		t.Fatal(err)
	}
	if costs.TotalFeesEUR != "11.80" || costs.TotalTaxesEUR != "27.50" || costs.NetCashEUR != "-459.30" {
		t.Fatalf("GC-05 cost reconciliation mismatch: %+v", costs)
	}

	// --- GC-04a: Re-uploading identical PDF -> DUPLICATE_EXACT (DUPLICATE_FILE_HASH), 0 new events ---
	batch4a, err := impSvc.CreatePreviewBatch(ctx, imports.CreateBatchInput{
		SourceType:      imports.SourceFlatexPDF,
		TargetAccountID: flatexDepot.ID,
		CashAccountID:   flatexCash.ID,
		Files:           []imports.UploadedFile{{Filename: "gc01-reupload.pdf", ContentType: "application/pdf", Content: gc01PDF}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if batch4a.Totals.DuplicateCount != 1 || batch4a.Totals.ReadyCount != 0 {
		t.Fatalf("GC-04a expected DUPLICATE_EXACT, got %+v", batch4a.Totals)
	}
	res4a, err := impSvc.CommitBatch(ctx, batch4a.ID, imports.CommitInput{ExpectedVersion: batch4a.Version}, "idem-gc04a")
	if err != nil || len(res4a.CommittedEventIDs) != 0 {
		t.Fatalf("GC-04a expected 0 new events, got %+v (%v)", res4a, err)
	}

	// --- GC-04b: Different bytes, same Belegnummer -> DUPLICATE_EXACT (DUPLICATE_EXTERNAL_REFERENCE) ---
	gc01AltBytesPDF := imports.BuildSyntheticPDF([]string{
		"FLATEX-AT-SYNTHETIC-V1",
		"WERTPAPIERABRECHNUNG KAUF",
		"Duplikat-Kopie: Hinweis",
		"Belegnummer: FLX-SYN-2026-0001",
		"Handelstag: 2026-01-15",
		"Valutatag: 2026-01-17",
		"ISIN: IE00B4L5Y983",
		"Bezeichnung: Synthetic World UCITS ETF",
		"Assetklasse: ETF",
		"Menge: 10",
		"Kurs: 100,00",
		"Handelswaehrung: EUR",
		"Kurswert: 1.000,00",
		"Provision: 5,90",
		"Fremdspesen: 0,00",
		"Steuer: 0,00",
		"Endbetrag: -1.005,90",
		"Abrechnungswaehrung: EUR",
	})
	batch4b, err := impSvc.CreatePreviewBatch(ctx, imports.CreateBatchInput{
		SourceType:      imports.SourceFlatexPDF,
		TargetAccountID: flatexDepot.ID,
		CashAccountID:   flatexCash.ID,
		Files:           []imports.UploadedFile{{Filename: "gc01-alt.pdf", ContentType: "application/pdf", Content: gc01AltBytesPDF}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if batch4b.Totals.DuplicateCount != 1 || *batch4b.Items[0].ReasonCode != "DUPLICATE_EXTERNAL_REFERENCE" {
		t.Fatalf("GC-04b expected DUPLICATE_EXTERNAL_REFERENCE, got %+v", batch4b.Items[0])
	}

	// --- GC-04c: Cross-source overlap (Parqet synthetic historical CSV vs Flatex PDF) + Cutover ---
	parqetCSV := strings.Join([]string{
		"format_marker;external_id;trade_date;value_date;event_type;isin;instrument_name;asset_class;quantity;unit_price;trade_currency;fx_rate_quote_per_eur;gross_amount;fee_amount;tax_amount;net_cash_amount;cash_currency",
		"PARQET_SYNTHETIC_EXAMPLE_V0;PQ-SYN-999;2026-01-15;2026-01-17;BUY;IE00B4L5Y983;Synthetic World UCITS ETF;ETF;10;100.00;EUR;;1000.00;5.90;0.00;-1005.90;EUR",
		"PARQET_SYNTHETIC_EXAMPLE_V0;PQ-SYN-AFTER;2026-05-01;2026-05-03;BUY;IE00B4L5Y983;Synthetic World UCITS ETF;ETF;1;110.00;EUR;;110.00;0.00;0.00;-110.00;EUR",
	}, "\n")
	cutover := "2026-04-30"
	batch4c, err := impSvc.CreatePreviewBatch(ctx, imports.CreateBatchInput{
		SourceType:      imports.SourceParqetSyntheticExample,
		TargetAccountID: flatexDepot.ID,
		CashAccountID:   flatexCash.ID,
		CutoverDate:     &cutover,
		Files:           []imports.UploadedFile{{Filename: "parqet-synthetic.csv", ContentType: "text/csv", Content: []byte(parqetCSV)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if batch4c.Totals.ConflictCount != 2 {
		t.Fatalf("GC-04c expected 2 conflicts (overlap + after-cutover), got %+v", batch4c.Totals)
	}
	// Committing without explicit conflict resolution MUST fail with 422 UNRESOLVED_CONFLICTS.
	if _, err := impSvc.CommitBatch(ctx, batch4c.ID, imports.CommitInput{ExpectedVersion: batch4c.Version}, "idem-gc04c-fail"); err == nil {
		t.Fatal("GC-04c expected UNRESOLVED_CONFLICTS error")
	}
	// Resolving both as SKIP_AS_DUPLICATE commits cleanly with 0 new ledger events.
	res4c, err := impSvc.CommitBatch(ctx, batch4c.ID, imports.CommitInput{
		ExpectedVersion: batch4c.Version,
		Resolutions: map[string]string{
			batch4c.Items[0].ID: "SKIP_AS_DUPLICATE",
			batch4c.Items[1].ID: "SKIP_AS_DUPLICATE",
		},
	}, "idem-gc04c-skip")
	if err != nil || len(res4c.CommittedEventIDs) != 0 || len(res4c.SkippedItemIDs) != 2 {
		t.Fatalf("GC-04c skip resolution failed: %+v (%v)", res4c, err)
	}

	// --- GC-09: Foreign currency USD Stock Buy settled in EUR ---
	gc09PDF := imports.BuildSyntheticPDF([]string{
		"FLATEX-AT-SYNTHETIC-V1",
		"WERTPAPIERABRECHNUNG KAUF",
		"Belegnummer: FLX-SYN-2026-0009",
		"Handelstag: 2026-02-05",
		"Valutatag: 2026-02-07",
		"ISIN: US0000000002",
		"Bezeichnung: Synthetic Tech USD",
		"Assetklasse: EQUITY",
		"Menge: 5",
		"Kurs: 220,00",
		"Handelswaehrung: USD",
		"Devisenkurs: 1,1000",
		"Kurswert: 1.100,00",
		"Provision: 15,90",
		"Fremdspesen: 0,00",
		"Steuer: 0,00",
		"Endbetrag: -1.015,90",
		"Abrechnungswaehrung: EUR",
	})
	batch9, err := impSvc.CreatePreviewBatch(ctx, imports.CreateBatchInput{
		SourceType:      imports.SourceFlatexPDF,
		TargetAccountID: flatexDepot.ID,
		CashAccountID:   flatexCash.ID,
		Files:           []imports.UploadedFile{{Filename: "gc09-usd-buy.pdf", ContentType: "application/pdf", Content: gc09PDF}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := impSvc.CommitBatch(ctx, batch9.ID, imports.CommitInput{ExpectedVersion: batch9.Version}, "idem-gc09"); err != nil {
		t.Fatalf("GC-09 commit failed: %v", err)
	}
	allPos, _ := cbSvc.ListPositions(ctx, flatexDepot.ID)
	foundUSD := false
	for _, p := range allPos {
		if p.ISIN == "US0000000002" {
			foundUSD = true
			if p.CostBasisEUR != "1015.90" || p.Quantity != "5.000000000000" {
				t.Fatalf("GC-09 FIFO mismatch: %+v", p)
			}
		}
	}
	if !foundUSD {
		t.Fatal("GC-09 USD stock position not found")
	}

	// --- GC-06: Reversal & Replacement (Storno + Ersatz) on GC-01 ---
	origEv, err := ledgerSvc.GetActivity(ctx, gc01EventID)
	if err != nil {
		t.Fatal(err)
	}
	var instID *string
	for _, l := range origEv.Legs {
		if l.LegRole == ledger.LegPosition {
			instID = l.InstrumentID
		}
	}
	q10 := "10.000000000000"
	p9950 := "99.50000000"
	revRes, _, err := ledgerSvc.ReverseAndReplace(ctx, gc01EventID, ledger.RevisionInput{
		Reason: "Korrektur Ausfuehrungskurs von 100.00 auf 99.50 EUR",
		Replacement: &ledger.PostEventInput{
			EventType:        ledger.EventBuy,
			TradeDate:        "2026-01-15",
			BookingDate:      "2026-01-15",
			PrimaryAccountID: flatexDepot.ID,
			SourceType:       imports.SourceFlatexPDF,
			Legs: []ledger.LegInput{
				{AccountID: flatexDepot.ID, InstrumentID: instID, LegRole: ledger.LegPosition, Quantity: &q10, UnitPrice: &p9950, Amount: "995.00", Currency: "EUR"},
				{AccountID: flatexCash.ID, LegRole: ledger.LegFee, Amount: "5.90", Currency: "EUR"},
				{AccountID: flatexCash.ID, LegRole: ledger.LegCash, Amount: "-1000.90", Currency: "EUR"},
			},
		},
	}, "idem-rev-gc01")
	if err != nil {
		t.Fatalf("GC-06 reversal+replacement failed: %v", err)
	}
	if revRes.ReversalEvent.EventType != ledger.EventReversal || revRes.ReplacementEvent == nil || revRes.ReplacementEvent.RevisionNumber != 2 {
		t.Fatalf("GC-06 unexpected revision result: %+v", revRes)
	}
	// Verify original is REVERSED and cannot be reversed a second time.
	origAfter, _ := ledgerSvc.GetActivity(ctx, gc01EventID)
	if origAfter.Status != ledger.StatusReversed {
		t.Fatalf("expected original status REVERSED, got %s", origAfter.Status)
	}
	if _, _, err := ledgerSvc.ReverseAndReplace(ctx, gc01EventID, ledger.RevisionInput{Reason: "second reversal"}, "idem-rev-gc01-dup"); err == nil {
		t.Fatal("reversing an already reversed event must fail")
	}
	// Verify FIFO rebuilt deterministically with corrected 1000.90 buy cost (4 sold from 1000.90 -> 400.36 cost, 6 remaining = 600.54).
	allPos, _ = cbSvc.ListPositions(ctx, flatexDepot.ID)
	for _, p := range allPos {
		if p.ISIN == "IE00B4L5Y983" {
			if p.Quantity != "6.000000000000" || p.CostBasisEUR != "600.54" {
				t.Fatalf("GC-06 rebuilt FIFO mismatch: expected qty 6 / cost 600.54, got %+v", p)
			}
		}
	}

	// --- GC-07: Internal Transfer Flatex Cash -> Coinbase Cash ---
	tr, err := ledgerSvc.PostTransfer(ctx, ledger.TransferInput{
		TradeDate:     "2026-04-10",
		FromAccountID: flatexCash.ID,
		ToAccountID:   coinbaseCash.ID,
		Amount:        "2500.00",
		Currency:      "EUR",
	})
	if err != nil || tr.TransferGroupID == "" {
		t.Fatalf("GC-07 transfer failed: %v", err)
	}
	cbBal, _ := ledgerSvc.GetAccountBalance(ctx, coinbaseCash.ID)
	if cbBal.CashByCcy["EUR"] != "2500.00" {
		t.Fatalf("GC-07 expected coinbase cash 2500.00, got %+v", cbBal.CashByCcy)
	}
	consolidatedCF, err := ledgerSvc.GetConsolidatedExternalCashflowEUR(ctx, []string{flatexCash.ID, coinbaseCash.ID})
	if err != nil || consolidatedCF != "0.00" {
		t.Fatalf("GC-07 expected consolidated external cashflow 0.00, got %s (%v)", consolidatedCF, err)
	}
	singleAcctCF, err := ledgerSvc.GetConsolidatedExternalCashflowEUR(ctx, []string{coinbaseCash.ID})
	if err != nil || singleAcctCF != "2500.00" {
		t.Fatalf("GC-07 expected single-account boundary cashflow 2500.00, got %s (%v)", singleAcctCF, err)
	}

	// --- GC-08: Credit Draw & Strict Coinbase Collateral Exclusion (Domain + SQLite Constraint/Trigger) ---
	if _, _, err := ledgerSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType:        ledger.EventCreditDraw,
		TradeDate:        "2026-04-15",
		PrimaryAccountID: flatexCredit.ID,
		SourceType:       "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: flatexCash.ID, LegRole: ledger.LegCash, Amount: "30000.00", Currency: "EUR"},
			{AccountID: flatexCredit.ID, LegRole: ledger.LegCash, Amount: "-30000.00", Currency: "EUR"},
		},
	}, "idem-gc08-draw"); err != nil {
		t.Fatalf("GC-08 credit draw failed: %v", err)
	}
	// Reject creating Coinbase account marked collateral-eligible.
	if _, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Illegal Coinbase Collateral", Provider: account.ProviderCoinbase, AccountType: account.AccountTypeCash, Currency: "EUR", CollateralEligible: true,
	}); err == nil {
		t.Fatal("GC-08 Coinbase collateralEligible=true must be rejected by service")
	}
	// Also verify SQLite CHECK constraint directly blocks raw SQL bypass!
	if _, err := store.WriteDB().ExecContext(ctx, `
		INSERT INTO accounts (id, name, provider, account_type, currency, collateral_eligible, created_at, updated_at)
		VALUES ('raw-cb-illegal', 'Illegal', 'COINBASE', 'CASH', 'EUR', 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')
	`); err == nil {
		t.Fatal("GC-08 SQLite CHECK constraint must block Coinbase collateral_eligible=1")
	}

	facility, err := acctSvc.CreateCreditFacility(ctx, account.CreateCreditFacilityInput{
		Name:                 "Flatex Kreditrahmen Synthetisch",
		CreditAccountID:      flatexCredit.ID,
		ContractCurrency:     "EUR",
		CreditLimit:          "70000.00",
		RuleVersion:          "SYNTHETIC_M1_V1",
		CollateralAccountIDs: []string{flatexDepot.ID},
	})
	if err != nil {
		t.Fatalf("GC-08 create Flatex credit facility failed: %v", err)
	}
	// Service must reject assigning Coinbase Crypto OR Coinbase Cash as Flatex collateral.
	if err := acctSvc.AssignCollateralAccount(ctx, facility.ID, coinbaseCrypto.ID); err == nil {
		t.Fatal("GC-08 Coinbase Crypto must be rejected as Flatex collateral")
	}
	if err := acctSvc.AssignCollateralAccount(ctx, facility.ID, coinbaseCash.ID); err == nil {
		t.Fatal("GC-08 Coinbase Cash must be rejected as Flatex collateral")
	}
	// SQLite TRIGGER must ALSO block raw SQL insert of Coinbase into credit_facility_collateral_accounts!
	if _, err := store.WriteDB().ExecContext(ctx, `
		INSERT INTO credit_facility_collateral_accounts (facility_id, account_id, created_at)
		VALUES (?, ?, '2026-01-01T00:00:00Z')
	`, facility.ID, coinbaseCash.ID); err == nil {
		t.Fatal("GC-08 SQLite trigger must block Coinbase account as Flatex credit collateral")
	}

	// --- GC-10: Unreadable PDF, Unknown PDF layout, Mismatched settlement, Unverified CSV ---
	corruptBatch, err := impSvc.CreatePreviewBatch(ctx, imports.CreateBatchInput{
		SourceType:      imports.SourceFlatexPDF,
		TargetAccountID: flatexDepot.ID,
		Files: []imports.UploadedFile{
			{Filename: "corrupt.pdf", ContentType: "application/pdf", Content: []byte("not-a-pdf-at-all")},
			{Filename: "unknown.pdf", ContentType: "application/pdf", Content: imports.BuildSyntheticPDF([]string{"SOME OTHER BANK STATEMENT", "Amount: 42.00"})},
			{Filename: "bad-math.pdf", ContentType: "application/pdf", Content: imports.BuildSyntheticPDF([]string{
				"FLATEX-AT-SYNTHETIC-V1", "WERTPAPIERABRECHNUNG KAUF", "Belegnummer: FLX-BAD-1",
				"Handelstag: 2026-01-15", "Valutatag: 2026-01-17", "ISIN: IE00B4L5Y983",
				"Bezeichnung: Bad Math", "Menge: 10", "Kurs: 100,00", "Handelswaehrung: EUR",
				"Kurswert: 1.000,00", "Provision: 5,90", "Endbetrag: -999,00", "Abrechnungswaehrung: EUR",
			})},
		},
	})
	if err != nil {
		t.Fatalf("GC-10 preview creation should succeed with item-level errors: %v", err)
	}
	if corruptBatch.Items[0].Status != "PARSE_FAILED" || *corruptBatch.Items[0].ReasonCode != "PDF_UNREADABLE" {
		t.Fatalf("GC-10a mismatch: %+v", corruptBatch.Items[0])
	}
	if corruptBatch.Items[1].Status != "UNSUPPORTED_FORMAT" || *corruptBatch.Items[1].ReasonCode != "UNKNOWN_FLATEX_LAYOUT" {
		t.Fatalf("GC-10b mismatch: %+v", corruptBatch.Items[1])
	}
	if corruptBatch.Items[2].Status != "VALIDATION_FAILED" || *corruptBatch.Items[2].ReasonCode != "SETTLEMENT_MISMATCH" {
		t.Fatalf("GC-10 bad-math mismatch: %+v", corruptBatch.Items[2])
	}

	unknownCSVBatch, err := impSvc.CreatePreviewBatch(ctx, imports.CreateBatchInput{
		SourceType:      imports.SourceParqetSyntheticExample,
		TargetAccountID: flatexDepot.ID,
		Files:           []imports.UploadedFile{{Filename: "real-parqet-guess.csv", ContentType: "text/csv", Content: []byte("date;type;isin;amount\n2026-01-01;Buy;IE00B4L5Y983;100\n")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if unknownCSVBatch.Items[0].Status != "UNSUPPORTED_FORMAT" || *unknownCSVBatch.Items[0].ReasonCode != "UNVERIFIED_PARQET_EXPORT_FORMAT" {
		t.Fatalf("GC-10c expected UNVERIFIED_PARQET_EXPORT_FORMAT, got %+v", unknownCSVBatch.Items[0])
	}
}

func TestParallelCommitConcurrencyAndIdempotency(t *testing.T) {
	store, _, _, _ := openTestEnv(t, "")
	ctx := context.Background()
	acctSvc := account.NewService(store)
	ledgerSvc := ledger.NewService(store)
	impSvc := imports.NewService(store, acctSvc, ledgerSvc, imports.NewAutoPdfExtractor())

	depot, _ := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Concurrent Depot", Provider: account.ProviderFlatex, AccountType: account.AccountTypeDepot, Currency: "EUR", CollateralEligible: true,
	})
	cash, _ := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Concurrent Cash", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCash, Currency: "EUR", CollateralEligible: true,
	})

	pdfA := imports.BuildSyntheticPDF([]string{
		"FLATEX-AT-SYNTHETIC-V1", "WERTPAPIERABRECHNUNG KAUF", "Belegnummer: FLX-CONC-001",
		"Handelstag: 2026-02-01", "Valutatag: 2026-02-03", "ISIN: IE00B4L5Y983",
		"Bezeichnung: Concurrent ETF", "Assetklasse: ETF", "Menge: 2", "Kurs: 50,00",
		"Handelswaehrung: EUR", "Kurswert: 100,00", "Provision: 1,50", "Endbetrag: -101,50", "Abrechnungswaehrung: EUR",
	})

	// Case 1: 8 goroutines racing to commit the SAME batch with DIFFERENT Idempotency-Keys.
	batchA, err := impSvc.CreatePreviewBatch(ctx, imports.CreateBatchInput{
		SourceType: imports.SourceFlatexPDF, TargetAccountID: depot.ID, CashAccountID: cash.ID,
		Files: []imports.UploadedFile{{Filename: "conc1.pdf", Content: pdfA}},
	})
	if err != nil {
		t.Fatal(err)
	}

	const workers = 8
	var wg sync.WaitGroup
	successes := 0
	conflicts := 0
	var mu sync.Mutex
	start := make(chan struct{})

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			_, err := impSvc.CommitBatch(ctx, batchA.ID, imports.CommitInput{ExpectedVersion: batchA.Version}, "race-key-"+string(rune('A'+idx)))
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				successes++
			} else if de, ok := domain.AsDomainError(err); ok && (de.Kind == domain.ErrKindConflict || de.Kind == domain.ErrKindPreconditionFailed) {
				conflicts++
			} else {
				t.Errorf("unexpected error from racing commit %d: %v", idx, err)
			}
		}(i)
	}
	close(start)
	wg.Wait()

	if successes != 1 || conflicts != workers-1 {
		t.Fatalf("expected exactly 1 success and %d conflicts, got successes=%d conflicts=%d", workers-1, successes, conflicts)
	}

	// Case 2: Replaying the winning Idempotency-Key with SAME payload replays deterministically,
	// while reusing the key with DIFFERENT payload returns 409 Conflict!
	pdfB := imports.BuildSyntheticPDF([]string{
		"FLATEX-AT-SYNTHETIC-V1", "WERTPAPIERABRECHNUNG KAUF", "Belegnummer: FLX-CONC-002",
		"Handelstag: 2026-02-02", "Valutatag: 2026-02-04", "ISIN: IE00B4L5Y983",
		"Bezeichnung: Concurrent ETF", "Assetklasse: ETF", "Menge: 3", "Kurs: 50,00",
		"Handelswaehrung: EUR", "Kurswert: 150,00", "Provision: 1,50", "Endbetrag: -151,50", "Abrechnungswaehrung: EUR",
	})
	batchB, _ := impSvc.CreatePreviewBatch(ctx, imports.CreateBatchInput{
		SourceType: imports.SourceFlatexPDF, TargetAccountID: depot.ID, CashAccountID: cash.ID,
		Files: []imports.UploadedFile{{Filename: "conc2.pdf", Content: pdfB}},
	})
	firstRes, err := impSvc.CommitBatch(ctx, batchB.ID, imports.CommitInput{ExpectedVersion: 0}, "idem-replay-key")
	if err != nil || firstRes.IdempotentReplay {
		t.Fatalf("first commit failed: %+v (%v)", firstRes, err)
	}
	replayRes, err := impSvc.CommitBatch(ctx, batchB.ID, imports.CommitInput{ExpectedVersion: 0}, "idem-replay-key")
	if err != nil || !replayRes.IdempotentReplay || len(replayRes.CommittedEventIDs) != 1 || replayRes.CommittedEventIDs[0] != firstRes.CommittedEventIDs[0] {
		t.Fatalf("idempotent replay mismatch: %+v (%v)", replayRes, err)
	}
	// Mismatched payload with same Idempotency-Key -> 409 Conflict.
	if _, err := impSvc.CommitBatch(ctx, batchB.ID, imports.CommitInput{ExpectedVersion: 99}, "idem-replay-key"); err == nil {
		t.Fatal("expected 409 conflict on reused Idempotency-Key with different payload")
	}

	// Case 3: Two DIFFERENT preview batches created BEFORE commit containing the SAME external reference
	// racing to commit concurrently -> SQLite partial unique index guarantees exactly 1 succeeds!
	pdfC := imports.BuildSyntheticPDF([]string{
		"FLATEX-AT-SYNTHETIC-V1", "WERTPAPIERABRECHNUNG KAUF", "Belegnummer: FLX-CONC-CROSS-BATCH",
		"Handelstag: 2026-02-05", "Valutatag: 2026-02-07", "ISIN: IE00B4L5Y983",
		"Bezeichnung: Concurrent ETF", "Assetklasse: ETF", "Menge: 1", "Kurs: 60,00",
		"Handelswaehrung: EUR", "Kurswert: 60,00", "Provision: 1,00", "Endbetrag: -61,00", "Abrechnungswaehrung: EUR",
	})
	b1, _ := impSvc.CreatePreviewBatch(ctx, imports.CreateBatchInput{
		SourceType: imports.SourceFlatexPDF, TargetAccountID: depot.ID, CashAccountID: cash.ID,
		Files: []imports.UploadedFile{{Filename: "cross1.pdf", Content: pdfC}},
	})
	b2, _ := impSvc.CreatePreviewBatch(ctx, imports.CreateBatchInput{
		SourceType: imports.SourceFlatexPDF, TargetAccountID: depot.ID, CashAccountID: cash.ID,
		Files: []imports.UploadedFile{{Filename: "cross2.pdf", Content: pdfC}},
	})
	var wg2 sync.WaitGroup
	crossOK, crossConflict := 0, 0
	goSignal := make(chan struct{})
	for i, bid := range []string{b1.ID, b2.ID} {
		wg2.Add(1)
		go func(idx int, id string) {
			defer wg2.Done()
			<-goSignal
			_, err := impSvc.CommitBatch(ctx, id, imports.CommitInput{ExpectedVersion: 0}, "cross-key-"+string(rune('1'+idx)))
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				crossOK++
			} else if de, ok := domain.AsDomainError(err); ok && de.Kind == domain.ErrKindConflict {
				crossConflict++
			} else {
				t.Errorf("unexpected cross-batch error: %v", err)
			}
		}(i, bid)
	}
	close(goSignal)
	wg2.Wait()
	if crossOK != 1 || crossConflict != 1 {
		t.Fatalf("expected 1 cross-batch success and 1 conflict, got ok=%d conflict=%d", crossOK, crossConflict)
	}

	// Final ledger must have EXACTLY 3 posted events (FLX-CONC-001, FLX-CONC-002, FLX-CONC-CROSS-BATCH).
	acts, _ := ledgerSvc.ListActivities(ctx, depot.ID, 50)
	if len(acts) != 3 {
		t.Fatalf("expected exactly 3 ledger events after all concurrent races, got %d", len(acts))
	}
}

func TestAtomicBackupVerificationTamperProtectionAndRestore(t *testing.T) {
	store, _, _, dir := openTestEnv(t, "")
	ctx := context.Background()
	acctSvc := account.NewService(store)
	ledgerSvc := ledger.NewService(store)

	cash, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Backup Test Cash", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCash, Currency: "EUR", CollateralEligible: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ledgerSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventDeposit, TradeDate: "2026-01-10", PrimaryAccountID: cash.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{{AccountID: cash.ID, LegRole: ledger.LegCash, Amount: "12345.67", Currency: "EUR"}},
	}, "idem-bk-1"); err != nil {
		t.Fatal(err)
	}

	receiptsDir := filepath.Join(dir, "receipts")
	if err := os.MkdirAll(receiptsDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(receiptsDir, "synthetic-receipt.pdf"), imports.BuildSyntheticPDF([]string{"SYNTHETIC RECEIPT"}), 0o640); err != nil {
		t.Fatal(err)
	}
	cfgFile := filepath.Join(dir, "config.env")
	if err := os.WriteFile(cfgFile, []byte("OPENPORTFOLIO_TIMEZONE=Europe/Vienna\n"), 0o640); err != nil {
		t.Fatal(err)
	}

	backupRoot := filepath.Join(dir, "backups")
	res1, err := backup.CreateBackup(ctx, store, backup.Options{
		BackupRootDir: backupRoot,
		ReceiptsDir:   receiptsDir,
		ConfigFiles:   []string{cfgFile},
	})
	if err != nil {
		t.Fatalf("CreateBackup failed: %v", err)
	}
	if res1.Manifest.IntegrityCheck != "ok" || res1.Manifest.ForeignKeyRows != 0 || len(res1.Manifest.ReceiptFiles) != 1 || len(res1.Manifest.ConfigFiles) != 1 {
		t.Fatalf("unexpected backup manifest: %+v", res1.Manifest)
	}

	// VerifyBackup succeeds on valid bundle.
	if _, err := backup.VerifyBackup(ctx, res1.BackupDir); err != nil {
		t.Fatalf("VerifyBackup failed: %v", err)
	}

	// Restore into an isolated target database and verify data & balances match 100%!
	restoredDBPath := filepath.Join(dir, "isolated-restore", "restored.sqlite")
	if _, err := backup.RestoreBackup(ctx, res1.BackupDir, restoredDBPath); err != nil {
		t.Fatalf("RestoreBackup failed: %v", err)
	}
	restoredStore, err := db.Open(ctx, restoredDBPath)
	if err != nil {
		t.Fatalf("open restored store: %v", err)
	}
	defer restoredStore.Close()

	restoredLedger := ledger.NewService(restoredStore)
	bal, err := restoredLedger.GetAccountBalance(ctx, cash.ID)
	if err != nil || bal.CashByCcy["EUR"] != "12345.67" {
		t.Fatalf("restored balance mismatch: %+v (%v)", bal, err)
	}

	// Tamper with a copy of the backup DB -> VerifyBackup & RestoreBackup MUST fail while leaving res1 valid!
	tamperedDir := filepath.Join(backupRoot, "tampered-copy")
	if err := os.MkdirAll(tamperedDir, 0o750); err != nil {
		t.Fatal(err)
	}
	mBytes, _ := os.ReadFile(filepath.Join(res1.BackupDir, "manifest.json"))
	_ = os.WriteFile(filepath.Join(tamperedDir, "manifest.json"), mBytes, 0o640)
	_ = os.WriteFile(filepath.Join(tamperedDir, "openportfolio.sqlite"), []byte("corrupted bytes"), 0o640)

	if _, err := backup.VerifyBackup(ctx, tamperedDir); err == nil {
		t.Fatal("VerifyBackup must reject tampered backup")
	}
	if _, err := backup.RestoreBackup(ctx, tamperedDir, filepath.Join(dir, "should-not-exist.sqlite")); err == nil {
		t.Fatal("RestoreBackup must refuse tampered backup")
	}
	// Original published backup res1 must still be intact.
	if _, err := backup.VerifyBackup(ctx, res1.BackupDir); err != nil {
		t.Fatalf("prior valid backup must remain intact: %v", err)
	}
}

func TestHTTPAPIHeadersAuthEmbeddedSPAAndMultipartImport(t *testing.T) {
	_, _, ts, _ := openTestEnv(t, "test-single-user-token")

	// 1. Embedded SPA served at / without auth token (static shell only, no financial data!).
	resp, err := http.Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "OpenPortfolio") {
		t.Fatalf("expected embedded SPA HTML, got status=%d", resp.StatusCode)
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("X-Frame-Options") != "DENY" {
		t.Fatalf("missing security headers: %+v", resp.Header)
	}

	// 2. Unauthenticated /api/v1/accounts -> 401 application/problem+json + Cache-Control: no-store.
	resp, err = http.Get(ts.URL + "/api/v1/accounts")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauthorized, got %d", resp.StatusCode)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("expected Cache-Control: no-store, got %q", resp.Header.Get("Cache-Control"))
	}
	if !strings.Contains(resp.Header.Get("Content-Type"), "application/problem+json") {
		t.Fatalf("expected application/problem+json, got %q", resp.Header.Get("Content-Type"))
	}

	// 3. Authenticated account creation + multipart PDF upload -> 202 preview -> commit -> 200.
	authReq := func(method, path string, body io.Reader, ct string, extra map[string]string) *http.Response {
		req, err := http.NewRequest(method, ts.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer test-single-user-token")
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		for k, v := range extra {
			req.Header.Set(k, v)
		}
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	rDepot := authReq("POST", "/api/v1/accounts", strings.NewReader(`{"name":"HTTP Flatex Depot","provider":"FLATEX","accountType":"DEPOT","currency":"EUR","collateralEligible":true}`), "application/json", nil)
	var depot account.Account
	_ = json.NewDecoder(rDepot.Body).Decode(&depot)
	rDepot.Body.Close()
	if rDepot.StatusCode != http.StatusCreated {
		t.Fatalf("create depot status=%d", rDepot.StatusCode)
	}

	rCash := authReq("POST", "/api/v1/accounts", strings.NewReader(`{"name":"HTTP Flatex Cash","provider":"FLATEX","accountType":"CASH","currency":"EUR","collateralEligible":true}`), "application/json", nil)
	var cash account.Account
	_ = json.NewDecoder(rCash.Body).Decode(&cash)
	rCash.Body.Close()

	// Multipart PDF upload.
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	_ = mw.WriteField("sourceType", imports.SourceFlatexPDF)
	_ = mw.WriteField("targetAccountId", depot.ID)
	_ = mw.WriteField("cashAccountId", cash.ID)
	fw, _ := mw.CreateFormFile("files", "http-buy.pdf")
	_, _ = fw.Write(imports.BuildSyntheticPDF([]string{
		"FLATEX-AT-SYNTHETIC-V1", "WERTPAPIERABRECHNUNG KAUF", "Belegnummer: FLX-HTTP-001",
		"Handelstag: 2026-03-01", "Valutatag: 2026-03-03", "ISIN: IE00B4L5Y983",
		"Bezeichnung: HTTP Test ETF", "Assetklasse: ETF", "Menge: 5", "Kurs: 100,00",
		"Handelswaehrung: EUR", "Kurswert: 500,00", "Provision: 5,00", "Endbetrag: -505,00", "Abrechnungswaehrung: EUR",
	}))
	_ = mw.Close()

	rImp := authReq("POST", "/api/v1/imports", &mpBuf, mw.FormDataContentType(), nil)
	var batch imports.BatchView
	_ = json.NewDecoder(rImp.Body).Decode(&batch)
	rImp.Body.Close()
	if rImp.StatusCode != http.StatusAccepted || batch.Totals.ReadyCount != 1 {
		t.Fatalf("expected 202 Accepted with 1 ready item, got status=%d totals=%+v", rImp.StatusCode, batch.Totals)
	}

	rCommit := authReq("POST", "/api/v1/imports/"+batch.ID+"/commit", strings.NewReader(`{"expectedVersion":0}`), "application/json", map[string]string{
		"Idempotency-Key": "http-idem-1",
	})
	var commitRes imports.CommitResult
	_ = json.NewDecoder(rCommit.Body).Decode(&commitRes)
	rCommit.Body.Close()
	if rCommit.StatusCode != http.StatusOK || len(commitRes.CommittedEventIDs) != 1 {
		t.Fatalf("expected 200 OK commit, got status=%d res=%+v", rCommit.StatusCode, commitRes)
	}
}

func TestProductionModeRefusesUnprotectedEndpoints(t *testing.T) {
	store, _, _, dir := openTestEnv(t, "")
	if _, err := api.NewServer(store, api.Config{
		Environment: "production",
		AuthToken:   "",
		BackupDir:   filepath.Join(dir, "backups"),
	}, imports.NewAutoPdfExtractor()); err == nil {
		t.Fatal("production mode must refuse to start without owner password hash")
	}
	if _, err := api.NewServer(store, api.Config{
		Environment: "", // default is production
		AuthToken:   "",
		BackupDir:   filepath.Join(dir, "backups"),
	}, imports.NewAutoPdfExtractor()); err == nil {
		t.Fatal("default environment (production) must refuse to start without owner password hash")
	}
}
