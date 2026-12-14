package api_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"dev.openportfolio/app/internal/account"
	"dev.openportfolio/app/internal/api"
)

// K28: View update/delete must enforce If-Match version precondition; transfers must honor Idempotency-Key;
// activities must filter by scope BEFORE applying limit.
func TestK28ViewIfMatchTransferIdempotencyAndActivityPagination(t *testing.T) {
	store, tmp := openPhase0TestStore(t)
	srv, err := api.NewServer(store, api.Config{
		Environment: "development",
		BackupDir:   filepath.Join(tmp, "backups"),
	}, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	doJSON := func(method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// Create 2 accounts (Flatex + Coinbase)
	r1 := doJSON("POST", "/api/v1/accounts", `{"name":"Flatex Cash","provider":"FLATEX","accountType":"CASH","currency":"EUR","collateralEligible":true}`, nil)
	var flx account.Account
	_ = json.Unmarshal(r1.Body.Bytes(), &flx)
	r2 := doJSON("POST", "/api/v1/accounts", `{"name":"Coinbase Cash","provider":"COINBASE","accountType":"CASH","currency":"EUR","collateralEligible":false}`, nil)
	var cb account.Account
	_ = json.Unmarshal(r2.Body.Bytes(), &cb)

	// 1. Saved View PUT without If-Match MUST return 412 Precondition Failed!
	rv := doJSON("POST", "/api/v1/views", `{"name":"My View","accountIds":["`+flx.ID+`"]}`, nil)
	if rv.Code != http.StatusCreated {
		t.Fatalf("create view status=%d body=%s", rv.Code, rv.Body.String())
	}
	var sv account.SavedView
	_ = json.Unmarshal(rv.Body.Bytes(), &sv)

	rNoMatch := doJSON("PUT", "/api/v1/views/"+sv.ID, `{"name":"Hijacked"}`, nil)
	if rNoMatch.Code != http.StatusPreconditionFailed {
		t.Errorf("K28 FAIL: PUT /views/{id} without If-Match returned %d, want 412", rNoMatch.Code)
	}
	if rNeg := doJSON("PUT", "/api/v1/views/"+sv.ID, `{"name":"Neg"}`, map[string]string{"If-Match": `"-1"`}); rNeg.Code != http.StatusPreconditionFailed {
		t.Errorf("K28 FAIL: PUT /views/{id} with negative If-Match returned %d, want 412", rNeg.Code)
	}
	if rDelNoMatch := doJSON("DELETE", "/api/v1/views/"+sv.ID, "", nil); rDelNoMatch.Code != http.StatusPreconditionFailed {
		t.Errorf("K28 FAIL: DELETE /views/{id} without If-Match returned %d, want 412", rDelNoMatch.Code)
	}
	// Concurrent PUT /views/{id} with same If-Match: "0" -> exactly 1 winner (200) and 1 loser (412)
	start := make(chan struct{})
	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i, nm := range []string{"WinnerA", "WinnerB"} {
		wg.Add(1)
		go func(idx int, name string) {
			defer wg.Done()
			<-start
			rec := doJSON("PUT", "/api/v1/views/"+sv.ID, `{"name":"`+name+`"}`, map[string]string{"If-Match": `"0"`})
			codes[idx] = rec.Code
		}(i, nm)
	}
	close(start)
	wg.Wait()
	if !((codes[0] == http.StatusOK && codes[1] == http.StatusPreconditionFailed) || (codes[1] == http.StatusOK && codes[0] == http.StatusPreconditionFailed)) {
		t.Errorf("K28 FAIL: concurrent view updates with If-Match 0 returned %v, want one 200 and one 412", codes)
	}

	// 2. Transfer Idempotency-Key must replay cleanly, reject different payload with 409, and support atomic group revision HTTP endpoint
	tBody := `{"tradeDate":"2025-01-05","fromAccountId":"` + flx.ID + `","toAccountId":"` + cb.ID + `","amount":"100.00","currency":"EUR"}`
	tBodyDiff := `{"tradeDate":"2025-01-05","fromAccountId":"` + flx.ID + `","toAccountId":"` + cb.ID + `","amount":"250.00","currency":"EUR"}`
	rt1 := doJSON("POST", "/api/v1/transfers", tBody, map[string]string{"Idempotency-Key": "tr-key-1"})
	rt2 := doJSON("POST", "/api/v1/transfers", tBody, map[string]string{"Idempotency-Key": "tr-key-1"})
	rtConflict := doJSON("POST", "/api/v1/transfers", tBodyDiff, map[string]string{"Idempotency-Key": "tr-key-1"})
	if rt1.Code != http.StatusCreated || rt2.Code != http.StatusOK {
		t.Fatalf("transfer idempotency statuses: first=%d second=%d", rt1.Code, rt2.Code)
	}
	if rtConflict.Code != http.StatusConflict {
		t.Errorf("K28 FAIL: transfer reuse of Idempotency-Key with different payload returned %d, want 409", rtConflict.Code)
	}
	var count int
	_ = store.ReadDB().QueryRow("SELECT COUNT(*) FROM ledger_events WHERE event_type IN ('TRANSFER_OUT','TRANSFER_IN')").Scan(&count)
	if count != 2 {
		t.Errorf("K28 FAIL: transfer retry with same Idempotency-Key created %d events (expected 2 = 1 transfer pair)", count)
	}
	var trResp struct {
		TransferGroupID string `json:"transferGroupId"`
	}
	_ = json.Unmarshal(rt1.Body.Bytes(), &trResp)
	rRev := doJSON("POST", "/api/v1/transfers/"+trResp.TransferGroupID+"/revisions", `{"reason":"api cancel"}`, map[string]string{"Idempotency-Key": "tr-rev-1"})
	if rRev.Code != http.StatusOK {
		t.Errorf("K02 FAIL: POST /api/v1/transfers/{groupId}/revisions returned %d body=%s", rRev.Code, rRev.Body.String())
	}

	// 3. Activities scope filtering BEFORE limit: post 5 Flatex deposits, then 2 Coinbase deposits, query scope=flatex&limit=5
	for i := 0; i < 5; i++ {
		_ = doJSON("POST", "/api/v1/activities", `{"eventType":"DEPOSIT","tradeDate":"2025-01-01","primaryAccountId":"`+flx.ID+`","sourceType":"MANUAL","legs":[{"accountId":"`+flx.ID+`","legRole":"CASH","amount":"10.00","currency":"EUR"}]}`, nil)
	}
	for i := 0; i < 4; i++ {
		_ = doJSON("POST", "/api/v1/activities", `{"eventType":"DEPOSIT","tradeDate":"2025-02-01","primaryAccountId":"`+cb.ID+`","sourceType":"MANUAL","legs":[{"accountId":"`+cb.ID+`","legRole":"CASH","amount":"10.00","currency":"EUR"}]}`, nil)
	}
	rAct := doJSON("GET", "/api/v1/activities?scope=flatex&limit=5", "", nil)
	var actResp struct {
		Items []map[string]any `json:"items"`
	}
	_ = json.Unmarshal(rAct.Body.Bytes(), &actResp)
	if len(actResp.Items) < 5 {
		t.Errorf("K28 FAIL: GET /api/v1/activities?scope=flatex&limit=5 returned only %d items (limit applied before scope filter)", len(actResp.Items))
	}
}

// K41 / R18: Invalid calendar dates and inverted intervals must return 422 even on empty portfolios.
func TestK41R18InvalidDatesAndInvertedRanges(t *testing.T) {
	store, tmp := openPhase0TestStore(t)
	srv, err := api.NewServer(store, api.Config{
		Environment: "development",
		BackupDir:   filepath.Join(tmp, "backups"),
	}, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	cases := []string{
		"/api/v1/summary?asOf=2025-02-31",
		"/api/v1/positions?asOf=2025-02-31",
		"/api/v1/allocation?asOf=2025-02-31",
		"/api/v1/credit/risk?asOf=2025-02-31",
		"/api/v1/credit/collateral?asOf=2025-02-31",
		"/api/v1/credit/history?from=2025-01-03&to=2025-01-01",
		"/api/v1/performance?from=2025-02-31&to=2025-03-01",
		"/api/v1/performance?from=2025-05-01&to=2025-01-01",
		"/api/v1/performance?from=1960-01-01&to=2025-01-01",
		"/api/v1/activities?from=2025-02-31",
	}
	for _, u := range cases {
		req := httptest.NewRequest(http.MethodGet, u, bytes.NewReader(nil))
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("K41 FAIL (R18): GET %s returned %d, want 422", u, rec.Code)
		}
	}
}
