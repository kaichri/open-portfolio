package valuation

import (
	"context"
	"errors"
	"fmt"
	"math"
	"testing"
	"time"

	"dev.openportfolio/app/internal/money"
	"github.com/cockroachdb/apd/v3"
)

func datePlusDays(base string, days int) string {
	t, _ := time.Parse("2006-01-02", base)
	return t.AddDate(0, 0, days).Format("2006-01-02")
}

// buildPolyCashflows constructs exact integer-year cashflows whose polynomial in x = 1 + r
// is prod_i (x - root_i) = sum_{k=0}^m c_k x^{m-k}, i.e. f(r) = sum c_k (1+r)^{-k} = 0 at each root_i.
func buildPolyCashflows(t *testing.T, roots []string) []XIRRCashflow {
	t.Helper()
	ctx := apd.BaseContext.WithPrecision(60)
	// Start with polynomial [1] (constant 1).
	coeffs := []*apd.Decimal{apd.New(1, 0)}
	for _, rStr := range roots {
		rDec, _, err := apd.NewFromString(rStr)
		if err != nil {
			t.Fatalf("parse root %s: %v", rStr, err)
		}
		// Multiply by (x - rDec): new[i] = coeffs[i] - rDec * coeffs[i-1]
		next := make([]*apd.Decimal, len(coeffs)+1)
		for i := range next {
			next[i] = apd.New(0, 0)
		}
		for i, c := range coeffs {
			// x * c -> next[i]
			_, _ = ctx.Add(next[i], next[i], c)
			// -r * c -> next[i+1]
			var prod apd.Decimal
			_, _ = ctx.Mul(&prod, rDec, c)
			_, _ = ctx.Sub(next[i+1], next[i+1], &prod)
		}
		coeffs = next
	}
	// Scale by 1e12 so all coefficients have exact integer/clean decimal representations.
	scale := apd.New(1, 12)
	flows := make([]XIRRCashflow, len(coeffs))
	for k, c := range coeffs {
		var sc apd.Decimal
		_, _ = ctx.Mul(&sc, c, scale)
		d, err := money.Parse(sc.Text('f'))
		if err != nil {
			t.Fatalf("money.Parse coeff[%d]=%s: %v", k, sc.Text('f'), err)
		}
		flows[k] = XIRRCashflow{
			Date:      datePlusDays("2020-01-01", k*365),
			AmountEUR: d,
		}
	}
	return flows
}

// TestM43b_N14_HighSignChangeSpuriousMultipleSolutions verifies the two independent N-14 counterexamples:
// (x-1)^2 * (x^2 - x + 1)^4 and (x-1)^4 * (x^2 + 1)^3 have S=10 and ONLY a single repeated root x=1 (f(x) >= 0 everywhere).
// The solver MUST NOT falsely report MULTIPLE_SOLUTIONS due to float64 cancellation!
func TestM43b_N14_HighSignChangeSpuriousMultipleSolutions(t *testing.T) {
	cases := []struct {
		name   string
		coeffs []int64
	}{
		{
			name:   "(x-1)^2*(x^2-x+1)^4",
			coeffs: []int64{1, -6, 19, -40, 61, -70, 61, -40, 19, -6, 1},
		},
		{
			name:   "(x-1)^4*(x^2+1)^3",
			coeffs: []int64{1, -4, 9, -16, 22, -24, 22, -16, 9, -4, 1},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			flows := make([]XIRRCashflow, len(tc.coeffs))
			for k, c := range tc.coeffs {
				flows[k] = XIRRCashflow{
					Date:      datePlusDays("2015-01-01", k*365),
					AmountEUR: money.MustParse(fmt.Sprintf("%d", c)),
				}
			}
			res, err := ComputeXIRR(flows)
			if err != nil {
				t.Fatalf("ComputeXIRR(%s) unexpected error: %v", tc.name, err)
			}
			if res.Status == "MULTIPLE_SOLUTIONS" {
				t.Fatalf("N-14 REGRESSION: %s falsely reported MULTIPLE_SOLUTIONS (reason=%s)", tc.name, res.ReasonCode)
			}
			if res.Status == "COMPUTED" || res.Status == "NO_SOLUTION" {
				t.Fatalf("N-14 soundness violation: %s reported %s (izf=%v, reason=%s)", tc.name, res.Status, res.IZFPct, res.ReasonCode)
			}
			if res.IZFPct != nil {
				t.Fatalf("expected nil IZFPct for %s, got %s", tc.name, *res.IZFPct)
			}
		})
	}
}

// TestM43b_N15_RootClustersAndExtremeBoundaryRounding verifies the independent N-15 counterexamples:
// - 3x1bp, 4x1bp, 7x1%, 8x1% clusters of simple roots -> MULTIPLE_SOLUTIONS (never NON_SIMPLE_TANGENT_ROOT or RATE_OUT_OF_SEARCH_BOUNDS)
// - True double root (-100/+220/-121) -> still AMBIGUOUS_ROOT / NON_SIMPLE_TANGENT_ROOT
// - Extreme boundary rate (-1 / +3584912846 over 365 days) -> COMPUTED 358491284500.00 (no 0.05pp drift)
func TestM43b_N15_RootClustersAndExtremeBoundaryRounding(t *testing.T) {
	clusters := []struct {
		name  string
		roots []string
	}{
		{name: "3x1bp", roots: []string{"1.1000", "1.1001", "1.1002"}},
		{name: "4x1bp", roots: []string{"1.1000", "1.1001", "1.1002", "1.1003"}},
		{name: "7x1pct", roots: []string{"1.10", "1.11", "1.12", "1.13", "1.14", "1.15", "1.16"}},
		{name: "8x1pct", roots: []string{"1.10", "1.11", "1.12", "1.13", "1.14", "1.15", "1.16", "1.17"}},
	}

	for _, tc := range clusters {
		t.Run(tc.name, func(t *testing.T) {
			flows := buildPolyCashflows(t, tc.roots)
			res, err := ComputeXIRR(flows)
			if err != nil {
				t.Fatalf("ComputeXIRR(%s) error: %v", tc.name, err)
			}
			if res.Status != "MULTIPLE_SOLUTIONS" {
				t.Fatalf("N-15 cluster %s expected MULTIPLE_SOLUTIONS, got status=%s reason=%s izf=%v",
					tc.name, res.Status, res.ReasonCode, res.IZFPct)
			}
		})
	}

	// True double tangent root must remain AMBIGUOUS_ROOT / NON_SIMPLE_TANGENT_ROOT.
	tanRes, err := ComputeXIRR([]XIRRCashflow{
		{Date: "2022-01-01", AmountEUR: money.MustParse("-100")},
		{Date: "2023-01-01", AmountEUR: money.MustParse("220")},
		{Date: "2024-01-01", AmountEUR: money.MustParse("-121")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if tanRes.Status != "AMBIGUOUS_ROOT" || tanRes.ReasonCode != "NON_SIMPLE_TANGENT_ROOT" {
		t.Fatalf("true tangent root expected AMBIGUOUS_ROOT/NON_SIMPLE_TANGENT_ROOT, got %+v", tanRes)
	}

	// Extreme boundary rate u ~ 21.9999999993: -1 at t=0, +3584912846 at t=365 days -> exact r = 358491284500.00%.
	extRes, err := ComputeXIRR([]XIRRCashflow{
		{Date: "2025-01-01", AmountEUR: money.MustParse("-1")},
		{Date: "2026-01-01", AmountEUR: money.MustParse("3584912846")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if extRes.Status != "COMPUTED" || extRes.IZFPct == nil || *extRes.IZFPct != "358491284500.00" {
		t.Fatalf("N-15 extreme boundary rounding expected COMPUTED 358491284500.00, got status=%s izf=%v reason=%s",
			extRes.Status, extRes.IZFPct, extRes.ReasonCode)
	}
}

// TestM43b_N13_RuntimeBoundsLargeFlowsAndCancellation verifies:
// - Typical 121-flow portfolios (S=1, S=3, S=5) and large S=1 (n=601) compute accurately and quickly.
// - Heavy S=8 / n=1000 alternating blocks terminate cleanly within bounded time (never hanging 15s+).
// - Context cancellation aborts immediately with UNAVAILABLE/COMPUTATION_CANCELED.
// - Explicit tight computation budgets return UNAVAILABLE/COMPUTATION_BUDGET_EXCEEDED without error.
func TestM43b_N13_RuntimeBoundsLargeFlowsAndCancellation(t *testing.T) {
	// 1. Typical 10-year monthly DCA (n=121, S=1, S=3) computes accurately within budget.
	makeMonthlyDCA := func(withdrawMonths []int) []XIRRCashflow {
		withdrawSet := map[int]bool{}
		for _, m := range withdrawMonths {
			withdrawSet[m] = true
		}
		flows := make([]XIRRCashflow, 0, 121)
		for m := 0; m < 120; m++ {
			amt := money.MustParse("-500.00")
			if withdrawSet[m] {
				amt = money.MustParse("1500.00")
			}
			flows = append(flows, XIRRCashflow{
				Date:      datePlusDays("2016-01-01", m*30),
				AmountEUR: amt,
			})
		}
		flows = append(flows, XIRRCashflow{
			Date:      datePlusDays("2016-01-01", 120*30),
			AmountEUR: money.MustParse("75000.00"),
		})
		return flows
	}

	for _, tc := range []struct {
		name      string
		withdraws []int
	}{
		{name: "121flows_S1", withdraws: nil},
		{name: "121flows_S3", withdraws: []int{60}},
		{name: "121flows_S5", withdraws: []int{40, 80}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flows := makeMonthlyDCA(tc.withdraws)
			start := time.Now()
			var (
				res XIRRResult
				err error
			)
			if xirrRaceDetectorEnabled {
				// Phase 0 rule: decouple wall-clock timeout from -race instrumentation overhead (~8x slower).
				res, err = ComputeXIRRWithOptions(context.Background(), flows, XIRROptions{MaxDuration: 15 * time.Second})
			} else {
				res, err = ComputeXIRRContext(context.Background(), flows)
			}
			elapsed := time.Since(start)
			if err != nil {
				t.Fatalf("%s error: %v", tc.name, err)
			}
			if res.Status != "COMPUTED" || res.IZFPct == nil {
				t.Fatalf("%s expected COMPUTED, got status=%s reason=%s (elapsed=%s)", tc.name, res.Status, res.ReasonCode, elapsed)
			}
			if !xirrRaceDetectorEnabled && elapsed > 2*time.Second {
				t.Fatalf("%s took too long: %s", tc.name, elapsed)
			}
		})
	}

	// 2. Large S=1 daily/regular flows (n=601) computes fast and accurately.
	flows601 := make([]XIRRCashflow, 0, 601)
	for i := 0; i < 600; i++ {
		flows601 = append(flows601, XIRRCashflow{
			Date:      datePlusDays("2024-01-01", i),
			AmountEUR: money.MustParse("-100.00"),
		})
	}
	flows601 = append(flows601, XIRRCashflow{
		Date:      datePlusDays("2024-01-01", 600),
		AmountEUR: money.MustParse("65000.00"),
	})
	start601 := time.Now()
	var (
		res601 XIRRResult
		err    error
	)
	if xirrRaceDetectorEnabled {
		res601, err = ComputeXIRRWithOptions(context.Background(), flows601, XIRROptions{MaxDuration: 15 * time.Second})
	} else {
		res601, err = ComputeXIRRContext(context.Background(), flows601)
	}
	elapsed601 := time.Since(start601)
	if err != nil {
		t.Fatalf("n=601 S=1 error: %v", err)
	}
	if res601.Status != "COMPUTED" || res601.IZFPct == nil {
		t.Fatalf("n=601 S=1 expected COMPUTED, got %+v", res601)
	}
	if !xirrRaceDetectorEnabled && elapsed601 > 1*time.Second {
		t.Fatalf("n=601 S=1 too slow: %s", elapsed601)
	}

	// 3. Heavy S=8, n=1000 alternating blocks MUST finish within bounded wall-clock time (never 15s+)
	//    and never return a false COMPUTED!
	heavyFlows := make([]XIRRCashflow, 1000)
	for i := 0; i < 1000; i++ {
		block := i / 112 // 9 blocks -> S=8 sign changes
		amt := money.MustParse("-100.00")
		if block%2 == 1 {
			amt = money.MustParse("50.00")
		}
		heavyFlows[i] = XIRRCashflow{
			Date:      datePlusDays("2020-01-01", i*3),
			AmountEUR: amt,
		}
	}
	startHeavy := time.Now()
	resHeavy, err := ComputeXIRRContext(context.Background(), heavyFlows)
	elapsedHeavy := time.Since(startHeavy)
	if err != nil {
		t.Fatalf("heavy S=8 n=1000 unexpected error: %v", err)
	}
	if resHeavy.Status == "COMPUTED" {
		t.Fatalf("heavy S=8 n=1000 must not emit false COMPUTED, got %+v", resHeavy)
	}
	if !xirrRaceDetectorEnabled && elapsedHeavy > 2*time.Second {
		t.Fatalf("N-13 REGRESSION: heavy S=8 n=1000 exceeded bounded runtime: %s (status=%s reason=%s)",
			elapsedHeavy, resHeavy.Status, resHeavy.ReasonCode)
	}

	// 4. Context cancellation aborts immediately with UNAVAILABLE / COMPUTATION_CANCELED.
	cCtx, cancel := context.WithCancel(context.Background())
	cancel()
	startCancel := time.Now()
	resCancel, errCancel := ComputeXIRRContext(cCtx, heavyFlows)
	if !errors.Is(errCancel, context.Canceled) {
		t.Fatalf("expected context.Canceled, got err=%v res=%+v", errCancel, resCancel)
	}
	if resCancel.Status != "UNAVAILABLE" || resCancel.ReasonCode != "COMPUTATION_CANCELED" {
		t.Fatalf("expected UNAVAILABLE/COMPUTATION_CANCELED, got %+v", resCancel)
	}
	if time.Since(startCancel) > 100*time.Millisecond {
		t.Fatalf("canceled context took too long: %s", time.Since(startCancel))
	}

	// 5. Explicit tight term-op budget returns UNAVAILABLE / COMPUTATION_BUDGET_EXCEEDED with nil error.
	resTight, errTight := ComputeXIRRWithOptions(context.Background(), heavyFlows, XIRROptions{
		MaxTermOps:  500,
		MaxDuration: 5 * time.Second,
	})
	if errTight != nil {
		t.Fatalf("tight budget unexpected error: %v", errTight)
	}
	if resTight.Status != "UNAVAILABLE" || resTight.ReasonCode != "COMPUTATION_BUDGET_EXCEEDED" || resTight.IZFPct != nil {
		t.Fatalf("expected UNAVAILABLE/COMPUTATION_BUDGET_EXCEEDED, got %+v", resTight)
	}

	// Silence unused math import if not needed directly.
	_ = math.Abs(0)
}
