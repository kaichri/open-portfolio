package api_test

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dev.openportfolio/app/internal/api"
	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/imports"
)

type m5ServerOptions struct {
	env        string
	now        func() time.Time
	sessionTTL time.Duration
	config     func(*api.Config)
}

func openM5Store(t *testing.T, dbPath string) *db.Store {
	t.Helper()
	store, err := db.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	return store
}

func newM5ServerOnStore(t *testing.T, store *db.Store, dir string, opts m5ServerOptions) *api.Server {
	t.Helper()
	env := opts.env
	if env == "" {
		env = "production"
	}
	cfg := api.Config{
		Environment:       env,
		OwnerPasswordHash: m5TestOwnerHash,
		SessionTTL:        opts.sessionTTL,
		BackupDir:         filepath.Join(dir, "backups"),
		ReceiptsDir:       filepath.Join(dir, "receipts"),
		Timezone:          "Europe/Vienna",
		Now:               opts.now,
	}
	if opts.config != nil {
		opts.config(&cfg)
	}
	srv, err := api.NewServer(store, cfg, imports.NewAutoPdfExtractor())
	if err != nil {
		t.Fatalf("api.NewServer: %v", err)
	}
	return srv
}

func m5NewEnv(t *testing.T, opts m5ServerOptions) (*db.Store, *api.Server, string) {
	t.Helper()
	dir := t.TempDir()
	store := openM5Store(t, filepath.Join(dir, "openportfolio.sqlite"))
	t.Cleanup(func() { _ = store.Close() })
	return store, newM5ServerOnStore(t, store, dir, opts), dir
}

func m5Do(h http.Handler, method, path, body string, cookie *http.Cookie, csrf string, headers map[string]string, remoteAddr string) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func m5Login(h http.Handler, username, password, remoteAddr string, headers map[string]string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]string{"username": username, "password": password})
	return m5Do(h, http.MethodPost, "/api/v1/auth/login", string(body), nil, "", headers, remoteAddr)
}

func m5SessionCookie(rec *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if strings.Contains(c.Name, "openportfolio_session") {
			return c
		}
	}
	return nil
}

type m5AuthBody struct {
	Authenticated bool   `json:"authenticated"`
	Username      string `json:"username"`
	CSRF          string `json:"csrfToken"`
	ExpiresAt     string `json:"expiresAt"`
	Expired       bool   `json:"expired"`
	Code          string `json:"code"`
	Detail        string `json:"detail"`
}

func decodeM5Auth(t *testing.T, rec *httptest.ResponseRecorder) m5AuthBody {
	t.Helper()
	var out m5AuthBody
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	return out
}

func TestM5LoginCookieSessionRotationAndCSRF(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	store, srv, _ := m5NewEnv(t, m5ServerOptions{
		now:        func() time.Time { return now },
		sessionTTL: time.Hour,
	})
	handler := srv.Handler()

	rec := m5Login(handler, m5TestOwnerUsername, m5TestOwnerPassword, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("login status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := decodeM5Auth(t, rec)
	if !body.Authenticated || body.Username != "owner" || body.CSRF == "" || body.ExpiresAt == "" {
		t.Fatalf("unexpected login body: %+v", body)
	}
	cookie := m5SessionCookie(rec)
	if cookie == nil {
		t.Fatal("missing session cookie")
	}
	if cookie.Name != "__Host-openportfolio_session" || cookie.Value == "" {
		t.Fatalf("unexpected cookie name/value length: name=%q len=%d", cookie.Name, len(cookie.Value))
	}
	if !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/" {
		t.Fatalf("unexpected cookie attributes: %+v", cookie)
	}
	if cookie.MaxAge != 3600 {
		t.Fatalf("cookie MaxAge=%d, want 3600", cookie.MaxAge)
	}
	if !cookie.Expires.Equal(now.Add(time.Hour)) {
		t.Fatalf("cookie Expires=%v, want %v", cookie.Expires, now.Add(time.Hour))
	}

	var tokenHash, csrfStored string
	if err := store.ReadDB().QueryRow(`SELECT token_hash, csrf_token FROM owner_sessions`).Scan(&tokenHash, &csrfStored); err != nil {
		t.Fatalf("query session row: %v", err)
	}
	sum := sha256.Sum256([]byte(cookie.Value))
	if tokenHash != hex.EncodeToString(sum[:]) {
		t.Fatal("stored token_hash must be SHA-256 of raw cookie token")
	}
	if tokenHash == cookie.Value {
		t.Fatal("raw session token must not be stored in SQLite")
	}
	if csrfStored != body.CSRF {
		t.Fatal("stored CSRF token mismatch")
	}

	// Session works for reading; mutations require the matching CSRF header.
	if recRead := m5Do(handler, http.MethodGet, "/api/v1/summary?scope=all&asOf=2026-12-15", "", cookie, "", nil, ""); recRead.Code != http.StatusOK {
		t.Fatalf("authenticated GET summary status=%d body=%s", recRead.Code, recRead.Body.String())
	}
	portfolioBody := `{"name":"Synthetic M5 Portfolio"}`
	insecure := m5Do(handler, http.MethodPost, "/api/v1/portfolios", portfolioBody, cookie, "", nil, "")
	if insecure.Code != http.StatusForbidden || !strings.Contains(insecure.Body.String(), "CSRF_INVALID") {
		t.Fatalf("POST without CSRF expected 403 CSRF_INVALID, got %d body=%s", insecure.Code, insecure.Body.String())
	}
	wrongCSRF := m5Do(handler, http.MethodPost, "/api/v1/portfolios", portfolioBody, cookie, "wrong-token", nil, "")
	if wrongCSRF.Code != http.StatusForbidden || !strings.Contains(wrongCSRF.Body.String(), "CSRF_INVALID") {
		t.Fatalf("POST with wrong CSRF expected 403, got %d body=%s", wrongCSRF.Code, wrongCSRF.Body.String())
	}
	withCSRF := m5Do(handler, http.MethodPost, "/api/v1/portfolios", portfolioBody, cookie, body.CSRF, nil, "")
	if withCSRF.Code != http.StatusCreated {
		t.Fatalf("POST with CSRF expected 201, got %d body=%s", withCSRF.Code, withCSRF.Body.String())
	}

	// Session rotation on login revokes the previously presented session.
	rotateBody, _ := json.Marshal(map[string]string{"username": m5TestOwnerUsername, "password": m5TestOwnerPassword})
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(string(rotateBody)))
	req2.Header.Set("Content-Type", "application/json")
	req2.AddCookie(cookie)
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("rotating login status=%d body=%s", rec2.Code, rec2.Body.String())
	}
	cookie2 := m5SessionCookie(rec2)
	body2 := decodeM5Auth(t, rec2)
	if cookie2 == nil || cookie2.Value == cookie.Value || body2.CSRF == body.CSRF {
		t.Fatal("login must issue a fresh session token and CSRF token")
	}
	if oldRec := m5Do(handler, http.MethodGet, "/api/v1/summary?scope=all", "", cookie, "", nil, ""); oldRec.Code != http.StatusUnauthorized {
		t.Fatalf("old session after rotation expected 401, got %d", oldRec.Code)
	}
	if newRec := m5Do(handler, http.MethodGet, "/api/v1/summary?scope=all", "", cookie2, "", nil, ""); newRec.Code != http.StatusOK {
		t.Fatalf("new session after rotation expected 200, got %d", newRec.Code)
	}
	var sessionCount int
	if err := store.ReadDB().QueryRow(`SELECT COUNT(*) FROM owner_sessions`).Scan(&sessionCount); err != nil {
		t.Fatal(err)
	}
	if sessionCount != 1 {
		t.Fatalf("expected exactly 1 active session row after rotation cleanup, got %d", sessionCount)
	}

	sessRec := m5Do(handler, http.MethodGet, "/api/v1/auth/session", "", cookie2, "", nil, "")
	if sessRec.Code != http.StatusOK {
		t.Fatalf("session status=%d", sessRec.Code)
	}
	sessBody := decodeM5Auth(t, sessRec)
	if !sessBody.Authenticated || sessBody.CSRF != body2.CSRF {
		t.Fatalf("session endpoint mismatch: %+v", sessBody)
	}
	anon := m5Do(handler, http.MethodGet, "/api/v1/auth/session", "", nil, "", nil, "")
	if anon.Code != http.StatusOK || decodeM5Auth(t, anon).Authenticated {
		t.Fatalf("anonymous session endpoint must report authenticated=false: %s", anon.Body.String())
	}
}

func TestM5LoginFailuresGenericAndRateLimited(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	store, srv, _ := m5NewEnv(t, m5ServerOptions{now: func() time.Time { return now }})
	handler := srv.Handler()

	wrong := m5Login(handler, m5TestOwnerUsername, "wrong-password-123", "", nil)
	unknown := m5Login(handler, "someone-else", "wrong-password-123", "", nil)
	if wrong.Code != http.StatusUnauthorized || unknown.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong credentials/unknown user, got %d/%d", wrong.Code, unknown.Code)
	}
	bWrong := decodeM5Auth(t, wrong)
	bUnknown := decodeM5Auth(t, unknown)
	if bWrong.Code != "INVALID_CREDENTIALS" || bUnknown.Code != bWrong.Code || bWrong.Detail != bUnknown.Detail {
		t.Fatalf("login errors must be generic and identical: %+v vs %+v", bWrong, bUnknown)
	}
	if strings.Contains(wrong.Body.String(), "wrong-password") || strings.Contains(unknown.Body.String(), "someone-else") {
		t.Fatal("login error must not echo credentials or username")
	}
	if m5SessionCookie(wrong) != nil || m5SessionCookie(unknown) != nil {
		t.Fatal("failed login must not set a session cookie")
	}

	for i := 0; i < 3; i++ {
		rec := m5Login(handler, m5TestOwnerUsername, "still-wrong-password", "", nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("failure %d expected 401, got %d", i+3, rec.Code)
		}
	}
	limited := m5Login(handler, m5TestOwnerUsername, m5TestOwnerPassword, "", nil)
	if limited.Code != http.StatusTooManyRequests || !strings.Contains(limited.Body.String(), "LOGIN_RATE_LIMITED") {
		t.Fatalf("6th attempt expected 429 LOGIN_RATE_LIMITED, got %d body=%s", limited.Code, limited.Body.String())
	}
	if limited.Header().Get("Retry-After") == "" {
		t.Fatal("429 must include Retry-After")
	}
	var count int
	if err := store.ReadDB().QueryRow(`SELECT COUNT(*) FROM owner_sessions`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("rate-limited attempts must not create sessions, got %d", count)
	}

	now = now.Add(16 * time.Minute)
	ok := m5Login(handler, m5TestOwnerUsername, m5TestOwnerPassword, "", nil)
	if ok.Code != http.StatusOK {
		t.Fatalf("after window expiry expected 200, got %d body=%s", ok.Code, ok.Body.String())
	}
	// A successful login resets the per-client failure budget.
	for i := 0; i < 4; i++ {
		if rec := m5Login(handler, m5TestOwnerUsername, "wrong-again-12345", "", nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("post-reset failure %d expected 401, got %d", i+1, rec.Code)
		}
	}
	if rec := m5Login(handler, m5TestOwnerUsername, m5TestOwnerPassword, "", nil); rec.Code != http.StatusOK {
		t.Fatalf("expected login allowed after 4 post-reset failures, got %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestM5SessionExpiryLogoutAndPersistence(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "openportfolio.sqlite")
	store := openM5Store(t, dbPath)
	srv := newM5ServerOnStore(t, store, dir, m5ServerOptions{
		now:        func() time.Time { return now },
		sessionTTL: time.Hour,
	})
	handler := srv.Handler()
	login := m5Login(handler, m5TestOwnerUsername, m5TestOwnerPassword, "", nil)
	if login.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", login.Code, login.Body.String())
	}
	cookie := m5SessionCookie(login)
	authBody := decodeM5Auth(t, login)

	now = now.Add(30 * time.Minute)
	if rec := m5Do(handler, http.MethodGet, "/api/v1/summary?scope=all", "", cookie, "", nil, ""); rec.Code != http.StatusOK {
		t.Fatalf("session within TTL expected 200, got %d", rec.Code)
	}
	now = now.Add(31 * time.Minute)
	expired := m5Do(handler, http.MethodGet, "/api/v1/summary?scope=all", "", cookie, "", nil, "")
	if expired.Code != http.StatusUnauthorized {
		t.Fatalf("expired session expected 401, got %d", expired.Code)
	}
	if cleared := m5SessionCookie(expired); cleared == nil || cleared.MaxAge >= 0 {
		t.Fatalf("expired session response should clear cookie, got %+v", cleared)
	}
	sessAfterExpiry := m5Do(handler, http.MethodGet, "/api/v1/auth/session", "", cookie, "", nil, "")
	expiredBody := decodeM5Auth(t, sessAfterExpiry)
	if sessAfterExpiry.Code != http.StatusOK || expiredBody.Authenticated || !expiredBody.Expired {
		t.Fatalf("auth/session on expired cookie expected authenticated=false expired=true: %s", sessAfterExpiry.Body.String())
	}

	// Fresh login, then logout requires CSRF and revokes the session.
	login2 := m5Login(handler, m5TestOwnerUsername, m5TestOwnerPassword, "", nil)
	cookie2 := m5SessionCookie(login2)
	csrf2 := decodeM5Auth(t, login2).CSRF
	if rec := m5Do(handler, http.MethodPost, "/api/v1/auth/logout", "", cookie2, "", nil, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("logout without CSRF expected 403, got %d", rec.Code)
	}
	if rec := m5Do(handler, http.MethodPost, "/api/v1/auth/logout", "", cookie2, "wrong-csrf", nil, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("logout with wrong CSRF expected 403, got %d", rec.Code)
	}
	logout := m5Do(handler, http.MethodPost, "/api/v1/auth/logout", "", cookie2, csrf2, nil, "")
	if logout.Code != http.StatusNoContent {
		t.Fatalf("logout expected 204, got %d body=%s", logout.Code, logout.Body.String())
	}
	if cleared := m5SessionCookie(logout); cleared == nil || cleared.MaxAge != -1 {
		t.Fatalf("logout must clear session cookie, got %+v", cleared)
	}
	if rec := m5Do(handler, http.MethodGet, "/api/v1/summary?scope=all", "", cookie2, "", nil, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("revoked session expected 401, got %d", rec.Code)
	}
	if rec := m5Do(handler, http.MethodPost, "/api/v1/auth/logout", "", cookie2, "", nil, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("idempotent logout with revoked cookie expected 204, got %d", rec.Code)
	}

	// Session persistence across a server/store restart on the same SQLite file.
	login3 := m5Login(handler, m5TestOwnerUsername, m5TestOwnerPassword, "", nil)
	cookie3 := m5SessionCookie(login3)
	if cookie3 == nil {
		t.Fatal("login3 cookie missing")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store2 := openM5Store(t, dbPath)
	defer store2.Close()
	srv2 := newM5ServerOnStore(t, store2, dir, m5ServerOptions{
		now:        func() time.Time { return now },
		sessionTTL: time.Hour,
	})
	if rec := m5Do(srv2.Handler(), http.MethodGet, "/api/v1/summary?scope=all", "", cookie3, "", nil, ""); rec.Code != http.StatusOK {
		t.Fatalf("session should persist across restart, got %d body=%s", rec.Code, rec.Body.String())
	}
	_ = authBody
}

func TestM5AllAPIEndpointsRequireAuthAndCSRF(t *testing.T) {
	_, srv, _ := m5NewEnv(t, m5ServerOptions{now: func() time.Time { return time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC) }})
	handler := srv.Handler()

	protected := []struct{ method, path string }{
		{http.MethodGet, "/api/v1/portfolios"},
		{http.MethodGet, "/api/v1/views"},
		{http.MethodGet, "/api/v1/accounts"},
		{http.MethodGet, "/api/v1/accounts/x/balance"},
		{http.MethodGet, "/api/v1/instruments"},
		{http.MethodGet, "/api/v1/credit-facilities"},
		{http.MethodGet, "/api/v1/credit-facilities/x"},
		{http.MethodGet, "/api/v1/activities"},
		{http.MethodGet, "/api/v1/activities/x"},
		{http.MethodGet, "/api/v1/summary?scope=all"},
		{http.MethodGet, "/api/v1/positions?scope=all"},
		{http.MethodGet, "/api/v1/positions/x"},
		{http.MethodGet, "/api/v1/performance?scope=all"},
		{http.MethodGet, "/api/v1/allocation?scope=all"},
		{http.MethodGet, "/api/v1/income?scope=all"},
		{http.MethodGet, "/api/v1/credit?scope=all"},
		{http.MethodGet, "/api/v1/credit/risk"},
		{http.MethodGet, "/api/v1/credit/collateral"},
		{http.MethodGet, "/api/v1/credit/history"},
		{http.MethodGet, "/api/v1/credit/lending-factors"},
		{http.MethodGet, "/api/v1/credit/rates"},
		{http.MethodGet, "/api/v1/credit/reported-snapshots"},
		{http.MethodGet, "/api/v1/credit/scenarios"},
		{http.MethodGet, "/api/v1/costs"},
		{http.MethodGet, "/api/v1/imports"},
		{http.MethodGet, "/api/v1/imports/migration/plan"},
		{http.MethodGet, "/api/v1/imports/x"},
		{http.MethodGet, "/api/v1/integrations/coinbase"},
		{http.MethodPost, "/api/v1/portfolios"},
		{http.MethodPatch, "/api/v1/portfolios/x"},
		{http.MethodPost, "/api/v1/views"},
		{http.MethodPut, "/api/v1/views/x"},
		{http.MethodDelete, "/api/v1/views/x"},
		{http.MethodPost, "/api/v1/accounts"},
		{http.MethodPost, "/api/v1/instruments"},
		{http.MethodPost, "/api/v1/credit-facilities"},
		{http.MethodPost, "/api/v1/credit-facilities/x/collateral-accounts"},
		{http.MethodPost, "/api/v1/activities"},
		{http.MethodPost, "/api/v1/activities/x/revisions"},
		{http.MethodPost, "/api/v1/transfers"},
		{http.MethodPost, "/api/v1/transfers/x/revisions"},
		{http.MethodPost, "/api/v1/credit/stress"},
		{http.MethodPost, "/api/v1/credit/simulate-trade"},
		{http.MethodPost, "/api/v1/credit/lending-factors"},
		{http.MethodPost, "/api/v1/credit/rates"},
		{http.MethodPost, "/api/v1/credit/reported-snapshots"},
		{http.MethodPost, "/api/v1/credit/scenarios"},
		{http.MethodDelete, "/api/v1/credit/scenarios/x"},
		{http.MethodPost, "/api/v1/market-data/prices"},
		{http.MethodPost, "/api/v1/market-data/fx"},
		{http.MethodPost, "/api/v1/imports"},
		{http.MethodPut, "/api/v1/imports/migration/policies"},
		{http.MethodPost, "/api/v1/imports/x/commit"},
		{http.MethodPost, "/api/v1/integrations/coinbase/sync"},
		{http.MethodPost, "/api/v1/integrations/coinbase/reconcile"},
		{http.MethodPost, "/api/v1/integrations/coinbase/csv-import"},
		{http.MethodPost, "/api/v1/admin/backups"},
		{http.MethodPost, "/api/v1/admin/backups/verify"},
	}
	for _, tc := range protected {
		rec := m5Do(handler, tc.method, tc.path, "", nil, "", nil, "")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s without session expected 401, got %d body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// Public endpoints minimal: health, static shell, auth session/login endpoints.
	health := m5Do(handler, http.MethodGet, "/healthz", "", nil, "", nil, "")
	if health.Code != http.StatusOK {
		t.Fatalf("healthz expected 200, got %d", health.Code)
	}
	for _, privateKey := range []string{"netEur", "accounts", "positions", "password"} {
		if strings.Contains(health.Body.String(), privateKey) {
			t.Fatalf("healthz must not expose %q: %s", privateKey, health.Body.String())
		}
	}
	spa := m5Do(handler, http.MethodGet, "/login", "", nil, "", nil, "")
	if spa.Code != http.StatusOK || !strings.Contains(spa.Body.String(), "<div id=\"root\">") || spa.Header().Get("Content-Security-Policy") == "" {
		t.Fatalf("public SPA login shell expected 200 with CSP, got %d csp=%q", spa.Code, spa.Header().Get("Content-Security-Policy"))
	}
	if rec := m5Do(handler, http.MethodGet, "/api/v1/auth/session", "", nil, "", nil, ""); rec.Code != http.StatusOK {
		t.Fatalf("anonymous session endpoint expected 200, got %d", rec.Code)
	}

	// Authenticated session: state-changing methods require CSRF; reads succeed without it.
	login := m5Login(handler, m5TestOwnerUsername, m5TestOwnerPassword, "", nil)
	cookie := m5SessionCookie(login)
	csrf := decodeM5Auth(t, login).CSRF
	mutations := []struct{ method, path string }{
		{http.MethodPost, "/api/v1/portfolios"},
		{http.MethodPatch, "/api/v1/portfolios/x"},
		{http.MethodPut, "/api/v1/views/x"},
		{http.MethodDelete, "/api/v1/views/x"},
		{http.MethodPost, "/api/v1/activities"},
		{http.MethodPost, "/api/v1/credit/stress"},
		{http.MethodPost, "/api/v1/admin/backups"},
	}
	for _, tc := range mutations {
		for _, token := range []string{"", "wrong-csrf"} {
			rec := m5Do(handler, tc.method, tc.path, `{}`, cookie, token, nil, "")
			if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "CSRF_INVALID") {
				t.Fatalf("%s %s with csrf=%q expected 403 CSRF_INVALID, got %d body=%s", tc.method, tc.path, token, rec.Code, rec.Body.String())
			}
		}
	}
	if rec := m5Do(handler, http.MethodGet, "/api/v1/summary?scope=all", "", cookie, "", nil, ""); rec.Code != http.StatusOK {
		t.Fatalf("authenticated GET without CSRF expected 200, got %d", rec.Code)
	}
	if rec := m5Do(handler, http.MethodGet, "/api/v1/auth/session", "", cookie, "", nil, ""); !decodeM5Auth(t, rec).Authenticated {
		t.Fatal("session endpoint should report authenticated with valid cookie")
	}
	_ = csrf
}

func TestM5ProductionConfigFailClosedAndTechnicalTokenScope(t *testing.T) {
	dir := t.TempDir()
	store := openM5Store(t, filepath.Join(dir, "openportfolio.sqlite"))
	defer store.Close()

	base := func() api.Config {
		return api.Config{
			Environment: "production",
			BackupDir:   filepath.Join(dir, "backups"),
			ReceiptsDir: filepath.Join(dir, "receipts"),
		}
	}
	cases := []struct {
		name   string
		mutate func(*api.Config)
	}{
		{"missing owner hash", func(c *api.Config) {}},
		{"legacy token alone", func(c *api.Config) { c.AuthToken = m5TestBackupToken }},
		{"malformed owner hash", func(c *api.Config) { c.OwnerPasswordHash = "not-a-phc-hash" }},
		{"weak owner hash params", func(c *api.Config) {
			c.OwnerPasswordHash = "$argon2id$v=19$m=8192,t=1,p=1$hOefkFUnv3a4W8PsRHAT5g$DqySeaVaTF32bKrplhjSTvZZBVcZimSMRouiaVhc40s"
		}},
		{"insecure cookie in production", func(c *api.Config) { c.OwnerPasswordHash = m5TestOwnerHash; c.DevInsecureCookie = true }},
		{"short technical token", func(c *api.Config) { c.OwnerPasswordHash = m5TestOwnerHash; c.AuthToken = "too-short" }},
		{"synthetic mode", func(c *api.Config) { c.OwnerPasswordHash = m5TestOwnerHash; c.SyntheticMode = true }},
		{"invalid trusted proxy", func(c *api.Config) {
			c.OwnerPasswordHash = m5TestOwnerHash
			c.TrustedProxyCIDRs = []string{"not-a-cidr"}
		}},
		{"invalid session ttl", func(c *api.Config) { c.OwnerPasswordHash = m5TestOwnerHash; c.SessionTTL = 31 * 24 * time.Hour }},
	}
	for _, tc := range cases {
		cfg := base()
		tc.mutate(&cfg)
		if _, err := api.NewServer(store, cfg, nil); err == nil {
			t.Fatalf("%s: NewServer should have failed in production", tc.name)
		}
	}

	// Production technical bearer token is scoped strictly to backup administration endpoints.
	srv := newM5ServerOnStore(t, store, dir, m5ServerOptions{config: func(c *api.Config) {
		c.AuthToken = m5TestBackupToken
	}})
	handler := srv.Handler()
	fmtReq := func(method, path, body, token string) *httptest.ResponseRecorder {
		headers := map[string]string{}
		if token != "" {
			headers["Authorization"] = "Bearer " + token
		}
		return m5Do(handler, method, path, body, nil, "", headers, "")
	}
	if rec := fmtReq(http.MethodGet, "/api/v1/summary?scope=all", "", m5TestBackupToken); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "TECHNICAL_TOKEN_SCOPE_FORBIDDEN") {
		t.Fatalf("backup token on summary expected 403 TECHNICAL_TOKEN_SCOPE_FORBIDDEN, got %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := fmtReq(http.MethodGet, "/api/v1/summary?scope=all", "", "wrong-token"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong bearer token expected 401, got %d", rec.Code)
	}
	bk := fmtReq(http.MethodPost, "/api/v1/admin/backups", "", m5TestBackupToken)
	if bk.Code != http.StatusCreated {
		t.Fatalf("backup token on admin backup expected 201, got %d body=%s", bk.Code, bk.Body.String())
	}
	var bkResp struct {
		BundleID string `json:"bundleId"`
	}
	if err := json.Unmarshal(bk.Body.Bytes(), &bkResp); err != nil || bkResp.BundleID == "" {
		t.Fatalf("unexpected backup response: %s", bk.Body.String())
	}
	verifyBody, _ := json.Marshal(map[string]string{"bundleId": bkResp.BundleID})
	verify := fmtReq(http.MethodPost, "/api/v1/admin/backups/verify", string(verifyBody), m5TestBackupToken)
	if verify.Code != http.StatusOK {
		t.Fatalf("backup token on verify expected 200, got %d body=%s", verify.Code, verify.Body.String())
	}
}

func TestM5DevelopmentModesAndLegacyBearer(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)

	// Development without owner hash and without token: compatibility convenience mode (no auth).
	_, srvOpen, _ := m5NewEnv(t, m5ServerOptions{
		env: "development",
		now: func() time.Time { return now },
		config: func(c *api.Config) {
			c.OwnerPasswordHash = ""
		},
	})
	openHandler := srvOpen.Handler()
	if rec := m5Do(openHandler, http.MethodGet, "/api/v1/summary?scope=all", "", nil, "", nil, ""); rec.Code != http.StatusOK {
		t.Fatalf("dev no-auth summary expected 200, got %d", rec.Code)
	}
	if rec := m5Do(openHandler, http.MethodGet, "/api/v1/auth/session", "", nil, "", nil, ""); !decodeM5Auth(t, rec).Authenticated {
		t.Fatal("dev no-auth session endpoint must report authenticated=true for compatibility")
	}
	if rec := m5Login(openHandler, m5TestOwnerUsername, m5TestOwnerPassword, "", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("dev no-auth login expected 403 AUTH_NOT_CONFIGURED, got %d", rec.Code)
	}

	// Development with owner hash + explicit insecure cookie override for local HTTP testing.
	_, srvDev, _ := m5NewEnv(t, m5ServerOptions{
		env:        "development",
		now:        func() time.Time { return now },
		sessionTTL: time.Hour,
		config: func(c *api.Config) {
			c.DevInsecureCookie = true
		},
	})
	devHandler := srvDev.Handler()
	if rec := m5Do(devHandler, http.MethodGet, "/api/v1/summary?scope=all", "", nil, "", nil, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("dev auth-enabled summary without session expected 401, got %d", rec.Code)
	}
	login := m5Login(devHandler, m5TestOwnerUsername, m5TestOwnerPassword, "", nil)
	if login.Code != http.StatusOK {
		t.Fatalf("dev auth login failed: %d %s", login.Code, login.Body.String())
	}
	cookie := m5SessionCookie(login)
	if cookie == nil || cookie.Name != "openportfolio_session" || cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("unexpected dev insecure cookie: %+v", cookie)
	}

	// Development legacy bearer token keeps full API access for local tooling/tests.
	_, srvBearer, _ := m5NewEnv(t, m5ServerOptions{
		env: "development",
		now: func() time.Time { return now },
		config: func(c *api.Config) {
			c.OwnerPasswordHash = ""
			c.AuthToken = "dev-tooling-token"
		},
	})
	bearerHandler := srvBearer.Handler()
	if rec := m5Do(bearerHandler, http.MethodGet, "/api/v1/summary?scope=all", "", nil, "", nil, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("dev bearer mode without token expected 401, got %d", rec.Code)
	}
	if rec := m5Do(bearerHandler, http.MethodGet, "/api/v1/summary?scope=all", "", nil, "", map[string]string{"Authorization": "Bearer dev-tooling-token"}, ""); rec.Code != http.StatusOK {
		t.Fatalf("dev bearer token expected 200, got %d", rec.Code)
	}
	if rec := m5Do(bearerHandler, http.MethodPost, "/api/v1/portfolios", `{"name":"Bearer Dev Portfolio"}`, nil, "", map[string]string{"Authorization": "Bearer dev-tooling-token"}, ""); rec.Code != http.StatusCreated {
		t.Fatalf("dev bearer write without CSRF expected 201, got %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestM5ProxyHeaderTrustBoundariesAndHSTS(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	_, srv, _ := m5NewEnv(t, m5ServerOptions{
		now: func() time.Time { return now },
		config: func(c *api.Config) {
			c.TrustedProxyCIDRs = []string{"10.0.0.0/8", "127.0.0.1/32"}
		},
	})
	handler := srv.Handler()

	// Untrusted peer: spoofed X-Forwarded-Proto must be ignored.
	untrusted := m5Do(handler, http.MethodGet, "/healthz", "", nil, "", map[string]string{"X-Forwarded-Proto": "https"}, "192.0.2.50:1234")
	if untrusted.Header().Get("Strict-Transport-Security") != "" {
		t.Fatal("HSTS must not be set from untrusted X-Forwarded-Proto")
	}
	// Trusted peer: rightmost X-Forwarded-Proto value decides.
	for _, tc := range []struct {
		header string
		want   bool
	}{
		{"https", true},
		{"http", false},
		{"http, https", true},
		{"https, http", false},
	} {
		rec := m5Do(handler, http.MethodGet, "/healthz", "", nil, "", map[string]string{"X-Forwarded-Proto": tc.header}, "10.1.2.3:443")
		got := rec.Header().Get("Strict-Transport-Security") != ""
		if got != tc.want {
			t.Fatalf("trusted X-Forwarded-Proto=%q: HSTS=%v want %v", tc.header, got, tc.want)
		}
	}
	// Direct TLS is always https.
	directReq := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	directReq.TLS = &tls.ConnectionState{}
	directRec := httptest.NewRecorder()
	handler.ServeHTTP(directRec, directReq)
	if directRec.Header().Get("Strict-Transport-Security") == "" {
		t.Fatal("direct TLS request must receive HSTS")
	}

	// Rate limiting must not be bypassable via spoofed X-Forwarded-For from an untrusted peer.
	for i := 0; i < 5; i++ {
		rec := m5Login(handler, m5TestOwnerUsername, "wrong-password-123", "192.0.2.50:1234", map[string]string{"X-Forwarded-For": "203.0.113.10"})
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("untrusted XFF failure %d expected 401, got %d", i+1, rec.Code)
		}
	}
	blocked := m5Login(handler, m5TestOwnerUsername, m5TestOwnerPassword, "192.0.2.50:1234", map[string]string{"X-Forwarded-For": "203.0.113.11"})
	if blocked.Code != http.StatusTooManyRequests {
		t.Fatalf("untrusted spoofed XFF must not bypass rate limit, got %d", blocked.Code)
	}

	// Trusted proxy: rightmost non-trusted XFF entry identifies the client; spoofed prefixes are ignored.
	for i := 0; i < 5; i++ {
		rec := m5Login(handler, m5TestOwnerUsername, "wrong-password-123", "10.1.2.3:443", map[string]string{"X-Forwarded-For": "198.51.100.99, 203.0.113.20"})
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("trusted XFF failure %d expected 401, got %d", i+1, rec.Code)
		}
	}
	if rec := m5Login(handler, m5TestOwnerUsername, m5TestOwnerPassword, "10.1.2.3:443", map[string]string{"X-Forwarded-For": "198.51.100.77, 203.0.113.20"}); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("spoofed left XFF entry must not bypass client rate limit, got %d", rec.Code)
	}
	if rec := m5Login(handler, m5TestOwnerUsername, m5TestOwnerPassword, "10.1.2.3:443", map[string]string{"X-Forwarded-For": "198.51.100.78, 203.0.113.21"}); rec.Code != http.StatusOK {
		t.Fatalf("different trusted client should not inherit rate limit, got %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestM5RestrictiveCORSAndSecurityHeaders(t *testing.T) {
	_, srv, _ := m5NewEnv(t, m5ServerOptions{now: func() time.Time { return time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC) }})
	handler := srv.Handler()

	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/auth/session"},
		{http.MethodGet, "/api/v1/summary?scope=all"},
		{http.MethodOptions, "/api/v1/portfolios"},
		{http.MethodGet, "/"},
	} {
		rec := m5Do(handler, tc.method, tc.path, "", nil, "", map[string]string{
			"Origin":                        "https://evil.example",
			"Access-Control-Request-Method": "POST",
		}, "")
		if v := rec.Header().Get("Access-Control-Allow-Origin"); v != "" {
			t.Fatalf("%s %s must not emit Access-Control-Allow-Origin, got %q", tc.method, tc.path, v)
		}
		if v := rec.Header().Get("Access-Control-Allow-Credentials"); v != "" {
			t.Fatalf("%s %s must not emit Access-Control-Allow-Credentials, got %q", tc.method, tc.path, v)
		}
	}
	apiResp := m5Do(handler, http.MethodGet, "/api/v1/auth/session", "", nil, "", nil, "")
	if apiResp.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("auth API response must be Cache-Control: no-store, got %q", apiResp.Header().Get("Cache-Control"))
	}
	spa := m5Do(handler, http.MethodGet, "/", "", nil, "", nil, "")
	if spa.Header().Get("Content-Security-Policy") == "" || spa.Header().Get("X-Content-Type-Options") != "nosniff" || spa.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatalf("SPA security headers missing: %v", spa.Header())
	}
}
