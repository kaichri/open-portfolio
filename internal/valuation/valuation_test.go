package valuation_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"dev.openportfolio/app/internal/account"
	"dev.openportfolio/app/internal/costbasis"
	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/ledger"
	"dev.openportfolio/app/internal/marketdata"
	"dev.openportfolio/app/internal/money"
	"dev.openportfolio/app/internal/valuation"
)

func dPtr(s string) *money.Decimal {
	d := money.MustParse(s)
	return &d
}

func TestIndependentTWRDrawdownAndXIRRGoldenCases(t *testing.T) {
	// Golden Case 1: Pure +10% market gain over 365 days -> TWR = +10.00%, IZF = +10.00%, MaxDD = 0.00%.
	res1, err := valuation.ComputeTWRAndDrawdown([]valuation.ValuationDayInput{
		{Date: "2025-01-01", NetValueEUR: dPtr("10000.00"), ExternalInflow: money.Zero(), ExternalOutflow: money.Zero()},
		{Date: "2026-01-01", NetValueEUR: dPtr("11000.00"), ExternalInflow: money.Zero(), ExternalOutflow: money.Zero()},
	}, money.MustParse("10000.00"))
	if err != nil {
		t.Fatal(err)
	}
	if *res1.TWRPct != "10.00" || *res1.MaxDrawdownPct != "0.00" || res1.Status != "COMPUTED" {
		t.Fatalf("GC1 pure gain mismatch: twr=%v dd=%v status=%s", res1.TWRPct, res1.MaxDrawdownPct, res1.Status)
	}
	x1, err := valuation.ComputeXIRR([]valuation.XIRRCashflow{
		{Date: "2025-01-01", AmountEUR: money.MustParse("-10000.00")},
		{Date: "2026-01-01", AmountEUR: money.MustParse("11000.00")},
	})
	if err != nil || x1.Status != "COMPUTED" || *x1.IZFPct != "10.00" {
		t.Fatalf("GC1 XIRR expected 10.00, got %+v (%v)", x1, err)
	}

	// Golden Case 2 (F08): Deposit without market movement MUST yield TWR = 0.00%.
	res2, err := valuation.ComputeTWRAndDrawdown([]valuation.ValuationDayInput{
		{Date: "2026-01-01", NetValueEUR: dPtr("10000.00"), ExternalInflow: money.Zero(), ExternalOutflow: money.Zero()},
		{Date: "2026-06-01", NetValueEUR: dPtr("15000.00"), ExternalInflow: money.MustParse("5000.00"), ExternalOutflow: money.Zero()},
		{Date: "2026-12-01", NetValueEUR: dPtr("15000.00"), ExternalInflow: money.Zero(), ExternalOutflow: money.Zero()},
	}, money.MustParse("10000.00"))
	if err != nil {
		t.Fatal(err)
	}
	if *res2.TWRPct != "0.00" {
		t.Fatalf("GC2 deposit invariance failed: expected TWR=0.00, got %s", *res2.TWRPct)
	}

	// Golden Case 3: TWR vs XIRR divergence (+20% H1, huge +100k deposit, -10% H2 -> TWR = +8.00%, IZF < 0!).
	// Period 1: 10000 -> 12000 (+20%).
	// Period 2: start 12000 + inflow 100000 = 112000 -> end 100800 (-10%).
	// Chained TWR = 1.20 * 0.90 - 1 = +8.00%.
	// Investor put in 10k + 100k = 110k and ended with 100.8k -> money-weighted IZF MUST be negative!
	res3, err := valuation.ComputeTWRAndDrawdown([]valuation.ValuationDayInput{
		{Date: "2025-01-01", NetValueEUR: dPtr("10000.00"), ExternalInflow: money.Zero(), ExternalOutflow: money.Zero()},
		{Date: "2025-07-02", NetValueEUR: dPtr("12000.00"), ExternalInflow: money.Zero(), ExternalOutflow: money.Zero()},
		{Date: "2026-01-01", NetValueEUR: dPtr("100800.00"), ExternalInflow: money.MustParse("100000.00"), ExternalOutflow: money.Zero()},
	}, money.MustParse("10000.00"))
	if err != nil {
		t.Fatal(err)
	}
	if *res3.TWRPct != "8.00" {
		t.Fatalf("GC3 TWR expected 8.00, got %s", *res3.TWRPct)
	}
	if *res3.MaxDrawdownPct != "-10.00" {
		t.Fatalf("GC3 MaxDD expected -10.00, got %s", *res3.MaxDrawdownPct)
	}
	x3, err := valuation.ComputeXIRR([]valuation.XIRRCashflow{
		{Date: "2025-01-01", AmountEUR: money.MustParse("-10000.00")},
		{Date: "2025-07-02", AmountEUR: money.MustParse("-100000.00")},
		{Date: "2026-01-01", AmountEUR: money.MustParse("100800.00")},
	})
	if err != nil || x3.Status != "COMPUTED" || !money.MustParse(*x3.IZFPct).IsNegative() {
		t.Fatalf("GC3 expected negative IZF while TWR is +8.00%%, got %+v (%v)", x3, err)
	}

	// Golden Case 4: Exact Drawdown (100 -> 120 -> 90 -> 108 => MaxDD = (90-120)/120 = -25.00%).
	res4, err := valuation.ComputeTWRAndDrawdown([]valuation.ValuationDayInput{
		{Date: "2026-01-01", NetValueEUR: dPtr("10000.00")},
		{Date: "2026-02-01", NetValueEUR: dPtr("12000.00")},
		{Date: "2026-03-01", NetValueEUR: dPtr("9000.00")},
		{Date: "2026-04-01", NetValueEUR: dPtr("10800.00")},
	}, money.MustParse("10000.00"))
	if err != nil {
		t.Fatal(err)
	}
	if *res4.MaxDrawdownPct != "-25.00" || *res4.TWRPct != "8.00" {
		t.Fatalf("GC4 expected MaxDD=-25.00 TWR=8.00, got dd=%s twr=%s", *res4.MaxDrawdownPct, *res4.TWRPct)
	}

	// Golden Case 5: Missing valuation produces explicit GAP (never silent 0 interpolation).
	res5, err := valuation.ComputeTWRAndDrawdown([]valuation.ValuationDayInput{
		{Date: "2026-01-01", NetValueEUR: dPtr("10000.00")},
		{Date: "2026-02-01", NetValueEUR: nil},
		{Date: "2026-03-01", NetValueEUR: dPtr("11000.00")},
	}, money.MustParse("10000.00"))
	if err != nil {
		t.Fatal(err)
	}
	if res5.Status != "PARTIAL_GAPS" || res5.Series[1].Status != "GAP" || res5.Series[1].PortfolioValueEUR != nil || res5.Series[1].TWRIndex != nil {
		t.Fatalf("GC5 expected GAP with nil value/index, got %+v", res5)
	}

	// Golden Case 6: XIRR invalid sign change returns clean reason code.
	xBad, err := valuation.ComputeXIRR([]valuation.XIRRCashflow{
		{Date: "2026-01-01", AmountEUR: money.MustParse("1000.00")},
		{Date: "2026-06-01", AmountEUR: money.MustParse("2000.00")},
	})
	if err != nil || xBad.Status != "INSUFFICIENT_SIGN_CHANGE" || xBad.IZFPct != nil {
		t.Fatalf("GC6 expected INSUFFICIENT_SIGN_CHANGE, got %+v (%v)", xBad, err)
	}
}

func TestVenuePriorityStaleMissingQuotesAndSnapshotInvalidation(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "val.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	acctSvc := account.NewService(store)
	ledgerSvc := ledger.NewService(store)
	cbSvc := costbasis.NewService(store)
	mdSvc := marketdata.NewService(store)
	eng := valuation.NewEngine(store, acctSvc, ledgerSvc, cbSvc, mdSvc)

	flatexDepot, _ := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Depot", Provider: account.ProviderFlatex, AccountType: account.AccountTypeDepot, Currency: "EUR", CollateralEligible: true,
	})
	flatexCash, _ := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Cash", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCash, Currency: "EUR", CollateralEligible: true,
	})
	flatexCredit, _ := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Kredit", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCreditFacility, Currency: "EUR", CollateralEligible: false,
	})
	coinbaseCrypto, _ := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Coinbase Crypto", Provider: account.ProviderCoinbase, AccountType: account.AccountTypeCrypto, Currency: "EUR", CollateralEligible: false,
	})
	coinbaseCash, _ := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Coinbase Cash", Provider: account.ProviderCoinbase, AccountType: account.AccountTypeCash, Currency: "EUR", CollateralEligible: false,
	})
	_, _ = acctSvc.CreateCreditFacility(ctx, account.CreateCreditFacilityInput{
		Name: "Flatex Kredit", CreditAccountID: flatexCredit.ID, ContractCurrency: "EUR", CreditLimit: "70000.00", RuleVersion: "SYNTHETIC_M2", CollateralAccountIDs: []string{flatexDepot.ID},
	})

	isinETF := "IE00B4L5Y983"
	instETF, _ := acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{
		Name: "World ETF", AssetClass: account.AssetClassETF, ISIN: &isinETF, QuantityScale: 2,
	})
	isinMissing := "DE000MISSING1"
	instMissing, _ := acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{
		Name: "Missing Quote ETC", AssetClass: account.AssetClassETC, ISIN: &isinMissing, QuantityScale: 2,
	})
	netBTC, idBTC := "BITCOIN", "BTC"
	instBTC, _ := acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{
		Name: "Bitcoin", AssetClass: account.AssetClassCrypto, CryptoNetwork: &netBTC, CryptoAssetID: &idBTC, QuantityScale: 8,
	})

	// Deposit 100k, buy 100 ETF @ 100 EUR (10k), buy 10 Missing ETC @ 100 EUR (1k), draw 30k credit, transfer 5k to Coinbase.
	_, _, _ = ledgerSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventDeposit, TradeDate: "2026-01-10", PrimaryAccountID: flatexCash.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{{AccountID: flatexCash.ID, LegRole: ledger.LegCash, Amount: "20000.00", Currency: "EUR"}},
	}, "dep-1")

	q100, p100 := "100.00", "100.00"
	buyEv, _, err := ledgerSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventBuy, TradeDate: "2026-01-15", PrimaryAccountID: flatexDepot.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: flatexDepot.ID, InstrumentID: &instETF.ID, LegRole: ledger.LegPosition, Quantity: &q100, UnitPrice: &p100, Amount: "10000.00", Currency: "EUR"},
			{AccountID: flatexCash.ID, LegRole: ledger.LegCash, Amount: "-10000.00", Currency: "EUR"},
		},
	}, "buy-etf")
	if err != nil {
		t.Fatal(err)
	}

	q10 := "10.00"
	_, _, _ = ledgerSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventBuy, TradeDate: "2026-01-15", PrimaryAccountID: flatexDepot.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: flatexDepot.ID, InstrumentID: &instMissing.ID, LegRole: ledger.LegPosition, Quantity: &q10, UnitPrice: &p100, Amount: "1000.00", Currency: "EUR"},
			{AccountID: flatexCash.ID, LegRole: ledger.LegCash, Amount: "-1000.00", Currency: "EUR"},
		},
	}, "buy-missing")

	// Internal transfer 5000 EUR Flatex Cash -> Coinbase Cash (consolidated external cashflow delta = 0).
	if _, err := ledgerSvc.PostTransfer(ctx, ledger.TransferInput{
		TradeDate: "2026-01-20", FromAccountID: flatexCash.ID, ToAccountID: coinbaseCash.ID, Amount: "5000.00", Currency: "EUR",
	}); err != nil {
		t.Fatal(err)
	}
	// Buy 0.10000000 BTC on Coinbase for 5000 EUR.
	qBTC, pBTC := "0.10000000", "50000.00"
	_, _, _ = ledgerSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventBuy, TradeDate: "2026-01-20", PrimaryAccountID: coinbaseCrypto.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: coinbaseCrypto.ID, InstrumentID: &instBTC.ID, LegRole: ledger.LegPosition, Quantity: &qBTC, UnitPrice: &pBTC, Amount: "5000.00", Currency: "EUR"},
			{AccountID: coinbaseCash.ID, LegRole: ledger.LegCash, Amount: "-5000.00", Currency: "EUR"},
		},
	}, "buy-btc")

	// Credit draw 3000 EUR -> net worth unchanged!
	_, _, _ = ledgerSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventCreditDraw, TradeDate: "2026-01-22", PrimaryAccountID: flatexCredit.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: flatexCash.ID, LegRole: ledger.LegCash, Amount: "3000.00", Currency: "EUR"},
			{AccountID: flatexCredit.ID, LegRole: ledger.LegCash, Amount: "-3000.00", Currency: "EUR"},
		},
	}, "credit-draw")

	// Test EUR venue priority: insert NASDAQ (USD 132 @ FX 1.10 = 120 EUR) AND Börse Stuttgart XSTU (EUR 125.00) on 2026-02-01.
	// Börse Stuttgart (XSTU, EUR) MUST win over NASDAQ+FX!
	_ = mdSvc.UpsertFXQuotes(ctx, []marketdata.FXQuoteInput{{
		BaseCurrency: "EUR", QuoteCurrency: "USD", Source: "ECB_FX", QuoteDate: "2026-02-01", Rate: "1.1000", Convention: "QUOTE_PER_EUR",
	}})
	_ = mdSvc.UpsertPriceQuotes(ctx, []marketdata.PriceQuoteInput{
		{InstrumentID: instETF.ID, Venue: marketdata.VenueNASDAQ, Source: "SYN_FEED", QuoteDate: "2026-02-01", Currency: "USD", Price: "132.00"},
		{InstrumentID: instETF.ID, Venue: marketdata.VenueBoerseStuttgart, Source: "SYN_FEED", QuoteDate: "2026-02-01", Currency: "EUR", Price: "125.00"},
		// Stale BTC quote (>1 day old on 2026-02-01) -> explicitly marked STALE!
		{InstrumentID: instBTC.ID, Venue: marketdata.VenueCoinbaseSpot, Source: "SYN_FEED", QuoteDate: "2026-01-25", Currency: "EUR", Price: "60000.00"},
	})

	positions, summary, err := eng.EvaluatePositions(ctx, "all", "2026-02-01")
	if err != nil {
		t.Fatal(err)
	}
	// Verify Börse Stuttgart (125 EUR * 100 = 12500 EUR) won over NASDAQ USD,
	// BTC (0.1 * 60000 = 6000 EUR) is marked STALE,
	// Missing ETC has marketValueEUR = nil and missingCount = 1 (PARTIAL status!).
	if summary.Status != "PARTIAL" || summary.MissingCount != 1 || summary.StaleCount != 1 {
		t.Fatalf("expected PARTIAL missing=1 stale=1, got status=%s missing=%d stale=%d", summary.Status, summary.MissingCount, summary.StaleCount)
	}
	// Assets = 12500 + 6000 = 18500.00; Cash = 20000 - 10000 - 1000 - 5000 + 3000 = 7000.00; Liabilities = 3000.00; Net = 22500.00!
	if summary.AssetsEUR != "18500.00" || summary.CashEUR != "7000.00" || summary.LiabilitiesEUR != "3000.00" || summary.NetEUR != "22500.00" {
		t.Fatalf("unexpected EUR balance: %+v", summary)
	}
	// K12: Without any configured lending factor rule, collateral MUST be 0.00 and headroom -3000.00 (NEVER 60% fallback!).
	if summary.Credit.EligibleCollateralEUR != "0.00" || summary.Credit.CreditHeadroomEUR != "-3000.00" || summary.Credit.MissingFactorCount != 1 {
		t.Fatalf("K12: without lending rule expected 0.00 collateral / -3000.00 headroom, got %+v", summary.Credit)
	}
	// Now explicitly configure a 60% lending factor for the Flatex ETF -> 12500 * 60% = 7500.00 collateral, 4500.00 headroom (Coinbase BTC still 0.00)!
	if err := store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO instrument_lending_factors (id, instrument_id, venue, lending_factor, rule_source, valid_from, notes, created_at)
			VALUES ('val-test-lf-60', ?, '', '0.6000', 'USER_CONFIGURED', '2026-01-01', 'Explicit 60% test rule', '2026-01-01T00:00:00Z')
		`, instETF.ID); err != nil {
			return err
		}
		_, _ = tx.ExecContext(ctx, `UPDATE valuation_snapshots SET valid = 0 WHERE valid = 1`)
		_, err := db.BumpInputRevisionTx(ctx, tx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	positions, summary, err = eng.EvaluatePositions(ctx, "all", "2026-02-01")
	if err != nil {
		t.Fatal(err)
	}
	if summary.Credit.EligibleCollateralEUR != "7500.00" || summary.Credit.CreditHeadroomEUR != "4500.00" {
		t.Fatalf("expected Flatex-only collateral 7500.00 / headroom 4500.00 with explicit 60%% rule, got %+v", summary.Credit)
	}
	for _, p := range positions {
		if p.InstrumentID == instETF.ID && p.Venue != marketdata.VenueBoerseStuttgart {
			t.Fatalf("expected Börse Stuttgart XSTU to take priority over USD NASDAQ, got %s", p.Venue)
		}
		if p.InstrumentID == instMissing.ID && (p.MarketValueEUR != nil || p.QuoteQuality != marketdata.QualityMissing) {
			t.Fatalf("missing quote must stay nil with MISSING status, got %+v", p)
		}
		if p.InstrumentID == instBTC.ID && p.QuoteQuality != marketdata.QualityStale {
			t.Fatalf("7-day old crypto quote must be STALE, got %s", p.QuoteQuality)
		}
	}

	// Now add XETRA quote (EUR 126.00) on same day -> XETRA (prio 10) MUST take precedence over XSTU (prio 20) AND invalidate snapshot!
	validBefore, _ := eng.GetValidSnapshotCount(ctx, "2026-02-01")
	if validBefore < 1 {
		t.Fatalf("expected cached valid snapshot before quote update")
	}
	_ = mdSvc.UpsertPriceQuotes(ctx, []marketdata.PriceQuoteInput{
		{InstrumentID: instETF.ID, Venue: marketdata.VenueXetra, Source: "SYN_FEED", QuoteDate: "2026-02-01", Currency: "EUR", Price: "126.00"},
	})
	validAfterQuote, _ := eng.GetValidSnapshotCount(ctx, "2026-02-01")
	if validAfterQuote != 0 {
		t.Fatalf("quote upsert must invalidate snapshots >= quote_date, still had %d valid", validAfterQuote)
	}
	_, summaryXetra, _ := eng.EvaluatePositions(ctx, "all", "2026-02-01")
	if summaryXetra.AssetsEUR != "18600.00" {
		t.Fatalf("expected XETRA 126*100 + 6000 = 18600.00, got %s", summaryXetra.AssetsEUR)
	}

	// Historical Ledger Correction (Storno+Ersatz on 2026-01-15) MUST invalidate cached snapshot on 2026-02-01!
	q110 := "110.00"
	_, _, err = ledgerSvc.ReverseAndReplace(ctx, buyEv.ID, ledger.RevisionInput{
		Reason: "Korrektur Stueckzahl 100 -> 110",
		Replacement: &ledger.PostEventInput{
			EventType: ledger.EventBuy, TradeDate: "2026-01-15", PrimaryAccountID: flatexDepot.ID, SourceType: "MANUAL",
			Legs: []ledger.LegInput{
				{AccountID: flatexDepot.ID, InstrumentID: &instETF.ID, LegRole: ledger.LegPosition, Quantity: &q110, UnitPrice: &p100, Amount: "11000.00", Currency: "EUR"},
				{AccountID: flatexCash.ID, LegRole: ledger.LegCash, Amount: "-11000.00", Currency: "EUR"},
			},
		},
	}, "rev-val-invalidation")
	if err != nil {
		t.Fatalf("reversal failed: %v", err)
	}
	validAfterCorrection, _ := eng.GetValidSnapshotCount(ctx, "2026-01-15")
	if validAfterCorrection != 0 {
		t.Fatalf("historical correction MUST invalidate cached valuation snapshots >= trade_date, found %d", validAfterCorrection)
	}
	_, summaryAfterCorr, _ := eng.EvaluatePositions(ctx, "all", "2026-02-01")
	// ETF now 110 * 126 = 13860 + BTC 6000 = 19860 assets; cash reduced by 1000 -> 6000; net = 22860.00!
	if summaryAfterCorr.AssetsEUR != "19860.00" || summaryAfterCorr.CashEUR != "6000.00" || summaryAfterCorr.NetEUR != "22860.00" {
		t.Fatalf("expected updated valuation after historical correction (19860/6000/22860), got %+v", summaryAfterCorr)
	}

	// Verify WAL threshold checkpoint avoids unnecessary TRUNCATE I/O on small DB.
	triggered, err := store.CheckpointIfWALExceeds(ctx, db.DefaultWALThresholdBytes)
	if err != nil {
		t.Fatal(err)
	}
	if triggered {
		t.Fatalf("expected small WAL (%d bytes) NOT to trigger unnecessary TRUNCATE checkpoint", store.WALSizeBytes())
	}
}
