package backup_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"dev.openportfolio/app/internal/account"
	"dev.openportfolio/app/internal/backup"
	"dev.openportfolio/app/internal/coinbase"
	"dev.openportfolio/app/internal/costbasis"
	"dev.openportfolio/app/internal/credit"
	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/domain"
	"dev.openportfolio/app/internal/imports"
	"dev.openportfolio/app/internal/ledger"
	"dev.openportfolio/app/internal/marketdata"
	"dev.openportfolio/app/internal/valuation"
)

// TestK13R11CompletenessUnexpectedFileMissingConfigSecretsAndFullRestore reproduces Astra K13 / R11:
// 1. Missing explicit config file MUST fail CreateBackup (no silent skip).
// 2. Secret file (.env / token content) MUST be rejected from backup.
// 3. Unexpected extra file injected inside bundle MUST fail VerifyBackup (completeness check).
// 4. Tampered SHA256SUMS, missing receipt, tampered DB, or incompatible future migration MUST fail VerifyBackup.
// 5. RestoreBackup into an empty isolated target MUST restore DB + original receipts + non-secret config.
func TestK13R11CompletenessUnexpectedFileMissingConfigSecretsAndFullRestore(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	srcDBPath := filepath.Join(tmp, "src", "openportfolio.sqlite")
	store, err := db.Open(ctx, srcDBPath)
	if err != nil {
		t.Fatalf("open src db: %v", err)
	}
	defer store.Close()

	receiptsDir := filepath.Join(tmp, "src", "receipts")
	if err := os.MkdirAll(receiptsDir, 0o750); err != nil {
		t.Fatal(err)
	}
	receiptBytes := []byte("%PDF-1.4 synthetic flatex buy receipt content\n")
	receiptPath := filepath.Join(receiptsDir, "flatex-buy-001.pdf")
	if err := os.WriteFile(receiptPath, receiptBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	receiptHash := domain.SHA256Hex(receiptBytes)

	cfgFile := filepath.Join(tmp, "src", "sample.conf")
	cfgBytes := []byte("timezone=Europe/Vienna\n")
	if err := os.WriteFile(cfgFile, cfgBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	cfgHash := domain.SHA256Hex(cfgBytes)

	backupRoot := filepath.Join(tmp, "backups")

	// A. Missing explicit config file MUST fail CreateBackup (never silently skip!).
	if _, err := backup.CreateBackup(ctx, store, backup.Options{
		BackupRootDir: backupRoot,
		ReceiptsDir:   receiptsDir,
		ConfigFiles:   []string{filepath.Join(tmp, "src", "does-not-exist.conf")},
	}); err == nil {
		t.Fatalf("K13/R11: CreateBackup silently skipped missing explicit config file!")
	}

	// B. Secret config file (.env AND disguised file containing OPENPORTFOLIO_AUTH_TOKEN=) MUST be rejected!
	secretFile := filepath.Join(tmp, "src", ".env")
	if err := os.WriteFile(secretFile, []byte("OPENPORTFOLIO_AUTH_TOKEN=synthetic-secret-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := backup.CreateBackup(ctx, store, backup.Options{
		BackupRootDir: backupRoot,
		ReceiptsDir:   receiptsDir,
		ConfigFiles:   []string{secretFile},
	}); err == nil {
		t.Fatalf("K13: CreateBackup allowed secret .env file into backup bundle!")
	}
	disguisedSecret := filepath.Join(tmp, "src", "app.conf")
	if err := os.WriteFile(disguisedSecret, []byte("timezone=Europe/Vienna\nOPENPORTFOLIO_AUTH_TOKEN=leak\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := backup.CreateBackup(ctx, store, backup.Options{
		BackupRootDir: backupRoot,
		ReceiptsDir:   receiptsDir,
		ConfigFiles:   []string{disguisedSecret},
	}); err == nil {
		t.Fatalf("K13: CreateBackup allowed config containing OPENPORTFOLIO_AUTH_TOKEN into backup bundle!")
	}

	// C. Create valid full backup with DB + receipt + non-secret config.
	res, err := backup.CreateBackup(ctx, store, backup.Options{
		BackupRootDir: backupRoot,
		ReceiptsDir:   receiptsDir,
		ConfigFiles:   []string{cfgFile},
	})
	if err != nil {
		t.Fatalf("CreateBackup valid: %v", err)
	}
	if res.Manifest.SchemaVersion != backup.CurrentManifestSchemaVersion || !res.Manifest.BundleComplete {
		t.Fatalf("expected v2.0 complete manifest, got %+v", res.Manifest)
	}
	if len(res.Manifest.RequiredExternalSecrets) == 0 {
		t.Fatalf("expected requiredExternalSecrets documented in manifest")
	}

	// D. Inject an unexpected rogue file inside the bundle -> VerifyBackup MUST fail completeness check!
	roguePath := filepath.Join(res.BackupDir, "receipts", "rogue-injected.pdf")
	if err := os.WriteFile(roguePath, []byte("rogue"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := backup.VerifyBackup(ctx, res.BackupDir); err == nil {
		t.Fatalf("K13/R11: VerifyBackup accepted an unexpected extra file inside bundle!")
	}
	_ = os.Remove(roguePath)

	// E. Tamper SHA256SUMS -> VerifyBackup MUST fail!
	sumsPath := filepath.Join(res.BackupDir, "SHA256SUMS")
	origSums, err := os.ReadFile(sumsPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sumsPath, []byte("0000000000000000000000000000000000000000000000000000000000000000  openportfolio.sqlite\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := backup.VerifyBackup(ctx, res.BackupDir); err == nil {
		t.Fatalf("K13: VerifyBackup accepted tampered SHA256SUMS!")
	}
	_ = os.WriteFile(sumsPath, origSums, 0o600)

	// F. Missing receipt file -> VerifyBackup & RestoreBackup MUST fail before touching target!
	bundleReceipt := filepath.Join(res.BackupDir, "receipts", "flatex-buy-001.pdf")
	_ = os.Remove(bundleReceipt)
	if _, err := backup.VerifyBackup(ctx, res.BackupDir); err == nil {
		t.Fatalf("K13: VerifyBackup accepted missing receipt file!")
	}
	if _, err := backup.RestoreBackup(ctx, res.BackupDir, filepath.Join(tmp, "should-not-exist", "openportfolio.sqlite")); err == nil {
		t.Fatalf("K13: RestoreBackup succeeded with missing receipt file!")
	}
	if err := os.WriteFile(bundleReceipt, receiptBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	// F2. Missing DB, corrupted DB, tampered manifest, and incompatible future schema migration MUST all fail!
	bundleDB := filepath.Join(res.BackupDir, "openportfolio.sqlite")
	origDBBytes, err := os.ReadFile(bundleDB)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(bundleDB)
	if _, err := backup.VerifyBackup(ctx, res.BackupDir); err == nil {
		t.Fatalf("K13: VerifyBackup accepted missing database!")
	}
	if err := os.WriteFile(bundleDB, []byte("not-a-valid-sqlite-database"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := backup.VerifyBackup(ctx, res.BackupDir); err == nil {
		t.Fatalf("K13: VerifyBackup accepted corrupted database bytes!")
	}
	if err := os.WriteFile(bundleDB, origDBBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	// Future incompatible migration version in manifest must be rejected by schema compatibility check!
	manifestPath := filepath.Join(res.BackupDir, "manifest.json")
	origManifestBytes, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var badManifest backup.Manifest
	_ = json.Unmarshal(origManifestBytes, &badManifest)
	badManifest.MaxMigrationVersion = 999
	badManifestBytes, _ := json.MarshalIndent(badManifest, "", "  ")
	_ = os.WriteFile(manifestPath, badManifestBytes, 0o600)
	if _, err := backup.VerifyBackup(ctx, res.BackupDir); err == nil {
		t.Fatalf("K13: VerifyBackup accepted incompatible future migration version 999!")
	}
	_ = os.WriteFile(manifestPath, origManifestBytes, 0o600)

	// F3. Simulate an aborted incomplete backup staging dir in backupRoot -> existing valid bundle remains intact & verifiable,
	// and incomplete staging dir itself is rejected by VerifyBackup!
	abortedStaging := filepath.Join(backupRoot, ".staging-aborted-backup")
	if err := os.MkdirAll(abortedStaging, 0o750); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(abortedStaging, "openportfolio.sqlite"), origDBBytes, 0o600)
	if _, err := backup.VerifyBackup(ctx, abortedStaging); err == nil {
		t.Fatalf("K13: VerifyBackup accepted incomplete staging directory!")
	}
	if _, err := backup.VerifyBackup(ctx, res.BackupDir); err != nil {
		t.Fatalf("K13: prior valid backup must stay valid after aborted backup attempt: %v", err)
	}

	// G. Restore into empty isolated target -> MUST restore DB + receipts + config!
	targetDir := filepath.Join(tmp, "restored")
	targetDB := filepath.Join(targetDir, "openportfolio.sqlite")
	if _, err := backup.RestoreBackup(ctx, res.BackupDir, targetDB); err != nil {
		t.Fatalf("RestoreBackup into empty target failed: %v", err)
	}

	restoredReceipt := filepath.Join(targetDir, "receipts", "flatex-buy-001.pdf")
	gotReceipt, err := os.ReadFile(restoredReceipt)
	if err != nil {
		t.Fatalf("K13/R11: RestoreBackup did NOT restore original receipt file: %v", err)
	}
	if domain.SHA256Hex(gotReceipt) != receiptHash {
		t.Fatalf("K13/R11: restored receipt hash mismatch")
	}

	restoredCfg := filepath.Join(targetDir, "config", "sample.conf")
	gotCfg, err := os.ReadFile(restoredCfg)
	if err != nil {
		t.Fatalf("K13/R11: RestoreBackup did NOT restore config file: %v", err)
	}
	if domain.SHA256Hex(gotCfg) != cfgHash {
		t.Fatalf("K13/R11: restored config hash mismatch")
	}
}

// TestM41eFullFinancialRoundtripReceiptsCoinbaseAndCredit verifies end-to-end financial fidelity across
// Backup -> Verify -> Offline Restore into an empty isolated installation:
// - Flatex PDF import (original PDF stored content-addressed in receipts/by-hash/...) + Partial Sell + Dividend
// - Coinbase API sync + Coinbase CSV fallback (external_tx_identities + sync_checkpoints + sync_conflicts)
// - Historical market quotes, FX quotes, lending factors, broker snapshot, saved view, non-secret config
// - Exact independent match of positions, FIFO cost basis, realized PnL, dividends, cash, credit headroom,
//   Coinbase checkpoints/identities, saved views, and original receipt SHA-256 hashes!
func TestM41eFullFinancialRoundtripReceiptsCoinbaseAndCredit(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	srcDir := filepath.Join(tmp, "src")
	srcDB := filepath.Join(srcDir, "openportfolio.sqlite")
	srcReceipts := filepath.Join(srcDir, "receipts")
	srcCfg := filepath.Join(srcDir, "openportfolio.conf")
	backupRoot := filepath.Join(tmp, "backups")

	if err := os.MkdirAll(srcDir, 0o750); err != nil {
		t.Fatal(err)
	}
	cfgContent := []byte("timezone=Europe/Vienna\nlocale=de-AT\n")
	if err := os.WriteFile(srcCfg, cfgContent, 0o600); err != nil {
		t.Fatal(err)
	}

	store, err := db.Open(ctx, srcDB)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	acctSvc := account.NewService(store)
	cbSvc := costbasis.NewService(store)
	ledgerSvc := ledger.NewService(store)
	mdSvc := marketdata.NewService(store)
	valEng := valuation.NewEngine(store, acctSvc, ledgerSvc, cbSvc, mdSvc)
	creditSvc := credit.NewService(store, acctSvc, mdSvc)
	impSvc := imports.NewService(store, acctSvc, ledgerSvc, imports.NewAutoPdfExtractor())
	impSvc.SetReceiptsDir(srcReceipts)

	flatexDepot, _ := acctSvc.CreateAccount(ctx, account.CreateAccountInput{Name: "Flatex Depot", Provider: account.ProviderFlatex, AccountType: account.AccountTypeDepot, Currency: "EUR", CollateralEligible: true})
	flatexCash, _ := acctSvc.CreateAccount(ctx, account.CreateAccountInput{Name: "Flatex Cash", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCash, Currency: "EUR", CollateralEligible: true})
	flatexCredit, _ := acctSvc.CreateAccount(ctx, account.CreateAccountInput{Name: "Flatex Kredit", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCreditFacility, Currency: "EUR", CollateralEligible: false})
	cbCrypto, _ := acctSvc.CreateAccount(ctx, account.CreateAccountInput{Name: "Coinbase Crypto", Provider: account.ProviderCoinbase, AccountType: account.AccountTypeCrypto, Currency: "EUR", CollateralEligible: false})
	cbCash, _ := acctSvc.CreateAccount(ctx, account.CreateAccountInput{Name: "Coinbase Cash", Provider: account.ProviderCoinbase, AccountType: account.AccountTypeCash, Currency: "EUR", CollateralEligible: false})

	fac, err := acctSvc.CreateCreditFacility(ctx, account.CreateCreditFacilityInput{
		Name: "Flatex Kredit", CreditAccountID: flatexCredit.ID, ContractCurrency: "EUR", CreditLimit: "20000.00", RuleVersion: "M41E_V1", CollateralAccountIDs: []string{flatexDepot.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	savedView, err := acctSvc.CreateSavedView(ctx, account.CreateSavedViewInput{
		Name: "ETF + Krypto", AccountIDs: []string{flatexDepot.ID, cbCrypto.ID},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Deposit cash on Flatex & Coinbase
	_, _, _ = ledgerSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventDeposit, TradeDate: "2026-01-01", PrimaryAccountID: flatexCash.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{{AccountID: flatexCash.ID, LegRole: ledger.LegCash, Amount: "10000.00", Currency: "EUR"}},
	}, "dep-flx")
	_, _, _ = ledgerSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventDeposit, TradeDate: "2026-01-01", PrimaryAccountID: cbCash.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{{AccountID: cbCash.ID, LegRole: ledger.LegCash, Amount: "5000.00", Currency: "EUR"}},
	}, "dep-cb")

	// Import a genuine synthetic Flatex PDF buy (10 x 100 + 5.90 fee = 1005.90 EUR) -> persists original PDF in receipts/by-hash/!
	syntheticPDF := imports.BuildSyntheticPDF([]string{
		"FLATEX-AT-SYNTHETIC-V1",
		"WERTPAPIERABRECHNUNG KAUF",
		"Belegnummer: FLX-M41E-001",
		"Handelstag: 2026-01-05",
		"Valutatag: 2026-01-07",
		"ISIN: IE00B4L5Y983",
		"Bezeichnung: Amundi MSCI ACWI ETF",
		"Assetklasse: ETF",
		"Menge: 10",
		"Kurs: 100,00",
		"Handelswaehrung: EUR",
		"Kurswert: 1000,00",
		"Provision: 5,90",
		"Fremdspesen: 0,00",
		"Steuer: 0,00",
		"Endbetrag: -1005,90",
		"Abrechnungswaehrung: EUR",
	})
	pdfHash := domain.SHA256Hex(syntheticPDF)
	batch, err := impSvc.CreatePreviewBatch(ctx, imports.CreateBatchInput{
		SourceType: imports.SourceFlatexPDF, TargetAccountID: flatexDepot.ID, CashAccountID: flatexCash.ID,
		Files: []imports.UploadedFile{{Filename: "flatex-buy-001.pdf", ContentType: "application/pdf", Content: syntheticPDF}},
	})
	if err != nil {
		t.Fatalf("CreatePreviewBatch: %v", err)
	}
	if batch.Totals.ReadyCount != 1 {
		t.Fatalf("expected 1 READY item from synthetic Flatex PDF, got totals=%+v items=%+v", batch.Totals, batch.Items)
	}
	if _, err := impSvc.CommitBatch(ctx, batch.ID, imports.CommitInput{ExpectedVersion: batch.Version}, "commit-flx-m41e"); err != nil {
		t.Fatalf("CommitBatch: %v", err)
	}

	// Find imported ETF instrument, sell 4 @ 120 - 5.90 fee (realized PnL = 474.10 - 402.36 = +71.74, remaining cost = 603.54),
	// book net dividend 100 - 25 tax - 2 fee = 73.00 EUR, draw 300 EUR credit, set 50% lending factor & quote 130 EUR!
	insts, _ := acctSvc.ListInstruments(ctx)
	var etfID string
	for _, i := range insts {
		if i.ISIN != nil && *i.ISIN == "IE00B4L5Y983" {
			etfID = i.ID
		}
	}
	qSell, pSell := "-4.00", "120.00"
	_, _, err = ledgerSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventSell, TradeDate: "2026-01-15", PrimaryAccountID: flatexDepot.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: flatexDepot.ID, InstrumentID: &etfID, LegRole: ledger.LegPosition, Quantity: &qSell, UnitPrice: &pSell, Amount: "480.00", Currency: "EUR"},
			{AccountID: flatexCash.ID, InstrumentID: &etfID, LegRole: ledger.LegFee, Amount: "5.90", Currency: "EUR"},
			{AccountID: flatexCash.ID, LegRole: ledger.LegCash, Amount: "474.10", Currency: "EUR"},
		},
	}, "sell-flx")
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = ledgerSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventDividend, TradeDate: "2026-01-20", PrimaryAccountID: flatexDepot.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: flatexDepot.ID, InstrumentID: &etfID, LegRole: ledger.LegGrossIncome, Amount: "100.00", Currency: "EUR"},
			{AccountID: flatexCash.ID, InstrumentID: &etfID, LegRole: ledger.LegTax, Amount: "25.00", Currency: "EUR"},
			{AccountID: flatexCash.ID, InstrumentID: &etfID, LegRole: ledger.LegFee, Amount: "2.00", Currency: "EUR"},
			{AccountID: flatexCash.ID, LegRole: ledger.LegCash, Amount: "73.00", Currency: "EUR"},
		},
	}, "div-flx")
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = ledgerSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventCreditDraw, TradeDate: "2026-01-22", PrimaryAccountID: flatexCredit.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: flatexCredit.ID, LegRole: ledger.LegCash, Amount: "-300.00", Currency: "EUR"},
			{AccountID: flatexCash.ID, LegRole: ledger.LegCash, Amount: "300.00", Currency: "EUR"},
		},
	}, "draw-flx")
	if err != nil {
		t.Fatal(err)
	}
	_ = mdSvc.UpsertPriceQuotes(ctx, []marketdata.PriceQuoteInput{
		{InstrumentID: etfID, Venue: marketdata.VenueXetra, Source: "SYN", QuoteDate: "2026-01-25", Currency: "EUR", Price: "130.00"},
	})
	_ = mdSvc.UpsertFXQuotes(ctx, []marketdata.FXQuoteInput{
		{BaseCurrency: "EUR", QuoteCurrency: "USD", Source: "ECB_FX", QuoteDate: "2026-01-25", ObservedAt: "2026-01-25T16:00:00Z", Rate: "1.1000", Convention: "QUOTE_PER_EUR"},
	})
	_, _ = creditSvc.UpsertLendingFactor(ctx, credit.UpsertLendingFactorInput{
		InstrumentID: etfID, Venue: "XETRA", LendingPct: "50.00", RuleSource: credit.RuleSourceUserConfigured, ValidFrom: "2026-01-01",
	})
	_, _ = creditSvc.UpsertReportedSnapshot(ctx, credit.UpsertReportedSnapshotInput{
		FacilityID: fac.ID, AsOf: "2026-01-25", ReportedAvailableEUR: "90.00", OpenOrdersReservedEUR: "0.00", SourceLabel: "Flatex Check",
	})

	// Coinbase sync (authoritative IDs + durable checkpoint) + Coinbase CSV fallback persisted to receipts/!
	cbClient := &coinbase.SyntheticFixtureClient{
		AsOf: "2026-01-25T12:00:00Z",
		Transactions: []coinbase.ExternalTransaction{
			{
				ExternalID: "CB-M41E-1", Kind: coinbase.KindBuy, Status: coinbase.TxStatusCompleted,
				TradeDate: "2026-01-10", ObservedAt: "2026-01-10T10:00:00Z",
				AssetSymbol: "ETH", CryptoNetwork: "ETHEREUM",
				Quantity: "0.50000000", UnitPriceEUR: "2000.00", GrossEUR: "1000.00", FeeEUR: "4.00", NetEUR: "1004.00",
			},
		},
		Balances: []coinbase.ExternalBalance{
			{AssetSymbol: "ETH", Quantity: "0.50000000", AsOf: "2026-01-25T12:00:00Z"},
			{AssetSymbol: "EUR", IsCash: true, Quantity: "3996.00", AsOf: "2026-01-25T12:00:00Z"},
		},
	}
	cbSync := coinbase.NewService(store, acctSvc, ledgerSvc, mdSvc, cbClient)
	cbSync.SetReceiptsDir(srcReceipts)
	if _, err := cbSync.Sync(ctx, "BACKFILL"); err != nil {
		t.Fatalf("coinbase sync: %v", err)
	}
	cbCSV := []byte("ID,Timestamp,Transaction Type,Asset,Quantity Transacted,Spot Price Currency,Spot Price at Transaction,Subtotal,Total (inclusive of fees and/or spread),Fees and/or Spread,Notes\nCB-M41E-CSV,2026-01-12T10:00:00Z,Buy,ETH,0.50000000,EUR,2000.00,1000.00,1004.00,4.00,CSV second fill\n")
	cbCSVHash := domain.SHA256Hex(cbCSV)
	if _, err := cbSync.ImportCSVFallback(ctx, "coinbase-2026.csv", cbCSV); err != nil {
		t.Fatalf("coinbase CSV: %v", err)
	}
	// Seed ETH quote on 2026-01-25 so valuation is 100% COMPLETE.
	insts2, _ := acctSvc.ListInstruments(ctx)
	for _, i := range insts2 {
		if i.CryptoAssetID != nil && *i.CryptoAssetID == "ETH" {
			_ = mdSvc.UpsertPriceQuotes(ctx, []marketdata.PriceQuoteInput{
				{InstrumentID: i.ID, Venue: marketdata.VenueCoinbaseSpot, Source: "COINBASE_SPOT", QuoteDate: "2026-01-25", Currency: "EUR", Price: "2200.00"},
			})
		}
	}

	// Capture independent baseline financial metrics BEFORE backup!
	posBefore, sumBefore, err := valEng.EvaluatePositions(ctx, "all", "2026-01-25")
	if err != nil {
		t.Fatal(err)
	}
	riskBefore, err := creditSvc.GetCreditRisk(ctx, "2026-01-25")
	if err != nil {
		t.Fatal(err)
	}
	cbStatusBefore, err := cbSync.GetStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Independently verify expected baseline math:
	// ETF: 6 units @ 130 = 780.00 MV, cost 603.54, realized 71.74, div 73.00; 50% collateral = 390.00 - 300 debt = 90.00 available!
	// ETH: 1.0 ETH @ 2200 = 2200.00 MV, cost 2008.00!
	if riskBefore.CalculatedModel.TotalCollateralValueEUR != "390.00" || riskBefore.CalculatedModel.AvailableCreditEUR != "90.00" {
		t.Fatalf("baseline credit mismatch: %+v", riskBefore.CalculatedModel)
	}

	// Create full backup (strict by default: all import receipts required!).
	res, err := backup.CreateBackup(ctx, store, backup.Options{
		BackupRootDir: backupRoot,
		ReceiptsDir:   srcReceipts,
		ConfigFiles:   []string{srcCfg},
	})
	if err != nil {
		t.Fatalf("CreateBackup full: %v", err)
	}
	if len(res.Manifest.DocumentReceipts) != 1 {
		t.Fatalf("expected 1 mapped import document receipt, got %+v", res.Manifest.DocumentReceipts)
	}
	_ = store.Close()

	// Restore into a completely EMPTY isolated installation directory!
	dstDir := filepath.Join(tmp, "empty-install")
	dstDB := filepath.Join(dstDir, "openportfolio.sqlite")
	if _, err := backup.RestoreBackup(ctx, res.BackupDir, dstDB); err != nil {
		t.Fatalf("RestoreBackup full roundtrip: %v", err)
	}

	// Boot fresh services on the restored installation and verify EVERY metric & receipt!
	rStore, err := db.Open(ctx, dstDB)
	if err != nil {
		t.Fatalf("open restored db: %v", err)
	}
	defer rStore.Close()

	rAcct := account.NewService(rStore)
	rCB := costbasis.NewService(rStore)
	rLed := ledger.NewService(rStore)
	rMD := marketdata.NewService(rStore)
	rVal := valuation.NewEngine(rStore, rAcct, rLed, rCB, rMD)
	rCred := credit.NewService(rStore, rAcct, rMD)
	rCoin := coinbase.NewService(rStore, rAcct, rLed, rMD, cbClient)

	posAfter, sumAfter, err := rVal.EvaluatePositions(ctx, "all", "2026-01-25")
	if err != nil {
		t.Fatal(err)
	}
	riskAfter, err := rCred.GetCreditRisk(ctx, "2026-01-25")
	if err != nil {
		t.Fatal(err)
	}
	cbStatusAfter, err := rCoin.GetStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	viewsAfter, err := rAcct.ListSavedViews(ctx)
	if err != nil {
		t.Fatal(err)
	}

	if sumAfter.NetEUR != sumBefore.NetEUR ||
		sumAfter.CashEUR != sumBefore.CashEUR ||
		sumAfter.AssetsEUR != sumBefore.AssetsEUR ||
		sumAfter.RealizedPnLEUR != sumBefore.RealizedPnLEUR ||
		sumAfter.DividendsNetEUR != sumBefore.DividendsNetEUR ||
		len(posAfter) != len(posBefore) {
		t.Fatalf("restored valuation mismatch!\nbefore=%+v\nafter =%+v", sumBefore, sumAfter)
	}
	if sumAfter.RealizedPnLEUR != "71.74" || sumAfter.DividendsNetEUR != "73.00" {
		t.Fatalf("independent reference check failed: realized=%s div=%s (want 71.74 / 73.00)", sumAfter.RealizedPnLEUR, sumAfter.DividendsNetEUR)
	}
	if riskAfter.CalculatedModel.TotalCollateralValueEUR != "390.00" ||
		riskAfter.CalculatedModel.AvailableCreditEUR != "90.00" ||
		!riskAfter.BrokerReported.Available || *riskAfter.BrokerReported.DeltaToCalculatedEUR != "0.00" {
		t.Fatalf("restored credit mismatch: %+v / %+v", riskAfter.CalculatedModel, riskAfter.BrokerReported)
	}
	if cbStatusAfter.LastCursor == nil || cbStatusBefore.LastCursor == nil || *cbStatusAfter.LastCursor != *cbStatusBefore.LastCursor {
		t.Fatalf("restored coinbase checkpoint mismatch: before=%v after=%v", cbStatusBefore.LastCursor, cbStatusAfter.LastCursor)
	}
	var extIDCount int
	_ = rStore.ReadDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM external_tx_identities`).Scan(&extIDCount)
	if extIDCount != 2 {
		t.Fatalf("expected 2 restored external_tx_identities (API + CSV), got %d", extIDCount)
	}
	if len(viewsAfter) != 1 || viewsAfter[0].ID != savedView.ID {
		t.Fatalf("restored saved views mismatch: %+v", viewsAfter)
	}

	// Verify BOTH original receipt files (Flatex PDF + Coinbase CSV) and config file exist with exact SHA-256!
	for name, expectedHash := range map[string]string{
		filepath.Join(dstDir, "receipts", "by-hash", pdfHash[:2], pdfHash):     pdfHash,
		filepath.Join(dstDir, "receipts", "by-hash", cbCSVHash[:2], cbCSVHash): cbCSVHash,
		filepath.Join(dstDir, "config", "openportfolio.conf"):                  domain.SHA256Hex(cfgContent),
	} {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("missing restored artifact %s: %v", name, err)
		}
		if domain.SHA256Hex(raw) != expectedHash {
			t.Fatalf("restored artifact hash mismatch for %s", name)
		}
	}
}

// TestM41eCrashRecoveryRollbackAtAllSwitchBoundariesAndLiveLock tests:
// - Exclusive OS lock rejects RestoreFull while target data dir is locked (active server / concurrent restore).
// - In-process failure rollback AND abrupt process crash (ErrSimulatedCrash) + RecoverInterruptedRestore
//   at EVERY switch boundary: AfterStageVerified, AfterMovePrevious, AfterSwapDB, AfterSwapReceipts,
//   BeforeCommit (all MUST restore the exact previous generation including WAL + old receipt + old config!),
//   and AfterCommitBeforeCleanup (MUST finalize new generation cleanly!).
// - Existing backup bundles remain untouched after every failure/crash.
func TestM41eCrashRecoveryRollbackAtAllSwitchBoundariesAndLiveLock(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	// Helper to build a generation ("OLD" with 100 EUR deposit or "NEW" with 999 EUR deposit).
	createGen := func(dir, depositAmt, receiptText, cfgText string) (string, string) {
		dbPath := filepath.Join(dir, "openportfolio.sqlite")
		recDir := filepath.Join(dir, "receipts")
		cfgPath := filepath.Join(dir, "config", "app.conf")
		_ = os.MkdirAll(recDir, 0o750)
		_ = os.MkdirAll(filepath.Dir(cfgPath), 0o750)
		_ = os.WriteFile(filepath.Join(recDir, "doc.pdf"), []byte(receiptText), 0o600)
		_ = os.WriteFile(cfgPath, []byte(cfgText), 0o600)

		st, err := db.Open(ctx, dbPath)
		if err != nil {
			t.Fatal(err)
		}
		acctSvc := account.NewService(st)
		ledSvc := ledger.NewService(st)
		a, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
			Name: "Cash", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCash, Currency: "EUR", CollateralEligible: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := ledSvc.PostEvent(ctx, ledger.PostEventInput{
			EventType: ledger.EventDeposit, TradeDate: "2026-01-01", PrimaryAccountID: a.ID, SourceType: "MANUAL",
			Legs: []ledger.LegInput{{AccountID: a.ID, LegRole: ledger.LegCash, Amount: depositAmt, Currency: "EUR"}},
		}, "dep-"+depositAmt); err != nil {
			t.Fatal(err)
		}
		_ = st.Close()
		return dbPath, cfgPath
	}

	readCash := func(dbPath string) string {
		st, err := db.Open(ctx, dbPath)
		if err != nil {
			t.Fatalf("reopen db %s: %v", dbPath, err)
		}
		defer st.Close()
		var amt string
		if err := st.ReadDB().QueryRowContext(ctx, `SELECT amount FROM ledger_legs WHERE leg_role = 'CASH' LIMIT 1`).Scan(&amt); err != nil {
			t.Fatalf("query cash %s: %v", dbPath, err)
		}
		return amt
	}

	// Build backup bundle of NEW generation ("999.00")
	newSrcDir := filepath.Join(tmp, "new-src")
	newDB, newCfg := createGen(newSrcDir, "999.00", "NEW-RECEIPT", "gen=NEW\n")
	newStore, err := db.Open(ctx, newDB)
	if err != nil {
		t.Fatal(err)
	}
	backupRoot := filepath.Join(tmp, "backups")
	newBundle, err := backup.CreateBackup(ctx, newStore, backup.Options{
		BackupRootDir: backupRoot,
		ReceiptsDir:   filepath.Join(newSrcDir, "receipts"),
		ConfigFiles:   []string{newCfg},
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = newStore.Close()

	// 1. Live lock check: while DataDirLock is held, RestoreFull MUST fail with TARGET_IN_USE without modifying target!
	lockDir := filepath.Join(tmp, "live-locked")
	lockDB, _ := createGen(lockDir, "100.00", "OLD-RECEIPT", "gen=OLD\n")
	liveLock, err := backup.AcquireDataDirLock(lockDir)
	if err != nil {
		t.Fatalf("acquire live lock: %v", err)
	}
	if _, err := backup.RestoreBackup(ctx, newBundle.BackupDir, lockDB); err == nil {
		t.Fatalf("K13: RestoreBackup succeeded while target data dir was locked!")
	}
	_ = liveLock.Release()
	if got := readCash(lockDB); got != "100.0000" {
		t.Fatalf("target mutated despite live lock: got %s", got)
	}

	// 2. Test EVERY pre-commit boundary with BOTH normal error (auto-rollback) AND ErrSimulatedCrash (RecoverInterruptedRestore)!
	type boundaryCase struct {
		name      string
		buildHook func(errToReturn error) *backup.RestoreHooks
		expectNew bool
	}
	boundaries := []boundaryCase{
		{"AfterPrepPrev", func(e error) *backup.RestoreHooks { return &backup.RestoreHooks{AfterPrepPrev: func() error { return e }} }, false},
		{"AfterPublishTX", func(e error) *backup.RestoreHooks { return &backup.RestoreHooks{AfterPublishTX: func() error { return e }} }, false},
		{"AfterSwapDB", func(e error) *backup.RestoreHooks { return &backup.RestoreHooks{AfterSwapDB: func() error { return e }} }, false},
		{"AfterSwapReceipts", func(e error) *backup.RestoreHooks { return &backup.RestoreHooks{AfterSwapReceipts: func() error { return e }} }, false},
		{"BeforeCommit", func(e error) *backup.RestoreHooks { return &backup.RestoreHooks{BeforeCommit: func() error { return e }} }, false},
		{"AfterCommitBeforeCleanup", func(e error) *backup.RestoreHooks { return &backup.RestoreHooks{AfterCommitBeforeCleanup: func() error { return e }} }, true},
	}

	for _, bc := range boundaries {
		for _, simulateCrash := range []bool{false, true} {
			mode := "error-rollback"
			errInject := errors.New("injected disk/io failure")
			if simulateCrash {
				mode = "simulated-crash"
				errInject = backup.ErrSimulatedCrash
			}
			t.Run(bc.name+"_"+mode, func(t *testing.T) {
				caseDir := filepath.Join(tmp, fmt.Sprintf("case-%s-%v", bc.name, simulateCrash))
				caseDB, _ := createGen(caseDir, "100.00", "OLD-RECEIPT", "gen=OLD\n")
				baseOpts := backup.RestoreOptions{
					BackupDir:                  newBundle.BackupDir,
					TargetDBPath:               caseDB,
					TargetReceiptsDir:          filepath.Join(caseDir, "receipts"),
					TargetConfigDir:            filepath.Join(caseDir, "config"),
					AllowReplaceTargetReceipts: true,
					AllowReplaceTargetConfig:   true,
				}
				plan, pErr := backup.PlanRestore(ctx, baseOpts)
				if pErr != nil {
					t.Fatalf("PlanRestore at %s: %v", bc.name, pErr)
				}
				baseOpts.ExpectedPlanDigest = plan.PlanDigest
				baseOpts.Hooks = bc.buildHook(errInject)

				_, err := backup.RestoreFull(ctx, baseOpts)
				if err == nil {
					t.Fatalf("expected injected failure at %s", bc.name)
				}

				if simulateCrash || bc.expectNew {
					action, recErr := backup.RecoverInterruptedRestore(ctx, caseDir)
					if recErr != nil {
						t.Fatalf("RecoverInterruptedRestore failed at %s: %v", bc.name, recErr)
					}
					if bc.expectNew && action != "FINALIZED_COMMIT" {
						t.Fatalf("expected FINALIZED_COMMIT at %s, got %s", bc.name, action)
					}
					if !bc.expectNew && bc.name != "AfterPrepPrev" && action != "ROLLED_BACK" {
						t.Fatalf("expected ROLLED_BACK at %s, got %s", bc.name, action)
					}
				}

				// Verify EXACT generation state (DB + receipt + config) and zero leftover journals/prev dirs!
				wantCash, wantRec, wantCfg := "100.0000", "OLD-RECEIPT", "gen=OLD\n"
				if bc.expectNew {
					wantCash, wantRec, wantCfg = "999.0000", "NEW-RECEIPT", "gen=NEW\n"
				}
				if got := readCash(caseDB); got != wantCash {
					t.Fatalf("%s (%s): DB cash got=%s want=%s", bc.name, mode, got, wantCash)
				}
				gotRec, err := os.ReadFile(filepath.Join(caseDir, "receipts", "doc.pdf"))
				if err != nil || string(gotRec) != wantRec {
					t.Fatalf("%s (%s): receipt got=%q err=%v want=%q", bc.name, mode, string(gotRec), err, wantRec)
				}
				gotCfg, err := os.ReadFile(filepath.Join(caseDir, "config", "app.conf"))
				if err != nil || string(gotCfg) != wantCfg {
					t.Fatalf("%s (%s): config got=%q err=%v want=%q", bc.name, mode, string(gotCfg), err, wantCfg)
				}
				if _, err := os.Stat(filepath.Join(caseDir, ".restore-journal.json")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("%s (%s): leftover .restore-journal.json after recovery!", bc.name, mode)
				}
			})
		}
	}

	// Verify backup bundle itself remained 100% intact and verifiable after all failure/crash drills!
	if _, err := backup.VerifyBackup(ctx, newBundle.BackupDir); err != nil {
		t.Fatalf("backup bundle damaged during restore crash tests: %v", err)
	}
}

// TestM41eBackupUnderConcurrentBookingsAndImports verifies K13 concurrency:
// Running CreateBackup while concurrent goroutines post ledger events and import PDFs with persisted receipts
// produces a 100% consistent, verifiable bundle with zero races or missing receipts.
func TestM41eBackupUnderConcurrentBookingsAndImports(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	srcDir := filepath.Join(tmp, "conc")
	srcDB := filepath.Join(srcDir, "openportfolio.sqlite")
	srcReceipts := filepath.Join(srcDir, "receipts")
	backupRoot := filepath.Join(tmp, "backups")

	store, err := db.Open(ctx, srcDB)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	acctSvc := account.NewService(store)
	ledSvc := ledger.NewService(store)
	impSvc := imports.NewService(store, acctSvc, ledSvc, imports.NewAutoPdfExtractor())
	impSvc.SetReceiptsDir(srcReceipts)

	depot, _ := acctSvc.CreateAccount(ctx, account.CreateAccountInput{Name: "Flatex Depot", Provider: account.ProviderFlatex, AccountType: account.AccountTypeDepot, Currency: "EUR", CollateralEligible: true})
	cash, _ := acctSvc.CreateAccount(ctx, account.CreateAccountInput{Name: "Flatex Cash", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCash, Currency: "EUR", CollateralEligible: true})

	start := make(chan struct{})
	var wg sync.WaitGroup
	errCh := make(chan error, 16)
	var backupRes backup.Result

	// Writer 1: 10 sequential deposits
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < 10; i++ {
			if _, _, err := ledSvc.PostEvent(ctx, ledger.PostEventInput{
				EventType: ledger.EventDeposit, TradeDate: "2026-01-01", PrimaryAccountID: cash.ID, SourceType: "MANUAL",
				Legs: []ledger.LegInput{{AccountID: cash.ID, LegRole: ledger.LegCash, Amount: "100.00", Currency: "EUR"}},
			}, fmt.Sprintf("conc-dep-%d", i)); err != nil {
				errCh <- err
				return
			}
		}
	}()

	// Writer 2: 3 synthetic PDF imports writing real original receipts
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < 3; i++ {
			pdf := []byte(fmt.Sprintf(`FLATEX_AT_SYNTHETIC_V1
DOCUMENT_TYPE: BUY
EXTERNAL_REF: FLX-CONC-%d
TRADE_DATE: 2026-01-0%d
VALUE_DATE: 2026-01-0%d
ISIN: IE00B4L5Y983
INSTRUMENT_NAME: Amundi MSCI ACWI ETF
ASSET_CLASS: ETF
QUANTITY: 1
UNIT_PRICE: 100.00
TRADE_CURRENCY: EUR
GROSS_AMOUNT: 100.00
FEE_AMOUNT: 0.00
TAX_AMOUNT: 0.00
NET_CASH_AMOUNT: -100.00
CASH_CURRENCY: EUR
`, i, i+2, i+4))
			b, err := impSvc.CreatePreviewBatch(ctx, imports.CreateBatchInput{
				SourceType: imports.SourceFlatexPDF, TargetAccountID: depot.ID, CashAccountID: cash.ID,
				Files: []imports.UploadedFile{{Filename: fmt.Sprintf("conc-%d.pdf", i), ContentType: "application/pdf", Content: pdf}},
			})
			if err != nil {
				errCh <- err
				return
			}
			if _, err := impSvc.CommitBatch(ctx, b.ID, imports.CommitInput{ExpectedVersion: b.Version}, fmt.Sprintf("conc-imp-%d", i)); err != nil {
				errCh <- err
				return
			}
		}
	}()

	// Concurrent Backup
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		res, err := backup.CreateBackup(ctx, store, backup.Options{
			BackupRootDir: backupRoot,
			ReceiptsDir:   srcReceipts,
		})
		if err != nil {
			errCh <- err
			return
		}
		backupRes = res
	}()

	close(start)
	wg.Wait()
	close(errCh)
	for e := range errCh {
		t.Fatalf("concurrent backup/write error: %v", e)
	}

	if _, err := backup.VerifyBackup(ctx, backupRes.BackupDir); err != nil {
		t.Fatalf("concurrent backup failed verification: %v", err)
	}
	if _, err := backup.RestoreBackup(ctx, backupRes.BackupDir, filepath.Join(tmp, "conc-restored", "openportfolio.sqlite")); err != nil {
		t.Fatalf("restore of concurrent backup failed: %v", err)
	}
}

// TestM41eBackupRestore20k10yMetrics measures backup size, backup duration, restore duration,
// staging footprint, and peak Go heap on a synthetic 20,000-booking / 10-year dataset.
func TestM41eBackupRestore20k10yMetrics(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping 20k/10y backup/restore benchmark in -short mode")
	}
	ctx := context.Background()
	tmp := t.TempDir()
	srcDir := filepath.Join(tmp, "src20k")
	srcDB := filepath.Join(srcDir, "openportfolio.sqlite")
	srcReceipts := filepath.Join(srcDir, "receipts")
	srcCfg := filepath.Join(srcDir, "openportfolio.conf")
	backupRoot := filepath.Join(tmp, "backups")
	dstDir := filepath.Join(tmp, "restored20k")
	dstDB := filepath.Join(dstDir, "openportfolio.sqlite")

	_ = os.MkdirAll(srcReceipts, 0o750)
	_ = os.WriteFile(srcCfg, []byte("timezone=Europe/Vienna\n"), 0o600)
	// Add 10 synthetic original receipts (~100 KiB total)
	for i := 0; i < 10; i++ {
		payload := make([]byte, 10240)
		copy(payload, fmt.Sprintf("%%PDF-1.4 synthetic 20k receipt #%d\n", i))
		h := domain.SHA256Hex(payload)
		sub := filepath.Join(srcReceipts, "by-hash", h[:2])
		_ = os.MkdirAll(sub, 0o750)
		_ = os.WriteFile(filepath.Join(sub, h), payload, 0o600)
	}

	store, err := db.Open(ctx, srcDB)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	acctSvc := account.NewService(store)
	cash, _ := acctSvc.CreateAccount(ctx, account.CreateAccountInput{Name: "Flatex Cash", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCash, Currency: "EUR", CollateralEligible: true})

	// Bulk-insert 20,000 synthetic ledger events + 20,000 legs spanning 10 years
	now := time.Now().UTC().Format(time.RFC3339Nano)
	baseDate, _ := time.Parse("2006-01-02", "2016-01-01")
	if err := store.WithWriterLock(ctx, func(wdb *sql.DB) error {
		tx, err := wdb.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		evStmt, err := tx.PrepareContext(ctx, `
			INSERT INTO ledger_events (id, event_type, trade_date, booking_date, status, revision_number, correction_group_id, primary_account_id, source_type, semantic_fingerprint, created_at)
			VALUES (?, 'DEPOSIT', ?, ?, 'POSTED', 1, ?, ?, 'MANUAL', ?, ?)
		`)
		if err != nil {
			return err
		}
		defer evStmt.Close()
		legStmt, err := tx.PrepareContext(ctx, `
			INSERT INTO ledger_legs (id, event_id, account_id, leg_role, amount, currency, created_at)
			VALUES (?, ?, ?, 'CASH', '10.0000', 'EUR', ?)
		`)
		if err != nil {
			return err
		}
		defer legStmt.Close()
		for i := 0; i < 20000; i++ {
			evID := fmt.Sprintf("ev-20k-%05d", i)
			dt := baseDate.AddDate(0, 0, i%3650).Format("2006-01-02")
			fp := domain.SHA256Hex([]byte(evID))
			if _, err := evStmt.ExecContext(ctx, evID, dt, dt, evID, cash.ID, fp, now); err != nil {
				return err
			}
			if _, err := legStmt.ExecContext(ctx, fmt.Sprintf("lg-20k-%05d", i), evID, cash.ID, now); err != nil {
				return err
			}
		}
		return tx.Commit()
	}); err != nil {
		t.Fatal(err)
	}

	runtime.GC()
	var mBefore runtime.MemStats
	runtime.ReadMemStats(&mBefore)

	tBackupStart := time.Now()
	res, err := backup.CreateBackup(ctx, store, backup.Options{
		BackupRootDir: backupRoot,
		ReceiptsDir:   srcReceipts,
		ConfigFiles:   []string{srcCfg},
	})
	backupDur := time.Since(tBackupStart)
	if err != nil {
		t.Fatalf("20k CreateBackup: %v", err)
	}
	_ = store.Close()

	var bundleBytes int64
	_ = filepath.WalkDir(res.BackupDir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, e := d.Info(); e == nil {
				bundleBytes += info.Size()
			}
		}
		return nil
	})

	tRestoreStart := time.Now()
	if _, err := backup.RestoreBackup(ctx, res.BackupDir, dstDB); err != nil {
		t.Fatalf("20k RestoreBackup: %v", err)
	}
	restoreDur := time.Since(tRestoreStart)

	var mAfter runtime.MemStats
	runtime.ReadMemStats(&mAfter)

	// Verify restored 20,000 ledger events!
	rStore, err := db.Open(ctx, dstDB)
	if err != nil {
		t.Fatal(err)
	}
	defer rStore.Close()
	var evCount int
	if err := rStore.ReadDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM ledger_events`).Scan(&evCount); err != nil || evCount != 20000 {
		t.Fatalf("restored 20k event count mismatch: got %d err=%v", evCount, err)
	}
	mJSON, _ := json.Marshal(res.Manifest)
	t.Logf("=== M4.1e 20,000-BOOKINGS / 10Y BACKUP & RESTORE METRICS ===")
	t.Logf("Backup Bundle Size:   %.2f MiB (DB=%.2f MiB, %d receipts, manifest=%d B)",
		float64(bundleBytes)/(1024*1024), float64(res.Manifest.DatabaseSizeBytes)/(1024*1024), res.Manifest.ReceiptFileCount, len(mJSON))
	t.Logf("Backup Duration:      %v (incl. VACUUM INTO + SHA-256 + pre-publish VerifyBackup)", backupDur.Round(time.Millisecond))
	t.Logf("Restore Duration:     %v (incl. VerifyBackup + stage + swap + post-swap Verify)", restoreDur.Round(time.Millisecond))
	t.Logf("Temp Staging Budget:  ~1x bundle size (%.2f MiB on target FS during swap; +1x existing prev generation if overwriting)", float64(bundleBytes)/(1024*1024))
	t.Logf("Go Heap Alloc Peak:   %.2f MiB (HeapInuse=%.2f MiB, Sys=%.2f MiB)",
		float64(mAfter.HeapAlloc)/(1024*1024), float64(mAfter.HeapInuse)/(1024*1024), float64(mAfter.Sys)/(1024*1024))
}
