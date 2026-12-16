package valuation

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"time"

	"dev.openportfolio/app/internal/domain"
	"dev.openportfolio/app/internal/money"
	"github.com/cockroachdb/apd/v3"
)

// ValuationDayInput represents a single evaluated calendar date for deterministic TWR/Drawdown calculation.
type ValuationDayInput struct {
	Date            string
	NetValueEUR     *money.Decimal // nil indicates missing/partial/stale/uncomputable valuation -> explicit GAP
	ExternalInflow  money.Decimal  // >= 0 external deposit / boundary inflow (start-of-day convention)
	ExternalOutflow money.Decimal  // >= 0 external withdrawal / boundary outflow (end-of-day convention)
	GapReason       string         // optional explicit reason code when NetValueEUR == nil
}

type SeriesPoint struct {
	Date               string  `json:"date"`
	PortfolioValueEUR  *string `json:"portfolioValueEur"`
	InvestedCapitalEUR string  `json:"investedCapitalEur"`
	TWRIndex           *string `json:"twrIndex"`
	DrawdownPct        *string `json:"drawdownPct"`
	Status             string  `json:"status"` // OK | GAP
	ReasonCode         string  `json:"reasonCode,omitempty"`
}

type TWRResult struct {
	TWRPct         *string       `json:"twrPct"`
	MaxDrawdownPct *string       `json:"maxDrawdownPct"`
	Status         string        `json:"status"` // COMPUTED | PARTIAL_GAPS | UNCOMPUTABLE
	ReasonCode     string        `json:"reasonCode,omitempty"`
	Series         []SeriesPoint `json:"series"`
}

// ComputeTWRAndDrawdown computes chained daily Time-Weighted Return and Drawdown strictly with apd/v3:
//   Factor_t = (V_end + Outflows_t) / (V_start + Inflows_t)
//   Inflows occur at start of day; outflows occur at end of day (domain-model.md).
//   Any GAP (missing/partial/stale valuation or non-positive capital base) terminates the current segment,
//   resets the post-gap segment index & peak to 100, and suppresses misleading full-period TWR/MaxDD (K07/R7).
func ComputeTWRAndDrawdown(days []ValuationDayInput, initialInvested money.Decimal) (TWRResult, error) {
	if len(days) == 0 {
		return TWRResult{Status: "UNCOMPUTABLE", ReasonCode: "EMPTY_SERIES", Series: []SeriesPoint{}}, nil
	}

	hundred := money.MustParse("100")
	one := money.MustParse("1")
	index := hundred
	peak := hundred
	maxDD := money.Zero()
	invested := initialInvested

	var prevVal *money.Decimal
	hasGap := false
	firstGapReason := ""
	hasAnyValid := false
	points := make([]SeriesPoint, 0, len(days))

	for i, d := range days {
		var err error
		invested, err = invested.Add(d.ExternalInflow)
		if err != nil {
			return TWRResult{}, err
		}
		invested, err = invested.Sub(d.ExternalOutflow)
		if err != nil {
			return TWRResult{}, err
		}
		invStr, err := invested.FormatAmount2()
		if err != nil {
			return TWRResult{}, err
		}

		if d.NetValueEUR == nil {
			hasGap = true
			if firstGapReason == "" {
				firstGapReason = d.GapReason
				if firstGapReason == "" {
					firstGapReason = "SEGMENT_INTERRUPTED_BY_MISSING_VALUATION"
				}
			}
			// K07 / R7: Terminate segment & reset index/peak so post-gap segments never inherit pre-gap peaks.
			prevVal = nil
			index = hundred
			peak = hundred
			points = append(points, SeriesPoint{
				Date:               d.Date,
				PortfolioValueEUR:  nil,
				InvestedCapitalEUR: invStr,
				TWRIndex:           nil,
				DrawdownPct:        nil,
				Status:             "GAP",
				ReasonCode:         d.GapReason,
			})
			continue
		}

		valCopy := *d.NetValueEUR
		valStr, err := valCopy.FormatAmount2()
		if err != nil {
			return TWRResult{}, err
		}

		if i == 0 || prevVal == nil {
			// Start of initial or fresh post-gap segment (base = 100.00, peak = 100.00, drawdown = 0.00).
			hasAnyValid = true
			prevVal = &valCopy
			index = hundred
			peak = hundred
			idxStr, _ := index.FormatAmount2()
			ddStr := "0.00"
			points = append(points, SeriesPoint{
				Date:               d.Date,
				PortfolioValueEUR:  &valStr,
				InvestedCapitalEUR: invStr,
				TWRIndex:           &idxStr,
				DrawdownPct:        &ddStr,
				Status:             "OK",
			})
			continue
		}

		denom, err := prevVal.Add(d.ExternalInflow)
		if err != nil {
			return TWRResult{}, err
		}
		if !denom.IsPositive() {
			hasGap = true
			if firstGapReason == "" {
				firstGapReason = "NON_POSITIVE_CAPITAL_BASE"
			}
			prevVal = nil
			index = hundred
			peak = hundred
			points = append(points, SeriesPoint{
				Date:               d.Date,
				PortfolioValueEUR:  &valStr,
				InvestedCapitalEUR: invStr,
				TWRIndex:           nil,
				DrawdownPct:        nil,
				Status:             "GAP",
				ReasonCode:         "NON_POSITIVE_CAPITAL_BASE",
			})
			continue
		}

		numer, err := valCopy.Add(d.ExternalOutflow)
		if err != nil {
			return TWRResult{}, err
		}
		factor, err := numer.Div(denom)
		if err != nil {
			return TWRResult{}, err
		}
		index, err = index.Mul(factor)
		if err != nil {
			return TWRResult{}, err
		}
		if index.Compare(peak) > 0 {
			peak = index
		}
		ddPct := computeDD(index, peak)
		if !hasGap && ddPct.Compare(maxDD) < 0 {
			maxDD = ddPct
		}

		idxStr, _ := index.FormatAmount2()
		ddStr, _ := ddPct.FormatAmount2()
		prevVal = &valCopy
		hasAnyValid = true

		points = append(points, SeriesPoint{
			Date:               d.Date,
			PortfolioValueEUR:  &valStr,
			InvestedCapitalEUR: invStr,
			TWRIndex:           &idxStr,
			DrawdownPct:        &ddStr,
			Status:             "OK",
		})
	}

	if !hasAnyValid {
		return TWRResult{Status: "UNCOMPUTABLE", ReasonCode: "ALL_POINTS_MISSING", Series: points}, nil
	}

	// K07 / R7: Never report a misleading full-period TWR or MaxDrawdown across an unvalued GAP!
	if hasGap {
		return TWRResult{
			TWRPct:         nil,
			MaxDrawdownPct: nil,
			Status:         "PARTIAL_GAPS",
			ReasonCode:     firstGapReason,
			Series:         points,
		}, nil
	}

	ratio, err := index.Div(hundred)
	if err != nil {
		return TWRResult{}, err
	}
	twrRatio, err := ratio.Sub(one)
	if err != nil {
		return TWRResult{}, err
	}
	twrPctDec, err := twrRatio.Mul(hundred)
	if err != nil {
		return TWRResult{}, err
	}
	twrStr, err := twrPctDec.FormatAmount2()
	if err != nil {
		return TWRResult{}, err
	}
	maxDDStr, err := maxDD.FormatAmount2()
	if err != nil {
		return TWRResult{}, err
	}

	return TWRResult{
		TWRPct:         &twrStr,
		MaxDrawdownPct: &maxDDStr,
		Status:         "COMPUTED",
		Series:         points,
	}, nil
}

// DownsampleSeriesPreservingExtremes reduces ONLY display chart points AFTER full daily metrics are computed (K06).
// Preserves endpoints, all GAP transitions, global min/max portfolio values, global min/max TWR index,
// and the exact MaxDrawdown trough and its preceding peak.
func DownsampleSeriesPreservingExtremes(series []SeriesPoint, maxPoints int) []SeriesPoint {
	n := len(series)
	if maxPoints < 10 || n <= maxPoints {
		return series
	}

	keep := map[int]struct{}{
		0:     {},
		n - 1: {},
	}

	var (
		minValIdx, maxValIdx = -1, -1
		minTWRIdx, maxTWRIdx = -1, -1
		minDDIdx             = -1
		minVal, maxVal       money.Decimal
		minTWR, maxTWR       money.Decimal
		minDD                money.Decimal
		curPeakIdx           = -1
		curPeakVal           money.Decimal
		ddPeakIdx            = -1
	)

	for i, p := range series {
		if p.Status == "GAP" {
			keep[i] = struct{}{}
			if i > 0 {
				keep[i-1] = struct{}{}
			}
			if i+1 < n {
				keep[i+1] = struct{}{}
			}
			curPeakIdx = -1
			continue
		}
		if p.PortfolioValueEUR != nil {
			if v, err := money.Parse(*p.PortfolioValueEUR); err == nil {
				if minValIdx == -1 || v.Compare(minVal) < 0 {
					minValIdx, minVal = i, v
				}
				if maxValIdx == -1 || v.Compare(maxVal) > 0 {
					maxValIdx, maxVal = i, v
				}
			}
		}
		if p.TWRIndex != nil {
			if v, err := money.Parse(*p.TWRIndex); err == nil {
				if minTWRIdx == -1 || v.Compare(minTWR) < 0 {
					minTWRIdx, minTWR = i, v
				}
				if maxTWRIdx == -1 || v.Compare(maxTWR) > 0 {
					maxTWRIdx, maxTWR = i, v
				}
				if curPeakIdx == -1 || v.Compare(curPeakVal) >= 0 {
					curPeakIdx, curPeakVal = i, v
				}
			}
		}
		if p.DrawdownPct != nil {
			if v, err := money.Parse(*p.DrawdownPct); err == nil {
				if minDDIdx == -1 || v.Compare(minDD) < 0 {
					minDDIdx, minDD = i, v
					ddPeakIdx = curPeakIdx
				}
			}
		}
	}

	for _, idx := range []int{minValIdx, maxValIdx, minTWRIdx, maxTWRIdx, minDDIdx, ddPeakIdx} {
		if idx >= 0 && idx < n {
			keep[idx] = struct{}{}
		}
	}

	// Fill remaining chart slots evenly across the full date range.
	step := float64(n-1) / float64(maxPoints-1)
	for i := 0; i < maxPoints; i++ {
		idx := int(float64(i)*step + 0.5)
		if idx >= n {
			idx = n - 1
		}
		keep[idx] = struct{}{}
	}

	indices := make([]int, 0, len(keep))
	for idx := range keep {
		indices = append(indices, idx)
	}
	sort.Ints(indices)

	out := make([]SeriesPoint, 0, len(indices))
	for _, idx := range indices {
		out = append(out, series[idx])
	}
	return out
}

func computeDD(index, peak money.Decimal) money.Decimal {
	if !peak.IsPositive() {
		return money.Zero()
	}
	diff, err := index.Sub(peak)
	if err != nil {
		return money.Zero()
	}
	rel, err := diff.Div(peak)
	if err != nil {
		return money.Zero()
	}
	pct, err := rel.Mul(money.MustParse("100"))
	if err != nil {
		return money.Zero()
	}
	return pct
}

// XIRRCashflow represents a dated external flow from the investor's perspective:
//   - negative for initial value and inflows (investor puts money in)
//   - positive for withdrawals and ending value (investor gets money out)
type XIRRCashflow struct {
	Date      string
	AmountEUR money.Decimal
}

type XIRRResult struct {
	IZFPct     *string `json:"izfPct"`
	Status     string  `json:"status"` // COMPUTED | INSUFFICIENT_SIGN_CHANGE | MULTIPLE_SOLUTIONS | AMBIGUOUS_ROOT | NO_SOLUTION | NUMERICAL_LIMIT | NON_CONVERGENT | UNCOMPUTABLE | UNAVAILABLE
	ReasonCode string  `json:"reasonCode,omitempty"`
}

// XIRROptions configures bounded execution limits for ComputeXIRRWithOptions (N-13).
type XIRROptions struct {
	MaxTermOps  int           // maximum 50-digit term evaluations across the solve (default 250000)
	MaxDuration time.Duration // maximum wall-clock duration for a single solve (default 500ms)
}

const (
	defaultXIRRMaxTermOps  = 400000
	defaultXIRRMaxDuration = 1500 * time.Millisecond
)

var (
	errXIRRBudgetExceeded = errors.New("xirr computation budget exceeded")
)

type xirrBudget struct {
	ctx      context.Context
	deadline time.Time
	termOps  int
	canceled bool
	exceeded bool
}

func newXIRRBudget(ctx context.Context, opts XIRROptions) *xirrBudget {
	if ctx == nil {
		ctx = context.Background()
	}
	maxOps := opts.MaxTermOps
	if maxOps <= 0 {
		maxOps = defaultXIRRMaxTermOps
	}
	maxDur := opts.MaxDuration
	if maxDur <= 0 {
		maxDur = defaultXIRRMaxDuration
	}
	return &xirrBudget{
		ctx:      ctx,
		deadline: time.Now().Add(maxDur),
		termOps:  maxOps,
	}
}

func (b *xirrBudget) checkCtxAndDeadline() error {
	if b.ctx != nil {
		if err := b.ctx.Err(); err != nil {
			b.canceled = true
			return err
		}
	}
	if !b.deadline.IsZero() && time.Now().After(b.deadline) {
		b.exceeded = true
		return errXIRRBudgetExceeded
	}
	return nil
}

func (b *xirrBudget) consume(ops int) error {
	if err := b.checkCtxAndDeadline(); err != nil {
		return err
	}
	if ops < 1 {
		ops = 1
	}
	if b.termOps < ops {
		b.exceeded = true
		return errXIRRBudgetExceeded
	}
	b.termOps -= ops
	return nil
}

// High-precision 50-digit decimal context for exact XIRR refinement & acceptance bound verification (K10/R8).
var xirrDecCtx = apd.Context{
	Precision:   50,
	MaxExponent: apd.MaxExponent,
	MinExponent: apd.MinExponent,
	Rounding:    apd.RoundHalfUp,
	Traps:       apd.SystemOverflow | apd.Overflow | apd.DivisionByZero | apd.DivisionUndefined | apd.InvalidOperation,
}

type consolidatedCF struct {
	date string
	days int64
	t    float64     // days / 365
	tDec apd.Decimal // exact 50-digit days / 365
	amt  money.Decimal
	aDec apd.Decimal
	aF64 float64
	sign int // -1 or +1
}

// ComputeXIRR solves the Actual/365 annualized money-weighted return (IZF) deterministically (K10/R8):
//  1. Consolidates same-day cashflows strictly in apd/v3 and removes exact zero days.
//  2. Uses Descartes' Rule of Signs on exponential polynomial h(u) = sum c_k * exp(-u * t_k), where 1+r = exp(u).
//     - For 1 sign change: strict monotonicity proves a unique simple root on (-1, +inf).
//     - For >=2 sign changes: locates ALL sign-change roots AND critical-point tangent roots; rejects
//       MULTIPLE_SOLUTIONS, AMBIGUOUS_ROOT (tangent/unproven), and NO_SOLUTION distinctly.
//  3. Refines proven-unique simple roots in 50-digit apd/v3 bisection and verifies BOTH acceptance bounds:
//     - Normalized residual |NPV(r)| / sum(|c_k| * (1+r)^(-t_k)) <= 1e-10
//     - Bracket width (rHi - rLo) <= 1e-10 * max(1, |r|)
func ComputeXIRR(flows []XIRRCashflow) (XIRRResult, error) {
	return ComputeXIRRWithOptions(context.Background(), flows, XIRROptions{})
}

// ComputeXIRRContext runs ComputeXIRR with context cancellation and default computation bounds (N-13).
func ComputeXIRRContext(ctx context.Context, flows []XIRRCashflow) (XIRRResult, error) {
	return ComputeXIRRWithOptions(ctx, flows, XIRROptions{})
}

// ComputeXIRRWithOptions runs ComputeXIRR with explicit context cancellation and computation limits (N-13).
func ComputeXIRRWithOptions(ctx context.Context, flows []XIRRCashflow, opts XIRROptions) (XIRRResult, error) {
	budget := newXIRRBudget(ctx, opts)
	if err := budget.checkCtxAndDeadline(); err != nil {
		if budget.canceled {
			return XIRRResult{Status: "UNAVAILABLE", ReasonCode: "COMPUTATION_CANCELED"}, err
		}
		return XIRRResult{Status: "UNAVAILABLE", ReasonCode: "COMPUTATION_BUDGET_EXCEEDED"}, nil
	}
	if len(flows) < 2 {
		return XIRRResult{Status: "INSUFFICIENT_SIGN_CHANGE", ReasonCode: "FEWER_THAN_TWO_FLOWS"}, nil
	}

	// 1. Exact decimal consolidation per calendar date.
	byDate := map[string]money.Decimal{}
	for _, cf := range flows {
		t, err := domain.ParseISODate(cf.Date)
		if err != nil {
			return XIRRResult{}, fmt.Errorf("parse xirr date %q: %w", cf.Date, err)
		}
		dKey := t.Format("2006-01-02")
		if cur, ok := byDate[dKey]; ok {
			sum, err := cur.Add(cf.AmountEUR)
			if err != nil {
				return XIRRResult{}, err
			}
			byDate[dKey] = sum
		} else {
			byDate[dKey] = cf.AmountEUR
		}
	}

	dates := make([]string, 0, len(byDate))
	for d, amt := range byDate {
		if !amt.IsZero() {
			dates = append(dates, d)
		}
	}
	sort.Strings(dates)

	if len(dates) < 2 {
		return XIRRResult{Status: "INSUFFICIENT_SIGN_CHANGE", ReasonCode: "FEWER_THAN_TWO_NONZERO_FLOWS"}, nil
	}

	t0, _ := domain.ParseISODate(dates[0])
	d365 := apd.New(365, 0)
	cfs := make([]consolidatedCF, 0, len(dates))
	hasPos, hasNeg := false, false
	signChanges := 0
	prevSign := 0

	for _, dStr := range dates {
		amt := byDate[dStr]
		sgn := 1
		if amt.IsNegative() {
			sgn = -1
			hasNeg = true
		} else {
			hasPos = true
		}
		if prevSign != 0 && sgn != prevSign {
			signChanges++
		}
		prevSign = sgn

		tCur, _ := domain.ParseISODate(dStr)
		days := int64(math.Round(tCur.Sub(t0).Hours() / 24.0))
		var tDec apd.Decimal
		if _, err := xirrDecCtx.Quo(&tDec, apd.New(days, 0), d365); err != nil {
			return XIRRResult{}, err
		}
		aDec, _, err := apd.NewFromString(amt.CanonicalString())
		if err != nil {
			return XIRRResult{}, err
		}
		aF64, err := aDec.Float64()
		if err != nil || math.IsNaN(aF64) || math.IsInf(aF64, 0) {
			return XIRRResult{Status: "NUMERICAL_LIMIT", ReasonCode: "AMOUNT_RANGE_EXCEEDED"}, nil
		}
		var tCopy, aCopy apd.Decimal
		tCopy.Set(&tDec)
		aCopy.Set(aDec)
		cfs = append(cfs, consolidatedCF{
			date: dStr,
			days: days,
			t:    float64(days) / 365.0,
			tDec: tCopy,
			amt:  amt,
			aDec: aCopy,
			aF64: aF64,
			sign: sgn,
		})
	}

	if !hasPos || !hasNeg {
		return XIRRResult{Status: "INSUFFICIENT_SIGN_CHANGE", ReasonCode: "MISSING_OPPOSITE_SIGN_FLOWS"}, nil
	}

	// Shifted float64 evaluators for safe bracket discovery across u in [-25, +25] without overflow/underflow.
	evalShiftedF64 := func(u float64) (val, scale, deriv float64, ok bool) {
		maxExp := -math.MaxFloat64
		for _, c := range cfs {
			e := -u * c.t
			if e > maxExp {
				maxExp = e
			}
		}
		for _, c := range cfs {
			w := math.Exp(-u*c.t - maxExp)
			if math.IsNaN(w) || math.IsInf(w, 0) {
				return 0, 0, 0, false
			}
			term := c.aF64 * w
			val += term
			scale += math.Abs(term)
			deriv += -c.t * term
		}
		if scale == 0 || math.IsNaN(val) || math.IsInf(val, 0) || math.IsNaN(deriv) || math.IsInf(deriv, 0) {
			return 0, 0, 0, false
		}
		return val, scale, deriv, true
	}

	// 2. Single sign change -> mathematically proven unique simple root on (-inf, +inf)!
	const (
		xirrRateDomainLimit  = 22.0 // r in (-99.99999997%, +3.58e9)
		xirrDerivSearchLimit = 60.0 // internal derivative root isolation bound
		xirrMaxRolleSignChg  = 8    // exact Rolle derivative-tree isolation up to S <= 8
	)

	if signChanges == 1 {
		uLo, uHi := -1.0, 1.0
		vLo, _, _, okLo := evalShiftedF64(uLo)
		vHi, _, _, okHi := evalShiftedF64(uHi)
		if !okLo || !okHi {
			return XIRRResult{Status: "NUMERICAL_LIMIT", ReasonCode: "EXPONENT_OVERFLOW"}, nil
		}
		for expanded := 0; expanded < 10 && ((vLo < 0 && vHi < 0) || (vLo > 0 && vHi > 0)); expanded++ {
			if err := budget.checkCtxAndDeadline(); err != nil {
				if budget.canceled {
					return XIRRResult{Status: "UNAVAILABLE", ReasonCode: "COMPUTATION_CANCELED"}, err
				}
				return XIRRResult{Status: "UNAVAILABLE", ReasonCode: "COMPUTATION_BUDGET_EXCEEDED"}, nil
			}
			uLo *= 2.0
			uHi *= 2.0
			if uLo < -xirrRateDomainLimit {
				uLo = -xirrRateDomainLimit
			}
			if uHi > xirrRateDomainLimit {
				uHi = xirrRateDomainLimit
			}
			vLo, _, _, okLo = evalShiftedF64(uLo)
			vHi, _, _, okHi = evalShiftedF64(uHi)
			if !okLo || !okHi {
				return XIRRResult{Status: "NUMERICAL_LIMIT", ReasonCode: "RATE_OUT_OF_DOMAIN"}, nil
			}
		}
		if (vLo < 0 && vHi < 0) || (vLo > 0 && vHi > 0) {
			return XIRRResult{Status: "NUMERICAL_LIMIT", ReasonCode: "RATE_OUT_OF_SEARCH_BOUNDS"}, nil
		}
		// Fast float64 pre-narrowing before 50-digit apd/v3 verification (N-13):
		// narrows [uLo, uHi] to ~1e-11 in microseconds, then verifies in exact 50-digit decimal.
		nLo, nHi, nVLo := uLo, uHi, vLo
		for iter := 0; iter < 50 && (nHi-nLo) > 1e-11; iter++ {
			mid := 0.5 * (nLo + nHi)
			vMid, scMid, _, okMid := evalShiftedF64(mid)
			if !okMid || math.Abs(vMid) <= 1e-11*scMid {
				break
			}
			if (nVLo < 0 && vMid < 0) || (nVLo > 0 && vMid > 0) {
				nLo = mid
				nVLo = vMid
			} else {
				nHi = mid
			}
		}
		padLo := math.Max(uLo, nLo-1e-9)
		padHi := math.Min(uHi, nHi+1e-9)
		res, err := refineAndVerifyDecimalXIRR(cfs, padLo, padHi, budget)
		if err != nil {
			return res, err
		}
		if res.Status == "NON_CONVERGENT" && res.ReasonCode == "BRACKET_NO_SIGN_CHANGE" {
			// Safe fallback to full un-narrowed bracket in 50-digit apd/v3.
			return refineAndVerifyDecimalXIRR(cfs, uLo, uHi, budget)
		}
		return res, nil
	}

	// 3. Multiple sign changes (S >= 2): mathematically sound Rolle's Theorem recursive critical-point
	// decomposition (N-03) with bounded term-ops/wall-clock execution and context cancellation (N-13).
	if signChanges <= xirrMaxRolleSignChg {
		terms := make([]expPolyTerm, len(cfs))
		for i, c := range cfs {
			terms[i] = expPolyTerm{
				tDec: c.tDec,
				cDec: c.aDec,
				tF64: c.t,
				cF64: c.aF64,
				sign: c.sign,
			}
		}
		iso, err := isolateExpPolyRoots(terms, signChanges, xirrDerivSearchLimit, budget)
		if err != nil {
			if budget.canceled {
				return XIRRResult{Status: "UNAVAILABLE", ReasonCode: "COMPUTATION_CANCELED"}, err
			}
			if budget.exceeded {
				return XIRRResult{Status: "UNAVAILABLE", ReasonCode: "COMPUTATION_BUDGET_EXCEEDED"}, nil
			}
			return XIRRResult{Status: "NUMERICAL_LIMIT", ReasonCode: "EXPONENT_OVERFLOW"}, nil
		}
		if budget.canceled {
			return XIRRResult{Status: "UNAVAILABLE", ReasonCode: "COMPUTATION_CANCELED"}, budget.ctx.Err()
		}

		// Classify isolated roots into in-domain (|u| <= xirrRateDomainLimit) vs proven out-of-domain.
		rateLimitDec := apd.New(int64(xirrRateDomainLimit), 0)
		var inDomainBrackets []decBracket
		outOfDomainCount := iso.outOfBoundsRoots
		for _, rb := range iso.roots {
			var absLo, absHi apd.Decimal
			absLo.Abs(&rb.lo)
			absHi.Abs(&rb.hi)
			if absLo.Cmp(rateLimitDec) > 0 && absHi.Cmp(rateLimitDec) > 0 {
				outOfDomainCount++
			} else {
				inDomainBrackets = append(inDomainBrackets, rb)
			}
		}

		totalProvenRoots := len(inDomainBrackets) + outOfDomainCount
		if totalProvenRoots >= 2 {
			return XIRRResult{Status: "MULTIPLE_SOLUTIONS", ReasonCode: "AMBIGUOUS_MULTIPLE_IRR_ROOTS"}, nil
		}
		if iso.budgetExceeded || budget.exceeded {
			return XIRRResult{Status: "UNAVAILABLE", ReasonCode: "COMPUTATION_BUDGET_EXCEEDED"}, nil
		}
		if iso.hasTangent {
			return XIRRResult{Status: "AMBIGUOUS_ROOT", ReasonCode: "NON_SIMPLE_TANGENT_ROOT"}, nil
		}
		if iso.uncertain {
			if outOfDomainCount > 0 || iso.outOfBoundsCrit {
				return XIRRResult{Status: "NUMERICAL_LIMIT", ReasonCode: "RATE_OUT_OF_SEARCH_BOUNDS"}, nil
			}
			return XIRRResult{Status: "AMBIGUOUS_ROOT", ReasonCode: "UNPROVEN_UNIQUENESS"}, nil
		}
		if totalProvenRoots == 0 {
			// Mathematically proven: all critical points isolated in 50-digit apd/v3 and ZERO sign changes on (-inf, +inf).
			return XIRRResult{Status: "NO_SOLUTION", ReasonCode: "NO_REAL_ROOT"}, nil
		}
		if len(inDomainBrackets) == 0 && outOfDomainCount >= 1 {
			// Mathematically proven: a real root exists beyond [-22, +22] -> NEVER return NO_SOLUTION!
			return XIRRResult{Status: "NUMERICAL_LIMIT", ReasonCode: "RATE_OUT_OF_SEARCH_BOUNDS"}, nil
		}

		// Proven unique simple root inside [-22, +22]: refine and verify strictly in 50-digit apd/v3!
		return refineAndVerifyDecimalXIRRDec(cfs, &inDomainBrackets[0].lo, &inDomainBrackets[0].hi, budget)
	}

	// 4. High sign-change count (S > 8): bounded conservative scan with 50-digit apd/v3 endpoint verification (N-14).
	// Never trusts float64 sign changes alone (prevents false MULTIPLE_SOLUTIONS from cancellation noise),
	// and never falsely returns COMPUTED or NO_SOLUTION when uniqueness/non-existence is unproven.
	const (
		uMin  = -xirrRateDomainLimit
		uMax  = xirrRateDomainLimit
		uStep = 0.05
	)
	type bracket struct{ lo, hi float64 }
	var provenBrackets []bracket
	verifyTol := apd.New(1, -35)
	prevU := uMin
	prevV, prevScale, _, prevOK := evalShiftedF64(prevU)
	if prevOK && math.Abs(prevV) <= 1e-9*prevScale {
		prevOK = false
	}
	stepIdx := 0
	for u := uMin + uStep; u <= uMax+1e-9; u += uStep {
		stepIdx++
		if stepIdx%16 == 0 {
			if err := budget.checkCtxAndDeadline(); err != nil {
				if budget.canceled {
					return XIRRResult{Status: "UNAVAILABLE", ReasonCode: "COMPUTATION_CANCELED"}, err
				}
				return XIRRResult{Status: "UNAVAILABLE", ReasonCode: "COMPUTATION_BUDGET_EXCEEDED"}, nil
			}
		}
		if u > uMax {
			u = uMax
		}
		v, sc, _, ok := evalShiftedF64(u)
		if !ok || math.Abs(v) <= 1e-9*sc {
			// Skip near-zero float64 cancellation zone without updating prevU/prevV so we can still
			// verify an exact decimal sign change across the zone if one genuinely exists.
			continue
		}
		if prevOK && ((prevV < 0 && v > 0) || (prevV > 0 && v < 0)) {
			// N-14: Verify BOTH bracket endpoints in exact 50-digit apd/v3 before claiming a real root!
			uLoDec, _, errLo := apd.NewFromString(fmt.Sprintf("%.6f", prevU))
			uHiDec, _, errHi := apd.NewFromString(fmt.Sprintf("%.6f", u))
			if errLo == nil && errHi == nil {
				vLoD, scLoD, err1 := evalDecimalShiftedBudget(cfs, uLoDec, budget)
				if err1 != nil {
					if budget.canceled {
						return XIRRResult{Status: "UNAVAILABLE", ReasonCode: "COMPUTATION_CANCELED"}, err1
					}
					return XIRRResult{Status: "UNAVAILABLE", ReasonCode: "COMPUTATION_BUDGET_EXCEEDED"}, nil
				}
				vHiD, scHiD, err2 := evalDecimalShiftedBudget(cfs, uHiDec, budget)
				if err2 != nil {
					if budget.canceled {
						return XIRRResult{Status: "UNAVAILABLE", ReasonCode: "COMPUTATION_CANCELED"}, err2
					}
					return XIRRResult{Status: "UNAVAILABLE", ReasonCode: "COMPUTATION_BUDGET_EXCEEDED"}, nil
				}
				if !scLoD.IsZero() && !scHiD.IsZero() && vLoD.Sign()*vHiD.Sign() < 0 {
					var absLo, absHi, nrLo, nrHi apd.Decimal
					absLo.Abs(&vLoD)
					absHi.Abs(&vHiD)
					_, _ = xirrDecCtx.Quo(&nrLo, &absLo, &scLoD)
					_, _ = xirrDecCtx.Quo(&nrHi, &absHi, &scHiD)
					if nrLo.Cmp(verifyTol) > 0 && nrHi.Cmp(verifyTol) > 0 {
						provenBrackets = append(provenBrackets, bracket{prevU, u})
						if len(provenBrackets) >= 2 {
							return XIRRResult{Status: "MULTIPLE_SOLUTIONS", ReasonCode: "AMBIGUOUS_MULTIPLE_IRR_ROOTS"}, nil
						}
					}
				}
			}
		}
		prevU, prevV, prevScale, prevOK = u, v, sc, true
	}
	if len(provenBrackets) == 0 {
		return XIRRResult{Status: "NUMERICAL_LIMIT", ReasonCode: "SEARCH_BOUND_UNPROVEN_HIGH_SIGN_CHANGES"}, nil
	}
	return XIRRResult{Status: "AMBIGUOUS_ROOT", ReasonCode: "UNPROVEN_UNIQUENESS_HIGH_SIGN_CHANGES"}, nil
}

type expPolyTerm struct {
	tDec apd.Decimal
	cDec apd.Decimal
	tF64 float64
	cF64 float64
	sign int
}

type decBracket struct {
	lo    apd.Decimal
	hi    apd.Decimal
	point apd.Decimal // best refined root estimate inside [lo, hi]
}

type polyIsolationResult struct {
	roots            []decBracket
	outOfBoundsRoots int
	outOfBoundsCrit  bool
	hasTangent       bool
	uncertain        bool
	budgetExceeded   bool
}

func evalExpPolyF64(terms []expPolyTerm, u float64) (val, scale float64, ok bool) {
	maxExp := -math.MaxFloat64
	for i := range terms {
		e := -u * terms[i].tF64
		if e > maxExp {
			maxExp = e
		}
	}
	for i := range terms {
		w := math.Exp(-u*terms[i].tF64 - maxExp)
		if math.IsNaN(w) || math.IsInf(w, 0) {
			return 0, 0, false
		}
		term := terms[i].cF64 * w
		val += term
		scale += math.Abs(term)
	}
	if scale == 0 || math.IsNaN(val) || math.IsInf(val, 0) {
		return 0, 0, false
	}
	return val, scale, true
}

func evalExpPolyDec(terms []expPolyTerm, u *apd.Decimal, budget *xirrBudget) (val, scale apd.Decimal, sgn int, normRes apd.Decimal, err error) {
	val, scale, _, sgn, normRes, err = evalExpPolyDecWithDeriv(terms, u, budget)
	return val, scale, sgn, normRes, err
}

func evalExpPolyDecWithDeriv(terms []expPolyTerm, u *apd.Decimal, budget *xirrBudget) (val, scale, deriv apd.Decimal, sgn int, normRes apd.Decimal, err error) {
	if err := budget.consume(len(terms)); err != nil {
		return val, scale, deriv, 0, normRes, err
	}

	tShift := &terms[0].tDec
	if u.Negative {
		tShift = &terms[len(terms)-1].tDec
	}
	var negU apd.Decimal
	negU.Neg(u)

	val = *apd.New(0, 0)
	scale = *apd.New(0, 0)
	deriv = *apd.New(0, 0)
	var dt, exArg, weight, term, absTerm, dTerm apd.Decimal
	for i := range terms {
		if _, err := xirrDecCtx.Sub(&dt, &terms[i].tDec, tShift); err != nil {
			return val, scale, deriv, 0, normRes, err
		}
		if _, err := xirrDecCtx.Mul(&exArg, &negU, &dt); err != nil {
			return val, scale, deriv, 0, normRes, err
		}
		if _, err := xirrDecCtx.Exp(&weight, &exArg); err != nil {
			return val, scale, deriv, 0, normRes, err
		}
		if _, err := xirrDecCtx.Mul(&term, &terms[i].cDec, &weight); err != nil {
			return val, scale, deriv, 0, normRes, err
		}
		if _, err := xirrDecCtx.Add(&val, &val, &term); err != nil {
			return val, scale, deriv, 0, normRes, err
		}
		absTerm.Abs(&term)
		if _, err := xirrDecCtx.Add(&scale, &scale, &absTerm); err != nil {
			return val, scale, deriv, 0, normRes, err
		}
		// Derivative of shifted function g(u) = sum c_i * exp(-u * dt_i) is sum (-dt_i) * term_i.
		if _, err := xirrDecCtx.Mul(&dTerm, &dt, &term); err != nil {
			return val, scale, deriv, 0, normRes, err
		}
		if _, err := xirrDecCtx.Sub(&deriv, &deriv, &dTerm); err != nil {
			return val, scale, deriv, 0, normRes, err
		}
	}
	if scale.IsZero() {
		return val, scale, deriv, 0, *apd.New(0, 0), nil
	}
	var absVal apd.Decimal
	absVal.Abs(&val)
	if _, err := xirrDecCtx.Quo(&normRes, &absVal, &scale); err != nil {
		return val, scale, deriv, 0, normRes, err
	}
	return val, scale, deriv, val.Sign(), normRes, nil
}

// shiftDerivative constructs d(u) = e^{-u t*} * d/du [ e^{u t*} f(u) ] = sum c_k (t* - t_k) e^{-u t_k}
// where t* = (t_{j-1} + t_j)/2 lies strictly inside the first sign change (j-1 -> j).
// Mathematically guaranteed: every coefficient is nonzero, real roots of d(u) are the exact critical
// points of h(u) = e^{u t*} f(u) (which shares exact roots with f(u)), and signChanges(d) == signChanges(f) - 1!
func shiftDerivative(terms []expPolyTerm) ([]expPolyTerm, error) {
	j := -1
	for i := 1; i < len(terms); i++ {
		if terms[i].sign != terms[i-1].sign {
			j = i
			break
		}
	}
	if j < 1 {
		return nil, fmt.Errorf("no sign change found in exponential polynomial")
	}
	half := apd.New(5, -1)
	var sumT, tStar apd.Decimal
	if _, err := xirrDecCtx.Add(&sumT, &terms[j-1].tDec, &terms[j].tDec); err != nil {
		return nil, err
	}
	if _, err := xirrDecCtx.Mul(&tStar, &sumT, half); err != nil {
		return nil, err
	}
	out := make([]expPolyTerm, len(terms))
	for i, tm := range terms {
		var factor, newC apd.Decimal
		if _, err := xirrDecCtx.Sub(&factor, &tStar, &tm.tDec); err != nil {
			return nil, err
		}
		if _, err := xirrDecCtx.Mul(&newC, &tm.cDec, &factor); err != nil {
			return nil, err
		}
		cf, _ := newC.Float64()
		sgn := newC.Sign()
		out[i] = expPolyTerm{
			tDec: tm.tDec,
			cDec: newC,
			tF64: tm.tF64,
			cF64: cf,
			sign: sgn,
		}
	}
	return out, nil
}

// bisectDecRoot refines a strictly monotone sign-change bracket [lo, hi] in 50-digit apd/v3
// down to width <= 1e-24 so downstream critical-point evaluations avoid cancellation even for ultra-close roots.
// Uses a verified float64 pre-narrowing step when safe to dramatically reduce 50-digit Exp calls (N-13).
func bisectDecRoot(terms []expPolyTerm, loIn, hiIn *apd.Decimal, sgnLo int, budget *xirrBudget) (uMid apd.Decimal, br decBracket, ok bool) {
	var lo, hi, sum, mid, width apd.Decimal
	lo.Set(loIn)
	hi.Set(hiIn)
	half := apd.New(5, -1)
	tolW := apd.New(1, -24)
	tolRes := apd.New(1, -35)

	// Optional verified float64 pre-narrowing when endpoints are inside [-25, +25] and bracket is wide.
	if loF, errL := lo.Float64(); errL == nil {
		if hiF, errH := hi.Float64(); errH == nil && loF >= -25.0 && hiF <= 25.0 && (hiF-loF) > 1e-9 {
			vLoF, scLoF, okL := evalExpPolyF64(terms, loF)
			vHiF, scHiF, okH := evalExpPolyF64(terms, hiF)
			if okL && okH && math.Abs(vLoF) > 1e-10*scLoF && math.Abs(vHiF) > 1e-10*scHiF && ((vLoF < 0 && vHiF > 0) || (vLoF > 0 && vHiF < 0)) {
				nLo, nHi, nVLo := loF, hiF, vLoF
				for iter := 0; iter < 45 && (nHi-nLo) > 1e-11; iter++ {
					midF := 0.5 * (nLo + nHi)
					vMF, scMF, okM := evalExpPolyF64(terms, midF)
					if !okM || math.Abs(vMF) <= 1e-10*scMF {
						break
					}
					if (nVLo < 0 && vMF < 0) || (nVLo > 0 && vMF > 0) {
						nLo = midF
						nVLo = vMF
					} else {
						nHi = midF
					}
				}
				padLo := math.Max(loF, nLo-1e-9)
				padHi := math.Min(hiF, nHi+1e-9)
				if padLo < padHi {
					candLo, _, e1 := apd.NewFromString(fmt.Sprintf("%.15f", padLo))
					candHi, _, e2 := apd.NewFromString(fmt.Sprintf("%.15f", padHi))
					if e1 == nil && e2 == nil {
						if candLo.Cmp(&lo) < 0 {
							candLo.Set(&lo)
						}
						if candHi.Cmp(&hi) > 0 {
							candHi.Set(&hi)
						}
						_, _, sCLo, _, err1 := evalExpPolyDec(terms, candLo, budget)
						if err1 != nil {
							return mid, decBracket{lo: lo, hi: hi}, false
						}
						_, _, sCHi, _, err2 := evalExpPolyDec(terms, candHi, budget)
						if err2 != nil {
							return mid, decBracket{lo: lo, hi: hi}, false
						}
						if sCLo == sgnLo && sCLo*sCHi < 0 {
							lo.Set(candLo)
							hi.Set(candHi)
						}
					}
				}
			}
		}
	}

	// Safeguarded Newton-Raphson + bisection in 50-digit apd/v3:
	// quadratic convergence reaches 1e-24 in ~4 iterations instead of ~80 pure bisection steps!
	var step, cand, nextU apd.Decimal
	haveNext := false
	for iter := 0; iter < 120; iter++ {
		if err := budget.checkCtxAndDeadline(); err != nil {
			return mid, decBracket{lo: lo, hi: hi}, false
		}
		if haveNext && nextU.Cmp(&lo) > 0 && nextU.Cmp(&hi) < 0 {
			mid.Set(&nextU)
		} else {
			_, _ = xirrDecCtx.Add(&sum, &lo, &hi)
			_, _ = xirrDecCtx.Mul(&mid, &sum, half)
		}
		haveNext = false

		valM, _, derivM, sgnM, normRes, err := evalExpPolyDecWithDeriv(terms, &mid, budget)
		if err != nil {
			return mid, decBracket{lo: lo, hi: hi}, false
		}
		if sgnM == 0 {
			return mid, decBracket{lo: mid, hi: mid, point: mid}, true
		}
		if sgnLo*sgnM <= 0 {
			hi.Set(&mid)
		} else {
			lo.Set(&mid)
			sgnLo = sgnM
		}
		if normRes.Cmp(tolRes) <= 0 {
			return mid, decBracket{lo: lo, hi: hi, point: mid}, true
		}
		_, _ = xirrDecCtx.Sub(&width, &hi, &lo)
		if width.Cmp(tolW) <= 0 {
			return mid, decBracket{lo: lo, hi: hi, point: mid}, true
		}
		// Compute safeguarded Newton candidate for next iteration when derivative is non-zero.
		if !derivM.IsZero() {
			if _, qErr := xirrDecCtx.Quo(&step, &valM, &derivM); qErr == nil {
				if _, sErr := xirrDecCtx.Sub(&cand, &mid, &step); sErr == nil && cand.Cmp(&lo) > 0 && cand.Cmp(&hi) < 0 {
					nextU.Set(&cand)
					haveNext = true
				}
			}
		}
	}
	return mid, decBracket{lo: lo, hi: hi, point: mid}, true
}

// isolateExpPolyRoots uses Rolle's Theorem recursively on shift-differentiated exponential polynomials
// to isolate ALL real roots of f(u) on (-inf, +inf) with mathematical soundness.
func isolateExpPolyRoots(terms []expPolyTerm, signChanges int, uBound float64, budget *xirrBudget) (polyIsolationResult, error) {
	if err := budget.checkCtxAndDeadline(); err != nil {
		return polyIsolationResult{budgetExceeded: budget.exceeded, uncertain: true}, err
	}
	if signChanges <= 0 {
		return polyIsolationResult{}, nil
	}

	uBoundDec, _, _ := apd.NewFromString(fmt.Sprintf("%.6f", uBound))
	var negUBoundDec apd.Decimal
	negUBoundDec.Neg(uBoundDec)
	// N-15: 1e-30 matches 50-digit apd/v3 precision and 1e-24 critical-point brackets:
	// true tangent roots yield normRes <= ~1e-45, while close simple root clusters (e.g. 3x1bp, 8x1%)
	// yield normRes >= 1e-20 and retain their exact sign.
	tangentTol := apd.New(1, -30)

	// Base case S == 1: proven unique simple root on (-inf, +inf) by Descartes' rule!
	if signChanges == 1 {
		// Asymptotic signs: as u -> -inf, sign(c_last); as u -> +inf, sign(c_0).
		lo := apd.New(-1, 0)
		hi := apd.New(1, 0)
		two := apd.New(2, 0)
		_, _, sLo, rLo, err := evalExpPolyDec(terms, lo, budget)
		if err != nil {
			return polyIsolationResult{budgetExceeded: budget.exceeded, uncertain: true}, err
		}
		if sLo == 0 || rLo.Cmp(tangentTol) <= 0 {
			return polyIsolationResult{roots: []decBracket{{lo: *lo, hi: *lo, point: *lo}}}, nil
		}
		_, _, sHi, rHi, err := evalExpPolyDec(terms, hi, budget)
		if err != nil {
			return polyIsolationResult{budgetExceeded: budget.exceeded, uncertain: true}, err
		}
		if sHi == 0 || rHi.Cmp(tangentTol) <= 0 {
			return polyIsolationResult{roots: []decBracket{{lo: *hi, hi: *hi, point: *hi}}}, nil
		}
		for expIter := 0; expIter < 8 && sLo*sHi > 0; expIter++ {
			_, _ = xirrDecCtx.Mul(lo, lo, two)
			_, _ = xirrDecCtx.Mul(hi, hi, two)
			if lo.Cmp(&negUBoundDec) < 0 {
				lo.Set(&negUBoundDec)
			}
			if hi.Cmp(uBoundDec) > 0 {
				hi.Set(uBoundDec)
			}
			_, _, sLo, _, err = evalExpPolyDec(terms, lo, budget)
			if err != nil {
				return polyIsolationResult{budgetExceeded: budget.exceeded, uncertain: true}, err
			}
			_, _, sHi, _, err = evalExpPolyDec(terms, hi, budget)
			if err != nil {
				return polyIsolationResult{budgetExceeded: budget.exceeded, uncertain: true}, err
			}
			if lo.Cmp(&negUBoundDec) == 0 && hi.Cmp(uBoundDec) == 0 {
				break
			}
		}
		if sLo*sHi > 0 {
			// Mathematically proven root exists strictly outside [-uBound, +uBound]!
			return polyIsolationResult{outOfBoundsRoots: 1}, nil
		}
		_, br, ok := bisectDecRoot(terms, lo, hi, sLo, budget)
		if !ok {
			if budget.canceled {
				return polyIsolationResult{uncertain: true}, budget.ctx.Err()
			}
			return polyIsolationResult{budgetExceeded: budget.exceeded, uncertain: true}, nil
		}
		return polyIsolationResult{roots: []decBracket{br}}, nil
	}

	// Inductive step S >= 2: find all critical points via shiftDerivative (guaranteed S - 1 sign changes!).
	dTerms, err := shiftDerivative(terms)
	if err != nil {
		return polyIsolationResult{uncertain: true}, nil
	}
	dIso, err := isolateExpPolyRoots(dTerms, signChanges-1, uBound, budget)
	if err != nil {
		return polyIsolationResult{budgetExceeded: budget.exceeded, uncertain: true}, err
	}

	// Extract sorted critical points u_1 < u_2 < ... < u_r using the refined root point from each bracket.
	critPoints := make([]apd.Decimal, 0, len(dIso.roots))
	for _, rb := range dIso.roots {
		critPoints = append(critPoints, rb.point)
	}
	sort.Slice(critPoints, func(i, j int) bool { return critPoints[i].Cmp(&critPoints[j]) < 0 })

	res := polyIsolationResult{
		uncertain:       dIso.uncertain || dIso.outOfBoundsRoots > 0 || dIso.hasTangent,
		outOfBoundsCrit: dIso.outOfBoundsRoots > 0 || dIso.outOfBoundsCrit,
		budgetExceeded:  dIso.budgetExceeded || budget.exceeded,
	}

	// Evaluate f at every critical point in 50-digit apd/v3.
	critSigns := make([]int, len(critPoints))
	for i := range critPoints {
		_, _, sgn, normRes, evalErr := evalExpPolyDec(terms, &critPoints[i], budget)
		if evalErr != nil {
			res.budgetExceeded = budget.exceeded
			res.uncertain = true
			if budget.canceled || budget.exceeded {
				return res, evalErr
			}
			return res, nil
		}
		if sgn == 0 || normRes.Cmp(tangentTol) <= 0 {
			res.hasTangent = true
			critSigns[i] = 0
		} else {
			critSigns[i] = sgn
		}
	}

	// Helper to search an unbounded monotone ray (-inf, rightU] or [leftU, +inf).
	searchLeftRay := func(rightU *apd.Decimal, sgnRight int) {
		sgnNegInf := terms[len(terms)-1].sign
		if sgnNegInf*sgnRight >= 0 {
			return // Same sign as u -> -inf on a monotone ray -> 0 roots!
		}
		// Root PROVEN in (-inf, rightU)! Bracket by stepping left from rightU down to -uBound.
		step := apd.New(1, 0)
		two := apd.New(2, 0)
		var cand apd.Decimal
		for iter := 0; iter < 10; iter++ {
			_, _ = xirrDecCtx.Sub(&cand, rightU, step)
			if cand.Cmp(&negUBoundDec) < 0 {
				cand.Set(&negUBoundDec)
			}
			_, _, sCand, _, evalErr := evalExpPolyDec(terms, &cand, budget)
			if evalErr != nil {
				res.budgetExceeded = budget.exceeded
				res.uncertain = true
				return
			}
			if sCand*sgnRight <= 0 {
				_, br, ok := bisectDecRoot(terms, &cand, rightU, sCand, budget)
				if !ok {
					res.budgetExceeded = budget.exceeded
					res.uncertain = true
					return
				}
				res.roots = append(res.roots, br)
				return
			}
			if cand.Cmp(&negUBoundDec) == 0 {
				break
			}
			_, _ = xirrDecCtx.Mul(step, step, two)
		}
		// Root is mathematically PROVEN to lie strictly below -uBound!
		res.outOfBoundsRoots++
	}

	searchRightRay := func(leftU *apd.Decimal, sgnLeft int) {
		sgnPosInf := terms[0].sign
		if sgnLeft*sgnPosInf >= 0 {
			return // Same sign as u -> +inf on a monotone ray -> 0 roots!
		}
		// Root PROVEN in (leftU, +inf)! Bracket by stepping right from leftU up to +uBound.
		step := apd.New(1, 0)
		two := apd.New(2, 0)
		var cand apd.Decimal
		for iter := 0; iter < 10; iter++ {
			_, _ = xirrDecCtx.Add(&cand, leftU, step)
			if cand.Cmp(uBoundDec) > 0 {
				cand.Set(uBoundDec)
			}
			_, _, sCand, _, evalErr := evalExpPolyDec(terms, &cand, budget)
			if evalErr != nil {
				res.budgetExceeded = budget.exceeded
				res.uncertain = true
				return
			}
			if sgnLeft*sCand <= 0 {
				_, br, ok := bisectDecRoot(terms, leftU, &cand, sgnLeft, budget)
				if !ok {
					res.budgetExceeded = budget.exceeded
					res.uncertain = true
					return
				}
				res.roots = append(res.roots, br)
				return
			}
			if cand.Cmp(uBoundDec) == 0 {
				break
			}
			_, _ = xirrDecCtx.Mul(step, step, two)
		}
		// Root is mathematically PROVEN to lie strictly above +uBound!
		res.outOfBoundsRoots++
	}

	if len(critPoints) == 0 {
		// h(u) has ZERO critical points -> strictly monotone on ALL of (-inf, +inf)!
		sgnNegInf := terms[len(terms)-1].sign
		sgnPosInf := terms[0].sign
		if sgnNegInf*sgnPosInf >= 0 {
			return res, nil // Strictly monotone with same sign at both infinities -> 0 roots!
		}
		// Exactly 1 root on (-inf, +inf): anchor at u=0 and search the ray with opposite sign!
		zero := apd.New(0, 0)
		_, _, sZero, rZero, evalErr := evalExpPolyDec(terms, zero, budget)
		if evalErr != nil {
			res.budgetExceeded = budget.exceeded
			res.uncertain = true
			if budget.canceled || budget.exceeded {
				return res, evalErr
			}
			return res, nil
		}
		if sZero == 0 || rZero.Cmp(tangentTol) <= 0 {
			res.roots = append(res.roots, decBracket{lo: *zero, hi: *zero, point: *zero})
			return res, nil
		}
		searchLeftRay(zero, sZero)
		if budget.canceled {
			return res, budget.ctx.Err()
		}
		searchRightRay(zero, sZero)
		if budget.canceled {
			return res, budget.ctx.Err()
		}
		return res, nil
	}

	// Partition (-inf, +inf) into monotone intervals: (-inf, c_0), (c_0, c_1), ..., (c_{r-1}, +inf).
	if critSigns[0] != 0 {
		searchLeftRay(&critPoints[0], critSigns[0])
		if budget.canceled {
			return res, budget.ctx.Err()
		}
	}
	for i := 0; i+1 < len(critPoints); i++ {
		if critSigns[i] != 0 && critSigns[i+1] != 0 && critSigns[i]*critSigns[i+1] < 0 {
			_, br, ok := bisectDecRoot(terms, &critPoints[i], &critPoints[i+1], critSigns[i], budget)
			if !ok {
				res.budgetExceeded = budget.exceeded
				res.uncertain = true
				if budget.canceled {
					return res, budget.ctx.Err()
				}
				return res, nil
			}
			res.roots = append(res.roots, br)
		}
	}
	lastIdx := len(critPoints) - 1
	if critSigns[lastIdx] != 0 {
		searchRightRay(&critPoints[lastIdx], critSigns[lastIdx])
		if budget.canceled {
			return res, budget.ctx.Err()
		}
	}

	return res, nil
}

func evalDecimalShiftedBudget(cfs []consolidatedCF, u *apd.Decimal, budget *xirrBudget) (val, scale apd.Decimal, err error) {
	val, scale, _, err = evalDecimalShiftedWithDerivBudget(cfs, u, budget)
	return val, scale, err
}

func evalDecimalShiftedWithDerivBudget(cfs []consolidatedCF, u *apd.Decimal, budget *xirrBudget) (val, scale, deriv apd.Decimal, err error) {
	if budget != nil {
		if err := budget.consume(len(cfs)); err != nil {
			return val, scale, deriv, err
		}
	}
	tShift := &cfs[0].tDec
	if u.Negative {
		tShift = &cfs[len(cfs)-1].tDec
	}
	var negU apd.Decimal
	negU.Neg(u)

	val = *apd.New(0, 0)
	scale = *apd.New(0, 0)
	deriv = *apd.New(0, 0)

	var dt, exArg, weight, term, absTerm, dTerm apd.Decimal
	for i := range cfs {
		if _, err := xirrDecCtx.Sub(&dt, &cfs[i].tDec, tShift); err != nil {
			return val, scale, deriv, err
		}
		if _, err := xirrDecCtx.Mul(&exArg, &negU, &dt); err != nil {
			return val, scale, deriv, err
		}
		if _, err := xirrDecCtx.Exp(&weight, &exArg); err != nil {
			return val, scale, deriv, err
		}
		if _, err := xirrDecCtx.Mul(&term, &cfs[i].aDec, &weight); err != nil {
			return val, scale, deriv, err
		}
		if _, err := xirrDecCtx.Add(&val, &val, &term); err != nil {
			return val, scale, deriv, err
		}
		absTerm.Abs(&term)
		if _, err := xirrDecCtx.Add(&scale, &scale, &absTerm); err != nil {
			return val, scale, deriv, err
		}
		if _, err := xirrDecCtx.Mul(&dTerm, &dt, &term); err != nil {
			return val, scale, deriv, err
		}
		if _, err := xirrDecCtx.Sub(&deriv, &deriv, &dTerm); err != nil {
			return val, scale, deriv, err
		}
	}
	return val, scale, deriv, nil
}

// evalDecimalShifted computes h(u) = sum c_k * exp(-u * (t_k - tShift)) and sum |c_k| * exp(-u * (t_k - tShift)) in 50-digit apd/v3.
func evalDecimalShifted(cfs []consolidatedCF, u *apd.Decimal) (val, scale apd.Decimal, err error) {
	// Shift exponent by t_0 or t_last so all exponents <= 0 (guaranteed no overflow!).
	tShift := &cfs[0].tDec
	if u.Negative {
		tShift = &cfs[len(cfs)-1].tDec
	}
	var negU apd.Decimal
	negU.Neg(u)

	val = *apd.New(0, 0)
	scale = *apd.New(0, 0)

	var dt, exArg, weight, term, absTerm apd.Decimal
	for i := range cfs {
		if _, err := xirrDecCtx.Sub(&dt, &cfs[i].tDec, tShift); err != nil {
			return val, scale, err
		}
		if _, err := xirrDecCtx.Mul(&exArg, &negU, &dt); err != nil {
			return val, scale, err
		}
		if _, err := xirrDecCtx.Exp(&weight, &exArg); err != nil {
			return val, scale, err
		}
		if _, err := xirrDecCtx.Mul(&term, &cfs[i].aDec, &weight); err != nil {
			return val, scale, err
		}
		if _, err := xirrDecCtx.Add(&val, &val, &term); err != nil {
			return val, scale, err
		}
		absTerm.Abs(&term)
		if _, err := xirrDecCtx.Add(&scale, &scale, &absTerm); err != nil {
			return val, scale, err
		}
	}
	return val, scale, nil
}

// refineAndVerifyDecimalXIRR bisects [uLo, uHi] in 50-digit apd/v3 and strictly verifies BOTH K10 acceptance bounds:
//   1. |NPV(r)| / sum(|c_k|*(1+r)^(-t_k)) <= 1e-10
//   2. (rHi - rLo) <= 1e-10 * max(1, |r|)
func refineAndVerifyDecimalXIRR(cfs []consolidatedCF, uLoF, uHiF float64, budget *xirrBudget) (XIRRResult, error) {
	uLo, _, err := apd.NewFromString(fmt.Sprintf("%.15f", uLoF))
	if err != nil {
		return XIRRResult{Status: "NON_CONVERGENT", ReasonCode: "INVALID_BRACKET"}, nil
	}
	uHi, _, err := apd.NewFromString(fmt.Sprintf("%.15f", uHiF))
	if err != nil {
		return XIRRResult{Status: "NON_CONVERGENT", ReasonCode: "INVALID_BRACKET"}, nil
	}
	return refineAndVerifyDecimalXIRRDec(cfs, uLo, uHi, budget)
}

func refineAndVerifyDecimalXIRRDec(cfs []consolidatedCF, uLoIn, uHiIn *apd.Decimal, budget *xirrBudget) (XIRRResult, error) {
	var uLoVal, uHiVal apd.Decimal
	uLoVal.Set(uLoIn)
	uHiVal.Set(uHiIn)
	uLo := &uLoVal
	uHi := &uHiVal

	vLo, scLo, err := evalDecimalShiftedBudget(cfs, uLo, budget)
	if err != nil {
		if budget != nil && budget.canceled {
			return XIRRResult{Status: "UNAVAILABLE", ReasonCode: "COMPUTATION_CANCELED"}, err
		}
		if budget != nil && budget.exceeded {
			return XIRRResult{Status: "UNAVAILABLE", ReasonCode: "COMPUTATION_BUDGET_EXCEEDED"}, nil
		}
		return XIRRResult{Status: "NUMERICAL_LIMIT", ReasonCode: "DECIMAL_EVAL_FAILED"}, nil
	}
	if scLo.IsZero() {
		return XIRRResult{Status: "NUMERICAL_LIMIT", ReasonCode: "DECIMAL_EVAL_FAILED"}, nil
	}
	vHi, scHi, err := evalDecimalShiftedBudget(cfs, uHi, budget)
	if err != nil {
		if budget != nil && budget.canceled {
			return XIRRResult{Status: "UNAVAILABLE", ReasonCode: "COMPUTATION_CANCELED"}, err
		}
		if budget != nil && budget.exceeded {
			return XIRRResult{Status: "UNAVAILABLE", ReasonCode: "COMPUTATION_BUDGET_EXCEEDED"}, nil
		}
		return XIRRResult{Status: "NUMERICAL_LIMIT", ReasonCode: "DECIMAL_EVAL_FAILED"}, nil
	}
	if scHi.IsZero() {
		return XIRRResult{Status: "NUMERICAL_LIMIT", ReasonCode: "DECIMAL_EVAL_FAILED"}, nil
	}
	if vLo.Sign()*vHi.Sign() > 0 {
		return XIRRResult{Status: "NON_CONVERGENT", ReasonCode: "BRACKET_NO_SIGN_CHANGE"}, nil
	}

	half := apd.New(5, -1)       // 0.5
	one := apd.New(1, 0)         // 1
	hundred := apd.New(100, 0)   // 100
	tolTarget := apd.New(1, -20) // 1e-20 internal target (accurate to 2 decimal places even at u=22 / 3.6e9%)
	tolAccept := apd.New(1, -10) // 1e-10 mandatory K10 acceptance bound

	var uMid, sumU, absVal, normRes, step, cand, nextU apd.Decimal
	haveNext := false
	for iter := 0; iter < 180; iter++ {
		if haveNext && nextU.Cmp(uLo) > 0 && nextU.Cmp(uHi) < 0 {
			uMid.Set(&nextU)
		} else {
			if _, err := xirrDecCtx.Add(&sumU, uLo, uHi); err != nil {
				return XIRRResult{Status: "NON_CONVERGENT", ReasonCode: "BISECTION_ARITH_ERROR"}, nil
			}
			if _, err := xirrDecCtx.Mul(&uMid, &sumU, half); err != nil {
				return XIRRResult{Status: "NON_CONVERGENT", ReasonCode: "BISECTION_ARITH_ERROR"}, nil
			}
		}
		haveNext = false

		vMid, scMid, derivMid, err := evalDecimalShiftedWithDerivBudget(cfs, &uMid, budget)
		if err != nil {
			if budget != nil && budget.canceled {
				return XIRRResult{Status: "UNAVAILABLE", ReasonCode: "COMPUTATION_CANCELED"}, err
			}
			if budget != nil && budget.exceeded {
				return XIRRResult{Status: "UNAVAILABLE", ReasonCode: "COMPUTATION_BUDGET_EXCEEDED"}, nil
			}
			return XIRRResult{Status: "NUMERICAL_LIMIT", ReasonCode: "DECIMAL_EVAL_FAILED"}, nil
		}
		if scMid.IsZero() {
			return XIRRResult{Status: "NUMERICAL_LIMIT", ReasonCode: "DECIMAL_EVAL_FAILED"}, nil
		}
		absVal.Abs(&vMid)
		if _, err := xirrDecCtx.Quo(&normRes, &absVal, &scMid); err != nil {
			return XIRRResult{Status: "NON_CONVERGENT", ReasonCode: "RESIDUAL_ERROR"}, nil
		}

		if vMid.IsZero() {
			uLo.Set(&uMid)
			uHi.Set(&uMid)
			break
		}
		if vLo.Sign()*vMid.Sign() <= 0 {
			uHi.Set(&uMid)
		} else {
			uLo.Set(&uMid)
			vLo.Set(&vMid)
		}
		var uWidth apd.Decimal
		_, _ = xirrDecCtx.Sub(&uWidth, uHi, uLo)
		if normRes.Cmp(tolTarget) <= 0 && uWidth.Cmp(tolTarget) <= 0 {
			break
		}
		// Safeguarded Newton step inside (uLo, uHi) for quadratic convergence to 1e-20.
		if !derivMid.IsZero() {
			if _, qErr := xirrDecCtx.Quo(&step, &vMid, &derivMid); qErr == nil {
				if _, sErr := xirrDecCtx.Sub(&cand, &uMid, &step); sErr == nil && cand.Cmp(uLo) > 0 && cand.Cmp(uHi) < 0 {
					nextU.Set(&cand)
					haveNext = true
				}
			}
		}
	}

	// Final rate r = exp(uMid) - 1 and bracket width (exp(uHi) - exp(uLo)) in 50-digit apd/v3.
	var expMid, expLo, expHi, rMid, rLo, rHi, rWidth, absR, maxOneR, widthBound apd.Decimal
	if _, err := xirrDecCtx.Exp(&expMid, &uMid); err != nil {
		return XIRRResult{Status: "NUMERICAL_LIMIT", ReasonCode: "RATE_OVERFLOW"}, nil
	}
	if _, err := xirrDecCtx.Exp(&expLo, uLo); err != nil {
		return XIRRResult{Status: "NUMERICAL_LIMIT", ReasonCode: "RATE_OVERFLOW"}, nil
	}
	if _, err := xirrDecCtx.Exp(&expHi, uHi); err != nil {
		return XIRRResult{Status: "NUMERICAL_LIMIT", ReasonCode: "RATE_OVERFLOW"}, nil
	}
	_, _ = xirrDecCtx.Sub(&rMid, &expMid, one)
	_, _ = xirrDecCtx.Sub(&rLo, &expLo, one)
	_, _ = xirrDecCtx.Sub(&rHi, &expHi, one)
	_, _ = xirrDecCtx.Sub(&rWidth, &rHi, &rLo)
	rWidth.Abs(&rWidth)
	absR.Abs(&rMid)
	maxOneR.Set(one)
	if absR.Cmp(one) > 0 {
		maxOneR.Set(&absR)
	}
	_, _ = xirrDecCtx.Mul(&widthBound, tolAccept, &maxOneR)

	// Re-verify final normalized residual & rate bracket width against K10 mandatory bounds (<= 1e-10).
	vFinal, scFinal, err := evalDecimalShifted(cfs, &uMid)
	if err != nil || scFinal.IsZero() {
		return XIRRResult{Status: "NON_CONVERGENT", ReasonCode: "FINAL_VERIFICATION_FAILED"}, nil
	}
	absVal.Abs(&vFinal)
	_, _ = xirrDecCtx.Quo(&normRes, &absVal, &scFinal)

	if normRes.Cmp(tolAccept) > 0 || rWidth.Cmp(&widthBound) > 0 {
		return XIRRResult{Status: "NON_CONVERGENT", ReasonCode: "TOLERANCE_NOT_MET"}, nil
	}

	// Format rMid * 100 via HALF_UP to 2 decimal places.
	var pct apd.Decimal
	if _, err := xirrDecCtx.Mul(&pct, &rMid, hundred); err != nil {
		return XIRRResult{Status: "NUMERICAL_LIMIT", ReasonCode: "PCT_FORMAT_ERROR"}, nil
	}
	var pctQ apd.Decimal
	if _, err := xirrDecCtx.Quantize(&pctQ, &pct, -2); err != nil {
		return XIRRResult{Status: "NUMERICAL_LIMIT", ReasonCode: "PCT_QUANTIZE_ERROR"}, nil
	}
	if pctQ.IsZero() {
		pctQ.Negative = false
	}
	outStr := pctQ.Text('f')
	return XIRRResult{
		IZFPct: &outStr,
		Status: "COMPUTED",
	}, nil
}
