package api_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dev.openportfolio/app/internal/account"
	"dev.openportfolio/app/internal/api"
	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/imports"
)

// TestM42_HTTP_N04BackupCompletenessAndN06MultiFacilityHarmonization verifies N-04 and N-06 at the HTTP API layer.
func TestM42_HTTP_N04BackupCompletenessAndN06MultiFacilityHarmonization(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "http_m42.sqlite")
	backupDir := filepath.Join(tmpDir, "backups")
	receiptsDir := filepath.Join(tmpDir, "receipts")
	_ = os.MkdirAll(receiptsDir, 0o750)

	store, err := db.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	srv, err := api.NewServer(store, api.Config{
		Environment:       "production",
		OwnerPasswordHash: m5TestOwnerHash,
		BackupDir:         backupDir,
		ReceiptsDir:       receiptsDir,
		Timezone:          "Europe/Vienna",
	}, imports.NewAutoPdfExtractor())
	if err != nil {
		t.Fatal(err)
	}
	handler := srv.Handler()
	sess := loginOwnerThroughHandler(t, handler)

	doReq := func(method, target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, nil)
		sess.apply(req)
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		return rr
	}

	// Seed 2 Flatex credit facilities + 1 legacy import_document lacking its receipt file.
	acctSvc := account.NewService(store)
	depot, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Depot", Provider: account.ProviderFlatex, AccountType: account.AccountTypeDepot, Currency: "EUR", CollateralEligible: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	cred1, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Kredit 1", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCreditFacility, Currency: "EUR",
	})
	if err != nil {
		t.Fatal(err)
	}
	cred2, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Kredit 2", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCreditFacility, Currency: "EUR",
	})
	if err != nil {
		t.Fatal(err)
	}
	fac1, err := acctSvc.CreateCreditFacility(ctx, account.CreateCreditFacilityInput{
		Name: "Facility 1", CreditAccountID: cred1.ID, ContractCurrency: "EUR", CreditLimit: "50000.00",
	})
	if err != nil {
		t.Fatal(err)
	}
	fac2, err := acctSvc.CreateCreditFacility(ctx, account.CreateCreditFacilityInput{
		Name: "Facility 2", CreditAccountID: cred2.ID, ContractCurrency: "EUR", CreditLimit: "30000.00",
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO import_batches (id, source_type, target_account_id, status, created_at, updated_at)
			VALUES ('batch-http-n04', 'FLATEX_PDF', ?, 'COMMITTED', '2026-06-01T10:00:00Z', '2026-06-01T10:00:00Z')
		`, depot.ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO import_documents (id, batch_id, filename, size_bytes, sha256_hash, parser_version, parse_status, created_at)
			VALUES ('doc-http-missing', 'batch-http-n04', 'legacy.pdf', 512, ?, 'v1', 'PARSED', '2026-06-01T10:00:00Z')
		`, strings.Repeat("b", 64))
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// --- N-04 / N-09 / B-13 HTTP checks ---
	// 1. Bare api.Config{} is fail-safe STRICT by default: POST /api/v1/admin/backups MUST return 422 MISSING_ORIGINAL_RECEIPT!
	rrDefaultStrict := doReq(http.MethodPost, "/api/v1/admin/backups")
	if rrDefaultStrict.Code != http.StatusUnprocessableEntity || !strings.Contains(rrDefaultStrict.Body.String(), "MISSING_ORIGINAL_RECEIPT") {
		t.Fatalf("B-13 strict default HTTP backup expected 422 MISSING_ORIGINAL_RECEIPT, got status=%d body=%s", rrDefaultStrict.Code, rrDefaultStrict.Body.String())
	}
	// 2. HTTP cannot weaken server strict policy: ?requireAllReceipts=false MUST return 403 BACKUP_POLICY_STRICT_ENFORCED!
	rrWeaken := doReq(http.MethodPost, "/api/v1/admin/backups?requireAllReceipts=false")
	if rrWeaken.Code != http.StatusForbidden || !strings.Contains(rrWeaken.Body.String(), "BACKUP_POLICY_STRICT_ENFORCED") {
		t.Fatalf("B-13 HTTP weaken attempt expected 403 BACKUP_POLICY_STRICT_ENFORCED, got status=%d body=%s", rrWeaken.Code, rrWeaken.Body.String())
	}
	// 3. Explicit server opt-out AllowIncompleteReceipts=true creates transparent incomplete bundle (201) and still allows ?requireAllReceipts=true tightening (422).
	optOutSrv, err := api.NewServer(store, api.Config{
		Environment:             "development",
		BackupDir:               filepath.Join(tmpDir, "backups-optout"),
		ReceiptsDir:             receiptsDir,
		AllowIncompleteReceipts: true,
	}, imports.NewAutoPdfExtractor())
	if err != nil {
		t.Fatal(err)
	}
	doOptOutReq := func(method, target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, nil)
		rr := httptest.NewRecorder()
		optOutSrv.Handler().ServeHTTP(rr, req)
		return rr
	}
	rrBackup := doOptOutReq(http.MethodPost, "/api/v1/admin/backups")
	if rrBackup.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/admin/backups (opt-out) status=%d body=%s", rrBackup.Code, rrBackup.Body.String())
	}
	var bResp struct {
		BundleID string `json:"bundleId"`
		Manifest struct {
			BundleComplete          bool     `json:"bundleComplete"`
			MissingReceiptCount     int      `json:"missingReceiptCount"`
			MissingReceiptDocuments []string `json:"missingReceiptDocuments"`
		} `json:"manifest"`
	}
	if err := json.Unmarshal(rrBackup.Body.Bytes(), &bResp); err != nil {
		t.Fatalf("decode backup response: %v", err)
	}
	if bResp.Manifest.BundleComplete || bResp.Manifest.MissingReceiptCount != 1 || len(bResp.Manifest.MissingReceiptDocuments) != 1 || bResp.Manifest.MissingReceiptDocuments[0] != "doc-http-missing" {
		t.Fatalf("N-04 HTTP backup must report bundleComplete=false & missingReceiptDocuments=[doc-http-missing], got %s", rrBackup.Body.String())
	}

	rrStrict := doOptOutReq(http.MethodPost, "/api/v1/admin/backups?requireAllReceipts=true")
	if rrStrict.Code != http.StatusUnprocessableEntity || !strings.Contains(rrStrict.Body.String(), "MISSING_ORIGINAL_RECEIPT") {
		t.Fatalf("N-04 strict HTTP backup expected 422 MISSING_ORIGINAL_RECEIPT, got status=%d body=%s", rrStrict.Code, rrStrict.Body.String())
	}

	// --- N-06 HTTP checks ---
	// 1. Implicit /api/v1/summary returns 200 with ambiguousFacility=true, creditIncluded=false, creditLimitEur="0.00".
	rrSum := doReq(http.MethodGet, "/api/v1/summary?scope=all&asOf=2026-06-15")
	if rrSum.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/summary status=%d body=%s", rrSum.Code, rrSum.Body.String())
	}
	var sumResp struct {
		Credit struct {
			CreditIncluded    bool   `json:"creditIncluded"`
			CreditStatus      string `json:"creditStatus"`
			AmbiguousFacility bool   `json:"ambiguousFacility"`
			FacilityCount     int    `json:"facilityCount"`
			FacilityID        string `json:"facilityId"`
			CreditLimitEUR    string `json:"creditLimitEur"`
		} `json:"credit"`
	}
	if err := json.Unmarshal(rrSum.Body.Bytes(), &sumResp); err != nil {
		t.Fatal(err)
	}
	if sumResp.Credit.CreditIncluded || !sumResp.Credit.AmbiguousFacility || sumResp.Credit.FacilityCount != 2 || sumResp.Credit.CreditStatus != "AMBIGUOUS_CREDIT_FACILITY" || sumResp.Credit.CreditLimitEUR != "0.00" {
		t.Fatalf("N-06 HTTP /summary implicit mismatch: %+v", sumResp.Credit)
	}

	// 2. Explicit ?facilityId=fac2 resolves Facility 2 cleanly (30000.00 EUR)!
	rrSumFac2 := doReq(http.MethodGet, "/api/v1/summary?scope=all&asOf=2026-06-15&facilityId="+fac2.ID)
	if rrSumFac2.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/summary?facilityId=fac2 status=%d body=%s", rrSumFac2.Code, rrSumFac2.Body.String())
	}
	if err := json.Unmarshal(rrSumFac2.Body.Bytes(), &sumResp); err != nil {
		t.Fatal(err)
	}
	if !sumResp.Credit.CreditIncluded || sumResp.Credit.FacilityID != fac2.ID || sumResp.Credit.CreditLimitEUR != "30000.00" {
		t.Fatalf("N-06 HTTP /summary explicit fac2 mismatch: %+v", sumResp.Credit)
	}

	// 3. Implicit /api/v1/credit, /api/v1/credit/risk, and /api/v1/credit/collateral ALL consistently return 409 AMBIGUOUS_CREDIT_FACILITY!
	for _, ep := range []string{
		"/api/v1/credit?scope=all&asOf=2026-06-15",
		"/api/v1/credit/risk?asOf=2026-06-15",
		"/api/v1/credit/collateral?asOf=2026-06-15",
	} {
		rr := doReq(http.MethodGet, ep)
		if rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), "AMBIGUOUS_CREDIT_FACILITY") {
			t.Fatalf("N-06 endpoint %s expected 409 AMBIGUOUS_CREDIT_FACILITY, got status=%d body=%s", ep, rr.Code, rr.Body.String())
		}
	}

	// 4. Explicit ?facilityId=fac1 succeeds with 200 across /credit, /credit/risk, and /credit/collateral!
	for _, ep := range []string{
		"/api/v1/credit?scope=all&asOf=2026-06-15&facilityId=" + fac1.ID,
		"/api/v1/credit/risk?asOf=2026-06-15&facilityId=" + fac1.ID,
		"/api/v1/credit/collateral?asOf=2026-06-15&facilityId=" + fac1.ID,
	} {
		rr := doReq(http.MethodGet, ep)
		if rr.Code != http.StatusOK {
			t.Fatalf("N-06 explicit endpoint %s expected 200, got status=%d body=%s", ep, rr.Code, rr.Body.String())
		}
	}
}
