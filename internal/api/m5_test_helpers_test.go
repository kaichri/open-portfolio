package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Synthetic-only M5 test credentials (never used in production deployments).
const (
	m5TestOwnerUsername = "owner"
	m5TestOwnerPassword = "M5-Synthetic-Test-Passphrase-2026!"
	m5TestOwnerHash     = "$argon2id$v=19$m=19456,t=1,p=1$hOefkFUnv3a4W8PsRHAT5g$DqySeaVaTF32bKrplhjSTvZZBVcZimSMRouiaVhc40s"
	m5TestBackupToken   = "m5-synthetic-technical-backup-token-0123456789abcdef"
)

type testSession struct {
	cookie *http.Cookie
	csrf   string
}

func loginOwnerThroughHandler(t *testing.T, handler http.Handler) testSession {
	t.Helper()
	body := fmt.Sprintf(`{"username":%q,"password":%q}`, m5TestOwnerUsername, m5TestOwnerPassword)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("test owner login failed: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Authenticated bool   `json:"authenticated"`
		Username      string `json:"username"`
		CSRF          string `json:"csrfToken"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode login response: %v", err)
	}
	if !resp.Authenticated || resp.Username != m5TestOwnerUsername || resp.CSRF == "" {
		t.Fatalf("unexpected login response: %+v", resp)
	}
	var cookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if strings.Contains(c.Name, "openportfolio_session") {
			cookie = c
			break
		}
	}
	if cookie == nil {
		t.Fatalf("login response did not set a session cookie: %v", rec.Header().Values("Set-Cookie"))
	}
	return testSession{cookie: cookie, csrf: resp.CSRF}
}

func (s testSession) apply(req *http.Request) {
	req.AddCookie(s.cookie)
	switch req.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
	default:
		if s.csrf != "" {
			req.Header.Set("X-CSRF-Token", s.csrf)
		}
	}
}
