package valuation

import (
	"context"
	"path/filepath"
	"testing"

	"dev.openportfolio/app/internal/account"
	"dev.openportfolio/app/internal/costbasis"
	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/domain"
	"dev.openportfolio/app/internal/ledger"
	"dev.openportfolio/app/internal/marketdata"
	"dev.openportfolio/app/internal/money"
)

// TestM42_N03_ThreeCloseSimpleRootsInsideOneCell verifies DeepSeek's exact counterexample:
// -965349 / +2930350 / -2965000 / +1000000 at days 0/365/730/1095 has 3 distinct simple roots
// (r ≈ 0.5025%, 1.0101%, 2.0408%; u ≈ 0.00501, 0.01005, 0.02020) all inside a single 0.025 cell.
// Rolle's Theorem derivative-tree isolation MUST prove all 3 roots and return MULTIPLE_SOLUTIONS.
func TestM42_N03_ThreeCloseSimpleRootsInsideOneCell(t *testing.T) {
	flows := []XIRRCashflow{
		{Date: "2020-01-01", AmountEUR: money.MustParse("-965349")},
		{Date: "2020-12-31", AmountEUR: money.MustParse("2930350")},
		{Date: "2021-12-31", AmountEUR: money.MustParse("-2965000")},
		{Date: "2022-12-31", AmountEUR: money.MustParse("1000000")},
	}
	res, err := ComputeXIRR(flows)
	if err != nil {
		t.Fatalf("ComputeXIRR error: %v", err)
	}
	if res.Status != "MULTIPLE_SOLUTIONS" || res.IZFPct != nil {
		t.Fatalf("expected MULTIPLE_SOLUTIONS with nil IZFPct, got Status=%s ReasonCode=%s IZFPct=%v", res.Status, res.ReasonCode, res.IZFPct)
	}
}

// TestM42_N03_UltraCloseTwinRootsSeparatedByOneBasisPoint verifies two distinct simple roots
// separated by only 0.01% (r1 = 1.00%, r2 = 1.01% => x1 = 1/1.01, x2 = 1/1.0101):
// h(x) = -1020201 + 2020100*x - 1000000*x^2 = -1000000*(x - 100/101)*(x - 10000/10101)...
// Exact integer polynomial with roots x1 = 10000/10100 (r=1.00%) and x2 = 10000/10101 (r=1.01%):
// -100000000 + 202010000*x - 102020100*x^2 (Wait: (10100*x - 10000)(10101*x - 10000) = 102020100*x^2 - 202010000*x + 100000000).
func TestM42_N03_UltraCloseTwinRootsSeparatedByOneBasisPoint(t *testing.T) {
	flows := []XIRRCashflow{
		{Date: "2020-01-01", AmountEUR: money.MustParse("-100000000")},
		{Date: "2020-12-31", AmountEUR: money.MustParse("202010000")},
		{Date: "2021-12-31", AmountEUR: money.MustParse("-102020100")},
	}
	res, err := ComputeXIRR(flows)
	if err != nil {
		t.Fatalf("ComputeXIRR error: %v", err)
	}
	if res.Status != "MULTIPLE_SOLUTIONS" || res.IZFPct != nil {
		t.Fatalf("expected MULTIPLE_SOLUTIONS for 1bp-separated twin roots (1.00%% & 1.01%%), got Status=%s ReasonCode=%s IZFPct=%v", res.Status, res.ReasonCode, res.IZFPct)
	}
}

// TestM42_N03_OutOfRangeRootNotClaimedNoSolution verifies that real roots outside u in [-22, +22]
// NEVER return NO_SOLUTION / NO_REAL_ROOT, and instead report NUMERICAL_LIMIT / RATE_OUT_OF_SEARCH_BOUNDS.
func TestM42_N03_OutOfRangeRootNotClaimedNoSolution(t *testing.T) {
	// Case A: S=3 unique positive-u root at u = ln(1e11) ≈ +25.3284 > +22.
	// h(x) = -1 + 1e11*x - x^2 + 1e11*x^3 = (1e11*x - 1)(x^2 + 1).
	resPos, err := ComputeXIRR([]XIRRCashflow{
		{Date: "2020-01-01", AmountEUR: money.MustParse("-1")},
		{Date: "2020-12-31", AmountEUR: money.MustParse("100000000000")},
		{Date: "2021-12-31", AmountEUR: money.MustParse("-1")},
		{Date: "2022-12-31", AmountEUR: money.MustParse("100000000000")},
	})
	if err != nil {
		t.Fatalf("ComputeXIRR pos out-of-range error: %v", err)
	}
	if resPos.Status != "NUMERICAL_LIMIT" || resPos.ReasonCode != "RATE_OUT_OF_SEARCH_BOUNDS" {
		t.Fatalf("expected NUMERICAL_LIMIT/RATE_OUT_OF_SEARCH_BOUNDS for u≈+25.33, got Status=%s ReasonCode=%s", resPos.Status, resPos.ReasonCode)
	}

	// Case B: S=3 unique negative-u root at u = -ln(1e11) ≈ -25.3284 < -22 (x = 1e11).
	// h(x) = -1e11 + x - 1e11*x^2 + x^3 = (x - 1e11)(x^2 + 1).
	resNeg, err := ComputeXIRR([]XIRRCashflow{
		{Date: "2020-01-01", AmountEUR: money.MustParse("-100000000000")},
		{Date: "2020-12-31", AmountEUR: money.MustParse("1")},
		{Date: "2021-12-31", AmountEUR: money.MustParse("-100000000000")},
		{Date: "2022-12-31", AmountEUR: money.MustParse("1")},
	})
	if err != nil {
		t.Fatalf("ComputeXIRR neg out-of-range error: %v", err)
	}
	if resNeg.Status != "NUMERICAL_LIMIT" || resNeg.ReasonCode != "RATE_OUT_OF_SEARCH_BOUNDS" {
		t.Fatalf("expected NUMERICAL_LIMIT/RATE_OUT_OF_SEARCH_BOUNDS for u≈-25.33, got Status=%s ReasonCode=%s", resNeg.Status, resNeg.ReasonCode)
	}

	// Case C: S=2 with ONE in-domain root (r = 10%, x = 10/11) AND ONE out-of-domain root (x = 1e-11, u ≈ 25.33):
	// h(x) = -(11*x - 10)*(1e11*x - 1) = -10 + (1e12 + 11)*x - 1.1e12*x^2.
	// MUST return MULTIPLE_SOLUTIONS, NEVER falsely COMPUTED 10.00%!
	resMixed, err := ComputeXIRR([]XIRRCashflow{
		{Date: "2020-01-01", AmountEUR: money.MustParse("-10")},
		{Date: "2020-12-31", AmountEUR: money.MustParse("1000000000011")},
		{Date: "2021-12-31", AmountEUR: money.MustParse("-1100000000000")},
	})
	if err != nil {
		t.Fatalf("ComputeXIRR mixed in+out roots error: %v", err)
	}
	if resMixed.Status != "MULTIPLE_SOLUTIONS" || resMixed.IZFPct != nil {
		t.Fatalf("expected MULTIPLE_SOLUTIONS when one root is in-domain and second is out-of-domain, got Status=%s ReasonCode=%s IZFPct=%v",
			resMixed.Status, resMixed.ReasonCode, resMixed.IZFPct)
	}
}

// TestM42_N03_ProvenUniqueS3RootAndHighSignChangeUncertainty verifies:
// - S=3 with mathematically proven UNIQUE real root at r = 10.00%: (11*x - 10)*(x^2 + 1) = -10 + 11*x - 10*x^2 + 11*x^3 => COMPUTED 10.00!
// - S=10 (> Rolle recursion bound 8) returns transparent uncertainty status, NEVER false COMPUTED or NO_SOLUTION!
func TestM42_N03_ProvenUniqueS3RootAndHighSignChangeUncertainty(t *testing.T) {
	resUnique, err := ComputeXIRR([]XIRRCashflow{
		{Date: "2020-01-01", AmountEUR: money.MustParse("-10")},
		{Date: "2020-12-31", AmountEUR: money.MustParse("11")},
		{Date: "2021-12-31", AmountEUR: money.MustParse("-10")},
		{Date: "2022-12-31", AmountEUR: money.MustParse("11")},
	})
	if err != nil {
		t.Fatalf("ComputeXIRR unique S=3 error: %v", err)
	}
	if resUnique.Status != "COMPUTED" || resUnique.IZFPct == nil || *resUnique.IZFPct != "10.00" {
		t.Fatalf("expected COMPUTED 10.00 for proven unique S=3 root, got Status=%s ReasonCode=%s IZFPct=%v",
			resUnique.Status, resUnique.ReasonCode, resUnique.IZFPct)
	}

	// S=10 alternating flows (exceeds exact Rolle bound S<=8): must NOT falsely claim COMPUTED or NO_SOLUTION.
	highS := []XIRRCashflow{
		{Date: "2015-01-01", AmountEUR: money.MustParse("-100")},
		{Date: "2016-01-01", AmountEUR: money.MustParse("10")},
		{Date: "2017-01-01", AmountEUR: money.MustParse("-10")},
		{Date: "2018-01-01", AmountEUR: money.MustParse("10")},
		{Date: "2019-01-01", AmountEUR: money.MustParse("-10")},
		{Date: "2020-01-01", AmountEUR: money.MustParse("10")},
		{Date: "2021-01-01", AmountEUR: money.MustParse("-10")},
		{Date: "2022-01-01", AmountEUR: money.MustParse("10")},
		{Date: "2023-01-01", AmountEUR: money.MustParse("-10")},
		{Date: "2024-01-01", AmountEUR: money.MustParse("10")},
		{Date: "2025-01-01", AmountEUR: money.MustParse("200")},
	}
	resHigh, err := ComputeXIRR(highS)
	if err != nil {
		t.Fatalf("ComputeXIRR high-S error: %v", err)
	}
	if resHigh.Status == "COMPUTED" || resHigh.Status == "NO_SOLUTION" {
		t.Fatalf("expected transparent uncertainty status for S=10, got Status=%s ReasonCode=%s", resHigh.Status, resHigh.ReasonCode)
	}
}

// TestM42_N06_MultiFacilitySummaryCreditAndCacheIsolation verifies N-06:
// 1. Two Flatex facilities -> /summary (implicit) MUST NOT silently pick facility #1:
//    CreditIncluded=false, AmbiguousFacility=true, FacilityCount=2, CreditStatus="AMBIGUOUS_CREDIT_FACILITY".
// 2. GetCreditDetail (implicit) MUST return 409 AMBIGUOUS_CREDIT_FACILITY (consistent with /credit/risk!).
// 3. Explicit facilityId=A vs facilityId=B MUST return exact respective credit limits with isolated snapshot cache keys!
// 4. Saved view containing ONLY credit account B MUST unambiguously resolve Facility B!
// 5. Unknown explicit facilityId MUST return 404 CREDIT_FACILITY_NOT_FOUND!
func TestM42_N06_MultiFacilitySummaryCreditAndCacheIsolation(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	store, err := db.Open(ctx, filepath.Join(tmpDir, "n06.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	acctSvc := account.NewService(store)
	ledgerSvc := ledger.NewService(store)
	cbSvc := costbasis.NewService(store)
	mdSvc := marketdata.NewService(store)
	eng := NewEngine(store, acctSvc, ledgerSvc, cbSvc, mdSvc)

	cred1, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Kredit A", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCreditFacility, Currency: "EUR",
	})
	if err != nil {
		t.Fatal(err)
	}
	cred2, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Kredit B", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCreditFacility, Currency: "EUR",
	})
	if err != nil {
		t.Fatal(err)
	}
	facA, err := acctSvc.CreateCreditFacility(ctx, account.CreateCreditFacilityInput{
		Name: "Facility A", CreditAccountID: cred1.ID, ContractCurrency: "EUR", CreditLimit: "50000.00",
	})
	if err != nil {
		t.Fatal(err)
	}
	facB, err := acctSvc.CreateCreditFacility(ctx, account.CreateCreditFacilityInput{
		Name: "Facility B", CreditAccountID: cred2.ID, ContractCurrency: "EUR", CreditLimit: "25000.00",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Implicit EvaluatePositions("all") MUST report ambiguous credit (NEVER silent first pick!).
	_, sumImplicit, err := eng.EvaluatePositions(ctx, "all", "2026-06-15")
	if err != nil {
		t.Fatalf("EvaluatePositions implicit failed: %v", err)
	}
	if sumImplicit.Credit.CreditIncluded || !sumImplicit.Credit.AmbiguousFacility || sumImplicit.Credit.FacilityCount != 2 || sumImplicit.Credit.CreditStatus != "AMBIGUOUS_CREDIT_FACILITY" || sumImplicit.Credit.CreditLimitEUR != "0.00" {
		t.Fatalf("N-06 unexpected implicit credit summary: %+v", sumImplicit.Credit)
	}

	// 2. Implicit GetCreditDetail("all") MUST return 409 AMBIGUOUS_CREDIT_FACILITY.
	if _, err := eng.GetCreditDetail(ctx, "all", "2026-06-15"); err == nil {
		t.Fatalf("expected 409 AMBIGUOUS_CREDIT_FACILITY from GetCreditDetail")
	} else if de, ok := domain.AsDomainError(err); !ok || de.Code != "AMBIGUOUS_CREDIT_FACILITY" || de.Kind != domain.ErrKindConflict {
		t.Fatalf("expected 409 AMBIGUOUS_CREDIT_FACILITY, got %v", err)
	}

	// 3. Explicit facilityId A vs B (called twice each to exercise snapshot cache isolation!).
	for iter := 0; iter < 2; iter++ {
		_, sumA, err := eng.EvaluatePositionsWithFacility(ctx, "all", "2026-06-15", facA.ID)
		if err != nil {
			t.Fatalf("EvaluatePositionsWithFacility(A) iter %d: %v", iter, err)
		}
		if !sumA.Credit.CreditIncluded || sumA.Credit.FacilityID != facA.ID || sumA.Credit.CreditLimitEUR != "50000.00" || sumA.Credit.CreditStatus != "COMPUTED" {
			t.Fatalf("iter %d facility A mismatch: %+v", iter, sumA.Credit)
		}

		_, sumB, err := eng.EvaluatePositionsWithFacility(ctx, "all", "2026-06-15", facB.ID)
		if err != nil {
			t.Fatalf("EvaluatePositionsWithFacility(B) iter %d: %v", iter, err)
		}
		if !sumB.Credit.CreditIncluded || sumB.Credit.FacilityID != facB.ID || sumB.Credit.CreditLimitEUR != "25000.00" || sumB.Credit.CreditStatus != "COMPUTED" {
			t.Fatalf("iter %d facility B mismatch: %+v", iter, sumB.Credit)
		}

		// Implicit summary MUST STILL be ambiguous (cache key isolated from facA & facB!).
		_, sumAgain, err := eng.EvaluatePositions(ctx, "all", "2026-06-15")
		if err != nil {
			t.Fatal(err)
		}
		if sumAgain.Credit.CreditIncluded || !sumAgain.Credit.AmbiguousFacility {
			t.Fatalf("iter %d cache collision polluted implicit summary: %+v", iter, sumAgain.Credit)
		}
	}

	// Explicit GetCreditDetailWithFacility(B) succeeds cleanly!
	detB, err := eng.GetCreditDetailWithFacility(ctx, "all", "2026-06-15", facB.ID)
	if err != nil {
		t.Fatalf("GetCreditDetailWithFacility(B) failed: %v", err)
	}
	if detB.Summary.FacilityID != facB.ID || detB.Summary.CreditLimitEUR != "25000.00" {
		t.Fatalf("GetCreditDetailWithFacility(B) mismatch: %+v", detB.Summary)
	}

	// 4. Saved view containing ONLY cred2 unambiguously resolves Facility B!
	svB, err := acctSvc.CreateSavedView(ctx, account.CreateSavedViewInput{
		Name: "Only Facility B View", AccountIDs: []string{cred2.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, sumViewB, err := eng.EvaluatePositions(ctx, "view:"+svB.ID, "2026-06-15")
	if err != nil {
		t.Fatalf("EvaluatePositions(view:B) failed: %v", err)
	}
	if !sumViewB.Credit.CreditIncluded || sumViewB.Credit.FacilityID != facB.ID || sumViewB.Credit.CreditLimitEUR != "25000.00" {
		t.Fatalf("expected view:B to resolve Facility B unambiguously, got %+v", sumViewB.Credit)
	}

	// 5. Unknown explicit facilityId returns 404 CREDIT_FACILITY_NOT_FOUND.
	if _, _, err := eng.EvaluatePositionsWithFacility(ctx, "all", "2026-06-15", "non-existent-fac"); err == nil {
		t.Fatalf("expected 404 for unknown facilityId")
	} else if de, ok := domain.AsDomainError(err); !ok || de.Code != "CREDIT_FACILITY_NOT_FOUND" || de.Kind != domain.ErrKindNotFound {
		t.Fatalf("expected 404 CREDIT_FACILITY_NOT_FOUND, got %v", err)
	}
}
