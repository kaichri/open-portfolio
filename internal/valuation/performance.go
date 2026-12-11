package valuation

import (
	"fmt"
	"math"
	"time"

	"dev.openportfolio/app/internal/money"
)

// ValuationDayInput represents a single evaluated calendar date for deterministic TWR/Drawdown calculation.
type ValuationDayInput struct {
	Date            string
	NetValueEUR     *money.Decimal // nil indicates missing/uncomputable valuation -> explicit GAP
	ExternalInflow  money.Decimal  // >= 0 external deposit / boundary inflow (start-of-day convention)
	ExternalOutflow money.Decimal  // >= 0 external withdrawal / boundary outflow (end-of-day convention)
}

type SeriesPoint struct {
	Date               string  `json:"date"`
	PortfolioValueEUR  *string `json:"portfolioValueEur"`
	InvestedCapitalEUR string  `json:"investedCapitalEur"`
	TWRIndex           *string `json:"twrIndex"`
	DrawdownPct        *string `json:"drawdownPct"`
	Status             string  `json:"status"` // OK | GAP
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
//   Missing valuation or non-positive capital base interrupts the segment (GAP, never interpolated).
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
	hasAnyValid := false
	points := make([]SeriesPoint, 0, len(days))

	for i, d := range days {
		// Update cumulative net invested capital (external inflows - external outflows).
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
			prevVal = nil
			points = append(points, SeriesPoint{
				Date:               d.Date,
				PortfolioValueEUR:  nil,
				InvestedCapitalEUR: invStr,
				TWRIndex:           nil,
				DrawdownPct:        nil,
				Status:             "GAP",
			})
			continue
		}

		valCopy := *d.NetValueEUR
		valStr, err := valCopy.FormatAmount2()
		if err != nil {
			return TWRResult{}, err
		}

		if i == 0 || prevVal == nil {
			// Start of initial or post-gap segment.
			hasAnyValid = true
			prevVal = &valCopy
			idxStr, _ := index.FormatAmount2()
			ddPct := computeDD(index, peak)
			ddStr, _ := ddPct.FormatAmount2()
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
			prevVal = &valCopy
			points = append(points, SeriesPoint{
				Date:               d.Date,
				PortfolioValueEUR:  &valStr,
				InvestedCapitalEUR: invStr,
				TWRIndex:           nil,
				DrawdownPct:        nil,
				Status:             "GAP",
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
		if ddPct.Compare(maxDD) < 0 {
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

	status := "COMPUTED"
	reason := ""
	if hasGap {
		status = "PARTIAL_GAPS"
		reason = "SEGMENT_INTERRUPTED_BY_MISSING_VALUATION"
	}
	return TWRResult{
		TWRPct:         &twrStr,
		MaxDrawdownPct: &maxDDStr,
		Status:         status,
		ReasonCode:     reason,
		Series:         points,
	}, nil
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
	Status     string  `json:"status"` // COMPUTED | INSUFFICIENT_SIGN_CHANGE | ZERO_DURATION | NON_CONVERGENT
	ReasonCode string  `json:"reasonCode,omitempty"`
}

// ComputeXIRR solves the Actual/365 annualized money-weighted return (IZF) deterministically.
// Uses guarded bracketed bisection + Newton-Raphson over canonical decimal cashflows; returns explicit reason codes when unsolvable.
func ComputeXIRR(flows []XIRRCashflow) (XIRRResult, error) {
	if len(flows) < 2 {
		return XIRRResult{Status: "INSUFFICIENT_SIGN_CHANGE", ReasonCode: "FEWER_THAN_TWO_FLOWS"}, nil
	}

	type parsedCF struct {
		days float64
		amt  float64
	}
	t0, err := time.Parse("2006-01-02", flows[0].Date)
	if err != nil {
		return XIRRResult{}, fmt.Errorf("parse xirr start date: %w", err)
	}
	hasPos := false
	hasNeg := false
	maxDays := 0.0
	cfs := make([]parsedCF, 0, len(flows))
	for _, cf := range flows {
		if cf.AmountEUR.IsZero() {
			continue
		}
		if cf.AmountEUR.IsPositive() {
			hasPos = true
		} else {
			hasNeg = true
		}
		t, err := time.Parse("2006-01-02", cf.Date)
		if err != nil {
			return XIRRResult{}, fmt.Errorf("parse xirr date %s: %w", cf.Date, err)
		}
		days := t.Sub(t0).Hours() / 24.0
		if days > maxDays {
			maxDays = days
		}
		var f float64
		if _, err := fmt.Sscanf(cf.AmountEUR.CanonicalString(), "%f", &f); err != nil {
			return XIRRResult{}, err
		}
		cfs = append(cfs, parsedCF{days: days, amt: f})
	}

	if !hasPos || !hasNeg {
		return XIRRResult{Status: "INSUFFICIENT_SIGN_CHANGE", ReasonCode: "MISSING_OPPOSITE_SIGN_FLOWS"}, nil
	}
	if maxDays <= 0 {
		return XIRRResult{Status: "ZERO_DURATION", ReasonCode: "SAME_DAY_PERIOD"}, nil
	}

	npv := func(rate float64) float64 {
		sum := 0.0
		for _, c := range cfs {
			sum += c.amt / math.Pow(1.0+rate, c.days/365.0)
		}
		return sum
	}
	dnpv := func(rate float64) float64 {
		sum := 0.0
		for _, c := range cfs {
			exp := c.days / 365.0
			if exp == 0 {
				continue
			}
			sum += -exp * c.amt / math.Pow(1.0+rate, exp+1.0)
		}
		return sum
	}

	// Find a clean sign-changing bracket in [-0.999, 100.0]
	grid := []float64{-0.99, -0.9, -0.75, -0.5, -0.25, -0.1, 0.0, 0.05, 0.1, 0.2, 0.5, 1.0, 2.0, 5.0, 10.0, 50.0, 100.0}
	lo, hi := 0.0, 0.0
	bracketFound := false
	prevR := grid[0]
	prevV := npv(prevR)
	for _, r := range grid[1:] {
		v := npv(r)
		if math.IsNaN(v) || math.IsInf(v, 0) {
			continue
		}
		if math.Abs(v) < 1e-10 {
			lo, hi, bracketFound = r, r, true
			break
		}
		if (prevV < 0 && v > 0) || (prevV > 0 && v < 0) {
			lo, hi, bracketFound = prevR, r, true
			break
		}
		prevR, prevV = r, v
	}

	if !bracketFound {
		return XIRRResult{Status: "NON_CONVERGENT", ReasonCode: "NO_ROOT_IN_VALID_DOMAIN"}, nil
	}

	// Safeguarded Newton-Bisection converges deterministically to < 1e-10.
	rate := 0.5 * (lo + hi)
	vLo := npv(lo)
	for iter := 0; iter < 120; iter++ {
		f := npv(rate)
		if math.Abs(f) < 1e-9 || math.Abs(hi-lo) < 1e-10 {
			break
		}
		if (vLo < 0 && f < 0) || (vLo > 0 && f > 0) {
			lo = rate
			vLo = f
		} else {
			hi = rate
		}
		df := dnpv(rate)
		next := rate - f/df
		if math.IsNaN(next) || math.IsInf(next, 0) || next <= lo || next >= hi {
			next = 0.5 * (lo + hi)
		}
		rate = next
	}

	// Quantize percentage result via apd/v3 for canonical decimal string output.
	pctStrRaw := fmt.Sprintf("%.8f", rate*100.0)
	pctDec, err := money.Parse(pctStrRaw)
	if err != nil {
		return XIRRResult{Status: "NON_CONVERGENT", ReasonCode: "RESULT_FORMAT_ERROR"}, nil
	}
	outStr, err := pctDec.FormatAmount2()
	if err != nil {
		return XIRRResult{}, err
	}
	return XIRRResult{
		IZFPct: &outStr,
		Status: "COMPUTED",
	}, nil
}
