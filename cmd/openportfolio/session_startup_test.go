package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dev.openportfolio/app/internal/auth"
	"dev.openportfolio/app/internal/db"
)

const (
	testPassword = "Synthetic M5.1 passphrase"
	testSummary  = "/api/v1/summary?scope=all&asOf=2026-12-15"
)

func TestServerRejectsLoggedOutCookieAfterOfflineRestore(t *testing.T) {
	server := newSessionTestServer(t)
	stop := server.start()
	cookie, csrf := server.login()

	account, _ := server.request("POST", "/api/v1/accounts",
		`{"name":"Synthetic cash","provider":"FLATEX","accountType":"CASH","currency":"EUR"}`, cookie, csrf, 201)
	accountID := jsonString(t, account, "id")
	deposit := fmt.Sprintf(`{"eventType":"DEPOSIT","tradeDate":"2026-12-01","bookingDate":"2026-12-01","primaryAccountId":%q,"sourceType":"MANUAL","legs":[{"accountId":%q,"legRole":"CASH","amount":"1234.56","currency":"EUR"}]}`, accountID, accountID)
	server.request("POST", "/api/v1/activities", deposit, cookie, csrf, 201)
	before, _ := server.request("GET", testSummary, "", cookie, "", 200)
	if net := jsonString(t, before, "netEur"); net != "1234.56" {
		t.Fatalf("synthetic netEur = %s, want 1234.56", net)
	}
	accounts, _ := server.request("GET", "/api/v1/accounts", "", cookie, "", 200)
	activities, _ := server.request("GET", "/api/v1/activities", "", cookie, "", 200)

	body, _ := server.request("POST", "/api/v1/admin/backups", "{}", cookie, csrf, 201)
	bundle := filepath.Join(server.backupDir, jsonString(t, body, "bundleId"))
	server.cli("verify-backup", bundle)
	server.request("POST", "/api/v1/auth/logout", "", cookie, "", 403)
	server.request("GET", testSummary, "", cookie, "", 200)
	server.request("POST", "/api/v1/auth/logout", "", cookie, csrf, 204)
	server.request("GET", testSummary, "", cookie, "", 401)

	restore := []string{"restore", bundle, server.dbPath}
	if out, err := server.command(t.Context(), restore...).CombinedOutput(); err == nil || !bytes.Contains(out, []byte("TARGET_IN_USE")) {
		t.Fatalf("running server must block restore with TARGET_IN_USE, got %v: %s", err, out)
	}
	stop()
	server.cli(restore...)
	server.start()
	server.request("GET", testSummary, "", cookie, "", 401)
	session, _ := server.request("GET", "/api/v1/auth/session", "", cookie, "", 200)
	var status struct{ Authenticated bool }
	if err := json.Unmarshal(session, &status); err != nil || status.Authenticated {
		t.Fatal("restored cookie unexpectedly authenticated")
	}

	fresh, freshCSRF := server.login()
	for path, previous := range map[string][]byte{
		testSummary:          before,
		"/api/v1/accounts":   accounts,
		"/api/v1/activities": activities,
	} {
		after, _ := server.request("GET", path, "", fresh, "", 200)
		if !bytes.Equal(previous, after) {
			t.Fatalf("synthetic data at %s changed after restore", path)
		}
	}
	server.request("POST", "/api/v1/auth/logout", "", fresh, csrf, 403)
	server.request("POST", "/api/v1/auth/logout", "", fresh, freshCSRF, 204)
	server.request("GET", testSummary, "", fresh, "", 401)
}

func TestServerInvalidatesSessionsOnRestartAndFailsClosed(t *testing.T) {
	server := newSessionTestServer(t)
	stop := server.start()
	old, _ := server.login()
	server.request("GET", testSummary, "", old, "", 200)
	stop()

	// Offline maintenance should leave the live session row intact.
	result := server.cli("backup")
	server.cli("verify-backup", filepath.Join(server.backupDir, jsonString(t, result, "bundleId")))
	store, err := db.Open(t.Context(), server.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	service, err := auth.NewService(store, auth.Options{PasswordHash: os.Getenv("OPENPORTFOLIO_OWNER_PASSWORD_HASH")})
	if err == nil {
		_, err = service.LookupSession(t.Context(), old.Value)
	}
	store.Close()
	if err != nil {
		t.Fatalf("offline backup or verify invalidated a session: %v", err)
	}

	stop = server.start()
	server.request("GET", testSummary, "", old, "", 401)
	fresh, _ := server.login()
	server.request("GET", testSummary, "", fresh, "", 200)
	stop()

	store, err = db.Open(t.Context(), server.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	err = store.WithWriteTx(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `CREATE TRIGGER reject_session_delete BEFORE DELETE ON owner_sessions
			BEGIN SELECT RAISE(ABORT, 'synthetic write failure'); END`)
		return err
	})
	store.Close()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	out, err := server.command(ctx, "serve").CombinedOutput()
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 1 || !bytes.Contains(out, []byte("invalidate browser sessions")) ||
		bytes.Contains(out, []byte("openportfolio listening")) {
		t.Fatalf("production did not fail closed before listening: %v: %s", err, out)
	}
}

// TestSessionCLIChild runs the real command dispatch in a subprocess so the
// listener, SQLite handles, and installation lock span the normal CLI lifetime.
func TestSessionCLIChild(t *testing.T) {
	if os.Getenv("OPENPORTFOLIO_TEST_CLI_CHILD") == "1" {
		os.Args = append(os.Args[:1], os.Args[3:]...)
		main()
	}
}

type sessionTestServer struct {
	t         *testing.T
	base      string
	dbPath    string
	backupDir string
	client    http.Client
}

func newSessionTestServer(t *testing.T) sessionTestServer {
	t.Helper()
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(strings.ToUpper(key), "OPENPORTFOLIO_") {
			t.Setenv(key, "")
		}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	listener.Close()
	dir := t.TempDir()
	data, backups := filepath.Join(dir, "data"), filepath.Join(dir, "backups")
	hash, err := auth.HashPassword(testPassword)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENPORTFOLIO_ENV", "production")
	t.Setenv("OPENPORTFOLIO_OWNER_PASSWORD_HASH", hash)
	t.Setenv("OPENPORTFOLIO_DATA_DIR", data)
	t.Setenv("OPENPORTFOLIO_BACKUP_DIR", backups)
	t.Setenv("OPENPORTFOLIO_LISTEN_ADDR", addr)
	return sessionTestServer{t, "http://" + addr, filepath.Join(data, "openportfolio.sqlite"), backups, http.Client{Timeout: 2 * time.Second}}
}

func (s sessionTestServer) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^TestSessionCLIChild$", "--"}, args...)...)
	cmd.Env = append(os.Environ(), "OPENPORTFOLIO_TEST_CLI_CHILD=1")
	return cmd
}

func (s sessionTestServer) cli(args ...string) []byte {
	s.t.Helper()
	cmd := s.command(s.t.Context(), args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		s.t.Fatalf("%s failed: %v: %s", args[0], err, stderr.String())
	}
	return out
}

func (s sessionTestServer) start() func() {
	s.t.Helper()
	var logs bytes.Buffer
	cmd := s.command(s.t.Context(), "serve")
	cmd.Stderr = &logs
	if err := cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	stopped := false
	stop := func() {
		if !stopped {
			stopped = true
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}
	s.t.Cleanup(stop)
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		resp, err := s.client.Get(s.base + "/healthz")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return stop
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	stop()
	s.t.Fatalf("server never became ready: %s", logs.String())
	return nil
}

func (s sessionTestServer) login() (*http.Cookie, string) {
	s.t.Helper()
	body, cookies := s.request("POST", "/api/v1/auth/login",
		fmt.Sprintf(`{"username":"owner","password":%q}`, testPassword), nil, "", 200)
	if len(cookies) != 1 || cookies[0].Name != "__Host-openportfolio_session" {
		s.t.Fatal("login did not set the production session cookie")
	}
	return cookies[0], jsonString(s.t, body, "csrfToken")
}

func (s sessionTestServer) request(method, path, body string, cookie *http.Cookie, csrf string, want int) ([]byte, []*http.Cookie) {
	s.t.Helper()
	req, err := http.NewRequestWithContext(s.t.Context(), method, s.base+path, strings.NewReader(body))
	if err != nil {
		s.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "synthetic-m51")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(resp.Body)
	if err != nil {
		s.t.Fatal(err)
	}
	if resp.StatusCode != want {
		s.t.Fatalf("%s %s got %d, want %d", method, path, resp.StatusCode, want)
	}
	return payload, resp.Cookies()
}

func jsonString(t *testing.T, body []byte, key string) string {
	t.Helper()
	var obj map[string]json.RawMessage
	var value string
	if err := json.Unmarshal(body, &obj); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(obj[key], &value); err != nil || value == "" {
		t.Fatalf("response missing %s: %v", key, err)
	}
	return value
}
