package money

import (
	"fmt"
	"strings"

	"github.com/cockroachdb/apd/v3"
)

// Explicit scales per domain convention (ADR-0002 / M0 contract).
const (
	ScaleSettlement = 2  // EUR / settlement rounding
	ScaleAmount     = 4  // Persisted monetary amounts
	ScalePrice      = 8  // Unit prices and unit cost basis
	ScaleFX         = 10 // FX rates
	ScaleQuantity   = 12 // Security & crypto quantities
)

// FXConvention defines the direction of an FX quote.
type FXConvention string

const (
	FXQuotePerEUR FXConvention = "QUOTE_PER_EUR" // e.g. 1.1000 USD per 1 EUR -> EUR = foreign / fx
	FXEURPerQuote FXConvention = "EUR_PER_QUOTE" // e.g. 0.9091 EUR per 1 USD -> EUR = foreign * fx
)

// baseCtx uses IEEE-754 decimal128 precision (34 digits) with explicit RoundHalfUp
// and traps on overflow, division by zero, and invalid operations.
var baseCtx = apd.Context{
	Precision:   34,
	MaxExponent: 999,
	MinExponent: -999,
	Rounding:    apd.RoundHalfUp,
	Traps:       apd.DefaultTraps,
}

// Decimal wraps apd.Decimal so no binary floating-point types ever enter financial calculations.
type Decimal struct {
	d apd.Decimal
}

// Zero returns an exact 0 decimal.
func Zero() Decimal {
	return Decimal{d: *apd.New(0, 0)}
}

// Parse parses a strict decimal string (no floats, no NaN/Inf, no whitespace).
func Parse(s string) (Decimal, error) {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return Decimal{}, fmt.Errorf("empty decimal string")
	}
	d, _, err := apd.NewFromString(trimmed)
	if err != nil {
		return Decimal{}, fmt.Errorf("invalid decimal %q: %w", s, err)
	}
	if d.Form != apd.Finite {
		return Decimal{}, fmt.Errorf("non-finite decimal %q not allowed", s)
	}
	return Decimal{d: *d}, nil
}

// MustParse panics on invalid decimal literal; use only for static constants/tests.
func MustParse(s string) Decimal {
	v, err := Parse(s)
	if err != nil {
		panic(err)
	}
	return v
}

// ParseGermanOrISO parses either standard dot notation ("1005.90") or German/AT broker notation ("1.005,90").
func ParseGermanOrISO(s string) (Decimal, error) {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return Decimal{}, fmt.Errorf("empty decimal string")
	}
	if strings.Contains(trimmed, ",") {
		// German/AT format: '.' thousands separator, ',' decimal separator
		trimmed = strings.ReplaceAll(trimmed, ".", "")
		trimmed = strings.ReplaceAll(trimmed, ",", ".")
	}
	return Parse(trimmed)
}

func (x Decimal) Add(y Decimal) (Decimal, error) {
	var out apd.Decimal
	if _, err := baseCtx.Add(&out, &x.d, &y.d); err != nil {
		return Decimal{}, fmt.Errorf("decimal add: %w", err)
	}
	return Decimal{d: out}, nil
}

func (x Decimal) Sub(y Decimal) (Decimal, error) {
	var out apd.Decimal
	if _, err := baseCtx.Sub(&out, &x.d, &y.d); err != nil {
		return Decimal{}, fmt.Errorf("decimal sub: %w", err)
	}
	return Decimal{d: out}, nil
}

func (x Decimal) Mul(y Decimal) (Decimal, error) {
	var out apd.Decimal
	if _, err := baseCtx.Mul(&out, &x.d, &y.d); err != nil {
		return Decimal{}, fmt.Errorf("decimal mul: %w", err)
	}
	return Decimal{d: out}, nil
}

func (x Decimal) Div(y Decimal) (Decimal, error) {
	if y.IsZero() {
		return Decimal{}, fmt.Errorf("decimal division by zero")
	}
	var out apd.Decimal
	if _, err := baseCtx.Quo(&out, &x.d, &y.d); err != nil {
		return Decimal{}, fmt.Errorf("decimal div: %w", err)
	}
	return Decimal{d: out}, nil
}

func (x Decimal) Neg() Decimal {
	var out apd.Decimal
	out.Neg(&x.d)
	if out.IsZero() {
		out.Negative = false
	}
	return Decimal{d: out}
}

func (x Decimal) Abs() Decimal {
	var out apd.Decimal
	out.Abs(&x.d)
	return Decimal{d: out}
}

// Quantize rounds x to the exact fixed scale using HALF_UP and normalizes -0 to 0.
func (x Decimal) Quantize(scale int32) (Decimal, error) {
	var out apd.Decimal
	if _, err := baseCtx.Quantize(&out, &x.d, -scale); err != nil {
		return Decimal{}, fmt.Errorf("decimal quantize(scale=%d): %w", scale, err)
	}
	if out.IsZero() {
		out.Negative = false
	}
	return Decimal{d: out}, nil
}

// Compare performs exact numeric comparison (-1 if x < y, 0 if x == y, +1 if x > y).
// Always use this instead of lexicographical string comparison.
func (x Decimal) Compare(y Decimal) int {
	return x.d.Cmp(&y.d)
}

func (x Decimal) Equal(y Decimal) bool {
	return x.d.Cmp(&y.d) == 0
}

func (x Decimal) IsZero() bool {
	return x.d.IsZero()
}

func (x Decimal) IsPositive() bool {
	return x.d.Sign() > 0
}

func (x Decimal) IsNegative() bool {
	return x.d.Sign() < 0
}

// FixedString formats x in plain non-scientific canonical decimal notation at the exact scale.
func (x Decimal) FixedString(scale int32) (string, error) {
	q, err := x.Quantize(scale)
	if err != nil {
		return "", err
	}
	return q.d.Text('f'), nil
}

// CanonicalString formats x in plain non-scientific decimal notation without trailing scientific exponent.
func (x Decimal) CanonicalString() string {
	if x.d.IsZero() {
		return "0"
	}
	return x.d.Text('f')
}

// FormatAmount4 formats monetary amounts for canonical SQLite storage (scale 4).
func (x Decimal) FormatAmount4() (string, error) {
	return x.FixedString(ScaleAmount)
}

// FormatAmount2 formats settlement amounts (scale 2, HALF_UP).
func (x Decimal) FormatAmount2() (string, error) {
	return x.FixedString(ScaleSettlement)
}

// FormatQuantity12 formats quantities for canonical SQLite storage (scale 12).
func (x Decimal) FormatQuantity12() (string, error) {
	return x.FixedString(ScaleQuantity)
}

// FormatPrice8 formats unit prices / unit costs (scale 8).
func (x Decimal) FormatPrice8() (string, error) {
	return x.FixedString(ScalePrice)
}

// FormatFX10 formats FX rates (scale 10).
func (x Decimal) FormatFX10() (string, error) {
	return x.FixedString(ScaleFX)
}

// ConvertToEUR converts a foreign-currency amount to EUR using an explicit FX rate and convention.
func ConvertToEUR(foreignAmount Decimal, fxRate Decimal, convention FXConvention, targetScale int32) (Decimal, error) {
	if !fxRate.IsPositive() {
		return Decimal{}, fmt.Errorf("fx rate must be positive, got %s", fxRate.CanonicalString())
	}
	var raw Decimal
	var err error
	switch convention {
	case FXQuotePerEUR:
		raw, err = foreignAmount.Div(fxRate)
	case FXEURPerQuote:
		raw, err = foreignAmount.Mul(fxRate)
	default:
		return Decimal{}, fmt.Errorf("unsupported fx convention %q", convention)
	}
	if err != nil {
		return Decimal{}, err
	}
	return raw.Quantize(targetScale)
}
