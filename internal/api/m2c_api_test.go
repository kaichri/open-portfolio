package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"dev.openportfolio/app/internal/imports"
	"dev.openportfolio/app/internal/seed"
	"dev.openportfolio/app/internal/valuation"
)

func TestM2cSeededValuationAndAPIEndpoints(t *testing.T) {
	store, _, ts, _ := openTestEnv(t, "")
	if err := seed.SeedSyntheticPortfolio(context.Background(), store, imports.NewAutoPdfExtractor()); err != nil {
		t.Fatalf("seed failed: %v", err)
	}
	// Verify idempotent re-seed does not duplicate anything.
	if err := seed.SeedSyntheticPortfolio(context.Background(), store, imports.NewAutoPdfExtractor()); err != nil {
		t.Fatalf("re-seed failed: %v", err)
	}

	getJSON := func(path string, dst any) int {
		t.Helper()
		resp, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("expected Cache-Control: no-store on %s", path)
		}
		if err := json.NewDecoder(resp.Body).Decode(dst); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		return resp.StatusCode
	}

	var sumAll valuation.SummaryResponse
	if st := getJSON("/api/v1/summary?scope=all&asOf=2026-12-11", &sumAll); st != http.StatusOK {
		t.Fatalf("summary all status=%d", st)
	}
	if sumAll.AssetsEUR != "125000.00" || sumAll.CashEUR != "15000.00" || sumAll.GrossEUR != "140000.00" || sumAll.LiabilitiesEUR != "30000.00" || sumAll.NetEUR != "110000.00" {
		t.Fatalf("summary all canonical numbers mismatch: %+v", sumAll)
	}
	if sumAll.Status != "PARTIAL" || sumAll.MissingCount != 1 {
		t.Fatalf("expected PARTIAL with 1 missing ETC, got %+v", sumAll)
	}
	if sumAll.Credit.CreditHeadroomEUR != "30000.00" || sumAll.Credit.EligibleCollateralEUR != "60000.00" {
		t.Fatalf("expected Flatex-only headroom 30000.00 / collateral 60000.00, got %+v", sumAll.Credit)
	}

	var sumFlatex valuation.SummaryResponse
	_ = getJSON("/api/v1/summary?scope=flatex&asOf=2026-12-11", &sumFlatex)
	if sumFlatex.NetEUR != "80000.00" || sumFlatex.Credit.CreditHeadroomEUR != "30000.00" {
		t.Fatalf("summary flatex mismatch: %+v", sumFlatex)
	}

	var sumCB valuation.SummaryResponse
	_ = getJSON("/api/v1/summary?scope=coinbase&asOf=2026-12-11", &sumCB)
	if sumCB.NetEUR != "30000.00" || sumCB.Credit.CreditIncluded || sumCB.Status != "COMPLETE" {
		t.Fatalf("summary coinbase mismatch: %+v", sumCB)
	}

	// Verify /api/v1/credit returns identical headroom to /api/v1/summary (UI05!) and lists Coinbase excluded.
	var creditDetail valuation.CreditDetailResponse
	_ = getJSON("/api/v1/credit?scope=all&asOf=2026-12-11", &creditDetail)
	if creditDetail.Summary.CreditHeadroomEUR != sumAll.Credit.CreditHeadroomEUR {
		t.Fatalf("dashboard & financing headroom diverged: %s vs %s", sumAll.Credit.CreditHeadroomEUR, creditDetail.Summary.CreditHeadroomEUR)
	}
	if len(creditDetail.EligiblePositions) != 3 || len(creditDetail.ExcludedAssets) != 3 {
		t.Fatalf("expected 3 eligible Flatex positions and 3 excluded Coinbase assets, got %d / %d", len(creditDetail.EligiblePositions), len(creditDetail.ExcludedAssets))
	}

	// Verify /api/v1/performance:
	// - scope=all contains 1 intentionally unquoted ETC (DE000SYN0099) -> under K07 must NOT emit deceptive full-period TWR/IZF!
	var perfAll valuation.PerformanceResponse
	_ = getJSON("/api/v1/performance?scope=all&from=2026-01-15&to=2026-12-11", &perfAll)
	if perfAll.Status == "COMPUTED" || perfAll.TWRPct != nil || perfAll.IZFPct != nil || len(perfAll.Series) < 5 {
		t.Fatalf("K07: expected non-COMPUTED with nil TWR/IZF for partial scope=all, got %+v", perfAll)
	}
	// - scope=coinbase is 100% daily quoted (BTC+ETH) -> must emit COMPUTED deterministic TWR & IZF!
	var perfCB valuation.PerformanceResponse
	_ = getJSON("/api/v1/performance?scope=coinbase&from=2026-01-15&to=2026-12-11", &perfCB)
	if perfCB.Status != "COMPUTED" || perfCB.TWRPct == nil || perfCB.IZFPct == nil || len(perfCB.Series) < 5 {
		t.Fatalf("coinbase performance incomplete: %+v", perfCB)
	}

	// Verify /api/v1/income returns 2026, 2025, 2024 dividend rows.
	var inc valuation.IncomeResponse
	_ = getJSON("/api/v1/income?scope=all", &inc)
	if len(inc.Years) != 3 || inc.Years[0].Year != 2026 || inc.Years[0].NetTotal != "1428.40" {
		t.Fatalf("income matrix mismatch: %+v", inc)
	}

	// Verify /api/v1/imports returns the 2 seeded preview batches (Flatex + Parqet synthetic).
	var impList struct {
		Items []imports.BatchView `json:"items"`
	}
	_ = getJSON("/api/v1/imports", &impList)
	if len(impList.Items) != 2 {
		t.Fatalf("expected 2 seeded preview batches, got %d", len(impList.Items))
	}
}
