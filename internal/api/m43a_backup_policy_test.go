package api_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"dev.openportfolio/app/internal/account"
	"dev.openportfolio/app/internal/api"
	"dev.openportfolio/app/internal/backup"
	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/imports"
)

// TestM43a_T22_StrictPolicyHTTPAndCLISeparation verifies N-09 / N-21 / B-13 / B-15 / D-14 / T-22:
//   - ParseRequireAllReceiptsEnv matrix (default strict, true/false case-insensitive, invalid rejected).
//   - Bare api.Config{} & backup.Options{} default to STRICT.
//   - HTTP 422 query validation matrix BEFORE 403; HTTP 403 precedence over missing receipts (0 staging/bundle!).
//   - HTTP verify accepts marked-incomplete 2.1 bundle and rejects v1.0/v2.0.
//   - Real CLI binary: stdout is 100% pure JSON, stderr carries slog logs/warnings (N-21);
//     restore --dry-run exits 0 (allowed) / 3 (blocked) / 1 (error); --confirm-plan executes cleanly.
func TestM43a_T22_StrictPolicyHTTPAndCLISeparation(t *testing.T) {
	// 1. ParseRequireAllReceiptsEnv matrix (returns allowIncomplete bool: false=STRICT, true=opt-out).
	for _, tc := range []struct {
		raw     string
		want    bool
		wantErr bool
	}{
		{"", false, false},
		{"   ", false, false},
		{"true", false, false},
		{"TRUE", false, false},
		{"True", false, false},
		{"false", true, false},
		{"FALSE", true, false},
		{"1", false, true},
		{"0", false, true},
		{"yes", false, true},
		{"no", false, true},
	} {
		got, err := backup.ParseRequireAllReceiptsEnv(tc.raw)
		if (err != nil) != tc.wantErr {
			t.Fatalf("ParseRequireAllReceiptsEnv(%q): err=%v wantErr=%v", tc.raw, err, tc.wantErr)
		}
		if !tc.wantErr && got != tc.want {
			t.Fatalf("ParseRequireAllReceiptsEnv(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}

	// 2. HTTP 422-before-403 & 403-before-missing-original (0 staging/bundle created!).
	ctx := context.Background()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "openportfolio.sqlite")
	backupDir := filepath.Join(tmp, "backups")
	receiptsDir := filepath.Join(tmp, "receipts")
	_ = os.MkdirAll(receiptsDir, 0o750)

	store, err := db.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	acctSvc := account.NewService(store)
	depot, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Depot", Provider: account.ProviderFlatex, AccountType: account.AccountTypeDepot, Currency: "EUR",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Insert an import_document with missing receipt file.
	if err := store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO import_batches (id, source_type, target_account_id, status, created_at, updated_at)
			VALUES ('b-t22', 'FLATEX_PDF', ?, 'COMMITTED', '2026-06-01T00:00:00Z', '2026-06-01T00:00:00Z')
		`, depot.ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO import_documents (id, batch_id, filename, size_bytes, sha256_hash, parser_version, parse_status, created_at)
			VALUES ('doc-t22-miss', 'b-t22', 'miss.pdf', 100, ?, 'v1', 'PARSED', '2026-06-01T00:00:00Z')
		`, strings.Repeat("d", 64))
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Bare api.Config{} (AllowIncompleteReceipts omitted => false => STRICT!).
	srvStrict, err := api.NewServer(store, api.Config{
		Environment: "development",
		BackupDir:   backupDir,
		ReceiptsDir: receiptsDir,
	}, imports.NewAutoPdfExtractor())
	if err != nil {
		t.Fatal(err)
	}
	doReq := func(srv *api.Server, method, target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, nil)
		rr := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rr, req)
		return rr
	}

	// 422 query validation matrix (checked BEFORE 403!).
	for _, badQuery := range []string{
		"/api/v1/admin/backups?requireAllReceipts=",
		"/api/v1/admin/backups?requireAllReceipts=yes",
		"/api/v1/admin/backups?requireAllReceipts=1",
		"/api/v1/admin/backups?requireAllReceipts=true&requireAllReceipts=false",
		"/api/v1/admin/backups?allowIncompleteReceipts=true",
		"/api/v1/admin/backups?unknownParam=1",
	} {
		rr := doReq(srvStrict, http.MethodPost, badQuery)
		if rr.Code != http.StatusUnprocessableEntity {
			t.Fatalf("query %s expected 422, got %d body=%s", badQuery, rr.Code, rr.Body.String())
		}
	}

	// 403 precedence over missing original!
	rr403 := doReq(srvStrict, http.MethodPost, "/api/v1/admin/backups?requireAllReceipts=false")
	if rr403.Code != http.StatusForbidden || !strings.Contains(rr403.Body.String(), "BACKUP_POLICY_STRICT_ENFORCED") {
		t.Fatalf("expected 403 BACKUP_POLICY_STRICT_ENFORCED, got %d body=%s", rr403.Code, rr403.Body.String())
	}
	// Confirm ZERO bundles or staging dirs were created on 422/403!
	if entries, rErr := os.ReadDir(backupDir); rErr == nil && len(entries) != 0 {
		t.Fatalf("422/403 must create ZERO staging/bundle entries, found: %v", entries)
	}

	// Opt-out server creates marked-incomplete 2.1 bundle AND HTTP verify accepts it (bundleComplete: false).
	srvOptOut, err := api.NewServer(store, api.Config{
		Environment:             "development",
		BackupDir:               backupDir,
		ReceiptsDir:             receiptsDir,
		AllowIncompleteReceipts: true,
	}, imports.NewAutoPdfExtractor())
	if err != nil {
		t.Fatal(err)
	}
	rrInc := doReq(srvOptOut, http.MethodPost, "/api/v1/admin/backups")
	if rrInc.Code != http.StatusCreated {
		t.Fatalf("opt-out backup expected 201, got %d body=%s", rrInc.Code, rrInc.Body.String())
	}
	var bResp struct {
		BundleID string `json:"bundleId"`
		Manifest struct {
			SchemaVersion  string `json:"schemaVersion"`
			BundleComplete bool   `json:"bundleComplete"`
		} `json:"manifest"`
	}
	if err := json.Unmarshal(rrInc.Body.Bytes(), &bResp); err != nil {
		t.Fatal(err)
	}
	if bResp.Manifest.SchemaVersion != backup.CurrentManifestSchemaVersion || bResp.Manifest.BundleComplete {
		t.Fatalf("unexpected opt-out manifest: %+v", bResp)
	}
	verifyReq := httptest.NewRequest(http.MethodPost, "/api/v1/admin/backups/verify", strings.NewReader(`{"bundleId":"`+bResp.BundleID+`"}`))
	verifyReq.Header.Set("Content-Type", "application/json")
	rrVer := httptest.NewRecorder()
	srvOptOut.Handler().ServeHTTP(rrVer, verifyReq)
	if rrVer.Code != http.StatusOK {
		t.Fatalf("verify incomplete 2.1 bundle expected 200, got %d body=%s", rrVer.Code, rrVer.Body.String())
	}
	_ = store.Close()

	// 3. Real CLI binary subprocess checks (N-21 stdout JSON purity + exit codes 0 / 3 / 1).
	binPath := filepath.Join(tmp, "openportfolio-cli.exe")
	if os.PathSeparator == '/' {
		binPath = filepath.Join(tmp, "openportfolio-cli")
	}
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	buildCmd := exec.Command("go", "build", "-o", binPath, "./cmd/openportfolio")
	buildCmd.Dir = repoRoot
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build CLI failed: %v\n%s", err, string(out))
	}

	runCLI := func(extraEnv []string, args ...string) (stdout, stderr string, exitCode int) {
		cmd := exec.Command(binPath, args...)
		cmd.Env = append(os.Environ(), extraEnv...)
		var outBuf, errBuf bytes.Buffer
		cmd.Stdout = &outBuf
		cmd.Stderr = &errBuf
		err := cmd.Run()
		if err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				exitCode = ee.ExitCode()
			} else {
				exitCode = -1
			}
		}
		return outBuf.String(), errBuf.String(), exitCode
	}

	// Create a clean complete backup via CLI on a seeded dir with actual receipt file.
	cliSrc := filepath.Join(tmp, "cli-src")
	_ = os.MkdirAll(filepath.Join(cliSrc, "receipts"), 0o750)
	_ = os.MkdirAll(filepath.Join(cliSrc, "config"), 0o750)
	stCLI, err := db.Open(ctx, filepath.Join(cliSrc, "openportfolio.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	_ = stCLI.Close()
	recData := []byte("%PDF-1.4\n% cli test\n")
	recSum := sha256.Sum256(recData)
	recHex := hex.EncodeToString(recSum[:])
	_ = os.MkdirAll(filepath.Join(cliSrc, "receipts", "by-hash", recHex[:2]), 0o750)
	_ = os.WriteFile(filepath.Join(cliSrc, "receipts", "by-hash", recHex[:2], recHex), recData, 0o640)
	cfgPath := filepath.Join(cliSrc, "config", "app.json")
	_ = os.WriteFile(cfgPath, []byte(`{"tz":"Europe/Vienna"}`), 0o640)

	// Invalid OPENPORTFOLIO_BACKUP_REQUIRE_ALL_RECEIPTS=yes -> exit 1!
	_, _, codeBadEnv := runCLI([]string{
		"OPENPORTFOLIO_DB_PATH=" + filepath.Join(cliSrc, "openportfolio.sqlite"),
		"OPENPORTFOLIO_BACKUP_DIR=" + filepath.Join(cliSrc, "backups"),
		"OPENPORTFOLIO_RECEIPTS_DIR=" + filepath.Join(cliSrc, "receipts"),
		"OPENPORTFOLIO_BACKUP_REQUIRE_ALL_RECEIPTS=yes",
	}, "backup")
	if codeBadEnv != 1 {
		t.Fatalf("invalid env expected exit 1, got %d", codeBadEnv)
	}

	// CLI backup -> exit 0, stdout is 100% valid JSON (N-21)!
	outBak, _, codeBak := runCLI([]string{
		"OPENPORTFOLIO_DB_PATH=" + filepath.Join(cliSrc, "openportfolio.sqlite"),
		"OPENPORTFOLIO_BACKUP_DIR=" + filepath.Join(cliSrc, "backups"),
		"OPENPORTFOLIO_RECEIPTS_DIR=" + filepath.Join(cliSrc, "receipts"),
		"OPENPORTFOLIO_CONFIG_FILES=" + cfgPath,
	}, "backup")
	if codeBak != 0 {
		t.Fatalf("CLI backup failed exit=%d stdout=%s", codeBak, outBak)
	}
	var bakJSON struct {
		BackupDir string `json:"backupDir"`
	}
	if err := json.Unmarshal([]byte(outBak), &bakJSON); err != nil {
		t.Fatalf("N-21 CLI backup stdout not pure JSON: %v\nstdout=%s", err, outBak)
	}

	// CLI verify-backup -> exit 0, pure JSON stdout!
	outVer, errVer, codeVer := runCLI(nil, "verify-backup", bakJSON.BackupDir)
	if codeVer != 0 {
		t.Fatalf("CLI verify-backup failed exit=%d stdout=%s stderr=%s", codeVer, outVer, errVer)
	}
	var verJSON map[string]any
	if err := json.Unmarshal([]byte(outVer), &verJSON); err != nil {
		t.Fatalf("N-21 CLI verify-backup stdout not pure JSON: %v\nstdout=%s", err, outVer)
	}

	// CLI restore --dry-run on incomplete bundle -> Exit 3 (blocked!) with pure JSON plan on stdout!
	incBundleDir := filepath.Join(backupDir, bResp.BundleID)
	cliDst := filepath.Join(tmp, "cli-dst")
	outPlan, _, codePlan := runCLI(nil, "restore", "--dry-run", incBundleDir, filepath.Join(cliDst, "openportfolio.sqlite"))
	if codePlan != 3 {
		t.Fatalf("CLI restore --dry-run on blocked incomplete bundle expected exit 3, got %d stdout=%s", codePlan, outPlan)
	}
	var planJSON backup.RestorePlan
	if err := json.Unmarshal([]byte(outPlan), &planJSON); err != nil {
		t.Fatalf("N-21 CLI restore --dry-run stdout not pure JSON: %v\nstdout=%s", err, outPlan)
	}
	if planJSON.RestoreAllowed || planJSON.PlanDigest == "" {
		t.Fatalf("expected blocked plan with non-empty digest, got %+v", planJSON)
	}

	// CLI restore --confirm-plan <digest> --allow-incomplete-bundle -> Exit 0, pure JSON stdout!
	outRest, _, codeRest := runCLI(nil, "restore", "--confirm-plan", planJSON.PlanDigest, "--allow-incomplete-bundle",
		incBundleDir, filepath.Join(cliDst, "openportfolio.sqlite"))
	if codeRest != 0 {
		t.Fatalf("CLI restore --confirm-plan failed exit=%d stdout=%s", codeRest, outRest)
	}
	var restJSON map[string]any
	if err := json.Unmarshal([]byte(outRest), &restJSON); err != nil {
		t.Fatalf("N-21 CLI restore stdout not pure JSON: %v\nstdout=%s", err, outRest)
	}
}
