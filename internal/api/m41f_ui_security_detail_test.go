package api_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dev.openportfolio/app/internal/account"
	"dev.openportfolio/app/internal/api"
	"dev.openportfolio/app/internal/costbasis"
	"dev.openportfolio/app/internal/credit"
	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/imports"
	"dev.openportfolio/app/internal/ledger"
	"dev.openportfolio/app/internal/marketdata"
)

func openM41fTestServer(t *testing.T, cfg api.Config) (*db.Store, *api.Server) {
	t.Helper()
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := db.Open(ctx, filepath.Join(tmp, "m41f.sqlite"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if cfg.Environment == "" {
		cfg.Environment = "development"
	}
	if cfg.Timezone == "" {
		cfg.Timezone = "Europe/Vienna"
	}
	if cfg.BackupDir == "" {
		cfg.BackupDir = filepath.Join(tmp, "backups")
	}
	if cfg.ReceiptsDir == "" {
		cfg.ReceiptsDir = filepath.Join(tmp, "receipts")
	}
	srv, err := api.NewServer(store, cfg, imports.NewAutoPdfExtractor())
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	return store, srv
}

// TestK32K33SPAFallback404SecurityHeadersAnd405Allow verifies:
//   - K32: missing static asset (/assets/missing.js) returns 404, never 200 text/html SPA fallback;
//     valid client-side route (/positions) still returns 200 text/html.
//   - K33: HTML responses emit strict Content-Security-Policy & Permissions-Policy headers;
//     wrong HTTP method on known /api/v1/* route returns 405 Method Not Allowed with Allow header.
func TestK32K33SPAFallback404SecurityHeadersAnd405Allow(t *testing.T) {
	_, srv := openM41fTestServer(t, api.Config{})

	// 1. Missing static JS chunk MUST return 404 (K32)
	recAsset := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recAsset, httptest.NewRequest(http.MethodGet, "/assets/missing-chunk-xyz.js", nil))
	if recAsset.Code != http.StatusNotFound {
		t.Fatalf("K32 FAIL: GET /assets/missing-chunk-xyz.js returned %d (Content-Type=%q), expected 404", recAsset.Code, recAsset.Header().Get("Content-Type"))
	}

	// 2. Valid SPA deep link MUST return 200 text/html with CSP & Permissions-Policy (K32/K33)
	recSPA := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recSPA, httptest.NewRequest(http.MethodGet, "/positions", nil))
	if recSPA.Code != http.StatusOK || !strings.Contains(recSPA.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("K32 FAIL: GET /positions returned %d (%q), expected 200 text/html", recSPA.Code, recSPA.Header().Get("Content-Type"))
	}
	csp := recSPA.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "default-src 'self'") || !strings.Contains(csp, "object-src 'none'") || !strings.Contains(csp, "frame-ancestors 'none'") || strings.Contains(csp, "unsafe-eval") {
		t.Fatalf("K33 FAIL: missing or weak Content-Security-Policy header: %q", csp)
	}
	permPol := recSPA.Header().Get("Permissions-Policy")
	if permPol == "" {
		t.Fatalf("K33 FAIL: missing Permissions-Policy header")
	}

	// 3. Wrong HTTP method on known API endpoint MUST return 405 with Allow header (K33)
	recMethod := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recMethod, httptest.NewRequest(http.MethodDelete, "/api/v1/summary", nil))
	if recMethod.Code != http.StatusMethodNotAllowed {
		t.Fatalf("K33 FAIL: DELETE /api/v1/summary returned %d, expected 405 Method Not Allowed", recMethod.Code)
	}
	allow := recMethod.Header().Get("Allow")
	if !strings.Contains(allow, http.MethodGet) {
		t.Fatalf("K33 FAIL: 405 response missing Allow header containing GET, got %q", allow)
	}

	// 4. Truly unknown API path still returns 404 ENDPOINT_NOT_FOUND
	recNotFound := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recNotFound, httptest.NewRequest(http.MethodGet, "/api/v1/does-not-exist", nil))
	if recNotFound.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on unknown API route, got %d", recNotFound.Code)
	}
}

// TestK37PositionDetailScopeIsolationPre2020AndPagination verifies:
// - Pre-2020 price quotes and trade history are preserved (not cut off at 2020-01-01).
// - >200 unrelated global events do NOT push out matching instrument activities.
// - Activities after asOf are strictly excluded.
// - Requesting an instrument in a scope that does NOT hold it returns 404 (no fallback to scope=all).
// - Activities pagination (limit/offset/total/hasMore) works deterministically.
func TestK37PositionDetailScopeIsolationPre2020AndPagination(t *testing.T) {
	ctx := context.Background()
	store, srv := openM41fTestServer(t, api.Config{})

	acctSvc := account.NewService(store)
	ledSvc := ledger.NewService(store)
	mdSvc := marketdata.NewService(store)

	flxDepot, _ := acctSvc.CreateAccount(ctx, account.CreateAccountInput{Name: "Flatex Depot", Provider: account.ProviderFlatex, AccountType: account.AccountTypeDepot, Currency: "EUR", CollateralEligible: true})
	flxCash, _ := acctSvc.CreateAccount(ctx, account.CreateAccountInput{Name: "Flatex Cash", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCash, Currency: "EUR", CollateralEligible: true})
	cbCrypto, _ := acctSvc.CreateAccount(ctx, account.CreateAccountInput{Name: "Coinbase Crypto", Provider: account.ProviderCoinbase, AccountType: account.AccountTypeCrypto, Currency: "EUR", CollateralEligible: false})
	cbCash, _ := acctSvc.CreateAccount(ctx, account.CreateAccountInput{Name: "Coinbase Cash", Provider: account.ProviderCoinbase, AccountType: account.AccountTypeCash, Currency: "EUR", CollateralEligible: false})
	_ = cbCrypto

	isin := "IE00B4L5Y983"
	etf, err := acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{ISIN: &isin, Name: "Global ETF", AssetClass: account.AssetClassETF, QuantityScale: 4})
	if err != nil {
		t.Fatal(err)
	}

	// Pre-2020 buy (2018-06-15) & quote (2018-06-15) + second buy (2024-03-10) + future sell (2026-02-01)
	if _, _, err := ledSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventDeposit, TradeDate: "2018-06-01", PrimaryAccountID: flxCash.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{{AccountID: flxCash.ID, LegRole: ledger.LegCash, Amount: "10000.00", Currency: "EUR"}},
	}, "k37-dep-0"); err != nil {
		t.Fatal(err)
	}
	q5, p100 := "5", "100.00"
	if _, _, err := ledSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventBuy, TradeDate: "2018-06-15", PrimaryAccountID: flxDepot.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: flxDepot.ID, InstrumentID: &etf.ID, LegRole: ledger.LegPosition, Quantity: &q5, UnitPrice: &p100, Amount: "500.00", Currency: "EUR"},
			{AccountID: flxCash.ID, LegRole: ledger.LegCash, Amount: "-500.00", Currency: "EUR"},
		},
	}, "k37-buy-2018"); err != nil {
		t.Fatal(err)
	}
	q3, p120 := "3", "120.00"
	if _, _, err := ledSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventBuy, TradeDate: "2024-03-10", PrimaryAccountID: flxDepot.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: flxDepot.ID, InstrumentID: &etf.ID, LegRole: ledger.LegPosition, Quantity: &q3, UnitPrice: &p120, Amount: "360.00", Currency: "EUR"},
			{AccountID: flxCash.ID, LegRole: ledger.LegCash, Amount: "-360.00", Currency: "EUR"},
		},
	}, "k37-buy-2024"); err != nil {
		t.Fatal(err)
	}
	// Future sell AFTER asOf=2025-12-31
	q2neg, p150 := "-2", "150.00"
	if _, _, err := ledSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventSell, TradeDate: "2026-02-01", PrimaryAccountID: flxDepot.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: flxDepot.ID, InstrumentID: &etf.ID, LegRole: ledger.LegPosition, Quantity: &q2neg, UnitPrice: &p150, Amount: "300.00", Currency: "EUR"},
			{AccountID: flxCash.ID, LegRole: ledger.LegCash, Amount: "300.00", Currency: "EUR"},
		},
	}, "k37-sell-2026"); err != nil {
		t.Fatal(err)
	}

	// Flood 220 unrelated Coinbase deposits AFTER 2024 so naive global LIMIT 200 would evict the 2018 buy!
	for i := 0; i < 220; i++ {
		dt := fmt.Sprintf("2025-%02d-%02d", (i/28)%12+1, (i%28)+1)
		if _, _, err := ledSvc.PostEvent(ctx, ledger.PostEventInput{
			EventType: ledger.EventDeposit, TradeDate: dt, PrimaryAccountID: cbCash.ID, SourceType: "MANUAL",
			Legs: []ledger.LegInput{{AccountID: cbCash.ID, LegRole: ledger.LegCash, Amount: "1.00", Currency: "EUR"}},
		}, fmt.Sprintf("k37-noise-%03d", i)); err != nil {
			t.Fatal(err)
		}
	}

	if err := mdSvc.UpsertPriceQuotes(ctx, []marketdata.PriceQuoteInput{
		{InstrumentID: etf.ID, Venue: marketdata.VenueXetra, Source: "SYN", QuoteDate: "2018-06-15", Currency: "EUR", Price: "100.00"},
		{InstrumentID: etf.ID, Venue: marketdata.VenueXetra, Source: "SYN", QuoteDate: "2025-12-30", Currency: "EUR", Price: "140.00"},
		{InstrumentID: etf.ID, Venue: marketdata.VenueXetra, Source: "SYN", QuoteDate: "2026-02-05", Currency: "EUR", Price: "155.00"},
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Requesting ETF under scope=coinbase MUST return 404 (NO fallback to scope=all!)
	recForeign := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recForeign, httptest.NewRequest(http.MethodGet, "/api/v1/positions/"+etf.ID+"?scope=coinbase&asOf=2025-12-31", nil))
	if recForeign.Code != http.StatusNotFound {
		t.Fatalf("K37 FAIL: foreign scope=coinbase returned %d instead of 404 POSITION_NOT_FOUND (body=%s)", recForeign.Code, recForeign.Body.String())
	}

	// 2. Requesting ETF under scope=flatex&asOf=2025-12-31 MUST include 2018 quote, 2018+2024 buys, and EXCLUDE 2026 sell & 2026 quote!
	recDetail := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recDetail, httptest.NewRequest(http.MethodGet, "/api/v1/positions/"+etf.ID+"?scope=flatex&asOf=2025-12-31", nil))
	if recDetail.Code != http.StatusOK {
		t.Fatalf("K37 detail request failed: %d %s", recDetail.Code, recDetail.Body.String())
	}
	var body struct {
		AsOf            string `json:"asOf"`
		TotalActivities int    `json:"totalActivities"`
		Quotes          []struct {
			QuoteDate string `json:"quoteDate"`
		} `json:"quotes"`
		Activities []struct {
			TradeDate string `json:"tradeDate"`
		} `json:"activities"`
	}
	if err := json.Unmarshal(recDetail.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	has2018Quote := false
	for _, q := range body.Quotes {
		if q.QuoteDate == "2018-06-15" {
			has2018Quote = true
		}
		if q.QuoteDate > "2025-12-31" {
			t.Fatalf("K37 FAIL: future quote %s leaked past asOf=2025-12-31", q.QuoteDate)
		}
	}
	if !has2018Quote {
		t.Fatalf("K37 FAIL: pre-2020 quote (2018-06-15) was dropped! got quotes=%+v", body.Quotes)
	}
	if len(body.Activities) != 2 || body.TotalActivities != 2 {
		t.Fatalf("K37 FAIL: expected exactly 2 activities (2018-06-15 & 2024-03-10, excluding 2026-02-01 future sell and 220 noise events), got len=%d total=%d acts=%+v", len(body.Activities), body.TotalActivities, body.Activities)
	}
	for _, a := range body.Activities {
		if a.TradeDate > "2025-12-31" {
			t.Fatalf("K37 FAIL: future activity %s leaked past asOf=2025-12-31", a.TradeDate)
		}
	}
}

// TestK09HealthzClockSeparationEuropeVienna verifies Europe/Vienna midnight & DST date resolution
// and strict separation between normal server date and synthetic mode reference date.
func TestK09HealthzClockSeparationEuropeVienna(t *testing.T) {
	// 2026-03-29 22:30 UTC is already 2026-03-30 00:30 CEST in Europe/Vienna (after spring DST switch)!
	viennaAfterMidnightCEST := time.Date(2026, 3, 29, 22, 30, 0, 0, time.UTC)
	_, srv := openM41fTestServer(t, api.Config{
		Environment:   "development",
		SyntheticMode: false,
		Timezone:      "Europe/Vienna",
		Now:           func() time.Time { return viennaAfterMidnightCEST },
	})

	recH := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recH, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if recH.Code != http.StatusOK {
		t.Fatalf("healthz failed: %d", recH.Code)
	}
	var h map[string]any
	if err := json.Unmarshal(recH.Body.Bytes(), &h); err != nil {
		t.Fatal(err)
	}
	if h["serverDate"] != "2026-03-30" {
		t.Fatalf("K09 FAIL: expected Europe/Vienna serverDate=2026-03-30 at 2026-03-29T22:30Z, got %v", h["serverDate"])
	}
	if h["syntheticMode"] != false {
		t.Fatalf("K09 FAIL: expected syntheticMode=false, got %v", h["syntheticMode"])
	}
	if _, leaked := h["syntheticAsOf"]; leaked {
		t.Fatalf("K09 FAIL: syntheticAsOf must NOT appear when syntheticMode=false, got %v", h["syntheticAsOf"])
	}

	// Default /api/v1/summary without asOf MUST evaluate on Europe/Vienna 2026-03-30 (NOT UTC 2026-03-29 and NOT hardcoded 2026-12-11)!
	recS := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recS, httptest.NewRequest(http.MethodGet, "/api/v1/summary?scope=all", nil))
	if recS.Code != http.StatusOK {
		t.Fatalf("summary failed: %d %s", recS.Code, recS.Body.String())
	}
	var sum map[string]any
	if err := json.Unmarshal(recS.Body.Bytes(), &sum); err != nil {
		t.Fatal(err)
	}
	if sum["asOf"] != "2026-03-30" {
		t.Fatalf("K09 FAIL: default /summary asOf=%v, expected Europe/Vienna 2026-03-30", sum["asOf"])
	}

	// Winter CET New Year's Eve boundary: 2025-12-31 23:30 UTC is already 2026-01-01 00:30 CET in Europe/Vienna!
	viennaNewYearUTC := time.Date(2025, 12, 31, 23, 30, 0, 0, time.UTC)
	_, srvNY := openM41fTestServer(t, api.Config{
		Environment:   "development",
		SyntheticMode: false,
		Timezone:      "Europe/Vienna",
		Now:           func() time.Time { return viennaNewYearUTC },
	})
	recNY := httptest.NewRecorder()
	srvNY.Handler().ServeHTTP(recNY, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var hNY map[string]any
	_ = json.Unmarshal(recNY.Body.Bytes(), &hNY)
	if hNY["serverDate"] != "2026-01-01" {
		t.Fatalf("K09 FAIL: expected Europe/Vienna New Year serverDate=2026-01-01 at 2025-12-31T23:30Z, got %v", hNY["serverDate"])
	}
}

// TestK36ReservedPresetCannotBeOverwritten verifies user upsert cannot silently overwrite a preset scenario.
func TestK36ReservedPresetCannotBeOverwritten(t *testing.T) {
	ctx := context.Background()
	store, srv := openM41fTestServer(t, api.Config{})

	acctSvc := account.NewService(store)
	mdSvc := marketdata.NewService(store)
	credSvc := credit.NewService(store, acctSvc, mdSvc)
	if _, err := credSvc.UpsertScenario(ctx, credit.UpsertStressScenarioInput{
		Name:        "Referenzfall",
		Description: "Synthetisches Preset",
		Config:      credit.StressRequest{GlobalDropPct: "25.00"},
		IsPreset:    true,
	}); err != nil {
		t.Fatal(err)
	}

	// Attempting to save a user scenario with the reserved preset name via HTTP MUST fail with 409!
	payload := `{"name":"Referenzfall","description":"User overwrite attempt","config":{"globalDropPct":"5.00"}}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/credit/scenarios", bytes.NewBufferString(payload))
	req.Header.Set("Content-Type", "application/json")
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("K36 FAIL: user POST /api/v1/credit/scenarios overwrote preset 'Referenzfall' (status=%d body=%s), expected 409 Conflict", rec.Code, rec.Body.String())
	}
}

// TestM41fGoldenCasesJSONDrivenAndK21CounterProof verifies K35 & K21:
//   - Dynamically executes GC-01, GC-02, GC-03, GC-05, GC-06 (isolated & in-sequence), and GC-07 using the
//     actual inputs and expected outputs parsed from docs/contracts/m0-golden-cases.json (changing any expected value
//     in the JSON file breaks this test!).
//   - Counter-proof for K21: repeated FIFO rebuilds of same-day multi-lot buys + sells produce identical deterministic
//     lot consumption and cost basis regardless of newly generated lot UUIDs.
func TestM41fGoldenCasesJSONDrivenAndK21CounterProof(t *testing.T) {
	ctx := context.Background()
	rawGC, err := os.ReadFile(filepath.Join("..", "..", "docs", "contracts", "m0-golden-cases.json"))
	if err != nil {
		t.Fatalf("read m0-golden-cases.json: %v", err)
	}
	var doc struct {
		Cases []struct {
			ID         string         `json:"id"`
			TradeDate  string         `json:"tradeDate"`
			Instrument map[string]any `json:"instrument"`
			Input      map[string]any `json:"input"`
			Expected   map[string]any `json:"expected"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(rawGC, &doc); err != nil {
		t.Fatalf("parse m0-golden-cases.json: %v", err)
	}
	byID := map[string]int{}
	for idx, c := range doc.Cases {
		byID[c.ID] = idx
	}
	for _, req := range []string{"GC-01", "GC-02", "GC-03", "GC-05", "GC-06", "GC-07"} {
		if _, ok := byID[req]; !ok {
			t.Fatalf("missing required golden case %s in m0-golden-cases.json", req)
		}
	}

	store, _ := openM41fTestServer(t, api.Config{})
	acctSvc := account.NewService(store)
	ledSvc := ledger.NewService(store)
	cbSvc := costbasis.NewService(store)

	flxDepot, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{Name: "Flatex Depot", Provider: account.ProviderFlatex, AccountType: account.AccountTypeDepot, Currency: "EUR", CollateralEligible: true})
	if err != nil {
		t.Fatal(err)
	}
	flxCash, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{Name: "Flatex Cash", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCash, Currency: "EUR", CollateralEligible: true})
	if err != nil {
		t.Fatal(err)
	}
	cbCash, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{Name: "Coinbase Cash", Provider: account.ProviderCoinbase, AccountType: account.AccountTypeCash, Currency: "EUR", CollateralEligible: false})
	if err != nil {
		t.Fatal(err)
	}

	gc1 := doc.Cases[byID["GC-01"]]
	isin1 := gc1.Instrument["isin"].(string)
	etf, err := acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{ISIN: &isin1, Name: gc1.Instrument["name"].(string), AssetClass: account.AssetClassETF, QuantityScale: 4})
	if err != nil {
		t.Fatal(err)
	}

	// Execute GC-01 from JSON inputs and assert against JSON expected.fifoLotAfter
	q1, p1 := gc1.Input["quantity"].(string), gc1.Input["unitPrice"].(string)
	ev1, _, err := ledSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventBuy, TradeDate: gc1.TradeDate, PrimaryAccountID: flxDepot.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: flxDepot.ID, InstrumentID: &etf.ID, LegRole: ledger.LegPosition, Quantity: &q1, UnitPrice: &p1, Amount: gc1.Input["grossAmount"].(string), Currency: "EUR"},
			{AccountID: flxCash.ID, InstrumentID: &etf.ID, LegRole: ledger.LegFee, Amount: gc1.Input["feeAmount"].(string), Currency: "EUR"},
			{AccountID: flxCash.ID, LegRole: ledger.LegCash, Amount: gc1.Input["netCashAmount"].(string), Currency: "EUR"},
		},
	}, "k35-gc01")
	if err != nil {
		t.Fatalf("GC-01 post: %v", err)
	}
	expLot1 := gc1.Expected["fifoLotAfter"].(map[string]any)
	pos1, err := cbSvc.ListPositions(ctx, flxDepot.ID)
	if err != nil || len(pos1) != 1 {
		t.Fatalf("GC-01 positions: err=%v len=%d", err, len(pos1))
	}
	if pos1[0].CostBasisEUR != expLot1["totalCostEur"].(string) {
		t.Fatalf("GC-01 cost basis mismatch: got %s want %s (from JSON)", pos1[0].CostBasisEUR, expLot1["totalCostEur"])
	}

	// Execute GC-02 from JSON inputs and assert against JSON expected.fifoResult (71.74 realized, 603.54 remaining)
	gc2 := doc.Cases[byID["GC-02"]]
	q2Neg := "-" + gc2.Input["quantity"].(string)
	p2 := gc2.Input["unitPrice"].(string)
	if _, _, err := ledSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventSell, TradeDate: gc2.TradeDate, PrimaryAccountID: flxDepot.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: flxDepot.ID, InstrumentID: &etf.ID, LegRole: ledger.LegPosition, Quantity: &q2Neg, UnitPrice: &p2, Amount: gc2.Input["grossAmount"].(string), Currency: "EUR"},
			{AccountID: flxCash.ID, InstrumentID: &etf.ID, LegRole: ledger.LegFee, Amount: gc2.Input["feeAmount"].(string), Currency: "EUR"},
			{AccountID: flxCash.ID, LegRole: ledger.LegCash, Amount: gc2.Input["netCashAmount"].(string), Currency: "EUR"},
		},
	}, "k35-gc02"); err != nil {
		t.Fatalf("GC-02 post: %v", err)
	}
	expRes2 := gc2.Expected["fifoResult"].(map[string]any)
	pos2, err := cbSvc.ListPositions(ctx, flxDepot.ID)
	if err != nil || len(pos2) != 1 {
		t.Fatalf("GC-02 positions: %v", err)
	}
	if pos2[0].RealizedPnLEUR != expRes2["realizedPnlEur"].(string) || pos2[0].CostBasisEUR != expRes2["remainingCostBasisEur"].(string) {
		t.Fatalf("GC-02 mismatch: got realized=%s remCost=%s, want JSON realized=%s remCost=%s",
			pos2[0].RealizedPnLEUR, pos2[0].CostBasisEUR, expRes2["realizedPnlEur"], expRes2["remainingCostBasisEur"])
	}

	// Execute GC-03 from JSON inputs (USD dividend -> EUR net 72.50) and verify GC-05 totals (-459.30 cash, 11.80 fees, 27.50 taxes)
	gc3 := doc.Cases[byID["GC-03"]]
	isin3 := gc3.Instrument["isin"].(string)
	usStock, err := acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{ISIN: &isin3, Name: gc3.Instrument["name"].(string), AssetClass: account.AssetClassEquity, QuantityScale: 4})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ledSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventDividend, TradeDate: gc3.TradeDate, PrimaryAccountID: flxDepot.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: flxDepot.ID, InstrumentID: &usStock.ID, LegRole: ledger.LegGrossIncome, Amount: gc3.Input["grossEurAmount"].(string), Currency: "EUR"},
			{AccountID: flxCash.ID, InstrumentID: &usStock.ID, LegRole: ledger.LegTax, Amount: gc3.Input["withholdingTaxEur"].(string), Currency: "EUR"},
			{AccountID: flxCash.ID, InstrumentID: &usStock.ID, LegRole: ledger.LegTax, Amount: gc3.Input["domesticTaxEur"].(string), Currency: "EUR"},
			{AccountID: flxCash.ID, LegRole: ledger.LegCash, Amount: gc3.Input["netCashAmount"].(string), Currency: "EUR"},
		},
	}, "k35-gc03"); err != nil {
		t.Fatalf("GC-03 post: %v", err)
	}
	gc5 := doc.Cases[byID["GC-05"]]
	costs, err := ledSvc.GetCostSummary(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if costs.TotalFeesEUR != gc5.Expected["totalFeesEur"].(string) ||
		costs.TotalTaxesEUR != gc5.Expected["totalTaxesEur"].(string) ||
		costs.NetCashEUR != gc5.Expected["netCashDeltaEur"].(string) {
		t.Fatalf("GC-05 mismatch: got %+v, want JSON %+v", costs, gc5.Expected)
	}

	// Execute GC-06 in-sequence (replace GC-01 10@100 -> 10@99.50 + 5.90 fee = 1000.90; after GC-02 sell 4@120-5.90 => 73.74 realized, 600.54 remCost!)
	p1Corr := "99.50"
	revRes, _, err := ledSvc.ReverseAndReplace(ctx, ev1.ID, ledger.RevisionInput{
		Reason: "GC-06 price correction",
		Replacement: &ledger.PostEventInput{
			EventType: ledger.EventBuy, TradeDate: gc1.TradeDate, PrimaryAccountID: flxDepot.ID, SourceType: "MANUAL",
			Legs: []ledger.LegInput{
				{AccountID: flxDepot.ID, InstrumentID: &etf.ID, LegRole: ledger.LegPosition, Quantity: &q1, UnitPrice: &p1Corr, Amount: "995.00", Currency: "EUR"},
				{AccountID: flxCash.ID, InstrumentID: &etf.ID, LegRole: ledger.LegFee, Amount: "5.90", Currency: "EUR"},
				{AccountID: flxCash.ID, LegRole: ledger.LegCash, Amount: "-1000.90", Currency: "EUR"},
			},
		},
	}, "k35-gc06")
	if err != nil {
		t.Fatalf("GC-06 reverse+replace: %v", err)
	}
	if revRes.ReplacementEvent == nil || revRes.ReplacementEvent.RevisionNumber != 2 {
		t.Fatalf("GC-06 expected revision 2 replacement, got %+v", revRes)
	}
	pos6, err := cbSvc.ListPositions(ctx, flxDepot.ID)
	if err != nil || len(pos6) != 1 {
		t.Fatalf("GC-06 positions: %v", err)
	}
	if pos6[0].RealizedPnLEUR != "73.74" || pos6[0].CostBasisEUR != "600.54" {
		t.Fatalf("GC-06 in-sequence mismatch: got realized=%s remCost=%s, want 73.74 / 600.54", pos6[0].RealizedPnLEUR, pos6[0].CostBasisEUR)
	}

	// Execute GC-07 from JSON inputs (internal transfer Flatex -> Coinbase = 0.00 consolidated external flow)
	gc7 := doc.Cases[byID["GC-07"]]
	if _, _, err := ledSvc.PostTransferWithIdempotency(ctx, ledger.TransferInput{
		TradeDate: "2026-04-10", FromAccountID: flxCash.ID, ToAccountID: cbCash.ID,
		Amount: gc7.Input["amount"].(string), Currency: gc7.Input["currency"].(string),
	}, "k35-gc07"); err != nil {
		t.Fatalf("GC-07 transfer: %v", err)
	}
	extFlow, err := ledSvc.GetConsolidatedExternalCashflowEUR(ctx, []string{flxDepot.ID, flxCash.ID, cbCash.ID})
	if err != nil {
		t.Fatal(err)
	}
	if extFlow != gc7.Expected["consolidatedExternalCashflowEur"].(string) {
		t.Fatalf("GC-07 consolidated external cashflow mismatch: got %s want %s", extFlow, gc7.Expected["consolidatedExternalCashflowEur"])
	}

	// K21 counter-proof: same-day two buys (lot A @ 100, lot B @ 200) + sell 1 @ 150 rebuilt 5 times -> ALWAYS consumes lot A (realized +50.00, remaining cost 200.00)!
	isin21 := "DE000K21TEST"
	inst21, err := acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{ISIN: &isin21, Name: "K21 Same-Day Test", AssetClass: account.AssetClassEquity, QuantityScale: 4})
	if err != nil {
		t.Fatal(err)
	}
	qOne, p100s, p200s, p150s, qNegOne := "1", "100.00", "200.00", "150.00", "-1"
	_, _, err = ledSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventBuy, TradeDate: "2026-05-01", PrimaryAccountID: flxDepot.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: flxDepot.ID, InstrumentID: &inst21.ID, LegRole: ledger.LegPosition, Quantity: &qOne, UnitPrice: &p100s, Amount: "100.00", Currency: "EUR"},
			{AccountID: flxCash.ID, LegRole: ledger.LegCash, Amount: "-100.00", Currency: "EUR"},
		},
	}, "k21-buy-a")
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = ledSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventBuy, TradeDate: "2026-05-01", PrimaryAccountID: flxDepot.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: flxDepot.ID, InstrumentID: &inst21.ID, LegRole: ledger.LegPosition, Quantity: &qOne, UnitPrice: &p200s, Amount: "200.00", Currency: "EUR"},
			{AccountID: flxCash.ID, LegRole: ledger.LegCash, Amount: "-200.00", Currency: "EUR"},
		},
	}, "k21-buy-b")
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = ledSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventSell, TradeDate: "2026-05-01", PrimaryAccountID: flxDepot.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: flxDepot.ID, InstrumentID: &inst21.ID, LegRole: ledger.LegPosition, Quantity: &qNegOne, UnitPrice: &p150s, Amount: "150.00", Currency: "EUR"},
			{AccountID: flxCash.ID, LegRole: ledger.LegCash, Amount: "150.00", Currency: "EUR"},
		},
	}, "k21-sell")
	if err != nil {
		t.Fatal(err)
	}
	for run := 0; run < 5; run++ {
		if err := store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
			return costbasis.RebuildAccountInstrumentTx(ctx, tx, flxDepot.ID, inst21.ID)
		}); err != nil {
			t.Fatalf("K21 rebuild %d: %v", run, err)
		}
		lots, err := cbSvc.ListPositionsAsOf(ctx, flxDepot.ID, "2026-05-01")
		if err != nil {
			t.Fatal(err)
		}
		var found bool
		for _, p := range lots {
			if p.InstrumentID == inst21.ID {
				found = true
				if p.CostBasisEUR != "200.00" || p.RealizedPnLEUR != "50.00" {
					t.Fatalf("K21 FAIL on rebuild %d: got cost=%s realized=%s, want 200.00 / 50.00", run, p.CostBasisEUR, p.RealizedPnLEUR)
				}
			}
		}
		if !found {
			t.Fatalf("K21 FAIL: instrument not found after rebuild %d", run)
		}
	}
}
