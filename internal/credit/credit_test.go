package credit_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"dev.openportfolio/app/internal/account"
	"dev.openportfolio/app/internal/costbasis"
	"dev.openportfolio/app/internal/credit"
	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/ledger"
	"dev.openportfolio/app/internal/marketdata"
	"dev.openportfolio/app/internal/valuation"
)

// TestM4CreditGoldenCases verifies independently calculated M4 credit, collateral, historical factor,
// stress simulation, trade simulation, zero-mutation, credit-draw TWR invariance, and strict Coinbase isolation rules.
func TestM4CreditGoldenCases(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "m4_golden.sqlite"))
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

	// Accounts: Flatex Depot + Cash + Credit, Coinbase Crypto + Cash
	flatexDepot, _ := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Depot", Provider: account.ProviderFlatex, AccountType: account.AccountTypeDepot, Currency: "EUR", CollateralEligible: true,
	})
	flatexCash, _ := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Cash", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCash, Currency: "EUR", CollateralEligible: true,
	})
	flatexCredit, _ := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Kredit", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCreditFacility, Currency: "EUR", CollateralEligible: false,
	})
	cbCrypto, _ := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Coinbase Crypto", Provider: account.ProviderCoinbase, AccountType: account.AccountTypeCrypto, Currency: "EUR", CollateralEligible: false,
	})
	cbCash, _ := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Coinbase Cash", Provider: account.ProviderCoinbase, AccountType: account.AccountTypeCash, Currency: "EUR", CollateralEligible: false,
	})

	// Contract limit = 50,000.00 EUR so we can test BOTH collateral-bound AND contract-limit-bound!
	fac, err := acctSvc.CreateCreditFacility(ctx, account.CreateCreditFacilityInput{
		Name: "Flatex Wertpapierkredit Test", CreditAccountID: flatexCredit.ID, ContractCurrency: "EUR",
		CreditLimit: "50000.00", RuleVersion: "M4_GOLDEN_V1", CollateralAccountIDs: []string{flatexDepot.ID},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Instruments:
	// 1. ETF (XETRA): 400 @ 100 = 40,000 EUR; lending factor changes historically: 70% in 2025 -> 60% in 2026!
	// 2. Equity (XSTU): 200 @ 150 = 30,000 EUR; lending factor 50% -> 15,000 EUR
	// 3. Gold ETC (XETRA): 100 @ 100 = 10,000 EUR; NO lending factor configured -> MUST yield 0.00 EUR collateral + MISSING status!
	// 4. Missing-Quote ETF: 50 units, NO quote -> MUST yield 0.00 EUR collateral + MISSING quote!
	// 5. Bitcoin on Coinbase: 1.0 BTC @ 80,000 EUR -> MUST NEVER enter Flatex collateral!
	isinETF, isinEQ, isinGold, isinNoQ := "IE00M4ETF001", "DE00M4EQ0002", "DE00M4GOLD03", "IE00M4NOQ004"
	instETF, _ := acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{Name: "World ETF", AssetClass: account.AssetClassETF, ISIN: &isinETF, QuantityScale: 2})
	instEQ, _ := acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{Name: "Tech Equity", AssetClass: account.AssetClassEquity, ISIN: &isinEQ, QuantityScale: 2})
	instGold, _ := acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{Name: "Physical Gold ETC", AssetClass: account.AssetClassETC, ISIN: &isinGold, QuantityScale: 2})
	instNoQ, _ := acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{Name: "Unquoted ETF", AssetClass: account.AssetClassETF, ISIN: &isinNoQ, QuantityScale: 2})
	netBTC, symBTC := "BITCOIN", "BTC"
	instBTC, _ := acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{Name: "Bitcoin", AssetClass: account.AssetClassCrypto, CryptoNetwork: &netBTC, CryptoAssetID: &symBTC, QuantityScale: 8})

	// Seed deposits & buys on 2025-06-01
	_, _, _ = ledgerSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventDeposit, TradeDate: "2025-06-01", PrimaryAccountID: flatexCash.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{{AccountID: flatexCash.ID, LegRole: ledger.LegCash, Amount: "100000.00", Currency: "EUR"}},
	}, "m4-dep-flx")
	_, _, _ = ledgerSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventDeposit, TradeDate: "2025-06-01", PrimaryAccountID: cbCash.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{{AccountID: cbCash.ID, LegRole: ledger.LegCash, Amount: "85000.00", Currency: "EUR"}},
	}, "m4-dep-cb")

	buy := func(key, acctID, cashID, instID, qty, price, gross string) {
		q, p := qty, price
		_, _, err := ledgerSvc.PostEvent(ctx, ledger.PostEventInput{
			EventType: ledger.EventBuy, TradeDate: "2025-06-01", PrimaryAccountID: acctID, SourceType: "MANUAL",
			Legs: []ledger.LegInput{
				{AccountID: acctID, InstrumentID: &instID, LegRole: ledger.LegPosition, Quantity: &q, UnitPrice: &p, Amount: gross, Currency: "EUR"},
				{AccountID: cashID, LegRole: ledger.LegCash, Amount: "-" + gross, Currency: "EUR"},
			},
		}, key)
		if err != nil {
			t.Fatalf("buy %s: %v", key, err)
		}
	}
	buy("b-etf", flatexDepot.ID, flatexCash.ID, instETF.ID, "400.00", "100.00", "40000.00")
	buy("b-eq", flatexDepot.ID, flatexCash.ID, instEQ.ID, "200.00", "150.00", "30000.00")
	buy("b-gold", flatexDepot.ID, flatexCash.ID, instGold.ID, "100.00", "100.00", "10000.00")
	buy("b-btc", cbCrypto.ID, cbCash.ID, instBTC.ID, "1.00000000", "80000.00", "80000.00")

	// Daily flat quotes across 2025-06-01..2026-06-15 so MC-04 tests true credit-draw/repay TWR neutrality
	// on a 100% completely quoted portfolio (separate from the unquoted K07 gap position added right after!).
	var flatQuotes []marketdata.PriceQuoteInput
	qStart, _ := time.Parse("2006-01-02", "2025-06-01")
	qEnd, _ := time.Parse("2006-01-02", "2026-06-15")
	for d := qStart; !d.After(qEnd); d = d.AddDate(0, 0, 1) {
		dt := d.Format("2006-01-02")
		flatQuotes = append(flatQuotes,
			marketdata.PriceQuoteInput{InstrumentID: instETF.ID, Venue: marketdata.VenueXetra, Source: "SYN", QuoteDate: dt, Currency: "EUR", Price: "100.00"},
			marketdata.PriceQuoteInput{InstrumentID: instEQ.ID, Venue: marketdata.VenueBoerseStuttgart, Source: "SYN", QuoteDate: dt, Currency: "EUR", Price: "150.00"},
			marketdata.PriceQuoteInput{InstrumentID: instGold.ID, Venue: marketdata.VenueXetra, Source: "SYN", QuoteDate: dt, Currency: "EUR", Price: "100.00"},
			marketdata.PriceQuoteInput{InstrumentID: instBTC.ID, Venue: marketdata.VenueCoinbaseSpot, Source: "SYN", QuoteDate: dt, Currency: "EUR", Price: "80000.00"},
		)
	}
	if err := mdSvc.UpsertPriceQuotes(ctx, flatQuotes); err != nil {
		t.Fatalf("seed flat quotes: %v", err)
	}

	// MC-04: Draw 25,000 EUR credit on 2025-12-15 and repay 5,000 EUR on 2026-01-10 -> net booked credit = 20,000.00 EUR!
	_, _, err = ledgerSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventCreditDraw, TradeDate: "2025-12-15", PrimaryAccountID: flatexCredit.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: flatexCredit.ID, LegRole: ledger.LegCash, Amount: "-25000.00", Currency: "EUR"},
			{AccountID: flatexCash.ID, LegRole: ledger.LegCash, Amount: "25000.00", Currency: "EUR"},
		},
	}, "m4-draw-1")
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = ledgerSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventCreditRepay, TradeDate: "2026-01-10", PrimaryAccountID: flatexCredit.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: flatexCredit.ID, LegRole: ledger.LegCash, Amount: "5000.00", Currency: "EUR"},
			{AccountID: flatexCash.ID, LegRole: ledger.LegCash, Amount: "-5000.00", Currency: "EUR"},
		},
	}, "m4-repay-1")
	if err != nil {
		t.Fatal(err)
	}
	// Verify MC-04 (completely quoted): Credit draw + repayment MUST produce 0.00% TWR (no artificial performance change)!
	perfCheck, err := valEng.GetPerformance(ctx, "flatex", "2025-06-01", "2026-01-10")
	if err != nil {
		t.Fatal(err)
	}
	if perfCheck.Status != "COMPUTED" || perfCheck.TWRPct == nil || *perfCheck.TWRPct != "0.00" {
		t.Fatalf("MC-04 failed: credit draw/repay distorted TWR to status=%s twr=%v (want COMPUTED, 0.00)", perfCheck.Status, perfCheck.TWRPct)
	}

	// Now add unquoted ETF position for MC-02 missing-quote collateral check AND verify K07 suppresses period TWR on missing quotes!
	buy("b-noq", flatexDepot.ID, flatexCash.ID, instNoQ.ID, "50.00", "100.00", "5000.00")
	perfGap, err := valEng.GetPerformance(ctx, "flatex", "2025-06-01", "2026-01-10")
	if err != nil {
		t.Fatal(err)
	}
	if perfGap.Status == "COMPUTED" || perfGap.TWRPct != nil {
		t.Fatalf("K07 check in MC-04 failed: unquoted position must suppress period TWR, got status=%s twr=%v", perfGap.Status, perfGap.TWRPct)
	}

	// Book interest event (120 EUR)
	_, _, err = ledgerSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventInterest, TradeDate: "2026-03-31", PrimaryAccountID: flatexCredit.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: flatexCredit.ID, LegRole: ledger.LegInterest, Amount: "120.00", Currency: "EUR"},
			{AccountID: flatexCash.ID, LegRole: ledger.LegCash, Amount: "-120.00", Currency: "EUR"},
		},
	}, "m4-int-1")
	if err != nil {
		t.Fatal(err)
	}

	// Versioned lending factors:
	// - ETF XETRA: 70% in 2025 (2025-01-01..2025-12-31) -> 60% from 2026-01-01!
	// - Equity XSTU: 50% from 2025-01-01!
	// - Gold ETC: NO factor configured -> missing factor test!
	// - BTC: MUST be rejected if anyone tries to assign a Flatex lending factor!
	if _, err := creditSvc.UpsertLendingFactor(ctx, credit.UpsertLendingFactorInput{
		InstrumentID: instBTC.ID, LendingPct: "50.00", RuleSource: credit.RuleSourceUserConfigured, ValidFrom: "2025-01-01",
	}); err == nil {
		t.Fatalf("MC-07 failed: expected error when assigning lending factor to crypto BTC")
	}

	end2025 := "2025-12-31"
	_, _ = creditSvc.UpsertLendingFactor(ctx, credit.UpsertLendingFactorInput{
		InstrumentID: instETF.ID, Venue: "XETRA", LendingPct: "70.00", RuleSource: credit.RuleSourceUserConfigured, ValidFrom: "2025-01-01", ValidTo: &end2025,
	})
	_, _ = creditSvc.UpsertLendingFactor(ctx, credit.UpsertLendingFactorInput{
		InstrumentID: instETF.ID, Venue: "XETRA", LendingPct: "60.00", RuleSource: credit.RuleSourceUserConfigured, ValidFrom: "2026-01-01",
	})
	_, _ = creditSvc.UpsertLendingFactor(ctx, credit.UpsertLendingFactorInput{
		InstrumentID: instEQ.ID, Venue: "XSTU", LendingPct: "50.00", RuleSource: credit.RuleSourceUserConfigured, ValidFrom: "2025-01-01",
	})
	_, _ = creditSvc.UpsertInterestRate(ctx, credit.UpsertInterestRateInput{
		FacilityID: fac.ID, AnnualRatePct: "6.00", RuleSource: credit.RuleSourceUserConfigured, ValidFrom: "2025-01-01",
	})
	// Reported snapshot with 1,000 EUR open order reservation & 25,000 EUR broker-reported availability
	_, _ = creditSvc.UpsertReportedSnapshot(ctx, credit.UpsertReportedSnapshotInput{
		FacilityID: fac.ID, AsOf: "2026-06-15", ReportedAvailableEUR: "17500.00", OpenOrdersReservedEUR: "1000.00", OtherRestrictionsEUR: "0.00", SourceLabel: "Flatex Web Test",
	})

	// === MC-01a: Collateral-Bound Case (2026-06-15) ===
	// ETF: 40,000 * 60% = 24,000; EQ: 30,000 * 50% = 15,000; Gold ETC (no factor): 0; Unquoted ETF (no quote): 0; BTC (Coinbase excluded): 0!
	// Total Collateral = 39,000.00 < Contract Limit 50,000.00 -> COLLATERAL_BOUND, Effective Line = 39,000.00!
	// Booked Credit = 20,000.00 + 1,000.00 Open Orders Reserved = 21,000.00 obligation!
	// Available Credit = 39,000 - 21,000 = 18,000.00 EUR!
	// Broker Reported = 17,500.00 -> Delta = -500.00 EUR!
	// Critical Drop d* = (1 - 21,000 / 39,000) * 100 = 46.1538... -> 46.15%!
	// Projected annual interest = 20,000 * 6.00% = 1,200.00 EUR (100.00/mo); Booked interest = 120.00 EUR!
	risk2026, err := creditSvc.GetCreditRisk(ctx, "2026-06-15")
	if err != nil {
		t.Fatal(err)
	}
	cm := risk2026.CalculatedModel
	if cm.TotalCollateralValueEUR != "39000.00" || cm.EffectiveCreditLineEUR != "39000.00" || cm.LimitingFactor != "COLLATERAL_BOUND" {
		t.Fatalf("MC-01a collateral-bound mismatch: %+v", cm)
	}
	if cm.BookedCreditBalanceEUR != "20000.00" || cm.OpenOrdersReservedEUR != "1000.00" || cm.AvailableCreditEUR != "18000.00" {
		t.Fatalf("MC-01a available credit mismatch: %+v", cm)
	}
	if cm.CriticalDropPct == nil || *cm.CriticalDropPct != "46.15" {
		t.Fatalf("MC-01a critical drop mismatch: got %v, want 46.15", cm.CriticalDropPct)
	}
	if !risk2026.BrokerReported.Available || *risk2026.BrokerReported.DeltaToCalculatedEUR != "-500.00" {
		t.Fatalf("MC-01a broker reported delta mismatch: %+v", risk2026.BrokerReported)
	}
	if risk2026.InterestAndCosts.BookedInterestEUR != "120.00" || *risk2026.InterestAndCosts.ProjectedAnnualInterestEUR != "1200.00" {
		t.Fatalf("MC-01a interest mismatch: %+v", risk2026.InterestAndCosts)
	}
	if risk2026.MissingQuoteCount != 1 || risk2026.MissingFactorCount != 2 { // Gold ETC + Unquoted ETF lack lending factors
		t.Fatalf("MC-02 missing counters mismatch: quotes=%d factors=%d", risk2026.MissingQuoteCount, risk2026.MissingFactorCount)
	}
	if cm.ExcludedCoinbaseTotalEUR != "85000.00" { // 80k BTC + 5k Coinbase Cash
		t.Fatalf("MC-07 excluded Coinbase total mismatch: got %s, want 85000.00", cm.ExcludedCoinbaseTotalEUR)
	}

	// === MC-03: Historical Lending Factor Change (2025-12-15 -> ETF was 70% = 28,000 + EQ 15,000 = 43,000!) ===
	hist, err := creditSvc.GetCreditHistory(ctx, "2025-12-15", "2026-06-15")
	if err != nil {
		t.Fatal(err)
	}
	if hist.TotalBookedInterest != "120.00" || len(hist.Series) < 2 {
		t.Fatalf("MC-03 credit history mismatch: interest=%s len=%d", hist.TotalBookedInterest, len(hist.Series))
	}
	if hist.Series[0].TotalCollateralValueEUR != "43000.00" || hist.Series[len(hist.Series)-1].TotalCollateralValueEUR != "39000.00" {
		t.Fatalf("MC-03 historical factor change not reflected: first=%s last=%s (want 43000.00 -> 39000.00)",
			hist.Series[0].TotalCollateralValueEUR, hist.Series[len(hist.Series)-1].TotalCollateralValueEUR)
	}

	// === MC-01b: Contract-Limit-Bound Case ===
	// Raise ETF lending factor to 90% (36k) and EQ to 80% (24k) -> Total Collateral = 60,000 > 50,000 Contract Limit!
	// Effective Credit Line MUST be capped at 50,000.00 (CONTRACT_LIMIT_BOUND)!
	// Available Credit = 50,000 - 21,000 = 29,000.00, while Safety Buffer = 60,000 - 21,000 = 39,000.00!
	_, _ = creditSvc.UpsertLendingFactor(ctx, credit.UpsertLendingFactorInput{
		InstrumentID: instETF.ID, Venue: "XETRA", LendingPct: "90.00", RuleSource: credit.RuleSourceUserConfigured, ValidFrom: "2026-07-01",
	})
	_, _ = creditSvc.UpsertLendingFactor(ctx, credit.UpsertLendingFactorInput{
		InstrumentID: instEQ.ID, Venue: "XSTU", LendingPct: "80.00", RuleSource: credit.RuleSourceUserConfigured, ValidFrom: "2026-07-01",
	})
	riskCap, err := creditSvc.GetCreditRisk(ctx, "2026-07-02")
	if err != nil {
		t.Fatal(err)
	}
	if riskCap.CalculatedModel.TotalCollateralValueEUR != "60000.00" ||
		riskCap.CalculatedModel.EffectiveCreditLineEUR != "50000.00" ||
		riskCap.CalculatedModel.LimitingFactor != "CONTRACT_LIMIT_BOUND" ||
		riskCap.CalculatedModel.AvailableCreditEUR != "29000.00" ||
		riskCap.CalculatedModel.SafetyBufferEUR != "39000.00" {
		t.Fatalf("MC-01b contract-limit-bound mismatch: %+v", riskCap.CalculatedModel)
	}

	// === MC-05 & MC-06: Stress Simulation + Trade Simulation + Zero-Mutation Guarantee ===
	var evCountBefore int
	_ = store.ReadDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM ledger_events`).Scan(&evCountBefore)

	// Combined Stress on 2026-06-15:
	// - Asset class drops: EQUITY -50% (30k -> 15k), ETF -40% (40k -> 24k)
	// - Global lending reduction: -10 pp (ETF 60%->50%, EQ 50%->40%)
	//   Stressed Collateral = ETF (24k * 50% = 12,000) + EQ (15k * 40% = 6,000) = 18,000.00!
	// - Credit delta: +5,000 EUR draw -> Booked = 25,000 + 1,000 open orders = 26,000 obligation!
	// - Available = 18,000 - 26,000 = -8,000.00 -> SHORTFALL of 8,000.00 EUR!
	// - Interest delta: +2.00 pp (6% -> 8%) -> Annual interest = 25,000 * 8% = 2,000.00 EUR!
	stressRes, err := creditSvc.SimulateStress(ctx, credit.StressRequest{
		AsOf:                      "2026-06-15",
		AssetClassDrops:           map[string]string{"EQUITY": "50.00", "ETF": "40.00"},
		GlobalLendingReductionPct: "10.00",
		CreditDeltaEUR:            "5000.00",
		InterestRateDeltaPct:      "2.00",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !stressRes.SimulationOnly || !stressRes.NonBinding {
		t.Fatalf("MC-05 simulation flags must be true")
	}
	st := stressRes.Stressed
	if st.TotalCollateralValueEUR != "18000.00" || st.AvailableCreditEUR != "-8000.00" || st.ShortfallEUR != "8000.00" || st.RiskStatus != "SHORTFALL" {
		t.Fatalf("MC-05 stressed shortfall mismatch: %+v", st)
	}
	if st.ProjectedAnnualInterestEUR == nil || *st.ProjectedAnnualInterestEUR != "2000.00" {
		t.Fatalf("MC-05 stressed interest mismatch: %v (want 2000.00)", st.ProjectedAnnualInterestEUR)
	}

	// MC-06 Trade Simulation: BUY 10,000 EUR of ETF (60% lending) on CREDIT + 10.00 EUR fee on 2026-06-15:
	// - Collateral increases by +6,000.00 (39k -> 45k)
	// - Booked credit increases by +10,010.00 (20k -> 30,010)
	// - Net available credit delta = +6,000 - 10,010 = -4,010.00 (18,000 -> 13,990.00), feasible = true!
	tradeRes, err := creditSvc.SimulateTrade(ctx, credit.TradeSimulationRequest{
		AsOf: "2026-06-15", Side: "BUY", InstrumentID: instETF.ID, GrossAmountEUR: "10000.00", FeeEUR: "10.00", FundingSource: "CREDIT",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !tradeRes.Feasible || tradeRes.CollateralDeltaEUR != "6000.00" || tradeRes.CreditBalanceDeltaEUR != "10010.00" || tradeRes.AvailableCreditDeltaEUR != "-4010.00" || tradeRes.After.AvailableCreditEUR != "13990.00" {
		t.Fatalf("MC-06 buy trade simulation mismatch: %+v", tradeRes)
	}

	// MC-07: Trade simulation on Coinbase BTC MUST be rejected with COINBASE_COLLATERAL_FORBIDDEN!
	if _, err := creditSvc.SimulateTrade(ctx, credit.TradeSimulationRequest{
		AsOf: "2026-06-15", Side: "BUY", InstrumentID: instBTC.ID, GrossAmountEUR: "5000.00", FundingSource: "CREDIT",
	}); err == nil {
		t.Fatalf("MC-07 failed: expected crypto trade collateral simulation to be rejected")
	}

	// Zero-mutation check: ledger_events count MUST be unchanged!
	var evCountAfter int
	_ = store.ReadDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM ledger_events`).Scan(&evCountAfter)
	if evCountBefore != evCountAfter {
		t.Fatalf("MC-06 zero-mutation violated: events before=%d after=%d", evCountBefore, evCountAfter)
	}
}
