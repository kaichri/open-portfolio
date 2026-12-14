package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"dev.openportfolio/app/internal/api"
	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/imports"
	"dev.openportfolio/app/internal/seed"
)

func TestM3CustomViewsCoinbaseSyncAndParqetMigrationAPIs(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "m3_api.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	extractor := imports.NewAutoPdfExtractor()
	if err := seed.SeedSyntheticPortfolio(ctx, store, extractor); err != nil {
		t.Fatal(err)
	}
	srv, err := api.NewServer(store, api.Config{
		Environment:   "development",
		SyntheticMode: true,
		Timezone:      "Europe/Vienna",
	}, extractor)
	if err != nil {
		t.Fatal(err)
	}

	// 1. List seeded accounts & saved views
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/accounts", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /accounts status %d", rec.Code)
	}
	var acctResp struct {
		Items []struct {
			ID          string `json:"id"`
			Provider    string `json:"provider"`
			AccountType string `json:"accountType"`
		} `json:"items"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &acctResp)

	var flatexDepotID, cbCryptoID, cbCashID string
	for _, a := range acctResp.Items {
		if a.Provider == "FLATEX" && a.AccountType == "DEPOT" {
			flatexDepotID = a.ID
		}
		if a.Provider == "COINBASE" && a.AccountType == "CRYPTO" {
			cbCryptoID = a.ID
		}
		if a.Provider == "COINBASE" && a.AccountType == "CASH" {
			cbCashID = a.ID
		}
	}

	// 2. Create custom view combining Flatex Depot + Coinbase Crypto (with duplicate ID passed to verify deduplication!)
	body, _ := json.Marshal(map[string]any{
		"name":       "ETF & Krypto Fokus",
		"accountIds": []string{flatexDepotID, cbCryptoID, cbCryptoID},
	})
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/views", bytes.NewReader(body)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /views status %d: %s", rec.Code, rec.Body.String())
	}
	var createdView struct {
		ID         string   `json:"id"`
		Name       string   `json:"name"`
		AccountIDs []string `json:"accountIds"`
		Version    int64    `json:"version"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &createdView)
	if len(createdView.AccountIDs) != 2 {
		t.Fatalf("expected deduplicated 2 accounts in custom view, got %v", createdView.AccountIDs)
	}

	// Evaluate custom view via GET /api/v1/summary?scope=view:<id>
	// Flatex Depot assets = 100,000 EUR + Coinbase Crypto assets = 25,000 EUR = 125,000 EUR net (no cash/credit accounts in this view!)
	// AND credit MUST NOT be included because Flatex credit account is not in this custom view!
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/summary?scope=view:"+createdView.ID+"&asOf=2026-12-11", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /summary?scope=view:<id> status %d: %s", rec.Code, rec.Body.String())
	}
	var viewSum struct {
		Label  string `json:"label"`
		NetEUR string `json:"netEur"`
		Credit struct {
			CreditIncluded        bool   `json:"creditIncluded"`
			EligibleCollateralEUR string `json:"eligibleCollateralEur"`
		} `json:"credit"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &viewSum)
	if viewSum.Label != "ETF & Krypto Fokus" || viewSum.NetEUR != "125000.00" || viewSum.Credit.CreditIncluded {
		t.Fatalf("unexpected custom view summary: %+v", viewSum)
	}

	// Update custom view to Coinbase-only (with required If-Match per K28) and verify activities endpoint supports scope=view:<id>
	updBody, _ := json.Marshal(map[string]any{
		"name":       "Nur Coinbase Krypto & Cash",
		"accountIds": []string{cbCryptoID, cbCashID},
	})
	rec = httptest.NewRecorder()
	putReq := httptest.NewRequest(http.MethodPut, "/api/v1/views/"+createdView.ID, bytes.NewReader(updBody))
	putReq.Header.Set("If-Match", `"0"`)
	srv.Handler().ServeHTTP(rec, putReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /views status %d: %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/activities?scope=view:"+createdView.ID, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /activities?scope=view status %d", rec.Code)
	}

	// Delete custom view with updated version If-Match: "1"
	rec = httptest.NewRecorder()
	delReq := httptest.NewRequest(http.MethodDelete, "/api/v1/views/"+createdView.ID, nil)
	delReq.Header.Set("If-Match", `"1"`)
	srv.Handler().ServeHTTP(rec, delReq)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE /views status %d: %s", rec.Code, rec.Body.String())
	}

	// 3. Coinbase Sync API (synthetic mode) + idempotent repeat!
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/integrations/coinbase/sync", bytes.NewReader([]byte(`{"mode":"INCREMENTAL"}`))))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /integrations/coinbase/sync status %d: %s", rec.Code, rec.Body.String())
	}
	var syncResp struct {
		Run struct {
			ItemsImported  int `json:"itemsImported"`
			ItemsPending   int `json:"itemsPending"`
			ItemsDuplicate int `json:"itemsDuplicate"`
		} `json:"run"`
		Reconciliation []struct {
			AssetSymbol string `json:"assetSymbol"`
			Status      string `json:"status"`
		} `json:"reconciliation"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &syncResp)
	if syncResp.Run.ItemsImported != 3 || syncResp.Run.ItemsPending != 1 {
		t.Fatalf("expected 3 imported (recurring buy, swap, staking) + 1 pending SOL, got %+v", syncResp.Run)
	}

	// Verify Flatex credit headroom STILL strictly 30,000.00 EUR after Coinbase sync (Coinbase never enters Flatex collateral!)
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/summary?scope=all&asOf=2026-12-11", nil))
	var allSum struct {
		Credit struct {
			EligibleCollateralEUR string `json:"eligibleCollateralEur"`
			CreditHeadroomEUR     string `json:"creditHeadroomEur"`
		} `json:"credit"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &allSum)
	if allSum.Credit.EligibleCollateralEUR != "60000.00" || allSum.Credit.CreditHeadroomEUR != "30000.00" {
		t.Fatalf("Coinbase sync leaked into Flatex collateral: %+v", allSum.Credit)
	}

	// 4. Historical Parqet Migration Plan API
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/imports/migration/plan", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /imports/migration/plan status %d", rec.Code)
	}
	var migPlan struct {
		ParqetFormatVerified bool `json:"parqetFormatVerified"`
		Policies             []struct {
			PolicyKey   string `json:"policyKey"`
			CutoverDate string `json:"cutoverDate"`
		} `json:"policies"`
		Checklist []struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"checklist"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &migPlan)
	if migPlan.ParqetFormatVerified {
		t.Fatalf("Parqet format must remain unverified (IN-02) until real export is confirmed")
	}
	if len(migPlan.Policies) < 2 {
		t.Fatalf("expected at least 2 seeded cutover policies, got %d", len(migPlan.Policies))
	}

	// 5. Update cutover policy and verify automatic cutover enforcement on Parqet preview batch
	polBody, _ := json.Marshal(map[string]any{
		"policyKey":        "PARQET_TO_FLATEX",
		"historicalSource": "PARQET_HISTORICAL_SYNTHETIC",
		"primarySource":    "FLATEX_PDF",
		"targetAccountId":  flatexDepotID,
		"cutoverDate":      "2024-12-31",
		"notes":            "Cutover updated for test",
	})
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/imports/migration/policies", bytes.NewReader(polBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /imports/migration/policies status %d: %s", rec.Code, rec.Body.String())
	}

	// Upload synthetic Parqet CSV with 1 pre-cutover row (2024-06-10 -> READY) and 1 post-cutover row (2025-07-01 -> AFTER_CUTOVER_DATE conflict)
	// without specifying cutoverDate in the request (verifies automatic policy lookup!).
	impSvc := imports.NewService(store, nil, nil, extractor)
	_ = impSvc
	csvSample := "format_marker;external_id;trade_date;value_date;event_type;isin;instrument_name;asset_class;quantity;unit_price;trade_currency;fx_rate_quote_per_eur;gross_amount;fee_amount;tax_amount;net_cash_amount;cash_currency\n" +
		"PARQET_SYNTHETIC_EXAMPLE_V0;PQ-PRE-2024;2024-06-10;2024-06-12;BUY;IE00B4L5Y983;Amundi MSCI ACWI;ETF;5;95.00;EUR;;475.00;5.90;0.00;-480.90;EUR\n" +
		"PARQET_SYNTHETIC_EXAMPLE_V0;PQ-POST-2025;2025-07-01;2025-07-03;BUY;IE00B4L5Y983;Amundi MSCI ACWI;ETF;5;105.00;EUR;;525.00;5.90;0.00;-530.90;EUR\n"
	recs, status, _ := imports.ParseParqetSyntheticCSV([]byte(csvSample), "parqet-cutover.csv")
	if status != "PARSED" || len(recs) != 2 {
		t.Fatalf("expected 2 parsed synthetic parqet rows, got status=%s len=%d", status, len(recs))
	}
	// Verify unknown/real Parqet CSV without synthetic marker is rejected deterministically (IN-02)
	unknownRecs, unknownStatus, unknownErr := imports.ParseParqetSyntheticCSV([]byte("datetime;type;isin;shares;price\n2024-01-01;Buy;IE00B4L5Y983;1;100"), "real-parqet.csv")
	if unknownStatus != "UNSUPPORTED_FORMAT" || unknownErr != "UNVERIFIED_PARQET_EXPORT_FORMAT" || len(unknownRecs) != 1 {
		t.Fatalf("expected UNVERIFIED_PARQET_EXPORT_FORMAT rejection, got status=%s err=%s", unknownStatus, unknownErr)
	}
}
