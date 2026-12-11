package money

import "testing"

func TestExactDecimalMathAndRounding(t *testing.T) {
	a := MustParse("1000.00")
	fee := MustParse("5.90")
	total, err := a.Add(fee)
	if err != nil {
		t.Fatalf("add failed: %v", err)
	}
	got, err := total.FormatAmount2()
	if err != nil {
		t.Fatalf("format failed: %v", err)
	}
	if got != "1005.90" {
		t.Fatalf("expected 1005.90, got %s", got)
	}

	// Verify classic IEEE-754 binary float failure (0.1 + 0.2 == 0.3 exactly).
	sum0102, err := MustParse("0.1").Add(MustParse("0.2"))
	if err != nil {
		t.Fatal(err)
	}
	if !sum0102.Equal(MustParse("0.3")) {
		t.Fatalf("expected exact 0.3, got %s", sum0102.CanonicalString())
	}

	// Verify HALF_UP rounding on midpoint.
	mid := MustParse("1.005")
	rounded, err := mid.FormatAmount2()
	if err != nil {
		t.Fatal(err)
	}
	if rounded != "1.01" {
		t.Fatalf("expected HALF_UP 1.01, got %s", rounded)
	}

	// Verify German/AT broker notation parsing.
	de, err := ParseGermanOrISO("1.234,56")
	if err != nil {
		t.Fatal(err)
	}
	if s, _ := de.FormatAmount2(); s != "1234.56" {
		t.Fatalf("expected 1234.56, got %s", s)
	}

	// Verify 12-decimal crypto quantity preservation.
	btc := MustParse("0.000123456789")
	if s, _ := btc.FormatQuantity12(); s != "0.000123456789" {
		t.Fatalf("expected 0.000123456789, got %s", s)
	}

	// Verify numeric Compare (NOT lexicographical!).
	if MustParse("9.99").Compare(MustParse("10.00")) >= 0 {
		t.Fatal("numeric compare failed: 9.99 must be < 10.00")
	}
	if MustParse("-20.00").Compare(MustParse("-3.00")) >= 0 {
		t.Fatal("numeric compare failed: -20.00 must be < -3.00")
	}

	// Verify FX conversion QUOTE_PER_EUR (110.00 USD / 1.1000 = 100.00 EUR).
	eur, err := ConvertToEUR(MustParse("110.00"), MustParse("1.1000"), FXQuotePerEUR, ScaleSettlement)
	if err != nil {
		t.Fatal(err)
	}
	if s, _ := eur.FormatAmount2(); s != "100.00" {
		t.Fatalf("expected 100.00 EUR, got %s", s)
	}

	// Verify division by zero is rejected.
	if _, err := MustParse("10").Div(Zero()); err == nil {
		t.Fatal("expected division by zero error")
	}
	if _, err := Parse("NaN"); err == nil {
		t.Fatal("expected NaN rejection")
	}
}
