package imports

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"dev.openportfolio/app/internal/account"
	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/domain"
	"dev.openportfolio/app/internal/ledger"
	"dev.openportfolio/app/internal/money"
	"github.com/google/uuid"
	"os"
	"path/filepath"
)

type UploadedFile struct {
	Filename    string
	ContentType string
	Content     []byte
}

type CreateBatchInput struct {
	SourceType      string
	TargetAccountID string
	CashAccountID   string
	CutoverDate     *string
	Files           []UploadedFile
}

type DocumentView struct {
	ID            string  `json:"id"`
	Filename      string  `json:"filename"`
	SizeBytes     int64   `json:"sizeBytes"`
	SHA256Hash    string  `json:"sha256Hash"`
	ParserVersion string  `json:"parserVersion"`
	ParseStatus   string  `json:"parseStatus"`
	ErrorCode     *string `json:"errorCode,omitempty"`
	ErrorMessage  *string `json:"errorMessage,omitempty"`
}

type ItemView struct {
	ID                  string        `json:"id"`
	DocumentID          string        `json:"documentId"`
	ItemIndex           int           `json:"itemIndex"`
	Status              string        `json:"status"`
	ReasonCode          *string       `json:"reasonCode,omitempty"`
	ReasonMessage       *string       `json:"reasonMessage,omitempty"`
	ExternalReference   *string       `json:"externalReference,omitempty"`
	SemanticFingerprint *string       `json:"semanticFingerprint,omitempty"`
	MatchedEventID      *string       `json:"matchedEventId,omitempty"`
	Resolution          *string       `json:"resolution,omitempty"`
	CommittedEventID    *string       `json:"committedEventId,omitempty"`
	Preview             *ParsedRecord `json:"preview,omitempty"`
}

type BatchTotals struct {
	TotalItems       int    `json:"totalItems"`
	ReadyCount       int    `json:"readyCount"`
	DuplicateCount   int    `json:"duplicateCount"`
	ConflictCount    int    `json:"conflictCount"`
	ErrorCount       int    `json:"errorCount"`
	CommittedCount   int    `json:"committedCount"`
	SkippedCount     int    `json:"skippedCount"`
	NetCashReadyEUR  string `json:"netCashReadyEur"`
}

type BatchView struct {
	ID              string         `json:"id"`
	SourceType      string         `json:"sourceType"`
	TargetAccountID string         `json:"targetAccountId"`
	CashAccountID   string         `json:"cashAccountId"`
	Status          string         `json:"status"`
	CutoverDate     *string        `json:"cutoverDate,omitempty"`
	Version         int64          `json:"version"`
	CommittedAt     *string        `json:"committedAt,omitempty"`
	CreatedAt       string         `json:"createdAt"`
	Totals          BatchTotals    `json:"totals"`
	Documents       []DocumentView `json:"documents"`
	Items           []ItemView     `json:"items"`
}

type CommitInput struct {
	ExpectedVersion int64             `json:"expectedVersion"`
	Resolutions     map[string]string `json:"resolutions,omitempty"` // itemID -> SKIP_AS_DUPLICATE | IMPORT_AS_DISTINCT
}

type CommitResult struct {
	BatchID           string   `json:"batchId"`
	Status            string   `json:"status"`
	Version           int64    `json:"version"`
	CommittedEventIDs []string `json:"committedEventIds"`
	SkippedItemIDs    []string `json:"skippedItemIds"`
	IdempotentReplay  bool     `json:"idempotentReplay"`
}

type Service struct {
	store       *db.Store
	accounts    *account.Service
	ledger      *ledger.Service
	extractor   PdfTextExtractor
	maxFileLen  int
	backupDir   string
	receiptsDir string
}

func NewService(store *db.Store, accounts *account.Service, ledgerSvc *ledger.Service, extractor PdfTextExtractor) *Service {
	if extractor == nil {
		extractor = NewAutoPdfExtractor()
	}
	return &Service{
		store:      store,
		accounts:   accounts,
		ledger:     ledgerSvc,
		extractor:  extractor,
		maxFileLen: DefaultMaxPDFBytes,
	}
}

func (s *Service) SetBackupDir(dir string) {
	s.backupDir = strings.TrimSpace(dir)
}

// SetReceiptsDir configures persistent content-addressed storage for original uploaded PDFs/CSVs (K13).
func (s *Service) SetReceiptsDir(dir string) {
	s.receiptsDir = strings.TrimSpace(dir)
}

// persistOriginalReceipt writes the exact original uploaded document bytes immutably under
// <receiptsDir>/by-hash/<sha256[:2]>/<sha256> using temp-file + fsync + atomic rename (K13).
func (s *Service) persistOriginalReceipt(docHash string, content []byte) error {
	if s.receiptsDir == "" || len(docHash) != 64 {
		return nil
	}
	subDir := filepath.Join(s.receiptsDir, "by-hash", docHash[:2])
	if err := os.MkdirAll(subDir, 0o750); err != nil {
		return fmt.Errorf("create receipts dir: %w", err)
	}
	finalPath := filepath.Join(subDir, docHash)
	if st, err := os.Stat(finalPath); err == nil && st.Mode().IsRegular() && st.Size() == int64(len(content)) {
		return nil
	}
	tmp, err := os.CreateTemp(subDir, ".receipt-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp receipt: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o640); err != nil {
		return err
	}
	if err := os.Rename(tmpName, finalPath); err != nil {
		// On Windows, if another concurrent upload just published the identical immutable hash, verify size.
		if st, sErr := os.Stat(finalPath); sErr == nil && st.Mode().IsRegular() && st.Size() == int64(len(content)) {
			return nil
		}
		return err
	}
	cleanup = false
	return nil
}

// CreatePreviewBatch validates, extracts, classifies duplicates/conflicts, and persists a preview batch
// without modifying the ledger.
func (s *Service) CreatePreviewBatch(ctx context.Context, in CreateBatchInput) (BatchView, error) {
	if len(in.Files) == 0 {
		return BatchView{}, domain.ValidationError("NO_FILES", "at least one file is required")
	}
	if in.SourceType != SourceFlatexPDF && in.SourceType != SourceParqetSyntheticExample {
		return BatchView{}, domain.ValidationError("UNSUPPORTED_SOURCE_TYPE", "sourceType must be FLATEX_PDF or PARQET_HISTORICAL_SYNTHETIC")
	}
	if strings.TrimSpace(in.TargetAccountID) == "" {
		return BatchView{}, domain.ValidationError("MISSING_TARGET_ACCOUNT", "targetAccountId is required")
	}
	cashAcctID := strings.TrimSpace(in.CashAccountID)
	if cashAcctID == "" {
		cashAcctID = in.TargetAccountID
	}

	// Verify target accounts exist before creating preview.
	if _, err := s.accounts.GetAccount(ctx, in.TargetAccountID); err != nil {
		return BatchView{}, err
	}
	if cashAcctID != in.TargetAccountID {
		if _, err := s.accounts.GetAccount(ctx, cashAcctID); err != nil {
			return BatchView{}, err
		}
	}

	batchID := uuid.NewString()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	parserVer := ParserVersionFlatexSynthetic
	cutoverDate := in.CutoverDate
	if cutoverDate != nil && strings.TrimSpace(*cutoverDate) != "" {
		c := strings.TrimSpace(*cutoverDate)
		if _, err := domain.ParseISODate(c); err != nil {
			return BatchView{}, domain.ValidationError("INVALID_CUTOVER_DATE", "cutoverDate must be a valid YYYY-MM-DD calendar date")
		}
		cutoverDate = &c
	}
	if in.SourceType == SourceParqetSyntheticExample {
		parserVer = ParserVersionParqetSynthetic
	}

	// K40 / R18: Validate file limits and execute PDF/CSV extraction COMPLETELY OUTSIDE the SQLite single-writer lock!
	type extractedFile struct {
		file        UploadedFile
		docHash     string
		records     []ParsedRecord
		parseStatus string
		errCode     string
	}
	extracted := make([]extractedFile, 0, len(in.Files))
	for _, f := range in.Files {
		if len(f.Content) > s.maxFileLen {
			return BatchView{}, domain.PayloadTooLargeError("FILE_TOO_LARGE", fmt.Sprintf("file %q exceeds max allowed size of %d bytes", f.Filename, s.maxFileLen))
		}
		docHash := domain.SHA256Hex(f.Content)
		var records []ParsedRecord
		var parseStatus, errCode string
		if in.SourceType == SourceFlatexPDF {
			records, parseStatus, errCode = ParseFlatexSyntheticPDF(ctx, s.extractor, f.Content, f.Filename)
		} else {
			records, parseStatus, errCode = ParseParqetSyntheticCSV(f.Content, f.Filename)
		}
		if s.receiptsDir != "" {
			if err := s.persistOriginalReceipt(docHash, f.Content); err != nil {
				return BatchView{}, fmt.Errorf("persist original receipt: %w", err)
			}
		}
		extracted = append(extracted, extractedFile{
			file:        f,
			docHash:     docHash,
			records:     records,
			parseStatus: parseStatus,
			errCode:     errCode,
		})
	}

	err := s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		// K25: Resolve cutover policy inside tx (account-specific first, then global NULL target).
		if in.SourceType == SourceParqetSyntheticExample && (cutoverDate == nil || *cutoverDate == "") {
			resolvedCutover, err := resolveCutoverPolicyTx(ctx, tx, in.TargetAccountID, SourceParqetSyntheticExample)
			if err != nil {
				return err
			}
			if resolvedCutover != "" {
				c := resolvedCutover
				cutoverDate = &c
			}
		}

		if _, err := tx.ExecContext(ctx, `
			INSERT INTO import_batches (id, source_type, target_account_id, cash_account_id, status, cutover_date, version, created_at, updated_at)
			VALUES (?, ?, ?, ?, 'PREVIEW_READY', ?, 0, ?, ?)
		`, batchID, in.SourceType, in.TargetAccountID, cashAcctID, cutoverDate, now, now); err != nil {
			return err
		}

		// Track fingerprints & references seen within this same batch so in-batch duplicates are also caught.
		seenRefsInBatch := map[string]bool{}
		seenFPInBatch := map[string]bool{}

		itemIdx := 0
		for _, ef := range extracted {
			f := ef.file
			docID := uuid.NewString()
			docHash := ef.docHash
			records := ef.records
			parseStatus := ef.parseStatus
			errCode := ef.errCode

			// Level 1 Deduplication: check if exact file SHA-256 was already committed in an earlier batch.
			var priorCommittedDocID string
			fileAlreadyCommitted := tx.QueryRowContext(ctx, `
				SELECT d.id
				FROM import_documents d
				JOIN import_batches b ON b.id = d.batch_id
				WHERE d.sha256_hash = ? AND b.status = 'COMMITTED' AND b.target_account_id = ?
				LIMIT 1
			`, docHash, in.TargetAccountID).Scan(&priorCommittedDocID) == nil

			var errCodePtr, errMsgPtr *string
			if errCode != "" {
				errCodePtr = &errCode
				if len(records) > 0 && records[0].ReasonMessage != "" {
					m := records[0].ReasonMessage
					errMsgPtr = &m
				}
			}

			if _, err := tx.ExecContext(ctx, `
				INSERT INTO import_documents (id, batch_id, filename, content_type, size_bytes, sha256_hash, parser_version, parse_status, error_code, error_message, created_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			`, docID, batchID, f.Filename, f.ContentType, int64(len(f.Content)), docHash, parserVer, parseStatus, errCodePtr, errMsgPtr, now); err != nil {
				return err
			}

			for rowIdx, rec := range records {
				itemID := uuid.NewString()
				status := rec.ItemStatus
				reasonCode := rec.ReasonCode
				reasonMsg := rec.ReasonMessage
				var matchedEventID *string
				var fpPtr *string

				if status == "READY" {
					fp := domain.SemanticFingerprint(
						in.TargetAccountID,
						string(rec.EventType),
						rec.TradeDate,
						rec.ISIN,
						rec.Quantity,
						rec.GrossEUR,
						"EUR",
						rec.NetCashEUR,
						rec.CashCurrency,
					)
					fpPtr = &fp

					// Level 1: identical file hash or claimed document row already committed
					var claimedEvID string
					rowAlreadyClaimed := tx.QueryRowContext(ctx, `
						SELECT ledger_event_id FROM import_document_row_claims
						WHERE target_account_id = ? AND document_sha256 = ? AND row_index = ?
						LIMIT 1
					`, in.TargetAccountID, docHash, rowIdx).Scan(&claimedEvID) == nil
					if fileAlreadyCommitted || rowAlreadyClaimed {
						status = "DUPLICATE_EXACT"
						reasonCode = "DUPLICATE_FILE_HASH"
						reasonMsg = "Identical document row was already committed for this account"
						if claimedEvID != "" {
							matchedEventID = &claimedEvID
						}
					}

					// Level 2: exact (source_type, primary_account_id, external_reference) match in active ledger
					if status == "READY" && rec.ExternalReference != "" {
						var existingID string
						err := tx.QueryRowContext(ctx, `
							SELECT id FROM ledger_events
							WHERE status = 'POSTED' AND source_type = ? AND primary_account_id = ? AND external_reference = ?
							LIMIT 1
						`, in.SourceType, in.TargetAccountID, rec.ExternalReference).Scan(&existingID)
						if err == nil {
							status = "DUPLICATE_EXACT"
							reasonCode = "DUPLICATE_EXTERNAL_REFERENCE"
							reasonMsg = "External receipt reference already exists in active ledger"
							matchedEventID = &existingID
						} else if seenRefsInBatch[rec.ExternalReference] {
							status = "DUPLICATE_EXACT"
							reasonCode = "DUPLICATE_IN_BATCH_REFERENCE"
							reasonMsg = "Duplicate external reference within the same import batch"
						}
					}

					// Level 3: semantic fingerprint match across sources (or missing external reference) -> CONFLICT_REVIEW
					if status == "READY" {
						var existingID, existingSource string
						err := tx.QueryRowContext(ctx, `
							SELECT id, source_type FROM ledger_events
							WHERE status = 'POSTED' AND primary_account_id = ? AND semantic_fingerprint = ?
							LIMIT 1
						`, in.TargetAccountID, fp).Scan(&existingID, &existingSource)
						if err == nil {
							status = "CONFLICT_REVIEW"
							reasonCode = "SEMANTIC_OVERLAP_CONFLICT"
							reasonMsg = fmt.Sprintf("Booking matches existing %s event by semantic fingerprint; explicit decision required", existingSource)
							matchedEventID = &existingID
						} else if seenFPInBatch[fp] {
							status = "CONFLICT_REVIEW"
							reasonCode = "SIMILAR_IN_BATCH_CONFLICT"
							reasonMsg = "Identical booking fingerprint found earlier in this batch; explicit decision required"
						}
					}

					// Historical cutover check (for Parqet synthetic historical export)
					if status == "READY" && cutoverDate != nil && *cutoverDate != "" && rec.TradeDate > *cutoverDate {
						status = "CONFLICT_REVIEW"
						reasonCode = "AFTER_CUTOVER_DATE"
						reasonMsg = fmt.Sprintf("Trade date %s is after historical cutover date %s; explicit decision required", rec.TradeDate, *cutoverDate)
					}

					if rec.ExternalReference != "" {
						seenRefsInBatch[rec.ExternalReference] = true
					}
					seenFPInBatch[fp] = true
				}

				payloadBytes, _ := json.Marshal(rec)
				var extRefPtr, rcPtr, rmPtr *string
				if rec.ExternalReference != "" {
					r := rec.ExternalReference
					extRefPtr = &r
				}
				if reasonCode != "" {
					rc := reasonCode
					rcPtr = &rc
				}
				if reasonMsg != "" {
					rm := reasonMsg
					rmPtr = &rm
				}

				if _, err := tx.ExecContext(ctx, `
					INSERT INTO import_items (
						id, batch_id, document_id, item_index, status, reason_code, reason_message,
						external_reference, semantic_fingerprint, matched_event_id, resolution, preview_payload_json, created_at
					) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, ?, ?)
				`, itemID, batchID, docID, itemIdx, status, rcPtr, rmPtr, extRefPtr, fpPtr, matchedEventID, string(payloadBytes), now); err != nil {
					return err
				}
				itemIdx++
			}
		}
		return nil
	})
	if err != nil {
		return BatchView{}, err
	}
	return s.GetBatch(ctx, batchID)
}

func (s *Service) GetBatch(ctx context.Context, batchID string) (BatchView, error) {
	var b BatchView
	err := s.store.ReadDB().QueryRowContext(ctx, `
		SELECT id, source_type, target_account_id, COALESCE(cash_account_id, target_account_id), status, cutover_date, version, committed_at, created_at
		FROM import_batches WHERE id = ?
	`, batchID).Scan(&b.ID, &b.SourceType, &b.TargetAccountID, &b.CashAccountID, &b.Status, &b.CutoverDate, &b.Version, &b.CommittedAt, &b.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return BatchView{}, domain.NotFoundError("BATCH_NOT_FOUND", "import batch not found")
	}
	if err != nil {
		return BatchView{}, err
	}

	docRows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT id, filename, size_bytes, sha256_hash, parser_version, parse_status, error_code, error_message
		FROM import_documents WHERE batch_id = ? ORDER BY created_at ASC, id ASC
	`, batchID)
	if err != nil {
		return BatchView{}, err
	}
	defer docRows.Close()
	b.Documents = []DocumentView{}
	for docRows.Next() {
		var d DocumentView
		if err := docRows.Scan(&d.ID, &d.Filename, &d.SizeBytes, &d.SHA256Hash, &d.ParserVersion, &d.ParseStatus, &d.ErrorCode, &d.ErrorMessage); err != nil {
			return BatchView{}, err
		}
		b.Documents = append(b.Documents, d)
	}
	if err := docRows.Err(); err != nil {
		return BatchView{}, err
	}

	itemRows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT id, document_id, item_index, status, reason_code, reason_message,
		       external_reference, semantic_fingerprint, matched_event_id, resolution, committed_event_id, preview_payload_json
		FROM import_items WHERE batch_id = ? ORDER BY item_index ASC
	`, batchID)
	if err != nil {
		return BatchView{}, err
	}
	defer itemRows.Close()

	b.Items = []ItemView{}
	readyCash := money.Zero()
	for itemRows.Next() {
		var it ItemView
		var payloadJSON sql.NullString
		if err := itemRows.Scan(&it.ID, &it.DocumentID, &it.ItemIndex, &it.Status, &it.ReasonCode, &it.ReasonMessage,
			&it.ExternalReference, &it.SemanticFingerprint, &it.MatchedEventID, &it.Resolution, &it.CommittedEventID, &payloadJSON); err != nil {
			return BatchView{}, err
		}
		if payloadJSON.Valid && payloadJSON.String != "" {
			var p ParsedRecord
			if json.Unmarshal([]byte(payloadJSON.String), &p) == nil {
				it.Preview = &p
			}
		}
		b.Totals.TotalItems++
		switch it.Status {
		case "READY":
			b.Totals.ReadyCount++
			if it.Preview != nil && it.Preview.NetCashEUR != "" {
				if d, err := money.Parse(it.Preview.NetCashEUR); err == nil {
					readyCash, _ = readyCash.Add(d)
				}
			}
		case "DUPLICATE_EXACT":
			b.Totals.DuplicateCount++
		case "CONFLICT_REVIEW":
			b.Totals.ConflictCount++
		case "COMMITTED":
			b.Totals.CommittedCount++
		case "SKIPPED":
			b.Totals.SkippedCount++
		default:
			b.Totals.ErrorCount++
		}
		b.Items = append(b.Items, it)
	}
	if err := itemRows.Err(); err != nil {
		return BatchView{}, err
	}
	b.Totals.NetCashReadyEUR, _ = readyCash.FormatAmount2()
	return b, nil
}

func (s *Service) ListBatches(ctx context.Context, limit int) ([]BatchView, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	rows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT id FROM import_batches ORDER BY created_at DESC, id DESC LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	out := make([]BatchView, 0, len(ids))
	for _, id := range ids {
		bv, err := s.GetBatch(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, bv)
	}
	return out, nil
}

// CommitBatch atomically commits all READY (and explicitly resolved IMPORT_AS_DISTINCT) items in the batch.
// Protected by BEGIN IMMEDIATE, Idempotency-Key replay/mismatch detection, optimistic version check,
// and PostgreSQL/SQLite partial unique index on active external references.
func (s *Service) CommitBatch(ctx context.Context, batchID string, in CommitInput, idempotencyKey string) (CommitResult, error) {
	if strings.TrimSpace(idempotencyKey) == "" {
		return CommitResult{}, domain.ValidationError("MISSING_IDEMPOTENCY_KEY", "Idempotency-Key header is required for atomic import commit")
	}

	reqBytes, _ := json.Marshal(in)
	reqHash := domain.SHA256Hex(reqBytes)
	scopeKey := "import:commit:" + batchID

	var result CommitResult
	var didWrite bool

	err := s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		// 1. Check Idempotency-Key inside the write lock.
		var storedHash, storedBody string
		err := tx.QueryRowContext(ctx, `
			SELECT request_hash, response_body FROM idempotency_keys
			WHERE scope_key = ? AND idempotency_key = ?
		`, scopeKey, idempotencyKey).Scan(&storedHash, &storedBody)
		if err == nil {
			if storedHash != reqHash {
				return domain.ConflictError("IDEMPOTENCY_KEY_REUSED_WITH_DIFFERENT_PAYLOAD",
					"Idempotency-Key was already used with a different commit payload")
			}
			if err := json.Unmarshal([]byte(storedBody), &result); err != nil {
				return err
			}
			result.IdempotentReplay = true
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}

		// 2. Load batch state and validate status + optimistic version.
		var sourceType, targetAcctID, cashAcctID, status string
		var version int64
		err = tx.QueryRowContext(ctx, `
			SELECT source_type, target_account_id, COALESCE(cash_account_id, target_account_id), status, version
			FROM import_batches WHERE id = ?
		`, batchID).Scan(&sourceType, &targetAcctID, &cashAcctID, &status, &version)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.NotFoundError("BATCH_NOT_FOUND", "import batch not found")
		}
		if err != nil {
			return err
		}
		if status == "COMMITTED" {
			return domain.ConflictError("BATCH_ALREADY_COMMITTED", "import batch has already been committed")
		}
		if version != in.ExpectedVersion {
			return domain.PreconditionError("BATCH_VERSION_MISMATCH",
				fmt.Sprintf("expected batch version %d, current version %d", in.ExpectedVersion, version))
		}

		// 3. Load all items in deterministic order together with their document SHA-256 and per-document row index (K03).
		rows, err := tx.QueryContext(ctx, `
			SELECT ii.id, ii.document_id, ii.item_index, d.sha256_hash, ii.status, ii.external_reference, ii.semantic_fingerprint, ii.preview_payload_json
			FROM import_items ii
			JOIN import_documents d ON d.id = ii.document_id
			WHERE ii.batch_id = ?
			ORDER BY ii.item_index ASC
		`, batchID)
		if err != nil {
			return err
		}
		type rawItem struct {
			id      string
			docID   string
			itemIdx int
			docRow  int
			docHash string
			status  string
			extRef  sql.NullString
			fp      sql.NullString
			payload sql.NullString
		}
		var items []rawItem
		docRowCounters := map[string]int{}
		for rows.Next() {
			var it rawItem
			if err := rows.Scan(&it.id, &it.docID, &it.itemIdx, &it.docHash, &it.status, &it.extRef, &it.fp, &it.payload); err != nil {
				rows.Close()
				return err
			}
			it.docRow = docRowCounters[it.docID]
			docRowCounters[it.docID]++
			items = append(items, it)
		}
		if err := rows.Close(); err != nil {
			return err
		}

		// Re-load current effective cutover policy at commit time inside the writer tx (K03 / K25).
		var activeCutover string
		var batchCutover sql.NullString
		_ = tx.QueryRowContext(ctx, `SELECT cutover_date FROM import_batches WHERE id = ?`, batchID).Scan(&batchCutover)
		if batchCutover.Valid && strings.TrimSpace(batchCutover.String) != "" {
			activeCutover = strings.TrimSpace(batchCutover.String)
		}
		if sourceType == SourceParqetSyntheticExample {
			policyCutover, err := resolveCutoverPolicyTx(ctx, tx, targetAcctID, SourceParqetSyntheticExample)
			if err != nil {
				return err
			}
			if policyCutover != "" && (activeCutover == "" || policyCutover < activeCutover) {
				activeCutover = policyCutover
			}
		}

		// 4. Verify all CONFLICT_REVIEW items have explicit valid resolutions before mutating anything.
		for _, it := range items {
			if it.status == "CONFLICT_REVIEW" {
				res := ""
				if in.Resolutions != nil {
					res = in.Resolutions[it.id]
				}
				if res != "SKIP_AS_DUPLICATE" && res != "IMPORT_AS_DISTINCT" {
					return domain.ValidationError("UNRESOLVED_CONFLICTS",
						fmt.Sprintf("item %s requires explicit conflict resolution (SKIP_AS_DUPLICATE or IMPORT_AS_DISTINCT)", it.id))
				}
			}
		}

		now := time.Now().UTC().Format(time.RFC3339Nano)
		committedEventIDs := []string{}
		skippedItemIDs := []string{}
		seenFPsInCommit := map[string]bool{}

		for _, it := range items {
			shouldCommit := false
			var resolutionPtr *string

			switch it.status {
			case "READY":
				shouldCommit = true
			case "CONFLICT_REVIEW":
				res := in.Resolutions[it.id]
				resolutionPtr = &res
				if res == "IMPORT_AS_DISTINCT" {
					shouldCommit = true
				} else {
					skippedItemIDs = append(skippedItemIDs, it.id)
					if _, err := tx.ExecContext(ctx, `UPDATE import_items SET status = 'SKIPPED', resolution = ? WHERE id = ?`, res, it.id); err != nil {
						return err
					}
					continue
				}
			case "DUPLICATE_EXACT", "UNSUPPORTED_FORMAT", "PARSE_FAILED", "VALIDATION_FAILED":
				skippedItemIDs = append(skippedItemIDs, it.id)
				if _, err := tx.ExecContext(ctx, `UPDATE import_items SET status = 'SKIPPED' WHERE id = ?`, it.id); err != nil {
					return err
				}
				continue
			}

			if !shouldCommit {
				continue
			}

			var rec ParsedRecord
			if err := json.Unmarshal([]byte(it.payload.String), &rec); err != nil {
				return domain.ValidationError("CORRUPT_PREVIEW_PAYLOAD", err.Error())
			}

			// K03 / R3 / K25 / K26: Re-validate ALL deduplication & cutover invariants inside the writer tx!
			// (a) Active external reference check first (preserves K26 DUPLICATE_EXTERNAL_REFERENCE).
			if it.extRef.Valid && strings.TrimSpace(it.extRef.String) != "" {
				var existingRefID string
				if err := tx.QueryRowContext(ctx, `
					SELECT id FROM ledger_events
					WHERE status = 'POSTED' AND source_type = ? AND primary_account_id = ? AND external_reference = ?
					LIMIT 1
				`, sourceType, targetAcctID, strings.TrimSpace(it.extRef.String)).Scan(&existingRefID); err == nil {
					return domain.ConflictError("DUPLICATE_EXTERNAL_REFERENCE",
						"an active ledger event with the same source and external reference already exists")
				}
			}

			// (b) Document-row uniqueness claim check (catches R3 serial & parallel commits of same file without external ID).
			var existingClaimEventID string
			if err := tx.QueryRowContext(ctx, `
				SELECT ledger_event_id FROM import_document_row_claims
				WHERE target_account_id = ? AND document_sha256 = ? AND row_index = ?
				LIMIT 1
			`, targetAcctID, it.docHash, it.docRow).Scan(&existingClaimEventID); err == nil {
				return domain.ConflictError("DUPLICATE_DOCUMENT_ROW",
					"this document row was already committed for this account; refresh preview before retrying")
			}

			// (c) Cutover policy change after preview (if item was READY without explicit IMPORT_AS_DISTINCT).
			if it.status == "READY" && activeCutover != "" && rec.TradeDate > activeCutover {
				return domain.ConflictError("IMPORT_PREVIEW_STALE",
					fmt.Sprintf("item trade date %s is now after active cutover date %s; refresh preview and resolve explicitly", rec.TradeDate, activeCutover))
			}

			// (d) New semantic overlap appearing between preview and commit (when item was READY, not explicitly resolved).
			if it.status == "READY" && it.fp.Valid && it.fp.String != "" {
				var existingFPID string
				if err := tx.QueryRowContext(ctx, `
					SELECT id FROM ledger_events
					WHERE status = 'POSTED' AND primary_account_id = ? AND semantic_fingerprint = ?
					LIMIT 1
				`, targetAcctID, it.fp.String).Scan(&existingFPID); err == nil || seenFPsInCommit[it.fp.String] {
					return domain.ConflictError("IMPORT_CONFLICT_CHANGED",
						"a matching booking appeared in the ledger after preview was created; refresh preview and resolve conflict explicitly")
				}
			}

			// Upsert instrument by ISIN when present.
			var instID *string
			if rec.ISIN != "" {
				inst, err := s.accounts.UpsertInstrumentByISIN(ctx, tx, rec.ISIN, rec.InstrumentName, rec.AssetClass)
				if err != nil {
					return err
				}
				idCopy := inst.ID
				instID = &idCopy
			}

			legs, err := buildLegsFromParsed(rec, targetAcctID, cashAcctID, instID)
			if err != nil {
				return err
			}

			var extRefPtr *string
			if it.extRef.Valid && it.extRef.String != "" {
				r := it.extRef.String
				extRefPtr = &r
			}
			var valDatePtr *string
			if rec.ValueDate != "" {
				vd := rec.ValueDate
				valDatePtr = &vd
			}
			batchIDCopy := batchID
			itemIDCopy := it.id

			ev, err := s.ledger.PostEventTx(ctx, tx, ledger.PostEventInput{
				EventType:           rec.EventType,
				TradeDate:           rec.TradeDate,
				BookingDate:         rec.TradeDate,
				ValueDate:           valDatePtr,
				PrimaryAccountID:    targetAcctID,
				SourceType:          sourceType,
				ExternalReference:   extRefPtr,
				ImportBatchID:       &batchIDCopy,
				ImportItemID:        &itemIDCopy,
				Legs:                legs,
				FingerprintOverride: it.fp.String,
			})
			if err != nil {
				return err
			}

			// Atomically record document-row claim in SQLite so no concurrent/subsequent preview can ever re-book it (K03).
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO import_document_row_claims (
					id, target_account_id, document_sha256, row_index, source_type,
					ledger_event_id, import_batch_id, import_item_id, created_at
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			`, uuid.NewString(), targetAcctID, it.docHash, it.docRow, sourceType, ev.ID, batchID, it.id, now); err != nil {
				if strings.Contains(strings.ToLower(err.Error()), "unique") {
					return domain.ConflictError("DUPLICATE_DOCUMENT_ROW", "this document row was already committed for this account")
				}
				return err
			}
			if it.fp.Valid && it.fp.String != "" {
				seenFPsInCommit[it.fp.String] = true
			}

			committedEventIDs = append(committedEventIDs, ev.ID)
			if _, err := tx.ExecContext(ctx, `
				UPDATE import_items SET status = 'COMMITTED', resolution = ?, committed_event_id = ? WHERE id = ?
			`, resolutionPtr, ev.ID, it.id); err != nil {
				return err
			}
		}

		newVersion := version + 1
		if _, err := tx.ExecContext(ctx, `
			UPDATE import_batches SET status = 'COMMITTED', version = ?, committed_at = ?, updated_at = ?
			WHERE id = ? AND version = ?
		`, newVersion, now, now, batchID, version); err != nil {
			return err
		}

		result = CommitResult{
			BatchID:           batchID,
			Status:            "COMMITTED",
			Version:           newVersion,
			CommittedEventIDs: committedEventIDs,
			SkippedItemIDs:    skippedItemIDs,
			IdempotentReplay:  false,
		}
		respBytes, err := json.Marshal(result)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO idempotency_keys (scope_key, idempotency_key, request_hash, response_status, response_body, created_at)
			VALUES (?, ?, ?, 200, ?, ?)
		`, scopeKey, idempotencyKey, reqHash, string(respBytes), now); err != nil {
			return err
		}
		didWrite = true
		return nil
	})
	if err != nil {
		return CommitResult{}, err
	}

	// Keep WAL bounded without forcing unnecessary TRUNCATE fsync I/O on small commits.
	if didWrite {
		_, _ = s.store.CheckpointIfWALExceeds(ctx, db.DefaultWALThresholdBytes)
	}
	return result, nil
}

func buildLegsFromParsed(rec ParsedRecord, depotAccountID, cashAccountID string, instID *string) ([]ledger.LegInput, error) {
	var legs []ledger.LegInput
	var fxPtr, fxConvPtr, origAmtPtr, origCcyPtr *string
	if rec.FXRate != "" {
		f := rec.FXRate
		fxPtr = &f
	}
	if rec.FXConvention != "" {
		fc := rec.FXConvention
		fxConvPtr = &fc
	}
	if rec.GrossOriginal != "" && rec.TradeCurrency != "" && rec.TradeCurrency != rec.CashCurrency {
		oa := rec.GrossOriginal
		oc := rec.TradeCurrency
		origAmtPtr = &oa
		origCcyPtr = &oc
	}

	switch rec.EventType {
	case ledger.EventBuy, ledger.EventSell:
		q := rec.Quantity
		p := rec.UnitPrice
		legs = append(legs, ledger.LegInput{
			AccountID:        depotAccountID,
			InstrumentID:     instID,
			LegRole:          ledger.LegPosition,
			Quantity:         &q,
			UnitPrice:        &p,
			Amount:           rec.GrossEUR,
			Currency:         rec.CashCurrency,
			OriginalAmount:   origAmtPtr,
			OriginalCurrency: origCcyPtr,
			FXRate:           fxPtr,
			FXConvention:     fxConvPtr,
		})
	case ledger.EventDividend:
		legs = append(legs, ledger.LegInput{
			AccountID:        depotAccountID,
			InstrumentID:     instID,
			LegRole:          ledger.LegGrossIncome,
			Amount:           rec.GrossEUR,
			Currency:         rec.CashCurrency,
			OriginalAmount:   origAmtPtr,
			OriginalCurrency: origCcyPtr,
			FXRate:           fxPtr,
			FXConvention:     fxConvPtr,
		})
	}

	if rec.FeeEUR != "" {
		if d, err := money.Parse(rec.FeeEUR); err == nil && !d.IsZero() {
			sub := "BROKER_FEE"
			legs = append(legs, ledger.LegInput{
				AccountID: cashAccountID,
				LegRole:   ledger.LegFee,
				Amount:    rec.FeeEUR,
				Currency:  rec.CashCurrency,
				Subtype:   &sub,
			})
		}
	}
	if rec.WithholdingTaxEUR != "" {
		if d, err := money.Parse(rec.WithholdingTaxEUR); err == nil && !d.IsZero() {
			sub := "WITHHOLDING"
			legs = append(legs, ledger.LegInput{
				AccountID: cashAccountID,
				LegRole:   ledger.LegTax,
				Amount:    rec.WithholdingTaxEUR,
				Currency:  rec.CashCurrency,
				Subtype:   &sub,
			})
		}
	}
	if rec.DomesticTaxEUR != "" {
		if d, err := money.Parse(rec.DomesticTaxEUR); err == nil && !d.IsZero() {
			sub := "KEST"
			legs = append(legs, ledger.LegInput{
				AccountID: cashAccountID,
				LegRole:   ledger.LegTax,
				Amount:    rec.DomesticTaxEUR,
				Currency:  rec.CashCurrency,
				Subtype:   &sub,
			})
		}
	}

	legs = append(legs, ledger.LegInput{
		AccountID: cashAccountID,
		LegRole:   ledger.LegCash,
		Amount:    rec.NetCashEUR,
		Currency:  rec.CashCurrency,
	})
	return legs, nil
}
