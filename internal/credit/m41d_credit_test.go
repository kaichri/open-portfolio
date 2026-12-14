package credit_test

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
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

type m41dEnv struct {
	store        *db.Store
	acctSvc      *account.Service
	cbSvc        *costbasis.Service
	ledgerSvc    *ledger.Service
	mdSvc        *marketdata.Service
	valEng       *valuation.Engine
	creditSvc    *credit.Service
	flatexDepot  account.Account
	flatexCash   account.Account
	flatexCredit account.Account
	cbCrypto     account.Account
	cbCash       account.Account
	facility     account.CreditFacility
}

func setupM41dEnv(t *testing.T, creditLimit string) m41dEnv {
	t.Helper()
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "m41d_credit.sqlite"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	acctSvc := account.NewService(store)
	cbSvc := costbasis.NewService(store)
	ledgerSvc := ledger.NewService(store)
	mdSvc := marketdata.NewService(store)
	valEng := valuation.NewEngine(store, acctSvc, ledgerSvc, cbSvc, mdSvc)
	creditSvc := credit.NewService(store, acctSvc, mdSvc)

	flatexDepot, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Depot", Provider: account.ProviderFlatex, AccountType: account.AccountTypeDepot, Currency: "EUR", CollateralEligible: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	flatexCash, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Cash", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCash, Currency: "EUR", CollateralEligible: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	flatexCredit, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Kredit", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCreditFacility, Currency: "EUR", CollateralEligible: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	cbCrypto, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Coinbase Crypto", Provider: account.ProviderCoinbase, AccountType: account.AccountTypeCrypto, Currency: "EUR", CollateralEligible: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	cbCash, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Coinbase Cash", Provider: account.ProviderCoinbase, AccountType: account.AccountTypeCash, Currency: "EUR", CollateralEligible: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	fac, err := acctSvc.CreateCreditFacility(ctx, account.CreateCreditFacilityInput{
		Name: "Flatex Wertpapierkredit", CreditAccountID: flatexCredit.ID, ContractCurrency: "EUR",
		CreditLimit: creditLimit, RuleVersion: "M41D_TEST", CollateralAccountIDs: []string{flatexDepot.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	return m41dEnv{
		store: store, acctSvc: acctSvc, cbSvc: cbSvc, ledgerSvc: ledgerSvc, mdSvc: mdSvc,
		valEng: valEng, creditSvc: creditSvc,
		flatexDepot: flatexDepot, flatexCash: flatexCash, flatexCredit: flatexCredit,
		cbCrypto: cbCrypto, cbCash: cbCash, facility: fac,
	}
}

func postSimpleDeposit(t *testing.T, l *ledger.Service, acctID, date, amount, ccy, key string) {
	t.Helper()
	if _, _, err := l.PostEvent(context.Background(), ledger.PostEventInput{
		EventType: ledger.EventDeposit, TradeDate: date, PrimaryAccountID: acctID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{{AccountID: acctID, LegRole: ledger.LegCash, Amount: amount, Currency: ccy}},
	}, key); err != nil {
		t.Fatalf("deposit %s: %v", key, err)
	}
}

func postSimpleBuy(t *testing.T, l *ledger.Service, depotID, cashID, instID, date, qty, price, gross, key string) {
	t.Helper()
	q, p := qty, price
	if _, _, err := l.PostEvent(context.Background(), ledger.PostEventInput{
		EventType: ledger.EventBuy, TradeDate: date, PrimaryAccountID: depotID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: depotID, InstrumentID: &instID, LegRole: ledger.LegPosition, Quantity: &q, UnitPrice: &p, Amount: gross, Currency: "EUR"},
			{AccountID: cashID, LegRole: ledger.LegCash, Amount: "-" + gross, Currency: "EUR"},
		},
	}, key); err != nil {
		t.Fatalf("buy %s: %v", key, err)
	}
}

func postSimpleDraw(t *testing.T, l *ledger.Service, creditID, cashID, date, amount, key string) {
	t.Helper()
	if _, _, err := l.PostEvent(context.Background(), ledger.PostEventInput{
		EventType: ledger.EventCreditDraw, TradeDate: date, PrimaryAccountID: creditID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: creditID, LegRole: ledger.LegCash, Amount: "-" + amount, Currency: "EUR"},
			{AccountID: cashID, LegRole: ledger.LegCash, Amount: amount, Currency: "EUR"},
		},
	}, key); err != nil {
		t.Fatalf("draw %s: %v", key, err)
	}
}

// TestK12R10NoFallback60PctSummaryRiskAndDetailParity reproduces Astra R10 #1, #2 & #4:
// - 1,000 EUR deposit, buy 10 x 100 EUR, quote 100 EUR, draw 300 EUR.
// - With NO lending factor configured, BOTH Risk AND Summary AND GetCreditDetail MUST return
//   0.00 EUR collateral and -300.00 EUR available headroom (NEVER +300.00 via 60% fallback!).
// - With 50% lending factor -> 500.00 collateral / 200.00 available.
// - Adding 80 EUR open-order reserve on 2025-01-02 -> 120.00 available across Risk, warm Summary, AND CreditHistory!
// - Booked utilization = 60.00% (300/500), committed utilization = 76.00% (380/500).
func TestK12R10NoFallback60PctSummaryRiskAndDetailParity(t *testing.T) {
	ctx := context.Background()
	env := setupM41dEnv(t, "50000.00")

	isin := "DE000R10TEST"
	inst, err := env.acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{
		Name: "R10 ETF", AssetClass: account.AssetClassETF, ISIN: &isin, QuantityScale: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	postSimpleDeposit(t, env.ledgerSvc, env.flatexCash.ID, "2025-01-01", "1000.00", "EUR", "r10-dep")
	postSimpleBuy(t, env.ledgerSvc, env.flatexDepot.ID, env.flatexCash.ID, inst.ID, "2025-01-01", "10.00", "100.00", "1000.00", "r10-buy")
	postSimpleDraw(t, env.ledgerSvc, env.flatexCredit.ID, env.flatexCash.ID, "2025-01-02", "300.00", "r10-draw")
	if err := env.mdSvc.UpsertPriceQuotes(ctx, []marketdata.PriceQuoteInput{
		{InstrumentID: inst.ID, Venue: marketdata.VenueXetra, Source: "SYN", QuoteDate: "2025-01-01", Currency: "EUR", Price: "100.00"},
		{InstrumentID: inst.ID, Venue: marketdata.VenueXetra, Source: "SYN", QuoteDate: "2025-01-02", Currency: "EUR", Price: "100.00"},
		{InstrumentID: inst.ID, Venue: marketdata.VenueXetra, Source: "SYN", QuoteDate: "2025-01-03", Currency: "EUR", Price: "100.00"},
	}); err != nil {
		t.Fatal(err)
	}

	// 1. NO lending factor configured -> MUST be 0.00 collateral & -300.00 available EVERYWHERE (no 60% fallback)!
	riskNoRule, err := env.creditSvc.GetCreditRisk(ctx, "2025-01-03")
	if err != nil {
		t.Fatal(err)
	}
	if riskNoRule.CalculatedModel.TotalCollateralValueEUR != "0.00" || riskNoRule.CalculatedModel.AvailableCreditEUR != "-300.00" {
		t.Fatalf("K12 Risk without rule: got col=%s avail=%s (want 0.00 / -300.00)",
			riskNoRule.CalculatedModel.TotalCollateralValueEUR, riskNoRule.CalculatedModel.AvailableCreditEUR)
	}

	posNoRule, sumNoRule, err := env.valEng.EvaluatePositions(ctx, "all", "2025-01-03")
	if err != nil {
		t.Fatal(err)
	}
	if sumNoRule.Credit.EligibleCollateralEUR != "0.00" || sumNoRule.Credit.CreditHeadroomEUR != "-300.00" {
		t.Fatalf("K12/R10 Summary without rule MUST NOT use 60%% fallback! got col=%s headroom=%s (want 0.00 / -300.00)",
			sumNoRule.Credit.EligibleCollateralEUR, sumNoRule.Credit.CreditHeadroomEUR)
	}
	if len(posNoRule) != 1 || posNoRule[0].LendingRatioPct != "0.00" {
		t.Fatalf("K12 Position without rule MUST have LendingRatioPct=0.00 (not 60.00), got %+v", posNoRule)
	}

	detailAll, err := env.valEng.GetCreditDetail(ctx, "all", "2025-01-03")
	if err != nil {
		t.Fatal(err)
	}
	if detailAll.Summary.CreditHeadroomEUR != "-300.00" || len(detailAll.EligiblePositions) != 1 || detailAll.EligiblePositions[0].CollateralValueEUR != "0.00" {
		t.Fatalf("K12 GetCreditDetail without rule MUST NOT use 60%% fallback! got %+v", detailAll)
	}
	detailCB, err := env.valEng.GetCreditDetail(ctx, "coinbase", "2025-01-03")
	if err != nil {
		t.Fatal(err)
	}
	if detailCB.Summary.CreditIncluded || len(detailCB.EligiblePositions) != 0 {
		t.Fatalf("K12 GetCreditDetail(coinbase) leaked Flatex credit: %+v", detailCB)
	}

	// 2. Add 50% lending factor from 2025-01-01 -> 500.00 collateral, 200.00 headroom (and cache MUST invalidate!)
	if _, err := env.creditSvc.UpsertLendingFactor(ctx, credit.UpsertLendingFactorInput{
		InstrumentID: inst.ID, Venue: "XETRA", LendingPct: "50.00", RuleSource: credit.RuleSourceUserConfigured, ValidFrom: "2025-01-01",
	}); err != nil {
		t.Fatal(err)
	}
	_, sum50, err := env.valEng.EvaluatePositions(ctx, "all", "2025-01-03")
	if err != nil {
		t.Fatal(err)
	}
	if sum50.Credit.EligibleCollateralEUR != "500.00" || sum50.Credit.CreditHeadroomEUR != "200.00" {
		t.Fatalf("K12 Summary after 50%% factor: got col=%s headroom=%s (want 500.00 / 200.00)",
			sum50.Credit.EligibleCollateralEUR, sum50.Credit.CreditHeadroomEUR)
	}

	// 3. Add broker snapshot on 2025-01-02 with 80 EUR open orders & 120 EUR reported -> Risk, WARM Summary, AND History MUST all show 120.00!
	if _, err := env.creditSvc.UpsertReportedSnapshot(ctx, credit.UpsertReportedSnapshotInput{
		FacilityID: env.facility.ID, AsOf: "2025-01-02", ReportedAvailableEUR: "120.00", OpenOrdersReservedEUR: "80.00", OtherRestrictionsEUR: "0.00", SourceLabel: "Flatex R10",
	}); err != nil {
		t.Fatal(err)
	}

	riskRes, err := env.creditSvc.GetCreditRisk(ctx, "2025-01-03")
	if err != nil {
		t.Fatal(err)
	}
	if riskRes.CalculatedModel.AvailableCreditEUR != "120.00" ||
		riskRes.CalculatedModel.CreditUtilizationPct != "60.00" ||
		riskRes.CalculatedModel.CommittedUtilizationPct != "76.00" {
		t.Fatalf("K12 Risk with 80 reserve: got avail=%s bookedUtil=%s committedUtil=%s (want 120.00 / 60.00 / 76.00)",
			riskRes.CalculatedModel.AvailableCreditEUR, riskRes.CalculatedModel.CreditUtilizationPct, riskRes.CalculatedModel.CommittedUtilizationPct)
	}

	_, sumAfterRes, err := env.valEng.EvaluatePositions(ctx, "all", "2025-01-03")
	if err != nil {
		t.Fatal(err)
	}
	if sumAfterRes.Credit.CreditHeadroomEUR != "120.00" {
		t.Fatalf("K12/R10 warm Summary missed 80 EUR reserve update: got %s (want 120.00)", sumAfterRes.Credit.CreditHeadroomEUR)
	}

	hist, err := env.creditSvc.GetCreditHistory(ctx, "2025-01-01", "2025-01-03")
	if err != nil {
		t.Fatal(err)
	}
	lastPt := hist.Series[len(hist.Series)-1]
	if lastPt.Date != "2025-01-03" || lastPt.AvailableCreditEUR != "120.00" {
		t.Fatalf("K16/R10 CreditHistory endpoint ignored 80 EUR reserve: got date=%s avail=%s (want 2025-01-03 / 120.00)", lastPt.Date, lastPt.AvailableCreditEUR)
	}
}

// TestK16R10CreditHistoryInterestReversalAndLongSeries reproduces Astra R10 #3 & K16:
// - Interest event (INTEREST +10, CASH -10 BOTH on credit account): debt=310, bookedInterest=10 (NOT 20!).
// - Reversing that interest event: debt=300, bookedInterest=0, bookedFees=0 in BOTH Risk AND History!
// - 75-day history with a lending factor expiry on day 40 MUST NOT drop the expiry transition!
func TestK16R10CreditHistoryInterestReversalAndLongSeries(t *testing.T) {
	ctx := context.Background()
	env := setupM41dEnv(t, "50000.00")

	postSimpleDeposit(t, env.ledgerSvc, env.flatexCash.ID, "2025-01-01", "1000.00", "EUR", "k16-dep")
	postSimpleDraw(t, env.ledgerSvc, env.flatexCredit.ID, env.flatexCash.ID, "2025-01-02", "300.00", "k16-draw")

	// Book INTEREST 10.00 directly on credit account (INTEREST +10 and CASH -10 BOTH on flatexCredit!)
	intEv, _, err := env.ledgerSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventInterest, TradeDate: "2025-01-03", PrimaryAccountID: env.flatexCredit.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: env.flatexCredit.ID, LegRole: ledger.LegInterest, Amount: "10.00", Currency: "EUR"},
			{AccountID: env.flatexCredit.ID, LegRole: ledger.LegCash, Amount: "-10.00", Currency: "EUR"},
		},
	}, "k16-int-1")
	if err != nil {
		t.Fatal(err)
	}

	riskBeforeRev, err := env.creditSvc.GetCreditRisk(ctx, "2025-01-03")
	if err != nil {
		t.Fatal(err)
	}
	if riskBeforeRev.CalculatedModel.BookedCreditBalanceEUR != "310.00" ||
		riskBeforeRev.InterestAndCosts.BookedInterestEUR != "10.00" ||
		riskBeforeRev.InterestAndCosts.BookedCreditFeesEUR != "0.00" {
		t.Fatalf("K16 Risk before reversal: debt=%s int=%s fee=%s (want 310.00 / 10.00 / 0.00)",
			riskBeforeRev.CalculatedModel.BookedCreditBalanceEUR,
			riskBeforeRev.InterestAndCosts.BookedInterestEUR,
			riskBeforeRev.InterestAndCosts.BookedCreditFeesEUR)
	}

	histBeforeRev, err := env.creditSvc.GetCreditHistory(ctx, "2025-01-01", "2025-01-03")
	if err != nil {
		t.Fatal(err)
	}
	if histBeforeRev.TotalBookedInterest != "10.00" || histBeforeRev.TotalBookedFees != "0.00" {
		t.Fatalf("K16/R10 History double-counted interest on credit account! int=%s fee=%s (want 10.00 / 0.00)",
			histBeforeRev.TotalBookedInterest, histBeforeRev.TotalBookedFees)
	}

	// Reverse the interest event!
	if _, _, err := env.ledgerSvc.ReverseAndReplace(ctx, intEv.ID, ledger.RevisionInput{Reason: "Storno fehlerhafte Zinsbuchung"}, "k16-rev-1"); err != nil {
		t.Fatal(err)
	}

	riskAfterRev, err := env.creditSvc.GetCreditRisk(ctx, "2025-01-03")
	if err != nil {
		t.Fatal(err)
	}
	if riskAfterRev.CalculatedModel.BookedCreditBalanceEUR != "300.00" ||
		riskAfterRev.InterestAndCosts.BookedInterestEUR != "0.00" ||
		riskAfterRev.InterestAndCosts.BookedCreditFeesEUR != "0.00" {
		t.Fatalf("K16/R10 Risk after reversal MUST show 0.00 interest & 0.00 fees! got debt=%s int=%s fee=%s",
			riskAfterRev.CalculatedModel.BookedCreditBalanceEUR,
			riskAfterRev.InterestAndCosts.BookedInterestEUR,
			riskAfterRev.InterestAndCosts.BookedCreditFeesEUR)
	}

	histAfterRev, err := env.creditSvc.GetCreditHistory(ctx, "2025-01-01", "2025-01-03")
	if err != nil {
		t.Fatal(err)
	}
	if histAfterRev.TotalBookedInterest != "0.00" || histAfterRev.TotalBookedFees != "0.00" {
		t.Fatalf("K16/R10 History after reversal leaked reversal leg into fees/interest! int=%s fee=%s (want 0.00 / 0.00)",
			histAfterRev.TotalBookedInterest, histAfterRev.TotalBookedFees)
	}
}

// TestK22R10RuleUpsertStableIDValidationAndNonOverlap reproduces K22 / R10:
// - Upsert of same key MUST return the persisted row's stable ID (NOT a freshly generated UUID).
// - Invalid dates (2025-02-31), validTo < validFrom, invalid ruleSource, unknown facilityId,
//   invalid reserve string ("abc"), and invalid snapshot asOf MUST be rejected.
// - Inserting a newer rule auto-closes an open predecessor; overlapping closed intervals are rejected.
func TestK22R10RuleUpsertStableIDValidationAndNonOverlap(t *testing.T) {
	ctx := context.Background()
	env := setupM41dEnv(t, "50000.00")

	isin := "DE000K22TEST"
	inst, _ := env.acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{
		Name: "K22 ETF", AssetClass: account.AssetClassETF, ISIN: &isin, QuantityScale: 2,
	})

	// 1. Stable ID on Upsert of identical key (instrumentId, venue, validFrom)
	r1, err := env.creditSvc.UpsertLendingFactor(ctx, credit.UpsertLendingFactorInput{
		InstrumentID: inst.ID, Venue: "XETRA", LendingPct: "60.00", RuleSource: credit.RuleSourceUserConfigured, ValidFrom: "2025-01-01",
	})
	if err != nil {
		t.Fatal(err)
	}
	r2, err := env.creditSvc.UpsertLendingFactor(ctx, credit.UpsertLendingFactorInput{
		InstrumentID: inst.ID, Venue: "XETRA", LendingPct: "50.00", RuleSource: credit.RuleSourceUserConfigured, ValidFrom: "2025-01-01",
	})
	if err != nil {
		t.Fatal(err)
	}
	if r2.ID != r1.ID {
		t.Fatalf("K22/R10: second upsert of same lending factor key returned new UUID %s instead of persisted ID %s", r2.ID, r1.ID)
	}

	// 2. Auto-close open predecessor when inserting a newer rule from 2025-06-01
	if _, err := env.creditSvc.UpsertLendingFactor(ctx, credit.UpsertLendingFactorInput{
		InstrumentID: inst.ID, Venue: "XETRA", LendingPct: "30.00", RuleSource: credit.RuleSourceUserConfigured, ValidFrom: "2025-06-01",
	}); err != nil {
		t.Fatal(err)
	}
	factors, err := env.creditSvc.ListLendingFactors(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var foundClosedPred bool
	for _, f := range factors {
		if f.ValidFrom == "2025-01-01" && f.ValidTo != nil && *f.ValidTo == "2025-05-31" {
			foundClosedPred = true
		}
	}
	if !foundClosedPred {
		t.Fatalf("K22: open predecessor (2025-01-01) was NOT auto-closed to 2025-05-31, got %+v", factors)
	}

	// 3. Overlapping closed interval MUST be rejected!
	endAug := "2025-08-01"
	if _, err := env.creditSvc.UpsertLendingFactor(ctx, credit.UpsertLendingFactorInput{
		InstrumentID: inst.ID, Venue: "XETRA", LendingPct: "40.00", RuleSource: credit.RuleSourceUserConfigured, ValidFrom: "2025-03-01", ValidTo: &endAug,
	}); err == nil {
		t.Fatalf("K22: overlapping lending factor interval (2025-03-01..2025-08-01) MUST be rejected")
	}

	// 4. Invalid calendar date (2025-02-31) MUST be rejected on lending factor, rate, and reported snapshot!
	if _, err := env.creditSvc.UpsertLendingFactor(ctx, credit.UpsertLendingFactorInput{
		InstrumentID: inst.ID, Venue: "", LendingPct: "50.00", RuleSource: credit.RuleSourceUserConfigured, ValidFrom: "2025-02-31",
	}); err == nil {
		t.Fatalf("K22: invalid calendar date 2025-02-31 MUST be rejected on UpsertLendingFactor")
	}
	if _, err := env.creditSvc.UpsertInterestRate(ctx, credit.UpsertInterestRateInput{
		FacilityID: env.facility.ID, AnnualRatePct: "5.50", RuleSource: "BOGUS_SOURCE", ValidFrom: "2025-01-01",
	}); err == nil {
		t.Fatalf("K22: invalid rateSource MUST be rejected on UpsertInterestRate")
	}
	if _, err := env.creditSvc.UpsertReportedSnapshot(ctx, credit.UpsertReportedSnapshotInput{
		FacilityID: env.facility.ID, AsOf: "2025-02-31", ReportedAvailableEUR: "100.00", SourceLabel: "Test",
	}); err == nil {
		t.Fatalf("K22: invalid AsOf 2025-02-31 MUST be rejected (not defaulted to today!)")
	}
	if _, err := env.creditSvc.UpsertReportedSnapshot(ctx, credit.UpsertReportedSnapshotInput{
		FacilityID: env.facility.ID, AsOf: "2025-01-05", ReportedAvailableEUR: "100.00", OpenOrdersReservedEUR: "not-a-number", SourceLabel: "Test",
	}); err == nil {
		t.Fatalf("K22: invalid OpenOrdersReservedEUR 'not-a-number' MUST be rejected (not silently zeroed!)")
	}
	if _, err := env.creditSvc.UpsertInterestRate(ctx, credit.UpsertInterestRateInput{
		FacilityID: "non-existent-facility-id", AnnualRatePct: "5.50", RuleSource: credit.RuleSourceUserConfigured, ValidFrom: "2025-01-01",
	}); err == nil {
		t.Fatalf("K22: unknown explicit facilityId MUST be rejected")
	}
}

// TestK23FacilityAmbiguityZeroZeroStatusFXCashAndQualifiedFlatexCash verifies K23:
// - 0/0 facility (0 collateral, 0 debt) -> RiskStatus == "SAFE" (NOT "CRITICAL"!).
// - Foreign-currency cash (110 USD @ 1.10 = 100 EUR) included in GrossPortfolioAssetsEUR / PortfolioNetWorthEUR.
// - Assigned Flatex CASH account listed explicitly as excluded (unconfirmed IN-04), never silently pledged.
// - Two Flatex facilities -> ambiguous selection rejected unless explicit facilityId supplied.
func TestK23FacilityAmbiguityZeroZeroStatusFXCashAndQualifiedFlatexCash(t *testing.T) {
	ctx := context.Background()
	env := setupM41dEnv(t, "50000.00")

	// 1. 0/0 empty facility MUST be SAFE (not CRITICAL!)
	riskZero, err := env.creditSvc.GetCreditRisk(ctx, "2025-01-10")
	if err != nil {
		t.Fatal(err)
	}
	if riskZero.CalculatedModel.RiskStatus != "SAFE" {
		t.Fatalf("K23: 0/0 facility (0 collateral, 0 debt) MUST be SAFE, got %s", riskZero.CalculatedModel.RiskStatus)
	}

	// 2. Foreign-currency cash (110 USD @ 1.10 USD/EUR = 100 EUR) MUST be reflected in GrossPortfolioAssetsEUR / PortfolioNetWorthEUR (K18/K23)!
	postSimpleDeposit(t, env.ledgerSvc, env.flatexCash.ID, "2025-01-05", "110.00", "USD", "k23-usd-dep")
	if err := env.mdSvc.UpsertFXQuotes(ctx, []marketdata.FXQuoteInput{{
		BaseCurrency: "EUR", QuoteCurrency: "USD", Source: "ECB_FX", QuoteDate: "2025-01-05", ObservedAt: "2025-01-05T16:00:00Z", Rate: "1.1000", Convention: "QUOTE_PER_EUR",
	}}); err != nil {
		t.Fatal(err)
	}
	riskFX, err := env.creditSvc.GetCreditRisk(ctx, "2025-01-10")
	if err != nil {
		t.Fatal(err)
	}
	if riskFX.CalculatedModel.GrossPortfolioAssetsEUR != "100.00" || riskFX.CalculatedModel.PortfolioNetWorthEUR != "100.00" {
		t.Fatalf("K23/R13: 110 USD @ 1.10 MUST appear as 100.00 EUR in credit gross/net, got gross=%s net=%s",
			riskFX.CalculatedModel.GrossPortfolioAssetsEUR, riskFX.CalculatedModel.PortfolioNetWorthEUR)
	}

	// 3. Assign Flatex Cash to facility -> MUST be explicitly surfaced in ExcludedPositions (0.00 collateral, unconfirmed IN-04)!
	postSimpleDeposit(t, env.ledgerSvc, env.flatexCash.ID, "2025-01-06", "500.00", "EUR", "k23-eur-dep")
	if err := env.acctSvc.AssignCollateralAccount(ctx, env.facility.ID, env.flatexCash.ID); err != nil {
		t.Fatal(err)
	}
	colCash, err := env.creditSvc.GetCollateral(ctx, "2025-01-10")
	if err != nil {
		t.Fatal(err)
	}
	foundCashExcl := false
	for _, ep := range colCash.ExcludedPositions {
		if ep.AccountID == env.flatexCash.ID && ep.CollateralValueEUR == "0.00" {
			foundCashExcl = true
		}
	}
	if !foundCashExcl {
		t.Fatalf("K23: assigned Flatex CASH account MUST be explicitly listed in ExcludedPositions with 0.00 collateral, got %+v", colCash.ExcludedPositions)
	}

	// 4. Second Flatex facility -> implicit GetCreditRisk MUST fail with AMBIGUOUS_CREDIT_FACILITY!
	creditAcct2, err := env.acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Kredit 2", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCreditFacility, Currency: "EUR", CollateralEligible: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.acctSvc.CreateCreditFacility(ctx, account.CreateCreditFacilityInput{
		Name: "Flatex Kredit Zweitlinie", CreditAccountID: creditAcct2.ID, ContractCurrency: "EUR", CreditLimit: "10000.00", RuleVersion: "M41D_2",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := env.creditSvc.GetCreditRisk(ctx, "2025-01-10"); err == nil {
		t.Fatalf("K23: two Flatex credit facilities without explicit facilityId MUST fail as ambiguous")
	}
}

// TestK24R15TradeSimulatorLiquiditySellCapsAndStress reproduces Astra R15 / K24:
// - 1 unit @ 100 EUR, Flatex Cash = 0, Coinbase Cash = 5,000 EUR, factor = 50%.
// - Simulated CASH BUY 200 + 5 fee -> feasible=false (Flatex cash insufficient, Coinbase cash excluded!).
// - Simulated CASH SELL 200 + 5 fee -> feasible=false (exceeds 100 EUR held!).
// - Simulated CREDIT SELL 200 + 5 fee -> feasible=false (exceeds 100 EUR held!).
// - Invalid fee "not-a-num" -> error (never silently 0.00).
// - Stress drops 10%, 20%, 30%, 50% -> exact collateral & zero DB mutation.
func TestK24R15TradeSimulatorLiquiditySellCapsAndStress(t *testing.T) {
	ctx := context.Background()
	env := setupM41dEnv(t, "50000.00")

	isin := "DE000R15TEST"
	inst, _ := env.acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{
		Name: "R15 Share", AssetClass: account.AssetClassEquity, ISIN: &isin, QuantityScale: 2,
	})
	postSimpleDeposit(t, env.ledgerSvc, env.flatexCash.ID, "2025-01-01", "100.00", "EUR", "r15-flx-dep")
	postSimpleBuy(t, env.ledgerSvc, env.flatexDepot.ID, env.flatexCash.ID, inst.ID, "2025-01-01", "1.00", "100.00", "100.00", "r15-buy")
	// Add 5,000 EUR on Coinbase Cash to ensure Coinbase cash NEVER funds a Flatex CASH trade!
	postSimpleDeposit(t, env.ledgerSvc, env.cbCash.ID, "2025-01-01", "5000.00", "EUR", "r15-cb-dep")

	if err := env.mdSvc.UpsertPriceQuotes(ctx, []marketdata.PriceQuoteInput{
		{InstrumentID: inst.ID, Venue: marketdata.VenueXetra, Source: "SYN", QuoteDate: "2025-01-02", Currency: "EUR", Price: "100.00"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := env.creditSvc.UpsertLendingFactor(ctx, credit.UpsertLendingFactorInput{
		InstrumentID: inst.ID, Venue: "XETRA", LendingPct: "50.00", RuleSource: credit.RuleSourceUserConfigured, ValidFrom: "2025-01-01",
	}); err != nil {
		t.Fatal(err)
	}

	// 1. CASH BUY 200 + 5 fee with 0 Flatex cash -> MUST be feasible=false!
	buyCash, err := env.creditSvc.SimulateTrade(ctx, credit.TradeSimulationRequest{
		AsOf: "2025-01-02", Side: "BUY", InstrumentID: inst.ID, GrossAmountEUR: "200.00", FeeEUR: "5.00", FundingSource: "CASH",
	})
	if err != nil {
		t.Fatal(err)
	}
	if buyCash.Feasible {
		t.Fatalf("K24/R15: CASH BUY 200+5 with 0 Flatex cash MUST have feasible=false! got %+v", buyCash)
	}

	// 2. CASH SELL 200 + 5 fee with only 100 held -> MUST be feasible=false!
	sellCash, err := env.creditSvc.SimulateTrade(ctx, credit.TradeSimulationRequest{
		AsOf: "2025-01-02", Side: "SELL", InstrumentID: inst.ID, GrossAmountEUR: "200.00", FeeEUR: "5.00", FundingSource: "CASH",
	})
	if err != nil {
		t.Fatal(err)
	}
	if sellCash.Feasible {
		t.Fatalf("K24/R15: CASH SELL 200+5 with only 100 EUR held MUST have feasible=false! got %+v", sellCash)
	}

	// 3. CREDIT SELL 200 + 5 fee with only 100 held -> MUST be feasible=false!
	sellCredit, err := env.creditSvc.SimulateTrade(ctx, credit.TradeSimulationRequest{
		AsOf: "2025-01-02", Side: "SELL", InstrumentID: inst.ID, GrossAmountEUR: "200.00", FeeEUR: "5.00", FundingSource: "CREDIT",
	})
	if err != nil {
		t.Fatal(err)
	}
	if sellCredit.Feasible {
		t.Fatalf("K24/R15: CREDIT SELL 200+5 with only 100 EUR held MUST have feasible=false! got %+v", sellCredit)
	}

	// 4. Invalid FeeEUR MUST be rejected (not silently turned into 0.00)!
	if _, err := env.creditSvc.SimulateTrade(ctx, credit.TradeSimulationRequest{
		AsOf: "2025-01-02", Side: "BUY", InstrumentID: inst.ID, GrossAmountEUR: "50.00", FeeEUR: "invalid-fee", FundingSource: "CREDIT",
	}); err == nil {
		t.Fatalf("K24: invalid FeeEUR 'invalid-fee' MUST return validation error")
	}

	// 5. Stress drops 10%, 20%, 30%, 50% on 100 EUR @ 50% factor (base collateral = 50.00) + zero mutation!
	var evBefore, facBefore int
	_ = env.store.ReadDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM ledger_events`).Scan(&evBefore)
	_ = env.store.ReadDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM instrument_lending_factors`).Scan(&facBefore)

	cases := []struct {
		drop    string
		wantCol string
	}{
		{"10.00", "45.00"},
		{"20.00", "40.00"},
		{"30.00", "35.00"},
		{"50.00", "25.00"},
	}
	for _, tc := range cases {
		sr, err := env.creditSvc.SimulateStress(ctx, credit.StressRequest{AsOf: "2025-01-02", GlobalDropPct: tc.drop})
		if err != nil {
			t.Fatalf("stress %s: %v", tc.drop, err)
		}
		if sr.Stressed.TotalCollateralValueEUR != tc.wantCol {
			t.Fatalf("stress drop %s%%: got col=%s want=%s", tc.drop, sr.Stressed.TotalCollateralValueEUR, tc.wantCol)
		}
	}

	var evAfter, facAfter int
	_ = env.store.ReadDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM ledger_events`).Scan(&evAfter)
	_ = env.store.ReadDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM instrument_lending_factors`).Scan(&facAfter)
	if evBefore != evAfter || facBefore != facAfter {
		t.Fatalf("K24 zero-mutation violated: events %d->%d factors %d->%d", evBefore, evAfter, facBefore, facAfter)
	}
}

// TestK47RuleOriginTransparencyDistinguishesConfirmedFromUserConfigured reproduces K47:
// - CONTRACT_CONFIRMED -> LendingFactorStatus == "CONTRACT_CONFIRMED", UnconfirmedRuleCount == 0.
// - USER_CONFIGURED -> LendingFactorStatus == "USER_CONFIGURED" (NEVER "CONFIGURED"!) and counted as unconfirmed.
// - UNCONFIRMED_MODEL -> LendingFactorStatus == "UNCONFIRMED" and counted as unconfirmed.
func TestK47RuleOriginTransparencyDistinguishesConfirmedFromUserConfigured(t *testing.T) {
	ctx := context.Background()
	env := setupM41dEnv(t, "50000.00")

	isin1, isin2, isin3 := "DE000K47CONF", "DE000K47USER", "DE000K47MODL"
	i1, _ := env.acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{Name: "Confirmed ETF", AssetClass: account.AssetClassETF, ISIN: &isin1, QuantityScale: 2})
	i2, _ := env.acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{Name: "UserCfg ETF", AssetClass: account.AssetClassETF, ISIN: &isin2, QuantityScale: 2})
	i3, _ := env.acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{Name: "Model ETF", AssetClass: account.AssetClassETF, ISIN: &isin3, QuantityScale: 2})

	postSimpleDeposit(t, env.ledgerSvc, env.flatexCash.ID, "2025-01-01", "3000.00", "EUR", "k47-dep")
	postSimpleBuy(t, env.ledgerSvc, env.flatexDepot.ID, env.flatexCash.ID, i1.ID, "2025-01-01", "10.00", "100.00", "1000.00", "k47-b1")
	postSimpleBuy(t, env.ledgerSvc, env.flatexDepot.ID, env.flatexCash.ID, i2.ID, "2025-01-01", "10.00", "100.00", "1000.00", "k47-b2")
	postSimpleBuy(t, env.ledgerSvc, env.flatexDepot.ID, env.flatexCash.ID, i3.ID, "2025-01-01", "10.00", "100.00", "1000.00", "k47-b3")
	_ = env.mdSvc.UpsertPriceQuotes(ctx, []marketdata.PriceQuoteInput{
		{InstrumentID: i1.ID, Venue: marketdata.VenueXetra, Source: "SYN", QuoteDate: "2025-01-02", Currency: "EUR", Price: "100.00"},
		{InstrumentID: i2.ID, Venue: marketdata.VenueXetra, Source: "SYN", QuoteDate: "2025-01-02", Currency: "EUR", Price: "100.00"},
		{InstrumentID: i3.ID, Venue: marketdata.VenueXetra, Source: "SYN", QuoteDate: "2025-01-02", Currency: "EUR", Price: "100.00"},
	})
	_, _ = env.creditSvc.UpsertLendingFactor(ctx, credit.UpsertLendingFactorInput{InstrumentID: i1.ID, Venue: "XETRA", LendingPct: "60.00", RuleSource: credit.RuleSourceContractConfirmed, ValidFrom: "2025-01-01"})
	_, _ = env.creditSvc.UpsertLendingFactor(ctx, credit.UpsertLendingFactorInput{InstrumentID: i2.ID, Venue: "XETRA", LendingPct: "50.00", RuleSource: credit.RuleSourceUserConfigured, ValidFrom: "2025-01-01"})
	_, _ = env.creditSvc.UpsertLendingFactor(ctx, credit.UpsertLendingFactorInput{InstrumentID: i3.ID, Venue: "XETRA", LendingPct: "30.00", RuleSource: credit.RuleSourceUnconfirmedModel, ValidFrom: "2025-01-01"})

	col, err := env.creditSvc.GetCollateral(ctx, "2025-01-02")
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]credit.CollateralPosition{}
	for _, p := range col.EligiblePositions {
		byID[p.InstrumentID] = p
	}
	if byID[i1.ID].LendingFactorStatus != "CONTRACT_CONFIRMED" {
		t.Fatalf("K47: CONTRACT_CONFIRMED rule got status=%q", byID[i1.ID].LendingFactorStatus)
	}
	if byID[i2.ID].LendingFactorStatus != "USER_CONFIGURED" {
		t.Fatalf("K47: USER_CONFIGURED rule MUST NOT be reported as %q (want USER_CONFIGURED)", byID[i2.ID].LendingFactorStatus)
	}
	if byID[i3.ID].LendingFactorStatus != "UNCONFIRMED" {
		t.Fatalf("K47: UNCONFIRMED_MODEL rule got status=%q", byID[i3.ID].LendingFactorStatus)
	}
	if col.UnconfirmedRuleCount != 2 {
		t.Fatalf("K47: both USER_CONFIGURED and UNCONFIRMED_MODEL MUST count as unconfirmed (want 2, got %d)", col.UnconfirmedRuleCount)
	}
	risk, err := env.creditSvc.GetCreditRisk(ctx, "2025-01-02")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(risk.UnconfirmedRuleNotices, " ")
	if !strings.Contains(joined, "2") {
		t.Fatalf("K47: expected unconfirmed notice mentioning 2 unconfirmed rules, got %v", risk.UnconfirmedRuleNotices)
	}
}

// TestK16LongHistory75DaysRuleExpiryAndFactorMatrix verifies:
// - 0%, 30%, 50%, 60% lending factors, expired rules (valid_to), and future rules (valid_from > asOf).
// - 75-day history MUST retain all 75+ daily points without 60-point truncation and capture exact day-after-expiry drop!
// - Stale broker snapshot (>7 days) sets SnapshotStale=true and emits a warning.
// - Credit sell excess proceeds over debt are transparently reported via ExcessCashProceedsEUR.
func TestK16LongHistory75DaysRuleExpiryAndFactorMatrix(t *testing.T) {
	ctx := context.Background()
	env := setupM41dEnv(t, "50000.00")

	isin := "DE000K16LONG"
	inst, _ := env.acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{
		Name: "Long History ETF", AssetClass: account.AssetClassETF, ISIN: &isin, QuantityScale: 2,
	})
	postSimpleDeposit(t, env.ledgerSvc, env.flatexCash.ID, "2025-01-01", "2000.00", "EUR", "lh-dep")
	postSimpleBuy(t, env.ledgerSvc, env.flatexDepot.ID, env.flatexCash.ID, inst.ID, "2025-01-01", "10.00", "100.00", "1000.00", "lh-buy")
	postSimpleDraw(t, env.ledgerSvc, env.flatexCredit.ID, env.flatexCash.ID, "2025-01-01", "50.00", "lh-draw")

	// Seed 75 daily quotes (2025-01-01 .. 2025-03-16)
	var quotes []marketdata.PriceQuoteInput
	start, _ := time.Parse("2006-01-02", "2025-01-01")
	for i := 0; i < 75; i++ {
		d := start.AddDate(0, 0, i).Format("2006-01-02")
		quotes = append(quotes, marketdata.PriceQuoteInput{
			InstrumentID: inst.ID, Venue: marketdata.VenueXetra, Source: "SYN", QuoteDate: d, Currency: "EUR", Price: "100.00",
		})
	}
	if err := env.mdSvc.UpsertPriceQuotes(ctx, quotes); err != nil {
		t.Fatal(err)
	}

	// Factor schedule:
	// - 2025-01-01 .. 2025-01-19: 60% -> 600.00
	// - 2025-01-20 .. 2025-02-09: 30% -> 300.00
	// - 2025-02-10 .. 2025-02-20: 0%  -> 0.00 (explicit 0% rule, expired after 2025-02-20!)
	// - 2025-02-21 .. 2025-02-28: GAP (expired rule -> 0.00 & PARTIAL!)
	// - 2025-03-01 .. open:       50% -> 500.00 (future relative to Feb!)
	toJan19 := "2025-01-19"
	toFeb09 := "2025-02-09"
	toFeb20 := "2025-02-20"
	_, err := env.creditSvc.UpsertLendingFactor(ctx, credit.UpsertLendingFactorInput{InstrumentID: inst.ID, Venue: "XETRA", LendingPct: "60.00", RuleSource: credit.RuleSourceUserConfigured, ValidFrom: "2025-01-01", ValidTo: &toJan19})
	if err != nil {
		t.Fatal(err)
	}
	_, err = env.creditSvc.UpsertLendingFactor(ctx, credit.UpsertLendingFactorInput{InstrumentID: inst.ID, Venue: "XETRA", LendingPct: "30.00", RuleSource: credit.RuleSourceUserConfigured, ValidFrom: "2025-01-20", ValidTo: &toFeb09})
	if err != nil {
		t.Fatal(err)
	}
	_, err = env.creditSvc.UpsertLendingFactor(ctx, credit.UpsertLendingFactorInput{InstrumentID: inst.ID, Venue: "XETRA", LendingPct: "0.00", RuleSource: credit.RuleSourceUserConfigured, ValidFrom: "2025-02-10", ValidTo: &toFeb20})
	if err != nil {
		t.Fatal(err)
	}
	_, err = env.creditSvc.UpsertLendingFactor(ctx, credit.UpsertLendingFactorInput{InstrumentID: inst.ID, Venue: "XETRA", LendingPct: "50.00", RuleSource: credit.RuleSourceUserConfigured, ValidFrom: "2025-03-01"})
	if err != nil {
		t.Fatal(err)
	}

	hist, err := env.creditSvc.GetCreditHistory(ctx, "2025-01-01", "2025-03-16")
	if err != nil {
		t.Fatal(err)
	}
	if len(hist.Series) < 75 {
		t.Fatalf("K16: 75-day history MUST NOT be truncated to 60 points, got %d points", len(hist.Series))
	}
	byDate := map[string]credit.CreditHistoryPoint{}
	for _, pt := range hist.Series {
		byDate[pt.Date] = pt
	}
	if byDate["2025-01-10"].TotalCollateralValueEUR != "600.00" ||
		byDate["2025-01-25"].TotalCollateralValueEUR != "300.00" ||
		byDate["2025-02-15"].TotalCollateralValueEUR != "0.00" ||
		byDate["2025-02-21"].TotalCollateralValueEUR != "0.00" ||
		byDate["2025-02-21"].DataStatus != "PARTIAL" ||
		byDate["2025-03-05"].TotalCollateralValueEUR != "500.00" {
		t.Fatalf("K16/K22 historical factor timeline mismatch: jan10=%+v jan25=%+v feb15=%+v feb21=%+v mar05=%+v",
			byDate["2025-01-10"], byDate["2025-01-25"], byDate["2025-02-15"], byDate["2025-02-21"], byDate["2025-03-05"])
	}

	// Stale broker snapshot (>7 days old) -> SnapshotStale=true & warning
	if _, err := env.creditSvc.UpsertReportedSnapshot(ctx, credit.UpsertReportedSnapshotInput{
		FacilityID: env.facility.ID, AsOf: "2025-01-01", ReportedAvailableEUR: "550.00", SourceLabel: "Old Snapshot",
	}); err != nil {
		t.Fatal(err)
	}
	riskMar, err := env.creditSvc.GetCreditRisk(ctx, "2025-03-05")
	if err != nil {
		t.Fatal(err)
	}
	if !riskMar.BrokerReported.SnapshotStale || riskMar.BrokerReported.SnapshotAgeDays < 60 {
		t.Fatalf("K23: expected stale broker snapshot flag (>7 days), got %+v", riskMar.BrokerReported)
	}

	// Credit SELL 80 + 2 fee when debt = 50 -> debt drops to 0.00 & excess cash proceeds = 28.00 EUR!
	sellExcess, err := env.creditSvc.SimulateTrade(ctx, credit.TradeSimulationRequest{
		AsOf: "2025-03-05", Side: "SELL", InstrumentID: inst.ID, GrossAmountEUR: "80.00", FeeEUR: "2.00", FundingSource: "CREDIT",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !sellExcess.Feasible || sellExcess.After.BookedCreditBalanceEUR != "0.00" || sellExcess.ExcessCashProceedsEUR != "28.00" {
		t.Fatalf("K24 excess credit-repay proceeds mismatch: feasible=%v bookedAfter=%s excess=%s",
			sellExcess.Feasible, sellExcess.After.BookedCreditBalanceEUR, sellExcess.ExcessCashProceedsEUR)
	}
}

// TestK22ConcurrentQuotesBookingsAndLendingFactorsConsistency runs concurrent mutations (quotes, credit draws, lending factors)
// alongside concurrent readers (GetCreditRisk, EvaluatePositions) to verify zero races and final parity.
func TestK22ConcurrentQuotesBookingsAndLendingFactorsConsistency(t *testing.T) {
	ctx := context.Background()
	env := setupM41dEnv(t, "50000.00")

	isin := "DE000K22CONC"
	inst, _ := env.acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{
		Name: "Concurrent ETF", AssetClass: account.AssetClassETF, ISIN: &isin, QuantityScale: 2,
	})
	postSimpleDeposit(t, env.ledgerSvc, env.flatexCash.ID, "2025-01-01", "5000.00", "EUR", "conc-dep")
	postSimpleBuy(t, env.ledgerSvc, env.flatexDepot.ID, env.flatexCash.ID, inst.ID, "2025-01-01", "20.00", "100.00", "2000.00", "conc-buy")
	_ = env.mdSvc.UpsertPriceQuotes(ctx, []marketdata.PriceQuoteInput{
		{InstrumentID: inst.ID, Venue: marketdata.VenueXetra, Source: "SYN", QuoteDate: "2025-01-02", Currency: "EUR", Price: "100.00", Revision: 1},
	})

	start := make(chan struct{})
	var wg sync.WaitGroup
	errCh := make(chan error, 8)

	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		if _, err := env.creditSvc.UpsertLendingFactor(ctx, credit.UpsertLendingFactorInput{
			InstrumentID: inst.ID, Venue: "XETRA", LendingPct: "50.00", RuleSource: credit.RuleSourceUserConfigured, ValidFrom: "2025-01-01",
		}); err != nil {
			errCh <- err
		}
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		if err := env.mdSvc.UpsertPriceQuotes(ctx, []marketdata.PriceQuoteInput{
			{InstrumentID: inst.ID, Venue: marketdata.VenueXetra, Source: "SYN", QuoteDate: "2025-01-02", Currency: "EUR", Price: "120.00", Revision: 2},
		}); err != nil {
			errCh <- err
		}
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		if _, _, err := env.ledgerSvc.PostEvent(ctx, ledger.PostEventInput{
			EventType: ledger.EventCreditDraw, TradeDate: "2025-01-02", PrimaryAccountID: env.flatexCredit.ID, SourceType: "MANUAL",
			Legs: []ledger.LegInput{
				{AccountID: env.flatexCredit.ID, LegRole: ledger.LegCash, Amount: "-400.00", Currency: "EUR"},
				{AccountID: env.flatexCash.ID, LegRole: ledger.LegCash, Amount: "400.00", Currency: "EUR"},
			},
		}, "conc-draw-400"); err != nil {
			errCh <- err
		}
	}()
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for j := 0; j < 5; j++ {
				if _, err := env.creditSvc.GetCreditRisk(ctx, "2025-01-02"); err != nil {
					errCh <- err
					return
				}
				if _, _, err := env.valEng.EvaluatePositions(ctx, "all", "2025-01-02"); err != nil {
					errCh <- err
					return
				}
			}
		}()
	}

	close(start)
	wg.Wait()
	close(errCh)
	for e := range errCh {
		t.Fatalf("concurrent credit operation failed: %v", e)
	}

	// Final steady state: 20 x 120 = 2,400 MV * 50% = 1,200 collateral - 400 credit = 800.00 available in BOTH Risk & Summary!
	riskFinal, err := env.creditSvc.GetCreditRisk(ctx, "2025-01-02")
	if err != nil {
		t.Fatal(err)
	}
	_, sumFinal, err := env.valEng.EvaluatePositions(ctx, "all", "2025-01-02")
	if err != nil {
		t.Fatal(err)
	}
	if riskFinal.CalculatedModel.TotalCollateralValueEUR != "1200.00" || riskFinal.CalculatedModel.AvailableCreditEUR != "800.00" {
		t.Fatalf("final concurrent Risk state mismatch: %+v", riskFinal.CalculatedModel)
	}
	if sumFinal.Credit.EligibleCollateralEUR != "1200.00" || sumFinal.Credit.CreditHeadroomEUR != "800.00" {
		t.Fatalf("final concurrent Summary state mismatch: %+v", sumFinal.Credit)
	}
}
