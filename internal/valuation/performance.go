package valuation

import (
	"fmt"
	"math"
	"sort"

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
	Status     string  `json:"status"` // COMPUTED | INSUFFICIENT_SIGN_CHANGE | ZERO_DURATION | MULTIPLE_SOLUTIONS | AMBIGUOUS_ROOT | NO_SOLUTION | NUMERICAL_LIMIT | NON_CONVERGENT | UNCOMPUTABLE
	ReasonCode string  `json:"reasonCode,omitempty"`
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
	var maxDays int64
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
		if days > maxDays {
			maxDays = days
		}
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
	if maxDays <= 0 {
		return XIRRResult{Status: "ZERO_DURATION", ReasonCode: "SAME_DAY_PERIOD"}, nil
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
	if signChanges == 1 {
		uLo, uHi := -1.0, 1.0
		vLo, _, _, okLo := evalShiftedF64(uLo)
		vHi, _, _, okHi := evalShiftedF64(uHi)
		if !okLo || !okHi {
			return XIRRResult{Status: "NUMERICAL_LIMIT", ReasonCode: "EXPONENT_OVERFLOW"}, nil
		}
		for expanded := 0; expanded < 10 && ((vLo < 0 && vHi < 0) || (vLo > 0 && vHi > 0)); expanded++ {
			uLo *= 2.0
			uHi *= 2.0
			if uLo < -22.0 {
				uLo = -22.0
			}
			if uHi > 22.0 {
				uHi = 22.0
			}
			vLo, _, _, okLo = evalShiftedF64(uLo)
			vHi, _, _, okHi = evalShiftedF64(uHi)
			if !okLo || !okHi {
				return XIRRResult{Status: "NUMERICAL_LIMIT", ReasonCode: "RATE_OUT_OF_DOMAIN"}, nil
			}
		}
		if (vLo < 0 && vHi < 0) || (vLo > 0 && vHi > 0) {
			return XIRRResult{Status: "NUMERICAL_LIMIT", ReasonCode: "RATE_OUT_OF_DOMAIN"}, nil
		}
		return refineAndVerifyDecimalXIRR(cfs, uLo, uHi)
	}

	// 3. Multiple sign changes (S >= 2): locate ALL simple roots AND critical-point tangent roots on u in [-20, +20].
	const (
		uMin  = -20.0
		uMax  = 20.0
		uStep = 0.025
	)
	type bracket struct{ lo, hi float64 }
	var rootBrackets []bracket
	var critBrackets []bracket
	var exactHitUs []float64

	prevU := uMin
	prevV, prevScale, prevD, prevOK := evalShiftedF64(prevU)
	for u := uMin + uStep; u <= uMax+1e-9; u += uStep {
		if u > uMax {
			u = uMax
		}
		v, sc, d, ok := evalShiftedF64(u)
		if ok && prevOK {
			if math.Abs(v)/sc < 1e-13 {
				exactHitUs = append(exactHitUs, u)
			}
			if (prevV < 0 && v > 0) || (prevV > 0 && v < 0) {
				rootBrackets = append(rootBrackets, bracket{prevU, u})
			}
			if (prevD < 0 && d > 0) || (prevD > 0 && d < 0) {
				critBrackets = append(critBrackets, bracket{prevU, u})
			}
		}
		prevU, prevV, prevScale, prevD, prevOK = u, v, sc, d, ok
	}
	_ = prevScale

	// Inspect every critical point (where h'(u) == 0) to detect tangent/double roots or close root pairs!
	hasTangentRoot := false
	for _, cb := range critBrackets {
		a, b := cb.lo, cb.hi
		da := 0.0
		if _, _, d0, ok := evalShiftedF64(a); ok {
			da = d0
		}
		for iter := 0; iter < 80; iter++ {
			mid := 0.5 * (a + b)
			_, _, dm, ok := evalShiftedF64(mid)
			if !ok {
				break
			}
			if (da < 0 && dm < 0) || (da > 0 && dm > 0) {
				a, da = mid, dm
			} else {
				b = mid
			}
		}
		uc := 0.5 * (a + b)
		vc, scc, _, okC := evalShiftedF64(uc)
		va, _, _, okA := evalShiftedF64(cb.lo)
		vb, _, _, okB := evalShiftedF64(cb.hi)
		if okC && okA && okB {
			if math.Abs(vc)/scc <= 1e-7 {
				// Tangent / even-multiplicity root (e.g., -100 / +220 / -121 at r = 10%)
				hasTangentRoot = true
			} else {
				// Check if critical point pushed h(u) across zero inside [cb.lo, cb.hi] (narrow twin roots!)
				if (va < 0 && vc > 0) || (va > 0 && vc < 0) {
					rootBrackets = append(rootBrackets, bracket{cb.lo, uc})
				}
				if (vc < 0 && vb > 0) || (vc > 0 && vb < 0) {
					rootBrackets = append(rootBrackets, bracket{uc, cb.hi})
				}
			}
		}
	}

	// Deduplicate simple roots found via sign changes & exact hits.
	var uniqueRoots []bracket
	addRoot := func(b bracket) {
		mid := 0.5 * (b.lo + b.hi)
		for _, ex := range uniqueRoots {
			if math.Abs(0.5*(ex.lo+ex.hi)-mid) < 1e-4 {
				return
			}
		}
		uniqueRoots = append(uniqueRoots, b)
	}
	for _, rb := range rootBrackets {
		addRoot(rb)
	}
	for _, hu := range exactHitUs {
		// Check whether h changes sign around hu; if not, it's a tangent root!
		vL, _, _, okL := evalShiftedF64(hu - 1e-4)
		vR, _, _, okR := evalShiftedF64(hu + 1e-4)
		if okL && okR && ((vL < 0 && vR > 0) || (vL > 0 && vR < 0)) {
			addRoot(bracket{hu - 1e-4, hu + 1e-4})
		} else {
			hasTangentRoot = true
		}
	}

	if len(uniqueRoots) >= 2 {
		return XIRRResult{Status: "MULTIPLE_SOLUTIONS", ReasonCode: "AMBIGUOUS_MULTIPLE_IRR_ROOTS"}, nil
	}
	if hasTangentRoot {
		return XIRRResult{Status: "AMBIGUOUS_ROOT", ReasonCode: "NON_SIMPLE_TANGENT_ROOT"}, nil
	}
	if len(uniqueRoots) == 0 {
		return XIRRResult{Status: "NO_SOLUTION", ReasonCode: "NO_REAL_ROOT"}, nil
	}

	// Single simple root with S >= 2: verify asymptotic signs match an odd root count (no hidden extra root at infinity).
	// As u -> +inf, h(u) has sign of c_0 (smallest t_0 = 0); as u -> -inf, h(u) has sign of c_last (largest t_m).
	if cfs[0].sign == cfs[len(cfs)-1].sign {
		// Same asymptotic sign at both ends => total roots (with multiplicity) must be even -> another root exists outside [-20, 20] or unproven!
		return XIRRResult{Status: "AMBIGUOUS_ROOT", ReasonCode: "UNPROVEN_UNIQUENESS"}, nil
	}

	return refineAndVerifyDecimalXIRR(cfs, uniqueRoots[0].lo, uniqueRoots[0].hi)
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
func refineAndVerifyDecimalXIRR(cfs []consolidatedCF, uLoF, uHiF float64) (XIRRResult, error) {
	uLo, _, err := apd.NewFromString(fmt.Sprintf("%.15f", uLoF))
	if err != nil {
		return XIRRResult{Status: "NON_CONVERGENT", ReasonCode: "INVALID_BRACKET"}, nil
	}
	uHi, _, err := apd.NewFromString(fmt.Sprintf("%.15f", uHiF))
	if err != nil {
		return XIRRResult{Status: "NON_CONVERGENT", ReasonCode: "INVALID_BRACKET"}, nil
	}

	vLo, scLo, err := evalDecimalShifted(cfs, uLo)
	if err != nil || scLo.IsZero() {
		return XIRRResult{Status: "NUMERICAL_LIMIT", ReasonCode: "DECIMAL_EVAL_FAILED"}, nil
	}
	vHi, scHi, err := evalDecimalShifted(cfs, uHi)
	if err != nil || scHi.IsZero() {
		return XIRRResult{Status: "NUMERICAL_LIMIT", ReasonCode: "DECIMAL_EVAL_FAILED"}, nil
	}
	if vLo.Sign()*vHi.Sign() > 0 {
		return XIRRResult{Status: "NON_CONVERGENT", ReasonCode: "BRACKET_NO_SIGN_CHANGE"}, nil
	}

	half := apd.New(5, -1)       // 0.5
	one := apd.New(1, 0)         // 1
	hundred := apd.New(100, 0)   // 100
	tolTarget := apd.New(1, -12) // 1e-12 internal target (2 orders stricter than 1e-10 acceptance bound)
	tolAccept := apd.New(1, -10) // 1e-10 mandatory K10 acceptance bound

	var uMid, sumU, absVal, normRes apd.Decimal
	for iter := 0; iter < 160; iter++ {
		if _, err := xirrDecCtx.Add(&sumU, uLo, uHi); err != nil {
			return XIRRResult{Status: "NON_CONVERGENT", ReasonCode: "BISECTION_ARITH_ERROR"}, nil
		}
		if _, err := xirrDecCtx.Mul(&uMid, &sumU, half); err != nil {
			return XIRRResult{Status: "NON_CONVERGENT", ReasonCode: "BISECTION_ARITH_ERROR"}, nil
		}
		vMid, scMid, err := evalDecimalShifted(cfs, &uMid)
		if err != nil || scMid.IsZero() {
			return XIRRResult{Status: "NUMERICAL_LIMIT", ReasonCode: "DECIMAL_EVAL_FAILED"}, nil
		}
		absVal.Abs(&vMid)
		if _, err := xirrDecCtx.Quo(&normRes, &absVal, &scMid); err != nil {
			return XIRRResult{Status: "NON_CONVERGENT", ReasonCode: "RESIDUAL_ERROR"}, nil
		}

		var uWidth apd.Decimal
		_, _ = xirrDecCtx.Sub(&uWidth, uHi, uLo)
		if normRes.Cmp(tolTarget) <= 0 && uWidth.Cmp(tolTarget) <= 0 {
			break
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
