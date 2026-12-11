package api

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"dev.openportfolio/app/internal/account"
	"dev.openportfolio/app/internal/backup"
	"dev.openportfolio/app/internal/costbasis"
	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/domain"
	"dev.openportfolio/app/internal/imports"
	"dev.openportfolio/app/internal/ledger"
	"dev.openportfolio/app/web"
	"github.com/google/uuid"
)

type Config struct {
	Environment string // "production" (default, fail-closed) or "development"
	AuthToken   string // Required in production; when set, all /api/v1/* calls require Authorization: Bearer <token>
	BackupDir   string
	ReceiptsDir string
	Timezone    string
}

type Server struct {
	cfg       Config
	store     *db.Store
	accounts  *account.Service
	ledger    *ledger.Service
	costbasis *costbasis.Service
	imports   *imports.Service
	extractor imports.PdfTextExtractor
	handler   http.Handler
}

func NewServer(store *db.Store, cfg Config, extractor imports.PdfTextExtractor) (*Server, error) {
	env := strings.ToLower(strings.TrimSpace(cfg.Environment))
	if env == "" {
		env = "production"
	}
	if env != "development" && strings.TrimSpace(cfg.AuthToken) == "" {
		return nil, errors.New("refusing to start in non-development mode without OPENPORTFOLIO_AUTH_TOKEN configured")
	}
	cfg.Environment = env
	if extractor == nil {
		extractor = imports.NewAutoPdfExtractor()
	}
	acctSvc := account.NewService(store)
	ledgerSvc := ledger.NewService(store)
	cbSvc := costbasis.NewService(store)
	impSvc := imports.NewService(store, acctSvc, ledgerSvc, extractor)

	s := &Server{
		cfg:       cfg,
		store:     store,
		accounts:  acctSvc,
		ledger:    ledgerSvc,
		costbasis: cbSvc,
		imports:   impSvc,
		extractor: extractor,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealth)

	// Portfolios & Views
	mux.HandleFunc("GET /api/v1/portfolios", s.handleListPortfolios)
	mux.HandleFunc("POST /api/v1/portfolios", s.handleCreatePortfolio)
	mux.HandleFunc("PATCH /api/v1/portfolios/{id}", s.handleUpdatePortfolio)
	mux.HandleFunc("GET /api/v1/views", s.handleListViews)
	mux.HandleFunc("POST /api/v1/views", s.handleCreateView)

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
	mux.HandleFunc("GET /api/v1/positions", s.handleListPositions)
	mux.HandleFunc("GET /api/v1/costs", s.handleGetCosts)

	// Two-phase Imports (Preview -> Atomic Commit)
	mux.HandleFunc("GET /api/v1/imports", s.handleListImports)
	mux.HandleFunc("POST /api/v1/imports", s.handleCreateImport)
	mux.HandleFunc("GET /api/v1/imports/{batchId}", s.handleGetImport)
	mux.HandleFunc("POST /api/v1/imports/{batchId}/commit", s.handleCommitImport)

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

func (s *Server) withSecurityAndCaching(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqID := r.Header.Get("X-Request-Id")
		if reqID == "" {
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
		"milestone":    "M1",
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
	writeJSON(w, http.StatusCreated, v)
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
	acctID := r.URL.Query().Get("accountId")
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	items, err := s.ledger.ListActivities(r.Context(), acctID, limit)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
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
	res, err := s.ledger.PostTransfer(r.Context(), in)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

func (s *Server) handleListPositions(w http.ResponseWriter, r *http.Request) {
	acctID := r.URL.Query().Get("accountId")
	items, err := s.costbasis.ListPositions(r.Context(), acctID)
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"methodVersion": costbasis.RuleVersionFIFO,
		"items":         items,
	})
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
	// Cap total multipart upload body at 25 MiB.
	r.Body = http.MaxBytesReader(w, r.Body, 25<<20)
	if err := r.ParseMultipartForm(16 << 20); err != nil {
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
			writeDomainError(w, r, domain.ValidationError("FILE_TOO_LARGE", "uploaded file exceeds 10 MiB limit"))
			return
		}
		f, err := fh.Open()
		if err != nil {
			writeDomainError(w, r, domain.ValidationError("FILE_OPEN_FAILED", "could not read uploaded file"))
			return
		}
		content, err := io.ReadAll(io.LimitReader(f, imports.DefaultMaxPDFBytes+1))
		_ = f.Close()
		if err != nil || len(content) > imports.DefaultMaxPDFBytes {
			writeDomainError(w, r, domain.ValidationError("FILE_TOO_LARGE", "uploaded file exceeds size limit"))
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
	})
	if err != nil {
		writeDomainError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

func (s *Server) handleVerifyBackup(w http.ResponseWriter, r *http.Request) {
	var in struct {
		BackupDir string `json:"backupDir"`
	}
	if err := decodeJSON(r, &in); err != nil {
		writeDomainError(w, r, err)
		return
	}
	m, err := backup.VerifyBackup(r.Context(), in.BackupDir)
	if err != nil {
		writeDomainError(w, r, domain.ValidationError("BACKUP_INVALID", err.Error()))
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
	dec := json.NewDecoder(io.LimitReader(r.Body, 2<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return domain.ValidationError("INVALID_JSON", "malformed or invalid JSON request body")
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
		}
		writeProblem(w, reqID, status, de.Code, de.Message)
		return
	}
	if errors.Is(err, r.Context().Err()) {
		writeProblem(w, reqID, http.StatusRequestTimeout, "REQUEST_CANCELED", "request canceled or timed out")
		return
	}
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
