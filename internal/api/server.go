package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"

	"dev.openportfolio/app/internal/account"
	"dev.openportfolio/app/internal/auth"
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
	Environment             string        // "production" (default, fail-closed) or "development"
	AuthToken               string        // Technical bearer token: full API access in development; in production scoped ONLY to /api/v1/admin/backups* (optional, >=32 chars)
	OwnerPasswordHash       string        // Argon2id PHC string for the single owner account; mandatory in production
	SessionTTL              time.Duration // Browser session lifetime (default 12h)
	TrustedProxyCIDRs       []string      // Reverse proxy source IPs/CIDRs allowed to supply X-Forwarded-Proto / X-Forwarded-For
	DevInsecureCookie       bool          // Development-only: omit Secure cookie attribute (rejected in production)
	BackupDir               string
	ReceiptsDir             string
	ConfigFiles             []string
	AllowIncompleteReceipts bool // Safe zero-value false = STRICT (fail-closed MISSING_ORIGINAL_RECEIPT); HTTP can NEVER weaken strict policy (B-13)
	Timezone                string
	SyntheticMode           bool // Only honored in development mode for opt-in synthetic Coinbase fixture client
	SyntheticAsOf           string
	Now                     func() time.Time // Optional injectable clock for deterministic timezone/midnight testing (K09)
	CoinbaseClient          coinbase.ReadOnlyClient
}

type apiRoutePattern struct {
	segments []string
	methods  []string
}

type Server struct {
	cfg               Config
	loc               *time.Location
	nowFn             func() time.Time
	store             *db.Store
	accounts          *account.Service
	ledger            *ledger.Service
	costbasis         *costbasis.Service
	marketdata        *marketdata.Service
	valuation         *valuation.Engine
	imports           *imports.Service
	coinbase          *coinbase.Service
	credit            *credit.Service
	extractor         imports.PdfTextExtractor
	authSvc           *auth.Service
	trustedProxies    []*net.IPNet
	sessionCookieName string
	secureCookies     bool
	apiRoutes         []apiRoutePattern
	handler           http.Handler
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
	cfg.OwnerPasswordHash = strings.TrimSpace(cfg.OwnerPasswordHash)
	if env == "production" && cfg.OwnerPasswordHash == "" {
		return nil, errors.New("refusing to start in production mode without OPENPORTFOLIO_OWNER_PASSWORD_HASH configured")
	}
	if env == "production" && cfg.DevInsecureCookie {
		return nil, errors.New("refusing to disable Secure cookies in production mode")
	}
	if env == "production" && cfg.AuthToken != "" && len(cfg.AuthToken) < 32 {
		return nil, errors.New("OPENPORTFOLIO_AUTH_TOKEN must be at least 32 characters in production")
	}
	if cfg.OwnerPasswordHash != "" {
		if _, err := auth.ParsePasswordHash(cfg.OwnerPasswordHash); err != nil {
			return nil, fmt.Errorf("invalid OPENPORTFOLIO_OWNER_PASSWORD_HASH: %w", err)
		}
	}
	if cfg.SessionTTL < 0 || cfg.SessionTTL > 30*24*time.Hour {
		return nil, errors.New("invalid session TTL: must be between 1s and 720h")
	}
	if env == "production" && cfg.SyntheticMode {
		return nil, errors.New("refusing to enable synthetic mode in production environment")
	}
	trustedProxies, err := parseTrustedProxyList(cfg.TrustedProxyCIDRs)
	if err != nil {
		return nil, fmt.Errorf("invalid trusted proxy list: %w", err)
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

	tzName := strings.TrimSpace(cfg.Timezone)
	if tzName == "" {
		tzName = "Europe/Vienna"
	}
	loc, err := time.LoadLocation(tzName)
	if err != nil {
		return nil, fmt.Errorf("invalid timezone %q: %w", tzName, err)
	}
	cfg.Timezone = tzName
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	var authSvc *auth.Service
	if cfg.OwnerPasswordHash != "" {
		authSvc, err = auth.NewService(store, auth.Options{
			PasswordHash: cfg.OwnerPasswordHash,
			SessionTTL:   cfg.SessionTTL,
			Now:          nowFn,
		})
		if err != nil {
			return nil, fmt.Errorf("init auth service: %w", err)
		}
	}
	secureCookies := !cfg.DevInsecureCookie
	sessionCookieName := sessionCookieBaseName
	if secureCookies {
		sessionCookieName = sessionCookieSecurePrefix + sessionCookieBaseName
	}

	s := &Server{
		cfg:               cfg,
		loc:               loc,
		nowFn:             nowFn,
		store:             store,
		accounts:          acctSvc,
		ledger:            ledgerSvc,
		costbasis:         cbSvc,
		marketdata:        mdSvc,
		valuation:         valEng,
		imports:           impSvc,
		coinbase:          cbSyncSvc,
		credit:            creditSvc,
		extractor:         extractor,
		authSvc:           authSvc,
		trustedProxies:    trustedProxies,
		sessionCookieName: sessionCookieName,
		secureCookies:     secureCookies,
	}

	mux := http.NewServeMux()
	routeMethods := map[string][]string{}
	registerAPI := func(method, pattern string, h http.HandlerFunc) {
		mux.HandleFunc(method+" "+pattern, h)
		routeMethods[pattern] = append(routeMethods[pattern], method)
	}

	mux.HandleFunc("GET /healthz", s.handleHealth)

	// Single-owner browser authentication (M5)
	registerAPI(http.MethodGet, "/api/v1/auth/session", s.handleAuthSession)
	registerAPI(http.MethodPost, "/api/v1/auth/login", s.handleAuthLogin)
	registerAPI(http.MethodPost, "/api/v1/auth/logout", s.handleAuthLogout)

	// Portfolios & Saved Views (separate, consolidated & custom)
	registerAPI(http.MethodGet, "/api/v1/portfolios", s.handleListPortfolios)
	registerAPI(http.MethodPost, "/api/v1/portfolios", s.handleCreatePortfolio)
	registerAPI(http.MethodPatch, "/api/v1/portfolios/{id}", s.handleUpdatePortfolio)
	registerAPI(http.MethodGet, "/api/v1/views", s.handleListViews)
	registerAPI(http.MethodPost, "/api/v1/views", s.handleCreateView)
	registerAPI(http.MethodPut, "/api/v1/views/{id}", s.handleUpdateView)
	registerAPI(http.MethodDelete, "/api/v1/views/{id}", s.handleDeleteView)

	// Accounts, Instruments & Credit Facilities
	registerAPI(http.MethodGet, "/api/v1/accounts", s.handleListAccounts)
	registerAPI(http.MethodPost, "/api/v1/accounts", s.handleCreateAccount)
	registerAPI(http.MethodGet, "/api/v1/accounts/{id}/balance", s.handleAccountBalance)
	registerAPI(http.MethodGet, "/api/v1/instruments", s.handleListInstruments)
	registerAPI(http.MethodPost, "/api/v1/instruments", s.handleCreateInstrument)
	registerAPI(http.MethodGet, "/api/v1/credit-facilities", s.handleListCreditFacilities)
	registerAPI(http.MethodPost, "/api/v1/credit-facilities", s.handleCreateCreditFacility)
	registerAPI(http.MethodGet, "/api/v1/credit-facilities/{id}", s.handleGetCreditFacility)
	registerAPI(http.MethodPost, "/api/v1/credit-facilities/{id}/collateral-accounts", s.handleAssignCollateral)

	// Ledger, Transfers, Positions & Costs
	registerAPI(http.MethodGet, "/api/v1/activities", s.handleListActivities)
	registerAPI(http.MethodPost, "/api/v1/activities", s.handlePostActivity)
	registerAPI(http.MethodGet, "/api/v1/activities/{id}", s.handleGetActivity)
	registerAPI(http.MethodPost, "/api/v1/activities/{id}/revisions", s.handleReviseActivity)
	registerAPI(http.MethodPost, "/api/v1/transfers", s.handlePostTransfer)
	registerAPI(http.MethodPost, "/api/v1/transfers/{groupId}/revisions", s.handleReviseTransferGroup)
	// Valuation, Performance, Allocation, Income, Credit & Market Data (M2b/M2c)
	registerAPI(http.MethodGet, "/api/v1/summary", s.handleGetSummary)
	registerAPI(http.MethodGet, "/api/v1/positions", s.handleListPositions)
	registerAPI(http.MethodGet, "/api/v1/positions/{instrumentId}", s.handleGetPositionDetail)
	registerAPI(http.MethodGet, "/api/v1/performance", s.handleGetPerformance)
	registerAPI(http.MethodGet, "/api/v1/allocation", s.handleGetAllocation)
	registerAPI(http.MethodGet, "/api/v1/income", s.handleGetIncome)
	registerAPI(http.MethodGet, "/api/v1/credit", s.handleGetCredit)

	// M4 Credit, Versioned Collateral, History & Read-Only Stress/Trade Simulators (MCP-ready REST contracts)
	registerAPI(http.MethodGet, "/api/v1/credit/risk", s.handleGetCreditRisk)
	registerAPI(http.MethodGet, "/api/v1/credit/collateral", s.handleGetCreditCollateral)
	registerAPI(http.MethodGet, "/api/v1/credit/history", s.handleGetCreditHistory)
	registerAPI(http.MethodPost, "/api/v1/credit/stress", s.handleStressTest)
	registerAPI(http.MethodPost, "/api/v1/credit/simulate-trade", s.handleSimulateTrade)
	registerAPI(http.MethodGet, "/api/v1/credit/lending-factors", s.handleListLendingFactors)
	registerAPI(http.MethodPost, "/api/v1/credit/lending-factors", s.handleUpsertLendingFactor)
	registerAPI(http.MethodGet, "/api/v1/credit/rates", s.handleListCreditRates)
	registerAPI(http.MethodPost, "/api/v1/credit/rates", s.handleUpsertCreditRate)
	registerAPI(http.MethodGet, "/api/v1/credit/reported-snapshots", s.handleListReportedSnapshots)
	registerAPI(http.MethodPost, "/api/v1/credit/reported-snapshots", s.handleUpsertReportedSnapshot)
	registerAPI(http.MethodGet, "/api/v1/credit/scenarios", s.handleListStressScenarios)
	registerAPI(http.MethodPost, "/api/v1/credit/scenarios", s.handleUpsertStressScenario)
	registerAPI(http.MethodDelete, "/api/v1/credit/scenarios/{id}", s.handleDeleteStressScenario)
	registerAPI(http.MethodPost, "/api/v1/market-data/prices", s.handleUpsertPrices)
	registerAPI(http.MethodPost, "/api/v1/market-data/fx", s.handleUpsertFX)
	registerAPI(http.MethodGet, "/api/v1/costs", s.handleGetCosts)

	// Two-phase Imports & Historical Parqet Migration Preparation
	registerAPI(http.MethodGet, "/api/v1/imports", s.handleListImports)
	registerAPI(http.MethodPost, "/api/v1/imports", s.handleCreateImport)
	registerAPI(http.MethodGet, "/api/v1/imports/migration/plan", s.handleGetMigrationPlan)
	registerAPI(http.MethodPut, "/api/v1/imports/migration/policies", s.handleUpsertCutoverPolicy)
	registerAPI(http.MethodGet, "/api/v1/imports/{batchId}", s.handleGetImport)
	registerAPI(http.MethodPost, "/api/v1/imports/{batchId}/commit", s.handleCommitImport)

	// Coinbase Read-Only Integration, CSV Fallback & Per-Asset Balance Reconciliation (M3)
	registerAPI(http.MethodGet, "/api/v1/integrations/coinbase", s.handleCoinbaseStatus)
	registerAPI(http.MethodPost, "/api/v1/integrations/coinbase/sync", s.handleCoinbaseSync)
	registerAPI(http.MethodPost, "/api/v1/integrations/coinbase/reconcile", s.handleCoinbaseReconcile)
	registerAPI(http.MethodPost, "/api/v1/integrations/coinbase/csv-import", s.handleCoinbaseCSVImport)

	// Admin Backup & Verification
	registerAPI(http.MethodPost, "/api/v1/admin/backups", s.handleCreateBackup)
	registerAPI(http.MethodPost, "/api/v1/admin/backups/verify", s.handleVerifyBackup)

	for pat, methods := range routeMethods {
		sort.Strings(methods)
		s.apiRoutes = append(s.apiRoutes, apiRoutePattern{
			segments: strings.Split(strings.Trim(pat, "/"), "/"),
			methods:  methods,
		})
	}

	// Embedded SPA via go:embed (serves React/Vite dist in M2+ and M1 status shell today)
	assetsFS, err := web.Assets()
	if err != nil {
		return nil, err
	}
	mux.Handle("/", s.spaHandler(assetsFS))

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

const defaultCSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; connect-src 'self'; worker-src 'self'; manifest-src 'self'; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'"

func (s *Server) todayLocalISO() string {
	return s.nowFn().In(s.loc).Format("2006-01-02")
}

func (s *Server) resolveAsOf(raw string) (string, error) {
	v, err := validateOptionalAsOf(raw)
	if err != nil {
		return "", err
	}
	if v == "" {
		return s.todayLocalISO(), nil
	}
	return v, nil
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
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=()")
		if s.requestHTTPS(r) {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		}

		if strings.HasPrefix(r.URL.Path, "/api/") {
			// Financial API responses must never be cached by browser or Service Worker.
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Pragma", "no-cache")
			if !strings.HasPrefix(r.URL.Path, "/api/v1/auth/") {
				var ok bool
				r, ok = s.authorizeAPIRequest(w, r, reqID)
				if !ok {
					return
				}
			}
		} else {
			w.Header().Set("Content-Security-Policy", defaultCSP)
		}

		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	now := s.nowFn()
	payload := map[string]any{
		"status":        "ok",
		"service":       "openportfolio",
		"milestone":     "M5",
		"pdfExtractor":  s.extractor.BackendName(),
		"timezone":      s.cfg.Timezone,
		"serverDate":    now.In(s.loc).Format("2006-01-02"),
		"timestampUtc":  now.UTC().Format(time.RFC3339),
		"syntheticMode": s.cfg.SyntheticMode,
	}
	if s.cfg.SyntheticMode {
		synAsOf := strings.TrimSpace(s.cfg.SyntheticAsOf)
		if synAsOf == "" {
			synAsOf = "2026-12-11"
		}
		payload["syntheticAsOf"] = synAsOf
	}
	writeJSON(w, http.StatusOK, payload)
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

func (s *Server) handleListCreditFacilities(w http.ResponseWriter, r *http.Request) {
	items, err := s.accounts.ListCreditFacilities(r.Context())
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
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

	total, err := s.ledger.CountActivitiesFiltered(r.Context(), filter)
	if err != nil {
		writeDomainError(w, r, err)
		return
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
	effLimit := filter.Limit
	if effLimit <= 0 || effLimit > 500 {
		effLimit = 100
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":   out,
		"total":   total,
		"limit":   effLimit,
		"offset":  filter.Offset,
		"hasMore": filter.Offset+len(out) < total,
	})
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
	asOf, err := s.resolveAsOf(r.URL.Query().Get("asOf"))
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	facilityID := strings.TrimSpace(r.URL.Query().Get("facilityId"))
	_, summary, err := s.valuation.EvaluatePositionsWithFacility(r.Context(), scope, asOf, facilityID)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

func (s *Server) handleListPositions(w http.ResponseWriter, r *http.Request) {
	scope := r.URL.Query().Get("scope")
	asOf, err := s.resolveAsOf(r.URL.Query().Get("asOf"))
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
	q := r.URL.Query()
	scope := q.Get("scope")
	asOf, err := s.resolveAsOf(q.Get("asOf"))
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	fromDate, toDate, err := validateOptionalRange(q.Get("from"), q.Get("to"))
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	limit := 200
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		v, err := strconv.Atoi(rawLimit)
		if err != nil || v <= 0 || v > 500 {
			writeDomainError(w, r, domain.ValidationError("INVALID_LIMIT", "limit must be between 1 and 500"))
			return
		}
		limit = v
	}
	offset := 0
	if rawOffset := strings.TrimSpace(q.Get("offset")); rawOffset != "" {
		v, err := strconv.Atoi(rawOffset)
		if err != nil || v < 0 {
			writeDomainError(w, r, domain.ValidationError("INVALID_OFFSET", "offset must be a non-negative integer"))
			return
		}
		offset = v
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
	// K37: Strict scope isolation — never fall back to scope=all and leak foreign depot positions.
	if found == nil {
		writeDomainError(w, r, domain.NotFoundError("POSITION_NOT_FOUND", "position not found in requested scope"))
		return
	}
	priceFrom := "1900-01-01"
	if fromDate != "" {
		priceFrom = fromDate
	}
	effectiveTo := summary.AsOf
	if toDate != "" && toDate < effectiveTo {
		effectiveTo = toDate
	}
	quotes, err := s.marketdata.ListPriceSeries(r.Context(), instID, priceFrom, effectiveTo)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	actFilter := ledger.ActivityFilter{
		AccountID:    strings.TrimSpace(q.Get("accountId")),
		InstrumentID: instID,
		From:         fromDate,
		To:           effectiveTo,
		Limit:        limit,
		Offset:       offset,
	}
	rawScope := strings.TrimSpace(scope)
	lowerScope := strings.ToLower(rawScope)
	switch {
	case lowerScope == "flatex":
		actFilter.Provider = string(account.ProviderFlatex)
	case lowerScope == "coinbase":
		actFilter.Provider = string(account.ProviderCoinbase)
	case strings.HasPrefix(lowerScope, "view:"):
		sv, err := s.accounts.GetSavedView(r.Context(), rawScope[5:])
		if err != nil {
			writeDomainError(w, r, err)
			return
		}
		if len(sv.AccountIDs) == 0 {
			writeJSON(w, http.StatusOK, map[string]any{
				"position":        found,
				"asOf":            summary.AsOf,
				"quotes":          quotes,
				"activities":      []ledger.Event{},
				"totalActivities": 0,
				"limit":           limit,
				"offset":          offset,
				"hasMore":         false,
			})
			return
		}
		actFilter.AccountIDs = sv.AccountIDs
	}
	totalActs, err := s.ledger.CountActivitiesFiltered(r.Context(), actFilter)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	instActs, err := s.ledger.ListActivitiesFiltered(r.Context(), actFilter)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"position":        found,
		"asOf":            summary.AsOf,
		"quotes":          quotes,
		"activities":      instActs,
		"totalActivities": totalActs,
		"limit":           limit,
		"offset":          offset,
		"hasMore":         offset+len(instActs) < totalActs,
	})
}

func (s *Server) handleGetPerformance(w http.ResponseWriter, r *http.Request) {
	scope := r.URL.Query().Get("scope")
	fromDate, toDate, err := validateOptionalRange(r.URL.Query().Get("from"), r.URL.Query().Get("to"))
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	if toDate == "" {
		toDate = s.todayLocalISO()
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
	asOf, err := s.resolveAsOf(r.URL.Query().Get("asOf"))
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
	asOf, err := validateOptionalAsOf(r.URL.Query().Get("asOf"))
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	res, err := s.valuation.GetIncomeAsOf(r.Context(), scope, asOf)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGetCredit(w http.ResponseWriter, r *http.Request) {
	scope := r.URL.Query().Get("scope")
	facilityID := strings.TrimSpace(r.URL.Query().Get("facilityId"))
	asOf, err := s.resolveAsOf(r.URL.Query().Get("asOf"))
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	res, err := s.valuation.GetCreditDetailWithFacility(r.Context(), scope, asOf, facilityID)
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
	// B-13 strict query validation order (422 before 403, before any staging or bundle creation!):
	// Only single optional query parameter `requireAllReceipts` (true/false) is allowed.
	q := r.URL.Query()
	for k := range q {
		if k != "requireAllReceipts" {
			writeDomainError(w, r, domain.ValidationError("INVALID_QUERY_PARAMETER",
				fmt.Sprintf("unsupported query parameter %q for backup creation", k)))
			return
		}
	}
	allowIncomplete := s.cfg.AllowIncompleteReceipts
	if vals, present := q["requireAllReceipts"]; present {
		if len(vals) != 1 {
			writeDomainError(w, r, domain.ValidationError("INVALID_QUERY_PARAMETER",
				"duplicate requireAllReceipts query parameter is not allowed"))
			return
		}
		rawVal := strings.TrimSpace(vals[0])
		switch {
		case strings.EqualFold(rawVal, "true"):
			// Tightening to strict is always permitted.
			allowIncomplete = false
		case strings.EqualFold(rawVal, "false"):
			// HTTP can NEVER weaken a server-configured strict policy (N-09, B-13)!
			if !s.cfg.AllowIncompleteReceipts {
				writeDomainError(w, r, domain.ForbiddenError("BACKUP_POLICY_STRICT_ENFORCED",
					"server backup policy requires all original receipts; HTTP cannot weaken strict policy"))
				return
			}
			allowIncomplete = true
		default:
			writeDomainError(w, r, domain.ValidationError("INVALID_QUERY_PARAMETER",
				fmt.Sprintf("invalid requireAllReceipts value %q: only 'true' or 'false' allowed", vals[0])))
			return
		}
	}

	res, err := backup.CreateBackup(r.Context(), s.store, backup.Options{
		BackupRootDir:           s.cfg.BackupDir,
		ReceiptsDir:             s.cfg.ReceiptsDir,
		ConfigFiles:             s.cfg.ConfigFiles,
		AllowIncompleteReceipts: allowIncomplete,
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

func (s *Server) matchAllowedMethods(urlPath string) []string {
	segs := strings.Split(strings.Trim(path.Clean(urlPath), "/"), "/")
	for _, rt := range s.apiRoutes {
		if len(rt.segments) != len(segs) {
			continue
		}
		matched := true
		for i, patSeg := range rt.segments {
			if strings.HasPrefix(patSeg, "{") && strings.HasSuffix(patSeg, "}") {
				if segs[i] == "" {
					matched = false
					break
				}
				continue
			}
			if patSeg != segs[i] {
				matched = false
				break
			}
		}
		if matched {
			return rt.methods
		}
	}
	return nil
}

func isStaticAssetPath(clean string) bool {
	if strings.HasPrefix(clean, "assets/") {
		return true
	}
	ext := strings.ToLower(path.Ext(clean))
	switch ext {
	case ".js", ".mjs", ".css", ".map", ".svg", ".png", ".jpg", ".jpeg", ".webp", ".ico", ".woff", ".woff2", ".ttf", ".json", ".webmanifest", ".txt", ".xml":
		return true
	}
	return false
}

func (s *Server) spaHandler(assets fs.FS) http.Handler {
	fileServer := http.FileServer(http.FS(assets))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			if allowed := s.matchAllowedMethods(r.URL.Path); len(allowed) > 0 {
				w.Header().Set("Allow", strings.Join(allowed, ", "))
				writeProblem(w, w.Header().Get("X-Request-Id"), http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "HTTP method not allowed for this endpoint")
				return
			}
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
		// K32: Missing static assets MUST return 404, never mask failures with index.html.
		if isStaticAssetPath(clean) {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}
		// SPA fallback to index.html for client-side navigation routes only.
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
	return decodeJSONLimit(r, dst, 2<<20)
}

func decodeJSONLimit(r *http.Request, dst any, maxJSONBytes int64) error {
	limited := io.LimitReader(r.Body, maxJSONBytes+1)
	raw, err := io.ReadAll(limited)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return domain.PayloadTooLargeError("PAYLOAD_TOO_LARGE", "JSON request body exceeds size limit")
		}
		return domain.ValidationError("INVALID_JSON", "could not read JSON request body")
	}
	if int64(len(raw)) > maxJSONBytes {
		return domain.PayloadTooLargeError("PAYLOAD_TOO_LARGE", "JSON request body exceeds size limit")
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
		case domain.ErrKindForbidden:
			status = http.StatusForbidden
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
