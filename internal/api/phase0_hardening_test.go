package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"dev.openportfolio/app/internal/api"
	"dev.openportfolio/app/internal/backup"
	"dev.openportfolio/app/internal/db"
)

func openPhase0TestStore(t *testing.T) (*db.Store, string) {
	t.Helper()
	tmp := t.TempDir()
	store, err := db.Open(context.Background(), filepath.Join(tmp, "phase0.sqlite"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store, tmp
}

// K08: Unknown OPENPORTFOLIO_ENV values must fail closed; production must reject synthetic mode.
func TestK08StrictEnvironmentValidationAndFailClosed(t *testing.T) {
	store, tmp := openPhase0TestStore(t)

	if _, err := api.NewServer(store, api.Config{
		Environment: "staging",
		AuthToken:   "test-secret-token-12345",
		BackupDir:   filepath.Join(tmp, "backups"),
	}, nil); err == nil {
		t.Fatalf("K08 FAIL: NewServer accepted unknown environment 'staging'")
	}

	if _, err := api.NewServer(store, api.Config{
		Environment:       "production",
		OwnerPasswordHash: m5TestOwnerHash,
		AuthToken:         "test-secret-token-12345",
		SyntheticMode:     true,
		BackupDir:         filepath.Join(tmp, "backups"),
	}, nil); err == nil {
		t.Fatalf("K08 FAIL: NewServer allowed SyntheticMode=true in production")
	}
	if _, err := api.NewServer(store, api.Config{
		Environment: "production",
		AuthToken:   "prod-secret-token-99999",
		BackupDir:   filepath.Join(tmp, "backups"),
	}, nil); err == nil {
		t.Fatalf("K08 FAIL: NewServer started production with legacy token but without owner password hash")
	}

	// Production with owner credential must enforce 401 on read, write & backup routes and allow authenticated requests.
	srv, err := api.NewServer(store, api.Config{
		Environment:       "production",
		OwnerPasswordHash: m5TestOwnerHash,
		BackupDir:         filepath.Join(tmp, "backups"),
	}, nil)
	if err != nil {
		t.Fatalf("NewServer production with owner hash: %v", err)
	}

	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/portfolios"},
		{http.MethodPost, "/api/v1/portfolios"},
		{http.MethodPost, "/api/v1/admin/backups"},
		{http.MethodPost, "/api/v1/admin/backups/verify"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("K08 FAIL: %s %s without session returned %d, want 401", tc.method, tc.path, rec.Code)
		}
	}

	sess := loginOwnerThroughHandler(t, srv.Handler())
	authReq := httptest.NewRequest(http.MethodGet, "/api/v1/portfolios", nil)
	sess.apply(authReq)
	authRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(authRec, authReq)
	if authRec.Code != http.StatusOK {
		t.Fatalf("K08 FAIL: authenticated GET /api/v1/portfolios returned %d, want 200", authRec.Code)
	}
}

// K14: Unverified live Coinbase mode must be blocked BEFORE any DB mutation (0 sync_runs created).
func TestK14CoinbaseLiveModeBlockedBeforeMutation(t *testing.T) {
	store, tmp := openPhase0TestStore(t)
	srv, err := api.NewServer(store, api.Config{
		Environment:       "production",
		OwnerPasswordHash: m5TestOwnerHash,
		BackupDir:         filepath.Join(tmp, "backups"),
	}, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	sess := loginOwnerThroughHandler(t, srv.Handler())

	req := httptest.NewRequest(http.MethodPost, "/api/v1/integrations/coinbase/sync", strings.NewReader(`{"mode":"INCREMENTAL"}`))
	sess.apply(req)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code < 400 {
		t.Fatalf("K14 FAIL: expected error status for unverified live Coinbase sync, got %d", rec.Code)
	}

	var runCount int
	if err := store.ReadDB().QueryRow("SELECT COUNT(*) FROM sync_runs").Scan(&runCount); err != nil {
		t.Fatalf("count sync_runs: %v", err)
	}
	if runCount != 0 {
		t.Fatalf("K14 FAIL: unverified live Coinbase sync mutated DB and created %d sync_runs row(s); expected 0", runCount)
	}
}

// K29: HTTP backup verification must NOT accept arbitrary filesystem paths outside configured BackupDir.
func TestK29VerifyBackupHTTPRejectsArbitraryPath(t *testing.T) {
	store, tmp := openPhase0TestStore(t)

	// Create a valid backup bundle in an OUTSIDE directory (not srv's BackupDir)
	outsideRoot := filepath.Join(tmp, "outside-backups")
	res, err := backup.CreateBackup(context.Background(), store, backup.Options{
		BackupRootDir: outsideRoot,
	})
	if err != nil {
		t.Fatalf("CreateBackup outside: %v", err)
	}

	srv, err := api.NewServer(store, api.Config{
		Environment: "development",
		BackupDir:   filepath.Join(tmp, "configured-backups"),
	}, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	payload, _ := json.Marshal(map[string]string{"backupDir": res.BackupDir})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/backups/verify", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code == http.StatusOK {
		t.Fatalf("K29 FAIL: POST /api/v1/admin/backups/verify accepted arbitrary external path %q outside configured BackupDir", res.BackupDir)
	}
}

// K30: Upload limits must return 413 (no silent truncation) and JSON decoder must reject trailing tokens.
func TestK30UploadLimit413AndStrictSingleJSON(t *testing.T) {
	store, tmp := openPhase0TestStore(t)
	srv, err := api.NewServer(store, api.Config{
		Environment: "development",
		BackupDir:   filepath.Join(tmp, "backups"),
	}, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	// 1. Trailing second JSON value must be rejected with 422
	req := httptest.NewRequest(http.MethodPost, "/api/v1/portfolios", strings.NewReader(`{"name":"First"}{"name":"Second"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("K30 FAIL: trailing JSON object returned %d, want 422", rec.Code)
	}

	// 2. Oversized Coinbase CSV (> 10 MiB) must return 413 Payload Too Large, never silently truncated
	oversized := bytes.Repeat([]byte("A"), (10<<20)+1)
	reqCSV := httptest.NewRequest(http.MethodPost, "/api/v1/integrations/coinbase/csv-import?filename=big.csv", bytes.NewReader(oversized))
	reqCSV.Header.Set("Content-Type", "text/csv")
	recCSV := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recCSV, reqCSV)
	if recCSV.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("K30 FAIL: oversized CSV upload returned %d, want 413 Payload Too Large", recCSV.Code)
	}

	// 3. Invalid X-Request-Id header must be replaced with a clean server-generated ID
	reqIDReq := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	reqIDReq.Header.Set("X-Request-Id", "bad header / value <script>")
	reqIDRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(reqIDRec, reqIDReq)
	gotReqID := reqIDRec.Header().Get("X-Request-Id")
	if gotReqID == "" || strings.ContainsAny(gotReqID, " <>/") {
		t.Fatalf("K30 FAIL: unsanitized X-Request-Id echoed back: %q", gotReqID)
	}

	// 4. Valid HTTP backup create -> verify using server-side bundleId must succeed without leaking host paths
	createReq := httptest.NewRequest(http.MethodPost, "/api/v1/admin/backups", nil)
	createRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create backup status=%d body=%s", createRec.Code, createRec.Body.String())
	}
	if strings.Contains(createRec.Body.String(), tmp) {
		t.Fatalf("K29/K30 FAIL: HTTP create backup leaked host filesystem path %q in response", tmp)
	}
	var createResp struct {
		BundleID string `json:"bundleId"`
	}
	if err := json.Unmarshal(createRec.Body.Bytes(), &createResp); err != nil || createResp.BundleID == "" {
		t.Fatalf("expected non-empty bundleId, got %s", createRec.Body.String())
	}
	verifyBody, _ := json.Marshal(map[string]string{"bundleId": createResp.BundleID})
	verifyReq := httptest.NewRequest(http.MethodPost, "/api/v1/admin/backups/verify", bytes.NewReader(verifyBody))
	verifyReq.Header.Set("Content-Type", "application/json")
	verifyRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(verifyRec, verifyReq)
	if verifyRec.Code != http.StatusOK {
		t.Fatalf("verify valid bundleId returned %d body=%s", verifyRec.Code, verifyRec.Body.String())
	}
}
