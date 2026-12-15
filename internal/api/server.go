package api

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"dev.openportfolio/app/internal/account"
	"dev.openportfolio/app/internal/backup"
	"dev.openportfolio/app/internal/coinbase"
	"dev.openportfolio/app/internal/costbasis"
	"dev.openportfolio/app/internal/credit"
	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/domain"
	"dev.openportfolio/app/internal/imports"
	"dev.openportfolio/app/internal/ledger"
	"dev.openportfolio/app/internal/marketdata"
	"dev.openportfolio/app/internal/valuation"
	"dev.openportfolio/app/web"
	"github.com/google/uuid"
)

type Config struct {
	Environment    string // "production" (default, fail-closed) or "development"
	AuthToken      string // Required in production; when set, all /api/v1/* calls require Authorization: Bearer <token>
	BackupDir      string
	ReceiptsDir    string
	ConfigFiles    []string
	Timezone       string
	SyntheticMode  bool // Only honored in development mode for opt-in synthetic Coinbase fixture client
	CoinbaseClient coinbase.ReadOnlyClient
}

type Server struct {
	cfg        Config
	store      *db.Store
	accounts   *account.Service
	ledger     *ledger.Service
	costbasis  *costbasis.Service
	marketdata *marketdata.Service
	valuation  *valuation.Engine
	imports    *imports.Service
	coinbase   *coinbase.Service
	credit     *credit.Service
	extractor  imports.PdfTextExtractor
	handler    http.Handler
}

func NewServer(store *db.Store, cfg Config, extractor imports.PdfTextExtractor) (*Server, error) {
	env := strings.ToLower(strings.TrimSpace(cfg.Environment))
	if env == "" {
		env = "production"
	}
	if env != "production" && env != "development" {
		return nil, fmt.Errorf("invalid environment %q: only 'production' or 'development' allowed", env)
	}
	cfg.AuthToken = strings.TrimSpace(cfg.AuthToken)
	if env == "production" && cfg.AuthToken == "" {
		return nil, errors.New("refusing to start in production mode without OPENPORTFOLIO_AUTH_TOKEN configured")
	}
	if env == "production" && cfg.SyntheticMode {
		return nil, errors.New("refusing to enable synthetic mode in production environment")
	}
	cfg.Environment = env
	if extractor == nil {
		extractor = imports.NewAutoPdfExtractor()
	}
	acctSvc := account.NewService(store)
	ledgerSvc := ledger.NewService(store)
	cbSvc := costbasis.NewService(store)
	mdSvc := marketdata.NewService(store)
	valEng := valuation.NewEngine(store, acctSvc, ledgerSvc, cbSvc, mdSvc)
	impSvc := imports.NewService(store, acctSvc, ledgerSvc, extractor)
	impSvc.SetBackupDir(cfg.BackupDir)
	impSvc.SetReceiptsDir(cfg.ReceiptsDir)
	cbClient := cfg.CoinbaseClient
	if cbClient == nil {
		if env == "development" && cfg.SyntheticMode {
			cbClient = coinbase.NewDefaultSyntheticClient()
		} else {
			cbClient = coinbase.NewReadOnlyHTTPClient("", "")
		}
	}
	cbSyncSvc := coinbase.NewService(store, acctSvc, ledgerSvc, mdSvc, cbClient)
	cbSyncSvc.SetReceiptsDir(cfg.ReceiptsDir)
	creditSvc := credit.NewService(store, acctSvc, mdSvc)

	s := &Server{
		cfg:        cfg,
		store:      store,
		accounts:   acctSvc,
		ledger:     ledgerSvc,
		costbasis:  cbSvc,
		marketdata: mdSvc,
		valuation:  valEng,
		imports:    impSvc,
		coinbase:   cbSyncSvc,
		credit:     creditSvc,
		extractor:  extractor,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealth)

	// Portfolios & Saved Views (separate, consolidated & custom)
	mux.HandleFunc("GET /api/v1/portfolios", s.handleListPortfolios)
	mux.HandleFunc("POST /api/v1/portfolios", s.handleCreatePortfolio)
	mux.HandleFunc("PATCH /api/v1/portfolios/{id}", s.handleUpdatePortfolio)
	mux.HandleFunc("GET /api/v1/views", s.handleListViews)
	mux.HandleFunc("POST /api/v1/views", s.handleCreateView)
	mux.HandleFunc("PUT /api/v1/views/{id}", s.handleUpdateView)
	mux.HandleFunc("DELETE /api/v1/views/{id}", s.handleDeleteView)

	// Accounts, Instruments & Credit Facilities
	mux.HandleFunc("GET /api/v1/accounts", s.handleListAccounts)
	mux.HandleFunc("POST /api/v1/accounts", s.handleCreateAccount)
	mux.HandleFunc("GET /api/v1/accounts/{id}/balance", s.handleAccountBalance)
	mux.HandleFunc("GET /api/v1/instruments", s.handleListInstruments)
	mux.HandleFunc("POST /api/v1/instruments", s.handleCreateInstrument)
	mux.HandleFunc("POST /api/v1/credit-facilities", s.handleCreateCreditFacility)
	mux.HandleFunc("GET /api/v1/credit-facilities/{id}", s.handleGetCreditFacility)
	mux.HandleFunc("POST /api/v1/credit-facilities/{id}/collateral-accounts", s.handleAssignCollateral)

	// Ledger, Transfers, Positions & Costs
	mux.HandleFunc("GET /api/v1/activities", s.handleListActivities)
	mux.HandleFunc("POST /api/v1/activities", s.handlePostActivity)
	mux.HandleFunc("GET /api/v1/activities/{id}", s.handleGetActivity)
	mux.HandleFunc("POST /api/v1/activities/{id}/revisions", s.handleReviseActivity)
	mux.HandleFunc("POST /api/v1/transfers", s.handlePostTransfer)
	mux.HandleFunc("POST /api/v1/transfers/{groupId}/revisions", s.handleReviseTransferGroup)
	// Valuation, Performance, Allocation, Income, Credit & Market Data (M2b/M2c)
	mux.HandleFunc("GET /api/v1/summary", s.handleGetSummary)
	mux.HandleFunc("GET /api/v1/positions", s.handleListPositions)
	mux.HandleFunc("GET /api/v1/positions/{instrumentId}", s.handleGetPositionDetail)
	mux.HandleFunc("GET /api/v1/performance", s.handleGetPerformance)
	mux.HandleFunc("GET /api/v1/allocation", s.handleGetAllocation)
	mux.HandleFunc("GET /api/v1/income", s.handleGetIncome)
	mux.HandleFunc("GET /api/v1/credit", s.handleGetCredit)

	// M4 Credit, Versioned Collateral, History & Read-Only Stress/Trade Simulators (MCP-ready REST contracts)
	mux.HandleFunc("GET /api/v1/credit/risk", s.handleGetCreditRisk)
	mux.HandleFunc("GET /api/v1/credit/collateral", s.handleGetCreditCollateral)
	mux.HandleFunc("GET /api/v1/credit/history", s.handleGetCreditHistory)
	mux.HandleFunc("POST /api/v1/credit/stress", s.handleStressTest)
	mux.HandleFunc("POST /api/v1/credit/simulate-trade", s.handleSimulateTrade)
	mux.HandleFunc("GET /api/v1/credit/lending-factors", s.handleListLendingFactors)
	mux.HandleFunc("POST /api/v1/credit/lending-factors", s.handleUpsertLendingFactor)
	mux.HandleFunc("GET /api/v1/credit/rates", s.handleListCreditRates)
	mux.HandleFunc("POST /api/v1/credit/rates", s.handleUpsertCreditRate)
	mux.HandleFunc("GET /api/v1/credit/reported-snapshots", s.handleListReportedSnapshots)
	mux.HandleFunc("POST /api/v1/credit/reported-snapshots", s.handleUpsertReportedSnapshot)
	mux.HandleFunc("GET /api/v1/credit/scenarios", s.handleListStressScenarios)
	mux.HandleFunc("POST /api/v1/credit/scenarios", s.handleUpsertStressScenario)
	mux.HandleFunc("DELETE /api/v1/credit/scenarios/{id}", s.handleDeleteStressScenario)
	mux.HandleFunc("POST /api/v1/market-data/prices", s.handleUpsertPrices)
	mux.HandleFunc("POST /api/v1/market-data/fx", s.handleUpsertFX)
	mux.HandleFunc("GET /api/v1/costs", s.handleGetCosts)

	// Two-phase Imports & Historical Parqet Migration Preparation
	mux.HandleFunc("GET /api/v1/imports", s.handleListImports)
	mux.HandleFunc("POST /api/v1/imports", s.handleCreateImport)
	mux.HandleFunc("GET /api/v1/imports/migration/plan", s.handleGetMigrationPlan)
	mux.HandleFunc("PUT /api/v1/imports/migration/policies", s.handleUpsertCutoverPolicy)
	mux.HandleFunc("GET /api/v1/imports/{batchId}", s.handleGetImport)
	mux.HandleFunc("POST /api/v1/imports/{batchId}/commit", s.handleCommitImport)

	// Coinbase Read-Only Integration, CSV Fallback & Per-Asset Balance Reconciliation (M3)
	mux.HandleFunc("GET /api/v1/integrations/coinbase", s.handleCoinbaseStatus)
	mux.HandleFunc("POST /api/v1/integrations/coinbase/sync", s.handleCoinbaseSync)
	mux.HandleFunc("POST /api/v1/integrations/coinbase/reconcile", s.handleCoinbaseReconcile)
	mux.HandleFunc("POST /api/v1/integrations/coinbase/csv-import", s.handleCoinbaseCSVImport)

	// Admin Backup & Verification
	mux.HandleFunc("POST /api/v1/admin/backups", s.handleCreateBackup)
	mux.HandleFunc("POST /api/v1/admin/backups/verify", s.handleVerifyBackup)

	// Embedded SPA via go:embed (serves React/Vite dist in M2+ and M1 status shell today)
	assetsFS, err := web.Assets()
	if err != nil {
		return nil, err
	}
	mux.Handle("/", spaHandler(assetsFS))

	s.handler = s.withSecurityAndCaching(mux)
	return s, nil
}

func (s *Server) Handler() http.Handler { return s.handler }

func isSafeRequestID(v string) bool {
	if len(v) == 0 || len(v) > 64 {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.'
		if !ok {
			return false
		}
	}
	return true
}

func (s *Server) withSecurityAndCaching(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqID := strings.TrimSpace(r.Header.Get("X-Request-Id"))
		if !isSafeRequestID(reqID) {
			reqID = uuid.NewString()
		}
		w.Header().Set("X-Request-Id", reqID)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")

		if strings.HasPrefix(r.URL.Path, "/api/") {
			// Financial API responses must never be cached by browser or Service Worker.
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Pragma", "no-cache")

			if s.cfg.AuthToken != "" {
				auth := r.Header.Get("Authorization")
				expected := "Bearer " + s.cfg.AuthToken
				if subtle.ConstantTimeCompare([]byte(auth), []byte(expected)) != 1 {
					writeProblem(w, reqID, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required")
					return
				}
			}
		}

		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":       "ok",
		"service":      "openportfolio",
		"milestone":    "M4",
		"pdfExtractor": s.extractor.BackendName(),
		"timezone":     s.cfg.Timezone,
		"timestampUtc": time.Now().UTC().Format(time.RFC3339),
	})
}

func (s *Server) handleListPortfolios(w http.ResponseWriter, r *http.Request) {
	items, err := s.accounts.ListPortfolios(r.Context())
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleCreatePortfolio(w http.ResponseWriter, r *http.Request) {
	var in account.CreatePortfolioInput
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, r, err)
		return
	}
	p, err := s.accounts.CreatePortfolio(r.Context(), in)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	w.Header().Set("ETag", `"`+strconv.FormatInt(p.Version, 10)+`"`)
	writeJSON(w, http.StatusCreated, p)
}

func (s *Server) handleUpdatePortfolio(w http.ResponseWriter, r *http.Request) {
	ifMatch := strings.Trim(strings.TrimSpace(r.Header.Get("If-Match")), `"`)
	if ifMatch == "" {
		writeDomainError(w, r, domain.PreconditionError("MISSING_IF_MATCH", "If-Match header with current version is required"))
		return
	}
	expectedVer, err := strconv.ParseInt(ifMatch, 10, 64)
	if err != nil {
		writeDomainError(w, r, domain.ValidationError("INVALID_IF_MATCH", "If-Match must contain numeric version"))
		return
	}
	var in account.UpdatePortfolioInput
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, r, err)
		return
	}
	p, err := s.accounts.UpdatePortfolio(r.Context(), r.PathValue("id"), expectedVer, in)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	w.Header().Set("ETag", `"`+strconv.FormatInt(p.Version, 10)+`"`)
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) handleListViews(w http.ResponseWriter, r *http.Request) {
	items, err := s.accounts.ListSavedViews(r.Context())
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleCreateView(w http.ResponseWriter, r *http.Request) {
	var in account.CreateSavedViewInput
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, r, err)
		return
	}
	v, err := s.accounts.CreateSavedView(r.Context(), in)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	w.Header().Set("ETag", `"`+strconv.FormatInt(v.Version, 10)+`"`)
	writeJSON(w, http.StatusCreated, v)
}

func parseRequiredIfMatch(r *http.Request) (int64, error) {
	raw := strings.TrimSpace(r.Header.Get("If-Match"))
	if raw == "" {
		return -1, domain.PreconditionError("MISSING_IF_MATCH", "If-Match header with current version is required")
	}
	if strings.HasPrefix(raw, "W/") {
		raw = strings.TrimSpace(strings.TrimPrefix(raw, "W/"))
	}
	trimmed := strings.Trim(raw, `"`)
	parsed, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil || parsed < 0 {
		return -1, domain.PreconditionError("INVALID_IF_MATCH", "If-Match must contain a non-negative numeric version")
	}
	return parsed, nil
}

func (s *Server) handleUpdateView(w http.ResponseWriter, r *http.Request) {
	expectedVer, err := parseRequiredIfMatch(r)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	var in account.UpdateSavedViewInput
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, r, err)
		return
	}
	v, err := s.accounts.UpdateSavedView(r.Context(), r.PathValue("id"), expectedVer, in)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	w.Header().Set("ETag", `"`+strconv.FormatInt(v.Version, 10)+`"`)
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) handleDeleteView(w http.ResponseWriter, r *http.Request) {
	expectedVer, err := parseRequiredIfMatch(r)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	if err := s.accounts.DeleteSavedView(r.Context(), r.PathValue("id"), expectedVer); err != nil {
		writeDomainError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleListAccounts(w http.ResponseWriter, r *http.Request) {
	items, err := s.accounts.ListAccounts(r.Context())
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleCreateAccount(w http.ResponseWriter, r *http.Request) {
	var in account.CreateAccountInput
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, r, err)
		return
	}
	a, err := s.accounts.CreateAccount(r.Context(), in)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, a)
}

func (s *Server) handleAccountBalance(w http.ResponseWriter, r *http.Request) {
	bal, err := s.ledger.GetAccountBalance(r.Context(), r.PathValue("id"))
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, bal)
}

func (s *Server) handleListInstruments(w http.ResponseWriter, r *http.Request) {
	items, err := s.accounts.ListInstruments(r.Context())
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleCreateInstrument(w http.ResponseWriter, r *http.Request) {
	var in account.CreateInstrumentInput
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, r, err)
		return
	}
	inst, err := s.accounts.CreateInstrument(r.Context(), in)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, inst)
}

func (s *Server) handleCreateCreditFacility(w http.ResponseWriter, r *http.Request) {
	var in account.CreateCreditFacilityInput
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, r, err)
		return
	}
	cf, err := s.accounts.CreateCreditFacility(r.Context(), in)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, cf)
}

func (s *Server) handleGetCreditFacility(w http.ResponseWriter, r *http.Request) {
	cf, err := s.accounts.GetCreditFacility(r.Context(), r.PathValue("id"))
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, cf)
}

func (s *Server) handleAssignCollateral(w http.ResponseWriter, r *http.Request) {
	var in struct {
		AccountID string `json:"accountId"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, r, err)
		return
	}
	if err := s.accounts.AssignCollateralAccount(r.Context(), r.PathValue("id"), in.AccountID); err != nil {
		writeDomainError(w, r, err)
		return
	}
	cf, err := s.accounts.GetCreditFacility(r.Context(), r.PathValue("id"))
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, cf)
}

func (s *Server) handleListActivities(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	acctID := strings.TrimSpace(q.Get("accountId"))
	instID := strings.TrimSpace(q.Get("instrumentId"))
	fromDate := strings.TrimSpace(q.Get("from"))
	toDate := strings.TrimSpace(q.Get("to"))
	if fromDate != "" {
		t, err := domain.ParseISODate(fromDate)
		if err != nil {
			writeDomainError(w, r, err)
			return
		}
		fromDate = t.Format("2006-01-02")
	}
	if toDate != "" {
		t, err := domain.ParseISODate(toDate)
		if err != nil {
			writeDomainError(w, r, err)
			return
		}
		toDate = t.Format("2006-01-02")
	}
	if fromDate != "" && toDate != "" {
		if _, _, err := domain.ValidateDateRange(fromDate, toDate); err != nil {
			writeDomainError(w, r, err)
			return
		}
	}

	rawScope := strings.TrimSpace(q.Get("scope"))
	scope := strings.ToLower(rawScope)
	filter := ledger.ActivityFilter{
		AccountID:    acctID,
		InstrumentID: instID,
		From:         fromDate,
		To:           toDate,
	}
	switch {
	case scope == "flatex":
		filter.Provider = string(account.ProviderFlatex)
	case scope == "coinbase":
		filter.Provider = string(account.ProviderCoinbase)
	case strings.HasPrefix(scope, "view:"):
		sv, err := s.accounts.GetSavedView(r.Context(), rawScope[5:])
		if err != nil {
			writeDomainError(w, r, err)
			return
		}
		if len(sv.AccountIDs) == 0 {
			writeJSON(w, http.StatusOK, map[string]any{"items": []any{}})
			return
		}
		filter.AccountIDs = sv.AccountIDs
	}

	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		v, err := strconv.Atoi(rawLimit)
		if err != nil || v < 0 {
			writeDomainError(w, r, domain.ValidationError("INVALID_LIMIT", "limit must be a non-negative integer"))
			return
		}
		filter.Limit = v
	}
	if rawOffset := strings.TrimSpace(q.Get("offset")); rawOffset != "" {
		v, err := strconv.Atoi(rawOffset)
		if err != nil || v < 0 {
			writeDomainError(w, r, domain.ValidationError("INVALID_OFFSET", "offset must be a non-negative integer"))
			return
		}
		filter.Offset = v
	}

	items, err := s.ledger.ListActivitiesFiltered(r.Context(), filter)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	accts, _ := s.accounts.ListAccounts(r.Context())
	acctByID := map[string]account.Account{}
	for _, a := range accts {
		acctByID[a.ID] = a
	}
	insts, _ := s.accounts.ListInstruments(r.Context())
	instByID := map[string]account.Instrument{}
	for _, i := range insts {
		instByID[i.ID] = i
	}

	type enrichedActivity struct {
		ledger.Event
		AccountName    string `json:"accountName"`
		Provider       string `json:"provider"`
		InstrumentID   string `json:"instrumentId,omitempty"`
		InstrumentName string `json:"instrumentName,omitempty"`
	}
	out := make([]enrichedActivity, 0, len(items))
	for _, ev := range items {
		a := acctByID[ev.PrimaryAccountID]
		ea := enrichedActivity{
			Event:       ev,
			AccountName: a.Name,
			Provider:    string(a.Provider),
		}
		for _, l := range ev.Legs {
			if l.InstrumentID != nil && *l.InstrumentID != "" {
				if inst, ok := instByID[*l.InstrumentID]; ok {
					ea.InstrumentID = inst.ID
					ea.InstrumentName = inst.Name
					break
				}
			}
		}
		out = append(out, ea)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (s *Server) handlePostActivity(w http.ResponseWriter, r *http.Request) {
	var in ledger.PostEventInput
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, r, err)
		return
	}
	idemKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	ev, replayed, err := s.ledger.PostEvent(r.Context(), in, idemKey)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	status := http.StatusCreated
	if replayed {
		status = http.StatusOK
	}
	writeJSON(w, status, ev)
}

func (s *Server) handleGetActivity(w http.ResponseWriter, r *http.Request) {
	ev, err := s.ledger.GetActivity(r.Context(), r.PathValue("id"))
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, ev)
}

func (s *Server) handleReviseActivity(w http.ResponseWriter, r *http.Request) {
	var in ledger.RevisionInput
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, r, err)
		return
	}
	idemKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	res, _, err := s.ledger.ReverseAndReplace(r.Context(), r.PathValue("id"), in, idemKey)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handlePostTransfer(w http.ResponseWriter, r *http.Request) {
	var in ledger.TransferInput
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, r, err)
		return
	}
	idemKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	res, replayed, err := s.ledger.PostTransferWithIdempotency(r.Context(), in, idemKey)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	status := http.StatusCreated
	if replayed {
		status = http.StatusOK
	}
	writeJSON(w, status, res)
}

func (s *Server) handleReviseTransferGroup(w http.ResponseWriter, r *http.Request) {
	var in ledger.TransferGroupRevisionInput
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, r, err)
		return
	}
	idemKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	res, _, err := s.ledger.ReverseOrReplaceTransferGroup(r.Context(), r.PathValue("groupId"), in, idemKey)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func validateOptionalAsOf(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	t, err := domain.ParseISODate(raw)
	if err != nil {
		return "", err
	}
	return t.Format("2006-01-02"), nil
}

func validateOptionalRange(rawFrom, rawTo string) (string, string, error) {
	rawFrom = strings.TrimSpace(rawFrom)
	rawTo = strings.TrimSpace(rawTo)
	if rawFrom != "" {
		t, err := domain.ParseISODate(rawFrom)
		if err != nil {
			return "", "", err
		}
		rawFrom = t.Format("2006-01-02")
	}
	if rawTo != "" {
		t, err := domain.ParseISODate(rawTo)
		if err != nil {
			return "", "", err
		}
		rawTo = t.Format("2006-01-02")
	}
	if rawFrom != "" && rawTo != "" {
		if _, _, err := domain.ValidateDateRange(rawFrom, rawTo); err != nil {
			return "", "", err
		}
	}
	return rawFrom, rawTo, nil
}

func (s *Server) handleGetSummary(w http.ResponseWriter, r *http.Request) {
	scope := r.URL.Query().Get("scope")
	asOf, err := validateOptionalAsOf(r.URL.Query().Get("asOf"))
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	_, summary, err := s.valuation.EvaluatePositions(r.Context(), scope, asOf)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

func (s *Server) handleListPositions(w http.ResponseWriter, r *http.Request) {
	scope := r.URL.Query().Get("scope")
	asOf, err := validateOptionalAsOf(r.URL.Query().Get("asOf"))
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	acctID := r.URL.Query().Get("accountId")
	if acctID != "" && scope == "" {
		items, err := s.costbasis.ListPositionsAsOf(r.Context(), acctID, asOf)
		if err != nil {
			writeDomainError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"methodVersion": costbasis.RuleVersionFIFO,
			"asOf":          asOf,
			"items":         items,
		})
		return
	}
	items, summary, err := s.valuation.EvaluatePositions(r.Context(), scope, asOf)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"methodVersion":     valuation.MethodVersion,
		"asOf":              summary.AsOf,
		"valuationRevision": summary.ValuationRevision,
		"status":            summary.Status,
		"missingCount":      summary.MissingCount,
		"items":             items,
	})
}

func (s *Server) handleGetPositionDetail(w http.ResponseWriter, r *http.Request) {
	scope := r.URL.Query().Get("scope")
	asOf, err := validateOptionalAsOf(r.URL.Query().Get("asOf"))
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	instID := r.PathValue("instrumentId")

	items, summary, err := s.valuation.EvaluatePositions(r.Context(), scope, asOf)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	var found *valuation.ValuedPosition
	for i := range items {
		if items[i].InstrumentID == instID {
			found = &items[i]
			break
		}
	}
	if found == nil {
		// Fall back across all scopes if user navigated directly by instrumentId
		allItems, _, err := s.valuation.EvaluatePositions(r.Context(), "all", asOf)
		if err == nil {
			for i := range allItems {
				if allItems[i].InstrumentID == instID {
					found = &allItems[i]
					break
				}
			}
		}
	}
	if found == nil {
		writeDomainError(w, r, domain.NotFoundError("POSITION_NOT_FOUND", "position not found"))
		return
	}
	quotes, _ := s.marketdata.ListPriceSeries(r.Context(), instID, "2020-01-01", summary.AsOf)
	instActs, _ := s.ledger.ListActivitiesFiltered(r.Context(), ledger.ActivityFilter{
		InstrumentID: instID,
		Limit:        200,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"position":   found,
		"asOf":       summary.AsOf,
		"quotes":     quotes,
		"activities": instActs,
	})
}

func (s *Server) handleGetPerformance(w http.ResponseWriter, r *http.Request) {
	scope := r.URL.Query().Get("scope")
	fromDate, toDate, err := validateOptionalRange(r.URL.Query().Get("from"), r.URL.Query().Get("to"))
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	res, err := s.valuation.GetPerformance(r.Context(), scope, fromDate, toDate)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGetAllocation(w http.ResponseWriter, r *http.Request) {
	scope := r.URL.Query().Get("scope")
	asOf, err := validateOptionalAsOf(r.URL.Query().Get("asOf"))
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	res, err := s.valuation.GetAllocation(r.Context(), scope, asOf)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGetIncome(w http.ResponseWriter, r *http.Request) {
	scope := r.URL.Query().Get("scope")
	res, err := s.valuation.GetIncome(r.Context(), scope)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGetCredit(w http.ResponseWriter, r *http.Request) {
	scope := r.URL.Query().Get("scope")
	asOf, err := validateOptionalAsOf(r.URL.Query().Get("asOf"))
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	res, err := s.valuation.GetCreditDetail(r.Context(), scope, asOf)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleUpsertPrices(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Quotes []marketdata.PriceQuoteInput `json:"quotes"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, r, err)
		return
	}
	if err := s.marketdata.UpsertPriceQuotes(r.Context(), in.Quotes); err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"upserted": len(in.Quotes)})
}

func (s *Server) handleUpsertFX(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Quotes []marketdata.FXQuoteInput `json:"quotes"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, r, err)
		return
	}
	if err := s.marketdata.UpsertFXQuotes(r.Context(), in.Quotes); err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"upserted": len(in.Quotes)})
}

func (s *Server) handleGetCosts(w http.ResponseWriter, r *http.Request) {
	acctID := r.URL.Query().Get("accountId")
	summary, err := s.ledger.GetCostSummary(r.Context(), acctID)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

func (s *Server) handleListImports(w http.ResponseWriter, r *http.Request) {
	items, err := s.imports.ListBatches(r.Context(), 50)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleCreateImport(w http.ResponseWriter, r *http.Request) {
	// Cap total multipart upload body at 25 MiB (K30).
	r.Body = http.MaxBytesReader(w, r.Body, 25<<20)
	if err := r.ParseMultipartForm(16 << 20); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeDomainError(w, r, domain.PayloadTooLargeError("PAYLOAD_TOO_LARGE", "multipart upload exceeds 25 MiB limit"))
			return
		}
		writeDomainError(w, r, domain.ValidationError("INVALID_MULTIPART", "invalid multipart upload"))
		return
	}
	defer r.MultipartForm.RemoveAll()

	sourceType := strings.TrimSpace(r.FormValue("sourceType"))
	targetAcctID := strings.TrimSpace(r.FormValue("targetAccountId"))
	cashAcctID := strings.TrimSpace(r.FormValue("cashAccountId"))
	cutoverStr := strings.TrimSpace(r.FormValue("cutoverDate"))
	var cutoverPtr *string
	if cutoverStr != "" {
		cutoverPtr = &cutoverStr
	}

	fileHeaders := r.MultipartForm.File["files"]
	if len(fileHeaders) == 0 {
		fileHeaders = r.MultipartForm.File["file"]
	}
	var uploaded []imports.UploadedFile
	for _, fh := range fileHeaders {
		if fh.Size > imports.DefaultMaxPDFBytes {
			writeDomainError(w, r, domain.PayloadTooLargeError("FILE_TOO_LARGE", "uploaded file exceeds 10 MiB limit"))
			return
		}
		f, err := fh.Open()
		if err != nil {
			writeDomainError(w, r, domain.ValidationError("FILE_OPEN_FAILED", "could not read uploaded file"))
			return
		}
		content, err := io.ReadAll(io.LimitReader(f, imports.DefaultMaxPDFBytes+1))
		_ = f.Close()
		if err != nil {
			writeDomainError(w, r, domain.ValidationError("FILE_READ_FAILED", "could not read uploaded file"))
			return
		}
		if len(content) > imports.DefaultMaxPDFBytes {
			writeDomainError(w, r, domain.PayloadTooLargeError("FILE_TOO_LARGE", "uploaded file exceeds 10 MiB limit"))
			return
		}
		uploaded = append(uploaded, imports.UploadedFile{
			Filename:    fh.Filename,
			ContentType: fh.Header.Get("Content-Type"),
			Content:     content,
		})
	}

	batch, err := s.imports.CreatePreviewBatch(r.Context(), imports.CreateBatchInput{
		SourceType:      sourceType,
		TargetAccountID: targetAcctID,
		CashAccountID:   cashAcctID,
		CutoverDate:     cutoverPtr,
		Files:           uploaded,
	})
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	// Per api-requirements.md: return 202 Accepted with batch overview.
	writeJSON(w, http.StatusAccepted, batch)
}

func (s *Server) handleGetImport(w http.ResponseWriter, r *http.Request) {
	batch, err := s.imports.GetBatch(r.Context(), r.PathValue("batchId"))
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, batch)
}

func (s *Server) handleCommitImport(w http.ResponseWriter, r *http.Request) {
	var in imports.CommitInput
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, r, err)
		return
	}
	idemKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	res, err := s.imports.CommitBatch(r.Context(), r.PathValue("batchId"), in, idemKey)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleCreateBackup(w http.ResponseWriter, r *http.Request) {
	if s.cfg.BackupDir == "" {
		writeDomainError(w, r, domain.ValidationError("BACKUP_DIR_NOT_CONFIGURED", "backup directory is not configured"))
		return
	}
	res, err := backup.CreateBackup(r.Context(), s.store, backup.Options{
		BackupRootDir: s.cfg.BackupDir,
		ReceiptsDir:   s.cfg.ReceiptsDir,
		ConfigFiles:   s.cfg.ConfigFiles,
	})
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	// Do not leak host filesystem paths over HTTP; return server-side bundleId + manifest (K29/K30).
	writeJSON(w, http.StatusCreated, map[string]any{
		"bundleId": res.BundleID,
		"manifest": res.Manifest,
	})
}

func (s *Server) handleVerifyBackup(w http.ResponseWriter, r *http.Request) {
	var in struct {
		BundleID string `json:"bundleId"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, r, err)
		return
	}
	m, err := backup.VerifyBackupInRoot(r.Context(), s.cfg.BackupDir, strings.TrimSpace(in.BundleID))
	if err != nil {
		if _, ok := domain.AsDomainError(err); ok {
			writeDomainError(w, r, err)
			return
		}
		slog.Warn("backup verification failed",
			"requestId", w.Header().Get("X-Request-Id"),
			"errorType", fmt.Sprintf("%T", err),
		)
		writeDomainError(w, r, domain.ValidationError("BACKUP_INVALID", "backup bundle failed integrity or checksum verification"))
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func spaHandler(assets fs.FS) http.Handler {
	fileServer := http.FileServer(http.FS(assets))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeProblem(w, w.Header().Get("X-Request-Id"), http.StatusNotFound, "ENDPOINT_NOT_FOUND", "API route not found")
			return
		}
		clean := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if clean == "" || clean == "." {
			clean = "index.html"
		}
		if _, err := fs.Stat(assets, clean); err == nil {
			if strings.HasPrefix(clean, "assets/") {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			} else {
				w.Header().Set("Cache-Control", "no-cache")
			}
			fileServer.ServeHTTP(w, r)
			return
		}
		// SPA fallback to index.html for client-side routes.
		w.Header().Set("Cache-Control", "no-cache")
		data, err := fs.ReadFile(assets, "index.html")
		if err != nil {
			http.Error(w, "UI shell unavailable", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(data)
	})
}

func decodeJSON(r *http.Request, dst any) error {
	const maxJSONBytes = 2 << 20
	limited := io.LimitReader(r.Body, maxJSONBytes+1)
	raw, err := io.ReadAll(limited)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return domain.PayloadTooLargeError("PAYLOAD_TOO_LARGE", "JSON request body exceeds 2 MiB limit")
		}
		return domain.ValidationError("INVALID_JSON", "could not read JSON request body")
	}
	if len(raw) > maxJSONBytes {
		return domain.PayloadTooLargeError("PAYLOAD_TOO_LARGE", "JSON request body exceeds 2 MiB limit")
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return domain.ValidationError("INVALID_JSON", "malformed or invalid JSON request body")
	}
	// K30: Reject trailing garbage or concatenated second JSON values.
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return domain.ValidationError("INVALID_JSON", "request body must contain exactly one JSON value")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeDomainError(w http.ResponseWriter, r *http.Request, err error) {
	reqID := w.Header().Get("X-Request-Id")
	if de, ok := domain.AsDomainError(err); ok {
		status := http.StatusInternalServerError
		switch de.Kind {
		case domain.ErrKindValidation:
			status = http.StatusUnprocessableEntity
		case domain.ErrKindConflict:
			status = http.StatusConflict
		case domain.ErrKindPreconditionFailed:
			status = http.StatusPreconditionFailed
		case domain.ErrKindNotFound:
			status = http.StatusNotFound
		case domain.ErrKindBusy:
			status = http.StatusServiceUnavailable
		case domain.ErrKindUnauthorized:
			status = http.StatusUnauthorized
		case domain.ErrKindPayloadTooLarge:
			status = http.StatusRequestEntityTooLarge
		}
		writeProblem(w, reqID, status, de.Code, de.Message)
		return
	}
	if errors.Is(err, r.Context().Err()) {
		writeProblem(w, reqID, http.StatusRequestTimeout, "REQUEST_CANCELED", "request canceled or timed out")
		return
	}
	slog.Error("unhandled api error",
		"requestId", reqID,
		"method", r.Method,
		"path", r.URL.Path,
		"errorType", fmt.Sprintf("%T", err),
	)
	writeProblem(w, reqID, http.StatusInternalServerError, "INTERNAL_ERROR", "an unexpected server error occurred")
}

func writeProblem(w http.ResponseWriter, reqID string, status int, code, detail string) {
	w.Header().Set("Content-Type", "application/problem+json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type":      "https://openportfolio.local/problems/" + strings.ToLower(code),
		"title":     http.StatusText(status),
		"status":    status,
		"code":      code,
		"detail":    detail,
		"requestId": reqID,
	})
}
