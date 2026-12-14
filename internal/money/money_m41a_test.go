package money_test

import (
	"testing"

	"dev.openportfolio/app/internal/money"
)

// K34: Strict canonical decimal parsing must reject scientific notation and invalid syntax.
func TestK34StrictDecimalParsingRejectsScientificAndInvalid(t *testing.T) {
	badInputs := []string{
		"1e3",
		"1E3",
		"1.5e-2",
		"NaN",
		"Infinity",
		"+Inf",
		"1,234.56",
		"10.00.00",
	}
	for _, raw := range badInputs {
		if v, err := money.Parse(raw); err == nil {
			t.Errorf("K34 FAIL: money.Parse(%q) succeeded with %s; expected error", raw, v.CanonicalString())
		}
	}
}
