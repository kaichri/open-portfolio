package coinbase

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"dev.openportfolio/app/internal/account"
	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/domain"
	"dev.openportfolio/app/internal/ledger"
	"dev.openportfolio/app/internal/marketdata"
	"dev.openportfolio/app/internal/money"
	"github.com/google/uuid"
)

type Service struct {
	store       *db.Store
	accounts    *account.Service
	ledger      *ledger.Service
	marketdata  *marketdata.Service
	client      ReadOnlyClient
	receiptsDir string
	syncMu      sync.Mutex
}

func NewService(store *db.Store, acctSvc *account.Service, ledgerSvc *ledger.Service, mdSvc *marketdata.Service, client ReadOnlyClient) *Service {
	if client == nil {
		client = NewReadOnlyHTTPClient("", "")
	}
	return &Service{
		store:      store,
		accounts:   acctSvc,
		ledger:     ledgerSvc,
		marketdata: mdSvc,
		client:     client,
	}
}

func (s *Service) SetClient(c ReadOnlyClient) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	if c != nil {
		s.client = c
	}
}

// SetReceiptsDir configures persistent content-addressed storage for uploaded Coinbase fallback CSVs (K13).
func (s *Service) SetReceiptsDir(dir string) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	s.receiptsDir = strings.TrimSpace(dir)
}

func (s *Service) persistOriginalCSV(csvBytes []byte) error {
	if s.receiptsDir == "" || len(csvBytes) == 0 {
		return nil
	}
	docHash := domain.SHA256Hex(csvBytes)
	subDir := filepath.Join(s.receiptsDir, "by-hash", docHash[:2])
	if err := os.MkdirAll(subDir, 0o750); err != nil {
		return fmt.Errorf("create receipts dir: %w", err)
	}
	finalPath := filepath.Join(subDir, docHash)
	if st, err := os.Stat(finalPath); err == nil && st.Mode().IsRegular() && st.Size() == int64(len(csvBytes)) {
		return nil
	}
	tmp, err := os.CreateTemp(subDir, ".cbcsv-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(csvBytes); err != nil {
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
		if st, sErr := os.Stat(finalPath); sErr == nil && st.Mode().IsRegular() && st.Size() == int64(len(csvBytes)) {
			return nil
		}
		return err
	}
	cleanup = false
	return nil
}

type checkpointState struct {
	exists       bool
	cursorValue  string
	pendingFloor string
	version      int64
}

type preparedTx struct {
	tx            ExternalTransaction
	idKind        IDKind
	extID         string
	obsTime       time.Time
	obsNorm       string
	tradeDate     string
	assetSym      string
	assetNet      string
	toAssetSym    string
	toAssetNet    string
	qtyDec        money.Decimal
	unitDec       money.Decimal
	grossDec      money.Decimal
	feeDec        money.Decimal
	netDec        money.Decimal
	toQtyDec      money.Decimal
	toUnitDec     money.Decimal
	toGrossDec    money.Decimal
	payloadHash   string
	effectiveKind TxKind
	isEURCash     bool
}

// GetStatus returns the complete Coinbase sync, conflict, and balance reconciliation status for the UI and REST API.
func (s *Service) GetStatus(ctx context.Context) (StatusResponse, error) {
	runs, err := s.listSyncRuns(ctx, 20)
	if err != nil {
		return StatusResponse{}, err
	}
	reconciliations, err := s.listLatestReconciliation(ctx)
	if err != nil {
		return StatusResponse{}, err
	}
	pending, err := s.listPendingTransfers(ctx, true)
	if err != nil {
		return StatusResponse{}, err
	}
	conflicts, err := s.listOpenConflicts(ctx, 50)
	if err != nil {
		return StatusResponse{}, err
	}

	var latestRun *SyncRun
	var lastCursor *string
	if len(runs) > 0 {
		r := runs[0]
		latestRun = &r
	}

	// Prefer the durable sync_checkpoints cursor over legacy sync_runs rows (K42).
	var cpCursor sql.NullString
	if err := s.store.ReadDB().QueryRowContext(ctx, `
		SELECT cursor_value FROM sync_checkpoints
		WHERE provider = ? AND cursor_value IS NOT NULL AND cursor_value != ''
		ORDER BY updated_at DESC LIMIT 1
	`, ProviderAPI).Scan(&cpCursor); err == nil && cpCursor.Valid && cpCursor.String != "" {
		c := cpCursor.String
		lastCursor = &c
	} else {
		for _, run := range runs {
			if run.Provider == ProviderAPI && run.CursorTo != nil && *run.CursorTo != "" {
				c := *run.CursorTo
				lastCursor = &c
				break
			}
		}
	}

	disabledReason := ""
	if !s.client.IsConfigured() {
		disabledReason = "Coinbase-Live-API ist bis zum Abschluss des privaten Integrationsnachweises IN-05 gesperrt. Bitte den lokalen CSV-Fallback verwenden."
	}

	return StatusResponse{
		ProviderName:           s.client.ProviderName(),
		ReadOnly:               true,
		APIConfigured:          s.client.IsConfigured(),
		SyntheticMode:          s.client.IsSynthetic(),
		LiveModeDisabledReason: disabledReason,
		CSVFallbackReady:       true,
		LastCursor:             lastCursor,
		LatestRun:              latestRun,
		Runs:                   runs,
		Reconciliation:         reconciliations,
		PendingTransfers:       pending,
		Conflicts:              conflicts,
	}, nil
}

// Sync runs a read-only Coinbase API sync (INCREMENTAL, BACKFILL, or RECONCILE) idempotently,
// committing each fetched page atomically with durable checkpoints, authoritative identity tracking,
// conflict preservation, pending transfer tracking, and per-asset balance reconciliation (K04/K14/K15/K17/K42/K48).
func (s *Service) Sync(ctx context.Context, mode string) (SyncResult, error) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()

	m := strings.ToUpper(strings.TrimSpace(mode))
	if m == "" {
		m = "INCREMENTAL"
	}
	if m != "INCREMENTAL" && m != "BACKFILL" && m != "RECONCILE" {
		return SyncResult{}, domain.ValidationError("INVALID_SYNC_MODE", "mode must be INCREMENTAL, BACKFILL, or RECONCILE")
	}
	// K14: Reject unverified/disabled live mode BEFORE any DB account creation or sync_runs write.
	if !s.client.IsConfigured() {
		return SyncResult{}, domain.PreconditionError("COINBASE_LIVE_MODE_DISABLED",
			"Coinbase live API mode is disabled pending IN-05 verification; use CSV fallback or explicit synthetic development mode")
	}

	cryptoAcct, cashAcct, err := s.findOrCreateCoinbaseAccounts(ctx)
	if err != nil {
		return SyncResult{}, err
	}

	cp, err := s.loadCheckpoint(ctx, ProviderAPI, cryptoAcct.ID)
	if err != nil {
		return SyncResult{}, err
	}

	var fetchCursor string
	if m == "INCREMENTAL" {
		fetchCursor = effectiveFetchCursor(cp)
	}

	startedAt := time.Now().UTC().Format(time.RFC3339Nano)
	run := SyncRun{
		ID:        uuid.NewString(),
		Provider:  ProviderAPI,
		Mode:      m,
		Status:    "RUNNING",
		StartedAt: startedAt,
	}
	if fetchCursor != "" {
		cf := fetchCursor
		run.CursorFrom = &cf
	}

	if err := s.insertSyncRun(ctx, run); err != nil {
		return SyncResult{}, err
	}

	if m != "RECONCILE" {
		if pagedClient, ok := s.client.(PagedReadOnlyClient); ok {
			pageToken := ""
			seenTokens := map[string]bool{}
			for pageNum := 0; pageNum < 1000; pageNum++ {
				// Fetch strictly OUTSIDE the SQLite writer lock (K42).
				page, err := pagedClient.FetchTransactionsPage(ctx, fetchCursor, pageToken)
				if err != nil {
					s.failSyncRun(ctx, &run, "FETCH_FAILED", sanitizeSyncError(err))
					return SyncResult{Run: run}, err
				}
				cp, err = s.ingestBatchAtomic(ctx, ProviderAPI, cryptoAcct, cashAcct, page.Transactions, page.NextCursor, cp, &run, true)
				if err != nil {
					s.failSyncRun(ctx, &run, "INGEST_FAILED", sanitizeSyncError(err))
					return SyncResult{Run: run}, err
				}
				if !page.HasMore || page.NextPageToken == "" {
					break
				}
				if seenTokens[page.NextPageToken] {
					err := domain.ValidationError("PAGINATION_LOOP_DETECTED", "provider returned repeated pagination token")
					s.failSyncRun(ctx, &run, "FETCH_FAILED", sanitizeSyncError(err))
					return SyncResult{Run: run}, err
				}
				seenTokens[page.NextPageToken] = true
				pageToken = page.NextPageToken
			}
		} else {
			// Single-page client: fetch OUTSIDE the SQLite writer lock.
			txs, nextCursor, err := s.client.FetchTransactions(ctx, fetchCursor)
			if err != nil {
				s.failSyncRun(ctx, &run, "FETCH_FAILED", sanitizeSyncError(err))
				return SyncResult{Run: run}, err
			}
			cp, err = s.ingestBatchAtomic(ctx, ProviderAPI, cryptoAcct, cashAcct, txs, nextCursor, cp, &run, true)
			if err != nil {
				s.failSyncRun(ctx, &run, "INGEST_FAILED", sanitizeSyncError(err))
				return SyncResult{Run: run}, err
			}
		}
		if cp.cursorValue != "" {
			nc := cp.cursorValue
			run.CursorTo = &nc
		}
	}

	reconciliations, err := s.reconcileBalancesLocked(ctx, run.ID, cryptoAcct, cashAcct)
	if err != nil {
		s.failSyncRun(ctx, &run, "RECONCILE_FAILED", sanitizeSyncError(err))
		return SyncResult{Run: run}, err
	}

	run.Status = "COMPLETED"
	if run.ItemsPending > 0 || run.ItemsConflict > 0 {
		run.Status = "PARTIAL"
	}
	finished := time.Now().UTC().Format(time.RFC3339Nano)
	run.FinishedAt = &finished
	if err := s.updateSyncRun(ctx, run); err != nil {
		return SyncResult{}, err
	}

	_, _ = s.store.CheckpointIfWALExceeds(ctx, db.DefaultWALThresholdBytes)

	pending, _ := s.listPendingTransfers(ctx, true)
	conflicts, _ := s.listOpenConflicts(ctx, 50)
	return SyncResult{
		Run:            run,
		Reconciliation: reconciliations,
		Pending:        pending,
		Conflicts:      conflicts,
	}, nil
}

// ImportCSVFallback parses a Coinbase CSV statement, pre-validates every row before touching the DB (K48),
// and ingests the entire CSV in a single atomic transaction with authoritative/cross-source identity checks (K04/K15).
func (s *Service) ImportCSVFallback(ctx context.Context, filename string, csvBytes []byte) (SyncResult, error) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()

	txs, err := ParseCoinbaseCSV(csvBytes, filename)
	if err != nil {
		return SyncResult{}, err
	}
	// Pre-validate EVERY transaction before creating accounts or sync_runs so invalid rows leave zero side effects (K48).
	if _, err := prepareTransactions(ProviderCSV, txs); err != nil {
		return SyncResult{}, err
	}
	if err := s.persistOriginalCSV(csvBytes); err != nil {
		return SyncResult{}, fmt.Errorf("persist coinbase csv receipt: %w", err)
	}

	cryptoAcct, cashAcct, err := s.findOrCreateCoinbaseAccounts(ctx)
	if err != nil {
		return SyncResult{}, err
	}

	startedAt := time.Now().UTC().Format(time.RFC3339Nano)
	run := SyncRun{
		ID:        uuid.NewString(),
		Provider:  ProviderCSV,
		Mode:      "CSV_FALLBACK",
		Status:    "RUNNING",
		StartedAt: startedAt,
	}
	if err := s.insertSyncRun(ctx, run); err != nil {
		return SyncResult{}, err
	}

	cp, err := s.loadCheckpoint(ctx, ProviderCSV, cryptoAcct.ID)
	if err != nil {
		s.failSyncRun(ctx, &run, "CHECKPOINT_LOAD_FAILED", sanitizeSyncError(err))
		return SyncResult{Run: run}, err
	}

	if _, err := s.ingestBatchAtomic(ctx, ProviderCSV, cryptoAcct, cashAcct, txs, "", cp, &run, false); err != nil {
		s.failSyncRun(ctx, &run, "CSV_INGEST_FAILED", sanitizeSyncError(err))
		return SyncResult{Run: run}, err
	}

	var reconciliations []ReconciliationRow
	if s.client.IsConfigured() {
		reconciliations, _ = s.reconcileBalancesLocked(ctx, run.ID, cryptoAcct, cashAcct)
	}

	run.Status = "COMPLETED"
	if run.ItemsPending > 0 || run.ItemsConflict > 0 {
		run.Status = "PARTIAL"
	}
	finished := time.Now().UTC().Format(time.RFC3339Nano)
	run.FinishedAt = &finished
	if err := s.updateSyncRun(ctx, run); err != nil {
		return SyncResult{}, err
	}
	_, _ = s.store.CheckpointIfWALExceeds(ctx, db.DefaultWALThresholdBytes)

	pending, _ := s.listPendingTransfers(ctx, true)
	conflicts, _ := s.listOpenConflicts(ctx, 50)
	return SyncResult{
		Run:            run,
		Reconciliation: reconciliations,
		Pending:        pending,
		Conflicts:      conflicts,
	}, nil
}

// ReconcileBalances compares OpenPortfolio's deterministic SQLite ledger balances per asset against
// the external Coinbase balances as of the external snapshot date (K17).
// It NEVER creates automatic adjustment ledger bookings.
func (s *Service) ReconcileBalances(ctx context.Context, syncRunID string) ([]ReconciliationRow, error) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()

	if !s.client.IsConfigured() {
		return nil, domain.PreconditionError("COINBASE_LIVE_MODE_DISABLED",
			"Coinbase live API balance reconciliation is disabled pending IN-05 verification")
	}
	cryptoAcct, cashAcct, err := s.findOrCreateCoinbaseAccounts(ctx)
	if err != nil {
		return nil, err
	}
	return s.reconcileBalancesLocked(ctx, syncRunID, cryptoAcct, cashAcct)
}

func (s *Service) reconcileBalancesLocked(ctx context.Context, syncRunID string, cryptoAcct, cashAcct account.Account) ([]ReconciliationRow, error) {
	extBalances, asOfRaw, err := s.client.FetchBalances(ctx)
	if err != nil {
		return nil, err
	}
	var asOfTime time.Time
	var asOf string
	if strings.TrimSpace(asOfRaw) == "" {
		asOfTime = time.Now().UTC()
		asOf = asOfTime.Format(time.RFC3339)
	} else {
		t, norm, err := NormalizeTimestampUTC(asOfRaw)
		if err != nil {
			return nil, err
		}
		asOfTime = t
		asOf = norm
	}
	asOfDate := asOfTime.Format("2006-01-02")

	// Read instruments, as-of ledger balances, and open pending transfers inside ONE consistent read snapshot.
	instByID := map[string]account.Instrument{}
	instsBySym := map[string][]account.Instrument{}
	ledgerCryptoQty := map[string]money.Decimal{}
	ledgerCashEUR := money.Zero()
	pendingBySym := map[string]money.Decimal{}

	if err := s.store.WithReadTx(ctx, func(ctx context.Context, rtx *sql.Tx) error {
		iRows, err := rtx.QueryContext(ctx, `
			SELECT id, name, asset_class, isin, wkn, crypto_network, crypto_asset_id, quantity_scale, created_at
			FROM instruments ORDER BY created_at ASC, id ASC
		`)
		if err != nil {
			return err
		}
		for iRows.Next() {
			var inst account.Instrument
			if err := iRows.Scan(&inst.ID, &inst.Name, &inst.AssetClass, &inst.ISIN, &inst.WKN, &inst.CryptoNetwork, &inst.CryptoAssetID, &inst.QuantityScale, &inst.CreatedAt); err != nil {
				iRows.Close()
				return err
			}
			instByID[inst.ID] = inst
			if inst.CryptoAssetID != nil && *inst.CryptoAssetID != "" {
				sym := strings.ToUpper(*inst.CryptoAssetID)
				instsBySym[sym] = append(instsBySym[sym], inst)
			}
		}
		if err := iRows.Err(); err != nil {
			iRows.Close()
			return err
		}
		iRows.Close()

		// K17: Respect asOfDate cutoff (e.trade_date <= asOfDate) and sum in exact apd/v3.
		rows, err := rtx.QueryContext(ctx, `
			SELECT l.instrument_id, l.quantity
			FROM ledger_legs l
			JOIN ledger_events e ON e.id = l.event_id
			WHERE l.account_id = ? AND l.leg_role = 'POSITION' AND l.quantity IS NOT NULL
			  AND e.trade_date <= ?
		`, cryptoAcct.ID, asOfDate)
		if err != nil {
			return err
		}
		for rows.Next() {
			var iid, qStr string
			if err := rows.Scan(&iid, &qStr); err != nil {
				rows.Close()
				return err
			}
			inst, ok := instByID[iid]
			if !ok || inst.CryptoAssetID == nil {
				continue
			}
			sym := strings.ToUpper(*inst.CryptoAssetID)
			q, err := money.Parse(qStr)
			if err != nil {
				rows.Close()
				return err
			}
			cur, ok := ledgerCryptoQty[sym]
			if !ok {
				cur = money.Zero()
			}
			ledgerCryptoQty[sym], err = cur.Add(q)
			if err != nil {
				rows.Close()
				return err
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		cRows, err := rtx.QueryContext(ctx, `
			SELECT l.amount
			FROM ledger_legs l
			JOIN ledger_events e ON e.id = l.event_id
			WHERE l.account_id = ? AND l.leg_role = 'CASH' AND l.currency = 'EUR'
			  AND e.trade_date <= ?
		`, cashAcct.ID, asOfDate)
		if err != nil {
			return err
		}
		for cRows.Next() {
			var aStr string
			if err := cRows.Scan(&aStr); err != nil {
				cRows.Close()
				return err
			}
			d, err := money.Parse(aStr)
			if err != nil {
				cRows.Close()
				return err
			}
			ledgerCashEUR, err = ledgerCashEUR.Add(d)
			if err != nil {
				cRows.Close()
				return err
			}
		}
		if err := cRows.Err(); err != nil {
			cRows.Close()
			return err
		}
		cRows.Close()

		// Collect active pending transfers scoped to this Coinbase account pair.
		pRows, err := rtx.QueryContext(ctx, `
			SELECT asset_symbol, direction, quantity
			FROM pending_external_transfers
			WHERE status = 'PENDING' AND account_id IN (?, ?)
		`, cryptoAcct.ID, cashAcct.ID)
		if err != nil {
			return err
		}
		for pRows.Next() {
			var sym, dir, qStr string
			if err := pRows.Scan(&sym, &dir, &qStr); err != nil {
				pRows.Close()
				return err
			}
			sym = strings.ToUpper(sym)
			q, err := money.Parse(qStr)
			if err != nil {
				pRows.Close()
				return err
			}
			if dir == "OUT" {
				q = q.Neg()
			}
			cur, ok := pendingBySym[sym]
			if !ok {
				cur = money.Zero()
			}
			pendingBySym[sym], err = cur.Add(q)
			if err != nil {
				pRows.Close()
				return err
			}
		}
		if err := pRows.Err(); err != nil {
			pRows.Close()
			return err
		}
		pRows.Close()
		return nil
	}); err != nil {
		return nil, err
	}

	// Aggregate external balances per symbol in exact apd/v3.
	symSet := map[string]bool{}
	extReported := map[string]bool{}
	extQtyBySym := map[string]money.Decimal{}
	for _, eb := range extBalances {
		sym := strings.ToUpper(strings.TrimSpace(eb.AssetSymbol))
		if sym == "" {
			continue
		}
		q, err := money.Parse(eb.Quantity)
		if err != nil {
			return nil, domain.ValidationError("INVALID_EXTERNAL_BALANCE", fmt.Sprintf("invalid external balance for %s", sym))
		}
		symSet[sym] = true
		extReported[sym] = true
		cur, ok := extQtyBySym[sym]
		if !ok {
			cur = money.Zero()
		}
		extQtyBySym[sym], err = cur.Add(q)
		if err != nil {
			return nil, err
		}
	}
	if !ledgerCashEUR.IsZero() || !pendingBySym["EUR"].IsZero() || extReported["EUR"] {
		symSet["EUR"] = true
	}
	for sym, q := range ledgerCryptoQty {
		if !q.IsZero() {
			symSet[sym] = true
		}
	}
	for sym, q := range pendingBySym {
		if !q.IsZero() {
			symSet[sym] = true
		}
	}

	syms := make([]string, 0, len(symSet))
	for sym := range symSet {
		syms = append(syms, sym)
	}
	sort.Strings(syms)

	now := time.Now().UTC().Format(time.RFC3339Nano)
	var runIDPtr *string
	if syncRunID != "" {
		r := syncRunID
		runIDPtr = &r
	}

	var results []ReconciliationRow
	err = s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		for _, sym := range syms {
			isCash := sym == "EUR"
			acctID := cryptoAcct.ID
			var instIDPtr *string
			if isCash {
				acctID = cashAcct.ID
			} else if insts := instsBySym[sym]; len(insts) == 1 {
				id := insts[0].ID
				instIDPtr = &id
			}

			ledgerDec, ok := ledgerCryptoQty[sym]
			if !ok {
				ledgerDec = money.Zero()
			}
			if isCash {
				ledgerDec = ledgerCashEUR
			}
			extDec := money.Zero()
			hasExternal := extReported[sym]
			if hasExternal {
				extDec = extQtyBySym[sym]
			}
			pendDec, ok := pendingBySym[sym]
			if !ok {
				pendDec = money.Zero()
			}

			// Delta = external - ledger
			deltaDec, err := extDec.Sub(ledgerDec)
			if err != nil {
				return err
			}
			// Unexplained delta = (external - ledger) - pending
			unexplainedDec, err := deltaDec.Sub(pendDec)
			if err != nil {
				return err
			}

			// K17 / R12 exact reconciliation truth table:
			// - MATCHED iff external reported AND delta == 0 AND pending == 0
			// - PENDING_TRANSFER iff external reported AND delta != 0 AND pending != 0 AND unexplained == 0
			// - DISCREPANCY in ALL other cases (including 300/300/+50 pending and missing external coverage!)
			var status, note string
			switch {
			case !hasExternal:
				status = "DISCREPANCY"
				note = fmt.Sprintf("Fehlende externe Bestandsmeldung von Coinbase für %s (Ledger: %s).",
					sym, strings.ReplaceAll(formatQtyOrCash(ledgerDec, isCash), ".", ","))
			case deltaDec.IsZero() && pendDec.IsZero():
				status = "MATCHED"
				note = "Ledger- und Coinbase-Bestand stimmen exakt überein."
			case !deltaDec.IsZero() && !pendDec.IsZero() && unexplainedDec.IsZero():
				status = "PENDING_TRANSFER"
				note = fmt.Sprintf("Differenz vollständig durch offenen Transfer (%s %s) erklärt.",
					strings.ReplaceAll(formatQtyOrCash(pendDec, isCash), ".", ","), sym)
			default:
				status = "DISCREPANCY"
				if deltaDec.IsZero() && !pendDec.IsZero() {
					note = fmt.Sprintf("Inkonsistenz: Externer und Ledger-Bestand sind gleich, aber es ist ein offener Transfer von %s %s registriert (ungeklärte Differenz %s %s).",
						strings.ReplaceAll(formatQtyOrCash(pendDec, isCash), ".", ","), sym,
						strings.ReplaceAll(formatQtyOrCash(unexplainedDec, isCash), ".", ","), sym)
				} else {
					note = fmt.Sprintf("Ungeklärte Abweichung von %s %s zwischen Coinbase und Ledger.",
						strings.ReplaceAll(formatQtyOrCash(unexplainedDec, isCash), ".", ","), sym)
				}
			}

			row := ReconciliationRow{
				ID:               uuid.NewString(),
				SyncRunID:        runIDPtr,
				AccountID:        acctID,
				InstrumentID:     instIDPtr,
				AssetSymbol:      sym,
				AsOf:             asOf,
				LedgerQuantity:   formatQtyOrCash(ledgerDec, isCash),
				ExternalQuantity: formatQtyOrCash(extDec, isCash),
				PendingQuantity:  formatQtyOrCash(pendDec, isCash),
				DeltaQuantity:    formatQtyOrCash(deltaDec, isCash),
				Status:           status,
				Note:             note,
				CreatedAt:        now,
			}

			if _, err := tx.ExecContext(ctx, `
				INSERT INTO balance_reconciliation_snapshots (
					id, sync_run_id, account_id, instrument_id, asset_symbol, as_of,
					ledger_quantity, external_quantity, pending_quantity, delta_quantity,
					status, note, created_at
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			`, row.ID, row.SyncRunID, row.AccountID, row.InstrumentID, row.AssetSymbol, row.AsOf,
				row.LedgerQuantity, row.ExternalQuantity, row.PendingQuantity, row.DeltaQuantity,
				row.Status, row.Note, row.CreatedAt); err != nil {
				return err
			}
			results = append(results, row)
		}
		return nil
	})
	return results, err
}

// ingestBatchAtomic pre-validates EVERY transaction outside the writer (K15/K48), then commits the entire batch/page
// in ONE atomic SQLite write transaction (instruments, ledger events, authoritative external identities,
// pending transfers, conflicts, checkpoint with optimistic version check, and input_revision bump).
func (s *Service) ingestBatchAtomic(
	ctx context.Context,
	provider string,
	cryptoAcct, cashAcct account.Account,
	txs []ExternalTransaction,
	pageNextCursor string,
	cp checkpointState,
	run *SyncRun,
	updateCheckpoint bool,
) (checkpointState, error) {
	// 1. Pre-validate & normalize ALL rows BEFORE touching SQLite (K15/K48).
	prepared, err := prepareTransactions(provider, txs)
	if err != nil {
		return cp, err
	}

	var nextCursorTime time.Time
	var nextCursorNorm string
	if strings.TrimSpace(pageNextCursor) != "" {
		t, norm, err := NormalizeTimestampUTC(pageNextCursor)
		if err != nil {
			return cp, err
		}
		nextCursorTime = t
		nextCursorNorm = norm
	}

	// Deterministic chronological order with stable tie-break by ExternalID (K42).
	sort.SliceStable(prepared, func(i, j int) bool {
		if !prepared[i].obsTime.Equal(prepared[j].obsTime) {
			return prepared[i].obsTime.Before(prepared[j].obsTime)
		}
		return prepared[i].extID < prepared[j].extID
	})

	now := time.Now().UTC().Format(time.RFC3339Nano)
	pageSeen := len(prepared)
	pageImported := 0
	pageDuplicate := 0
	pagePending := 0
	pageConflict := 0
	var covStart, covEnd string
	if run.CoverageStart != nil {
		covStart = *run.CoverageStart
	}
	if run.CoverageEnd != nil {
		covEnd = *run.CoverageEnd
	}
	var maxObsTime time.Time
	var maxObsNorm, maxExtID string
	for _, p := range prepared {
		if p.tradeDate != "" {
			if covStart == "" || p.tradeDate < covStart {
				covStart = p.tradeDate
			}
			if covEnd == "" || p.tradeDate > covEnd {
				covEnd = p.tradeDate
			}
		}
		if maxObsTime.IsZero() || p.obsTime.After(maxObsTime) || (p.obsTime.Equal(maxObsTime) && p.extID > maxExtID) {
			maxObsTime = p.obsTime
			maxObsNorm = p.obsNorm
			maxExtID = p.extID
		}
	}

	newCP := cp
	err = s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if updateCheckpoint {
			if err := verifyCheckpointVersionTx(ctx, tx, provider, cryptoAcct.ID, cp); err != nil {
				return err
			}
		}

		didMutate := false

		for _, p := range prepared {
			targetAcctID := cryptoAcct.ID
			if p.isEURCash {
				targetAcctID = cashAcct.ID
			}

			// Handle PENDING transfers without booking premature ledger events.
			if p.tx.Status == TxStatusPending {
				var instID *string
				if !p.isEURCash {
					inst, err := s.ensureCryptoInstrumentTx(ctx, tx, p.assetSym, p.tx.AssetName, p.assetNet)
					if err != nil {
						return err
					}
					instID = &inst.ID
				}
				if err := upsertPendingTransferTx(ctx, tx, provider, targetAcctID, instID, p, now); err != nil {
					return err
				}
				pagePending++
				didMutate = true
				continue
			}

			// Handle CANCELLED rows: zero position/cash/quote side effects, only cancel scoped pending row.
			if p.tx.Status == TxStatusCancelled {
				changed, err := markPendingStatusTx(ctx, tx, provider, targetAcctID, p.extID, "CANCELLED", nil, now)
				if err != nil {
					return err
				}
				if changed {
					didMutate = true
				}
				continue
			}

			// Resolve or create crypto instruments INSIDE this atomic write transaction (K48).
			// NEVER overwrite market spot quotes from trade execution prices!
			var primaryInst *account.Instrument
			if !p.isEURCash {
				inst, err := s.ensureCryptoInstrumentTx(ctx, tx, p.assetSym, p.tx.AssetName, p.assetNet)
				if err != nil {
					return err
				}
				primaryInst = &inst
			}
			var targetInst *account.Instrument
			if p.effectiveKind == KindSwap {
				inst, err := s.ensureCryptoInstrumentTx(ctx, tx, p.toAssetSym, p.tx.ToAssetName, p.toAssetNet)
				if err != nil {
					return err
				}
				targetInst = &inst
			}

			postIn, fp, err := buildLedgerEventInput(provider, cryptoAcct.ID, cashAcct.ID, primaryInst, targetInst, p)
			if err != nil {
				return err
			}
			postIn.FingerprintOverride = fp

			// K04: Authoritative identity & cross-source deduplication INSIDE the write transaction!
			outcome, matchedEventID, conflictReason, conflictMsg, err := classifyIdentityTx(ctx, tx, provider, postIn.PrimaryAccountID, p, fp)
			if err != nil {
				return err
			}

			switch outcome {
			case identityDuplicate:
				pageDuplicate++
				if _, err := markPendingStatusTx(ctx, tx, provider, postIn.PrimaryAccountID, p.extID, "SETTLED", &matchedEventID, now); err != nil {
					return err
				}
				continue

			case identityCrossSourceConfirmed:
				pageDuplicate++
				if p.idKind == IDKindAuthoritative {
					if err := insertExternalIdentityTx(ctx, tx, provider, postIn.PrimaryAccountID, p, fp, matchedEventID, now); err != nil {
						return err
					}
				}
				if _, err := markPendingStatusTx(ctx, tx, provider, postIn.PrimaryAccountID, p.extID, "SETTLED", &matchedEventID, now); err != nil {
					return err
				}
				didMutate = true
				continue

			case identityConflict:
				var existingPtr *string
				if matchedEventID != "" {
					eid := matchedEventID
					existingPtr = &eid
				}
				if err := recordSyncConflictTx(ctx, tx, run.ID, provider, postIn.PrimaryAccountID, p, fp, conflictReason, conflictMsg, existingPtr, now); err != nil {
					return err
				}
				pageConflict++
				didMutate = true
				continue

			case identityNew:
				ev, err := s.ledger.PostEventTx(ctx, tx, postIn)
				if err != nil {
					return err
				}
				if err := insertExternalIdentityTx(ctx, tx, provider, postIn.PrimaryAccountID, p, fp, ev.ID, now); err != nil {
					return err
				}
				if _, err := markPendingStatusTx(ctx, tx, provider, postIn.PrimaryAccountID, p.extID, "SETTLED", &ev.ID, now); err != nil {
					return err
				}
				pageImported++
				didMutate = true
			}
		}

		// K42: Persist durable checkpoint atomically inside the SAME transaction, rewinding cleanly
		// whenever an unsettled PENDING transfer exists with an earlier observed_at timestamp!
		if updateCheckpoint {
			updated, err := advanceCheckpointTx(ctx, tx, provider, cryptoAcct.ID, cashAcct.ID, cp, maxObsTime, maxObsNorm, maxExtID, nextCursorTime, nextCursorNorm, now)
			if err != nil {
				return err
			}
			newCP = updated
		}

		if didMutate {
			if _, err := db.BumpInputRevisionTx(ctx, tx); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return cp, err
	}

	run.ItemsSeen += pageSeen
	run.ItemsImported += pageImported
	run.ItemsDuplicate += pageDuplicate
	run.ItemsPending += pagePending
	run.ItemsConflict += pageConflict
	if covStart != "" {
		cs := covStart
		run.CoverageStart = &cs
	}
	if covEnd != "" {
		ce := covEnd
		run.CoverageEnd = &ce
	}
	return newCP, nil
}

type identityDecision int

const (
	identityNew identityDecision = iota
	identityDuplicate
	identityCrossSourceConfirmed
	identityConflict
)

// classifyIdentityTx enforces K04 inside the active write transaction:
// - Authoritative external IDs (AUTHORITATIVE_TX_ID) are matched strictly by identity, NEVER collapsed by semantic fingerprint against sibling fills!
// - Mutated payloads under an already-booked authoritative/derived ID produce an explicit AUTHORITATIVE_PAYLOAD_CHANGED conflict.
// - Cross-source matching (API x CSV x Parqet) requires a unique exact UTC timestamp + semantic fingerprint match;
//   ambiguous matches are persisted in sync_conflicts (CROSS_SOURCE_AMBIGUOUS_MATCH), never silently dropped or double-booked.
func classifyIdentityTx(
	ctx context.Context,
	tx *sql.Tx,
	provider string,
	primaryAcctID string,
	p preparedTx,
	fp string,
) (identityDecision, string, string, string, error) {
	// 1. Check authoritative identity table first.
	if p.idKind == IDKindAuthoritative {
		var existingHash, existingEventID string
		err := tx.QueryRowContext(ctx, `
			SELECT payload_hash, ledger_event_id
			FROM external_tx_identities
			WHERE account_id = ? AND id_kind = 'AUTHORITATIVE_TX_ID' AND external_id = ?
			LIMIT 1
		`, primaryAcctID, p.extID).Scan(&existingHash, &existingEventID)
		if err == nil {
			if existingHash == p.payloadHash {
				return identityDuplicate, existingEventID, "", "", nil
			}
			return identityConflict, existingEventID, "AUTHORITATIVE_PAYLOAD_CHANGED",
				fmt.Sprintf("authoritative transaction %s was replayed with altered financial payload", p.extID), nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return identityNew, "", "", "", err
		}
	} else {
		// CSV_DERIVED_ID exact replay within same provider/account.
		var existingHash, existingEventID string
		err := tx.QueryRowContext(ctx, `
			SELECT payload_hash, ledger_event_id
			FROM external_tx_identities
			WHERE provider = ? AND account_id = ? AND id_kind = 'CSV_DERIVED_ID' AND external_id = ?
			LIMIT 1
		`, provider, primaryAcctID, p.extID).Scan(&existingHash, &existingEventID)
		if err == nil {
			if existingHash == p.payloadHash {
				return identityDuplicate, existingEventID, "", "", nil
			}
			return identityConflict, existingEventID, "AUTHORITATIVE_PAYLOAD_CHANGED",
				fmt.Sprintf("derived CSV transaction %s replayed with altered payload", p.extID), nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return identityNew, "", "", "", err
		}
	}

	// 2. Check legacy pre-0007 ledger_events with exact external_reference on Coinbase sources.
	if p.extID != "" {
		var legacyEventID string
		err := tx.QueryRowContext(ctx, `
			SELECT id FROM ledger_events
			WHERE status = 'POSTED' AND primary_account_id = ? AND external_reference = ?
			  AND source_type IN ('COINBASE_API', 'COINBASE_CSV')
			LIMIT 1
		`, primaryAcctID, p.extID).Scan(&legacyEventID)
		if err == nil && legacyEventID != "" {
			return identityDuplicate, legacyEventID, "", "", nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return identityNew, "", "", "", err
		}
	}

	// 3. Cross-source matching (ONLY against OTHER source_types, NEVER against sibling transactions from the SAME provider!).
	rows, err := tx.QueryContext(ctx, `
		SELECT e.id, e.source_type,
		       COALESCE(i.observed_at, ''),
		       COALESCE(i.id_kind, ''),
		       COALESCE(i.external_id, '')
		FROM ledger_events e
		LEFT JOIN external_tx_identities i ON i.ledger_event_id = e.id AND i.account_id = e.primary_account_id
		WHERE e.status = 'POSTED'
		  AND e.primary_account_id = ?
		  AND e.semantic_fingerprint = ?
		  AND e.source_type != ?
	`, primaryAcctID, fp, provider)
	if err != nil {
		return identityNew, "", "", "", err
	}
	defer rows.Close()

	type crossCand struct {
		eventID    string
		sourceType string
		observedAt string
		idKind     string
		externalID string
	}
	var cands []crossCand
	for rows.Next() {
		var c crossCand
		if err := rows.Scan(&c.eventID, &c.sourceType, &c.observedAt, &c.idKind, &c.externalID); err != nil {
			return identityNew, "", "", "", err
		}
		// If both incoming and existing carry DIFFERENT authoritative Coinbase IDs, they are distinct transactions!
		if p.idKind == IDKindAuthoritative && c.idKind == string(IDKindAuthoritative) && c.externalID != "" && c.externalID != p.extID {
			continue
		}
		cands = append(cands, c)
	}
	if err := rows.Err(); err != nil {
		return identityNew, "", "", "", err
	}

	if len(cands) == 0 {
		return identityNew, "", "", "", nil
	}

	// Distinguish a confirmed 1:1 cross-source duplicate (exact UTC timestamp match) from ambiguous matches (K04).
	exactMatches := map[string]struct{}{}
	for _, c := range cands {
		if c.observedAt != "" && c.observedAt == p.obsNorm {
			exactMatches[c.eventID] = struct{}{}
		}
	}
	if len(exactMatches) == 1 {
		for eid := range exactMatches {
			return identityCrossSourceConfirmed, eid, "", "", nil
		}
	}

	// Ambiguous cross-source overlap (0 exact timestamp matches or >1 timestamp ties): hold in sync_conflicts!
	return identityConflict, cands[0].eventID, "CROSS_SOURCE_AMBIGUOUS_MATCH",
		fmt.Sprintf("ambiguous cross-source overlap for %s (%d candidate ledger event(s) with matching semantic fingerprint)", p.extID, len(cands)), nil
}

func insertExternalIdentityTx(ctx context.Context, tx *sql.Tx, provider, accountID string, p preparedTx, fp, ledgerEventID, now string) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO external_tx_identities (
			id, provider, account_id, id_kind, external_id, payload_hash,
			semantic_fingerprint, observed_at, ledger_event_id, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(provider, account_id, id_kind, external_id) DO NOTHING
	`, uuid.NewString(), provider, accountID, string(p.idKind), p.extID, p.payloadHash, fp, p.obsNorm, ledgerEventID, now)
	return err
}

func recordSyncConflictTx(
	ctx context.Context,
	tx *sql.Tx,
	syncRunID, provider, accountID string,
	p preparedTx,
	fp, reasonCode, reasonMessage string,
	existingEventID *string,
	now string,
) error {
	var runPtr *string
	if syncRunID != "" {
		r := syncRunID
		runPtr = &r
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO sync_conflicts (
			id, sync_run_id, provider, account_id, id_kind, external_id,
			reason_code, reason_message, payload_hash, semantic_fingerprint,
			existing_event_id, status, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'OPEN', ?)
		ON CONFLICT(provider, account_id, external_id, reason_code, payload_hash) WHERE status = 'OPEN'
		DO NOTHING
	`, uuid.NewString(), runPtr, provider, accountID, string(p.idKind), p.extID,
		reasonCode, reasonMessage, p.payloadHash, fp, existingEventID, now)
	return err
}

func prepareTransactions(provider string, txs []ExternalTransaction) ([]preparedTx, error) {
	out := make([]preparedTx, 0, len(txs))
	for i, tx := range txs {
		p, err := prepareSingleTx(provider, tx, i+1)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

func prepareSingleTx(provider string, tx ExternalTransaction, rowNum int) (preparedTx, error) {
	// Status validation
	switch tx.Status {
	case TxStatusCompleted, TxStatusPending, TxStatusCancelled:
	default:
		return preparedTx{}, domain.ValidationError("INVALID_TX_STATUS", fmt.Sprintf("item %d: unsupported status %q", rowNum, tx.Status))
	}

	// Timestamp normalization to canonical UTC RFC3339Nano (K42)
	obsRaw := strings.TrimSpace(tx.ObservedAt)
	if obsRaw == "" {
		obsRaw = strings.TrimSpace(tx.TradeDate)
	}
	obsTime, obsNorm, err := NormalizeTimestampUTC(obsRaw)
	if err != nil {
		return preparedTx{}, domain.ValidationError("INVALID_TIMESTAMP", fmt.Sprintf("item %d: invalid observedAt timestamp", rowNum))
	}
	tradeDate := strings.TrimSpace(tx.TradeDate)
	if tradeDate == "" {
		tradeDate = obsTime.Format("2006-01-02")
	} else if _, err := domain.ParseISODate(tradeDate); err != nil {
		return preparedTx{}, domain.ValidationError("INVALID_TRADE_DATE", fmt.Sprintf("item %d: invalid tradeDate", rowNum))
	}

	// External ID & IDKind (K04)
	extID := strings.TrimSpace(tx.ExternalID)
	idKind := tx.IDKind
	if idKind == "" {
		if provider == ProviderAPI {
			idKind = IDKindAuthoritative
		} else {
			idKind = IDKindCSVDerived
		}
	}
	if idKind != IDKindAuthoritative && idKind != IDKindCSVDerived {
		return preparedTx{}, domain.ValidationError("INVALID_ID_KIND", fmt.Sprintf("item %d: invalid idKind %q", rowNum, idKind))
	}
	if extID == "" {
		return preparedTx{}, domain.ValidationError("MISSING_EXTERNAL_ID", fmt.Sprintf("item %d: externalId is required", rowNum))
	}

	// Asset & currency classification (K15)
	assetSym := strings.ToUpper(strings.TrimSpace(tx.AssetSymbol))
	if assetSym == "" {
		return preparedTx{}, domain.ValidationError("MISSING_ASSET_SYMBOL", fmt.Sprintf("item %d: assetSymbol is required", rowNum))
	}
	if isNonEURFiat(assetSym) {
		return preparedTx{}, domain.ValidationError("UNSUPPORTED_FIAT_CURRENCY",
			fmt.Sprintf("item %d: non-EUR fiat currency %s cannot be booked into EUR cash without explicit FX conversion", rowNum, assetSym))
	}
	isEUR := assetSym == "EUR"
	assetNet := strings.ToUpper(strings.TrimSpace(tx.CryptoNetwork))
	if !isEUR && assetNet == "" {
		assetNet = defaultCryptoNetwork(assetSym)
	}

	// Strict decimal parsing with explicit scale bounds (K15/K34/K48)
	qtyDec, err := money.ParseMaxScale(tx.Quantity, money.ScaleQuantity)
	if err != nil || !qtyDec.IsPositive() {
		return preparedTx{}, domain.ValidationError("INVALID_QUANTITY", fmt.Sprintf("item %d: quantity must be strictly positive (max 12 decimals)", rowNum))
	}
	unitDec, err := money.ParseMaxScale(defaultZero(tx.UnitPriceEUR), money.ScalePrice)
	if err != nil || unitDec.IsNegative() {
		return preparedTx{}, domain.ValidationError("INVALID_UNIT_PRICE", fmt.Sprintf("item %d: unitPriceEur must be non-negative (max 8 decimals)", rowNum))
	}
	grossDec, err := money.ParseMaxScale(defaultZero(tx.GrossEUR), money.ScaleAmount)
	if err != nil || grossDec.IsNegative() {
		return preparedTx{}, domain.ValidationError("INVALID_GROSS_AMOUNT", fmt.Sprintf("item %d: grossEur must be non-negative (max 4 decimals)", rowNum))
	}
	feeDec, err := money.ParseMaxScale(defaultZero(tx.FeeEUR), money.ScaleAmount)
	if err != nil || feeDec.IsNegative() {
		return preparedTx{}, domain.ValidationError("INVALID_FEE_AMOUNT", fmt.Sprintf("item %d: feeEur must be non-negative (max 4 decimals)", rowNum))
	}
	netDec, err := money.ParseMaxScale(defaultZero(tx.NetEUR), money.ScaleAmount)
	if err != nil || netDec.IsNegative() {
		return preparedTx{}, domain.ValidationError("INVALID_NET_AMOUNT", fmt.Sprintf("item %d: netEur must be non-negative (max 4 decimals)", rowNum))
	}

	// Effective kind & settlement math validation (K15)
	effectiveKind := tx.Kind
	var toAssetSym, toAssetNet string
	toQtyDec := money.Zero()
	toUnitDec := money.Zero()
	toGrossDec := money.Zero()

	switch tx.Kind {
	case KindBuy, KindRecurringBuy:
		if isEUR {
			return preparedTx{}, domain.ValidationError("INVALID_ASSET_FOR_TRADE", fmt.Sprintf("item %d: BUY requires a crypto asset, not EUR", rowNum))
		}
		if tx.Status == TxStatusCompleted {
			if !grossDec.IsPositive() {
				return preparedTx{}, domain.ValidationError("INVALID_GROSS_AMOUNT", fmt.Sprintf("item %d: BUY requires positive grossEur", rowNum))
			}
			expectedNet, err := grossDec.Add(feeDec)
			if err != nil {
				return preparedTx{}, err
			}
			if strings.TrimSpace(tx.NetEUR) != "" && !netDec.IsZero() {
				diff, _ := expectedNet.Sub(netDec)
				if diff.Abs().Compare(money.MustParse("0.01")) > 0 {
					return preparedTx{}, domain.ValidationError("SETTLEMENT_MISMATCH",
						fmt.Sprintf("item %d: BUY netEur %s does not match grossEur + feeEur = %s", rowNum, netDec.CanonicalString(), expectedNet.CanonicalString()))
				}
			} else {
				netDec = expectedNet
			}
		}

	case KindSell:
		if isEUR {
			return preparedTx{}, domain.ValidationError("INVALID_ASSET_FOR_TRADE", fmt.Sprintf("item %d: SELL requires a crypto asset, not EUR", rowNum))
		}
		if tx.Status == TxStatusCompleted {
			if !grossDec.IsPositive() {
				return preparedTx{}, domain.ValidationError("INVALID_GROSS_AMOUNT", fmt.Sprintf("item %d: SELL requires positive grossEur", rowNum))
			}
			expectedNet, err := grossDec.Sub(feeDec)
			if err != nil {
				return preparedTx{}, err
			}
			if expectedNet.IsNegative() {
				return preparedTx{}, domain.ValidationError("SETTLEMENT_MISMATCH", fmt.Sprintf("item %d: SELL feeEur exceeds grossEur", rowNum))
			}
			if strings.TrimSpace(tx.NetEUR) != "" && !netDec.IsZero() {
				diff, _ := expectedNet.Sub(netDec)
				if diff.Abs().Compare(money.MustParse("0.01")) > 0 {
					return preparedTx{}, domain.ValidationError("SETTLEMENT_MISMATCH",
						fmt.Sprintf("item %d: SELL netEur %s does not match grossEur - feeEur = %s", rowNum, netDec.CanonicalString(), expectedNet.CanonicalString()))
				}
			} else {
				netDec = expectedNet
			}
		}

	case KindSwap:
		if isEUR {
			return preparedTx{}, domain.ValidationError("INVALID_ASSET_FOR_SWAP", fmt.Sprintf("item %d: CRYPTO_SWAP source must be a crypto asset", rowNum))
		}
		toAssetSym = strings.ToUpper(strings.TrimSpace(tx.ToAssetSymbol))
		if toAssetSym == "" || toAssetSym == "EUR" || isNonEURFiat(toAssetSym) {
			return preparedTx{}, domain.ValidationError("SWAP_MISSING_TARGET", fmt.Sprintf("item %d: CRYPTO_SWAP requires a valid crypto target asset", rowNum))
		}
		toAssetNet = strings.ToUpper(strings.TrimSpace(tx.ToCryptoNetwork))
		if toAssetNet == "" {
			toAssetNet = defaultCryptoNetwork(toAssetSym)
		}
		if assetSym == toAssetSym && assetNet == toAssetNet {
			return preparedTx{}, domain.ValidationError("CRYPTO_SWAP_DISTINCT_ASSETS", fmt.Sprintf("item %d: CRYPTO_SWAP source and target must differ", rowNum))
		}
		var err error
		toQtyDec, err = money.ParseMaxScale(tx.ToQuantity, money.ScaleQuantity)
		if err != nil || !toQtyDec.IsPositive() {
			return preparedTx{}, domain.ValidationError("SWAP_INVALID_TARGET_QTY", fmt.Sprintf("item %d: CRYPTO_SWAP requires positive target quantity", rowNum))
		}
		toUnitDec, err = money.ParseMaxScale(defaultZero(tx.ToUnitPriceEUR), money.ScalePrice)
		if err != nil || toUnitDec.IsNegative() {
			return preparedTx{}, domain.ValidationError("INVALID_UNIT_PRICE", fmt.Sprintf("item %d: invalid swap target unit price", rowNum))
		}
		toGrossDec, err = money.ParseMaxScale(defaultZero(tx.ToGrossEUR), money.ScaleAmount)
		if err != nil || toGrossDec.IsNegative() {
			return preparedTx{}, domain.ValidationError("INVALID_GROSS_AMOUNT", fmt.Sprintf("item %d: invalid swap target gross EUR", rowNum))
		}
		if tx.Status == TxStatusCompleted {
			expectedAcq, err := grossDec.Sub(feeDec)
			if err != nil {
				return preparedTx{}, err
			}
			if expectedAcq.IsNegative() {
				return preparedTx{}, domain.ValidationError("SETTLEMENT_MISMATCH", fmt.Sprintf("item %d: SWAP feeEur exceeds grossEur", rowNum))
			}
			if strings.TrimSpace(tx.NetEUR) != "" && !netDec.IsZero() {
				diff, _ := expectedAcq.Sub(netDec)
				if diff.Abs().Compare(money.MustParse("0.01")) > 0 {
					return preparedTx{}, domain.ValidationError("SETTLEMENT_MISMATCH",
						fmt.Sprintf("item %d: SWAP netEur %s does not match grossEur - feeEur = %s", rowNum, netDec.CanonicalString(), expectedAcq.CanonicalString()))
				}
			}
			if strings.TrimSpace(tx.ToGrossEUR) != "" && !toGrossDec.IsZero() {
				diff, _ := expectedAcq.Sub(toGrossDec)
				if diff.Abs().Compare(money.MustParse("0.01")) > 0 {
					return preparedTx{}, domain.ValidationError("SETTLEMENT_MISMATCH",
						fmt.Sprintf("item %d: SWAP toGrossEur %s does not match grossEur - feeEur = %s", rowNum, toGrossDec.CanonicalString(), expectedAcq.CanonicalString()))
				}
			} else {
				toGrossDec = expectedAcq
			}
			netDec = expectedAcq
		}

	case KindStakingReward:
		if isEUR {
			return preparedTx{}, domain.ValidationError("INVALID_ASSET_FOR_STAKING", fmt.Sprintf("item %d: STAKING_REWARD requires a crypto asset", rowNum))
		}
		if tx.Status == TxStatusCompleted {
			if !grossDec.IsPositive() {
				return preparedTx{}, domain.ValidationError("INVALID_GROSS_AMOUNT", fmt.Sprintf("item %d: STAKING_REWARD requires positive grossEur", rowNum))
			}
			expectedFair, err := grossDec.Sub(feeDec)
			if err != nil {
				return preparedTx{}, err
			}
			if expectedFair.IsNegative() {
				return preparedTx{}, domain.ValidationError("SETTLEMENT_MISMATCH", fmt.Sprintf("item %d: STAKING_REWARD feeEur exceeds grossEur", rowNum))
			}
			if strings.TrimSpace(tx.NetEUR) != "" && !netDec.IsZero() {
				diff, _ := expectedFair.Sub(netDec)
				if diff.Abs().Compare(money.MustParse("0.01")) > 0 {
					return preparedTx{}, domain.ValidationError("SETTLEMENT_MISMATCH",
						fmt.Sprintf("item %d: STAKING_REWARD netEur %s does not match grossEur - feeEur = %s", rowNum, netDec.CanonicalString(), expectedFair.CanonicalString()))
				}
			} else {
				netDec = expectedFair
			}
		}

	case KindDeposit:
		// K15 / R12: Only EUR deposits are EUR cash deposits. Stablecoins (USDC/USDT) and crypto assets
		// are strictly crypto TRANSFER_IN positions on the crypto account — NEVER EUR cash!
		if !isEUR {
			effectiveKind = KindTransferIn
		} else if tx.Status == TxStatusCompleted {
			cashAmt := resolveEURCashAmount(netDec, grossDec, qtyDec)
			if !cashAmt.IsPositive() {
				return preparedTx{}, domain.ValidationError("INVALID_DEPOSIT_AMOUNT", fmt.Sprintf("item %d: EUR deposit requires positive amount", rowNum))
			}
			netDec = cashAmt
		}

	case KindWithdrawal:
		// K15 / R12: Only EUR withdrawals are EUR cash withdrawals; crypto/stablecoins map to TRANSFER_OUT.
		if !isEUR {
			effectiveKind = KindTransferOut
		} else if tx.Status == TxStatusCompleted {
			cashAmt := resolveEURCashAmount(netDec, grossDec, qtyDec)
			if !cashAmt.IsPositive() {
				return preparedTx{}, domain.ValidationError("INVALID_WITHDRAWAL_AMOUNT", fmt.Sprintf("item %d: EUR withdrawal requires positive amount", rowNum))
			}
			netDec = cashAmt
		}

	case KindTransferIn, KindTransferOut:
		if isEUR && tx.Status == TxStatusCompleted {
			cashAmt := resolveEURCashAmount(netDec, grossDec, qtyDec)
			if !cashAmt.IsPositive() {
				return preparedTx{}, domain.ValidationError("INVALID_TRANSFER_AMOUNT", fmt.Sprintf("item %d: EUR transfer requires positive amount", rowNum))
			}
			netDec = cashAmt
		}

	default:
		return preparedTx{}, domain.ValidationError("UNSUPPORTED_TX_KIND", fmt.Sprintf("item %d: unsupported Coinbase tx kind %q", rowNum, tx.Kind))
	}

	qtyCanon, _ := qtyDec.FormatQuantity12()
	grossCanon, _ := grossDec.FormatAmount4()
	feeCanon, _ := feeDec.FormatAmount4()
	netCanon, _ := netDec.FormatAmount4()
	toQtyCanon, _ := toQtyDec.FormatQuantity12()
	toGrossCanon, _ := toGrossDec.FormatAmount4()

	// Canonical financial payload hash for K04 replay / mutation detection.
	payloadSig := strings.Join([]string{
		string(effectiveKind),
		tradeDate,
		obsNorm,
		assetSym,
		assetNet,
		qtyCanon,
		grossCanon,
		feeCanon,
		netCanon,
		toAssetSym,
		toAssetNet,
		toQtyCanon,
		toGrossCanon,
	}, "|")

	return preparedTx{
		tx:            tx,
		idKind:        idKind,
		extID:         extID,
		obsTime:       obsTime,
		obsNorm:       obsNorm,
		tradeDate:     tradeDate,
		assetSym:      assetSym,
		assetNet:      assetNet,
		toAssetSym:    toAssetSym,
		toAssetNet:    toAssetNet,
		qtyDec:        qtyDec,
		unitDec:       unitDec,
		grossDec:      grossDec,
		feeDec:        feeDec,
		netDec:        netDec,
		toQtyDec:      toQtyDec,
		toUnitDec:     toUnitDec,
		toGrossDec:    toGrossDec,
		payloadHash:   domain.SHA256Hex([]byte(payloadSig)),
		effectiveKind: effectiveKind,
		isEURCash:     isEUR,
	}, nil
}

func resolveEURCashAmount(netDec, grossDec, qtyDec money.Decimal) money.Decimal {
	if netDec.IsPositive() {
		return netDec
	}
	if grossDec.IsPositive() {
		return grossDec
	}
	return qtyDec
}

func buildLedgerEventInput(provider, cryptoAcctID, cashAcctID string, inst, toInst *account.Instrument, p preparedTx) (ledger.PostEventInput, string, error) {
	extRef := p.extID
	var extRefPtr *string
	if extRef != "" {
		extRefPtr = &extRef
	}
	var notesPtr *string
	if p.tx.Notes != "" {
		n := p.tx.Notes
		notesPtr = &n
	}
	var tgPtr *string
	if p.tx.TransferGroupID != "" {
		tg := p.tx.TransferGroupID
		tgPtr = &tg
	}

	qtyCanon, _ := p.qtyDec.FormatQuantity12()
	negQtyCanon, _ := p.qtyDec.Neg().FormatQuantity12()
	unitCanon, _ := p.unitDec.FormatPrice8()
	grossCanon, _ := p.grossDec.FormatAmount4()
	feeCanon, _ := p.feeDec.FormatAmount4()

	var evType ledger.EventType
	primaryAcct := cryptoAcctID
	var legs []ledger.LegInput
	fpQty := qtyCanon
	fpNet := grossCanon

	switch p.effectiveKind {
	case KindBuy, KindRecurringBuy:
		evType = ledger.EventBuy
		sub := "COINBASE_BUY"
		if p.effectiveKind == KindRecurringBuy {
			sub = "RECURRING_BUY"
		}
		expectedCash, _ := p.grossDec.Add(p.feeDec)
		cashNeg, _ := expectedCash.Neg().FormatAmount4()
		fpNet = cashNeg
		legs = append(legs, ledger.LegInput{
			AccountID:    cryptoAcctID,
			InstrumentID: &inst.ID,
			LegRole:      ledger.LegPosition,
			Quantity:     &qtyCanon,
			UnitPrice:    &unitCanon,
			Amount:       grossCanon,
			Currency:     "EUR",
			Subtype:      &sub,
		})
		if p.feeDec.IsPositive() {
			fSub := "COINBASE_FEE"
			legs = append(legs, ledger.LegInput{
				AccountID:    cashAcctID,
				InstrumentID: &inst.ID,
				LegRole:      ledger.LegFee,
				Amount:       feeCanon,
				Currency:     "EUR",
				Subtype:      &fSub,
			})
		}
		legs = append(legs, ledger.LegInput{
			AccountID: cashAcctID,
			LegRole:   ledger.LegCash,
			Amount:    cashNeg,
			Currency:  "EUR",
		})

	case KindSell:
		evType = ledger.EventSell
		expectedCash, _ := p.grossDec.Sub(p.feeDec)
		cashPos, _ := expectedCash.FormatAmount4()
		fpQty = negQtyCanon
		fpNet = cashPos
		legs = append(legs, ledger.LegInput{
			AccountID:    cryptoAcctID,
			InstrumentID: &inst.ID,
			LegRole:      ledger.LegPosition,
			Quantity:     &negQtyCanon,
			UnitPrice:    &unitCanon,
			Amount:       grossCanon,
			Currency:     "EUR",
		})
		if p.feeDec.IsPositive() {
			fSub := "COINBASE_FEE"
			legs = append(legs, ledger.LegInput{
				AccountID:    cashAcctID,
				InstrumentID: &inst.ID,
				LegRole:      ledger.LegFee,
				Amount:       feeCanon,
				Currency:     "EUR",
				Subtype:      &fSub,
			})
		}
		legs = append(legs, ledger.LegInput{
			AccountID: cashAcctID,
			LegRole:   ledger.LegCash,
			Amount:    cashPos,
			Currency:  "EUR",
		})

	case KindSwap:
		evType = ledger.EventCryptoSwap
		toQtyCanon, _ := p.toQtyDec.FormatQuantity12()
		toUnitCanon, _ := p.toUnitDec.FormatPrice8()
		acqEUR, _ := p.grossDec.Sub(p.feeDec)
		acqCanon, _ := acqEUR.FormatAmount4()
		fpNet = acqCanon
		subOut := "SWAP_OUT"
		subIn := "SWAP_IN"
		legs = append(legs,
			ledger.LegInput{
				AccountID:    cryptoAcctID,
				InstrumentID: &inst.ID,
				LegRole:      ledger.LegPosition,
				Quantity:     &negQtyCanon,
				UnitPrice:    &unitCanon,
				Amount:       grossCanon,
				Currency:     "EUR",
				Subtype:      &subOut,
			},
			ledger.LegInput{
				AccountID:    cryptoAcctID,
				InstrumentID: &toInst.ID,
				LegRole:      ledger.LegPosition,
				Quantity:     &toQtyCanon,
				UnitPrice:    &toUnitCanon,
				Amount:       acqCanon,
				Currency:     "EUR",
				Subtype:      &subIn,
			},
		)
		if p.feeDec.IsPositive() {
			fSub := "SWAP_FEE"
			legs = append(legs, ledger.LegInput{
				AccountID:    cryptoAcctID,
				InstrumentID: &inst.ID,
				LegRole:      ledger.LegFee,
				Amount:       feeCanon,
				Currency:     "EUR",
				Subtype:      &fSub,
			})
		}

	case KindStakingReward:
		evType = ledger.EventDividend
		sub := "STAKING_REWARD"
		fairEUR, _ := p.grossDec.Sub(p.feeDec)
		fairCanon, _ := fairEUR.FormatAmount4()
		fpNet = fairCanon
		legs = append(legs,
			ledger.LegInput{
				AccountID:    cryptoAcctID,
				InstrumentID: &inst.ID,
				LegRole:      ledger.LegGrossIncome,
				Amount:       grossCanon,
				Currency:     "EUR",
				Subtype:      &sub,
			},
			ledger.LegInput{
				AccountID:    cryptoAcctID,
				InstrumentID: &inst.ID,
				LegRole:      ledger.LegPosition,
				Quantity:     &qtyCanon,
				UnitPrice:    &unitCanon,
				Amount:       fairCanon,
				Currency:     "EUR",
				Subtype:      &sub,
			},
		)
		if p.feeDec.IsPositive() {
			fSub := "STAKING_FEE"
			legs = append(legs, ledger.LegInput{
				AccountID:    cryptoAcctID,
				InstrumentID: &inst.ID,
				LegRole:      ledger.LegFee,
				Amount:       feeCanon,
				Currency:     "EUR",
				Subtype:      &fSub,
			})
		}

	case KindDeposit:
		evType = ledger.EventDeposit
		primaryAcct = cashAcctID
		amtPos, _ := p.netDec.FormatAmount4()
		fpQty = "0.000000000000"
		fpNet = amtPos
		legs = append(legs, ledger.LegInput{
			AccountID: cashAcctID,
			LegRole:   ledger.LegCash,
			Amount:    amtPos,
			Currency:  "EUR",
		})

	case KindWithdrawal:
		evType = ledger.EventWithdrawal
		primaryAcct = cashAcctID
		amtNeg, _ := p.netDec.Neg().FormatAmount4()
		fpQty = "0.000000000000"
		fpNet = amtNeg
		legs = append(legs, ledger.LegInput{
			AccountID: cashAcctID,
			LegRole:   ledger.LegCash,
			Amount:    amtNeg,
			Currency:  "EUR",
		})

	case KindTransferIn:
		evType = ledger.EventTransferIn
		if p.isEURCash {
			primaryAcct = cashAcctID
			amtPos, _ := p.netDec.FormatAmount4()
			fpQty = "0.000000000000"
			fpNet = amtPos
			legs = append(legs, ledger.LegInput{AccountID: cashAcctID, LegRole: ledger.LegCash, Amount: amtPos, Currency: "EUR"})
		} else {
			legs = append(legs, ledger.LegInput{
				AccountID:    cryptoAcctID,
				InstrumentID: &inst.ID,
				LegRole:      ledger.LegPosition,
				Quantity:     &qtyCanon,
				UnitPrice:    &unitCanon,
				Amount:       grossCanon,
				Currency:     "EUR",
			})
			if p.feeDec.IsPositive() {
				fSub := "NETWORK_FEE"
				legs = append(legs, ledger.LegInput{
					AccountID:    cryptoAcctID,
					InstrumentID: &inst.ID,
					LegRole:      ledger.LegFee,
					Amount:       feeCanon,
					Currency:     "EUR",
					Subtype:      &fSub,
				})
			}
		}

	case KindTransferOut:
		evType = ledger.EventTransferOut
		if p.isEURCash {
			primaryAcct = cashAcctID
			amtNeg, _ := p.netDec.Neg().FormatAmount4()
			fpQty = "0.000000000000"
			fpNet = amtNeg
			legs = append(legs, ledger.LegInput{AccountID: cashAcctID, LegRole: ledger.LegCash, Amount: amtNeg, Currency: "EUR"})
		} else {
			fpQty = negQtyCanon
			legs = append(legs, ledger.LegInput{
				AccountID:    cryptoAcctID,
				InstrumentID: &inst.ID,
				LegRole:      ledger.LegPosition,
				Quantity:     &negQtyCanon,
				UnitPrice:    &unitCanon,
				Amount:       grossCanon,
				Currency:     "EUR",
			})
			if p.feeDec.IsPositive() {
				fSub := "NETWORK_FEE"
				legs = append(legs, ledger.LegInput{
					AccountID:    cryptoAcctID,
					InstrumentID: &inst.ID,
					LegRole:      ledger.LegFee,
					Amount:       feeCanon,
					Currency:     "EUR",
					Subtype:      &fSub,
				})
			}
		}

	default:
		return ledger.PostEventInput{}, "", domain.ValidationError("UNSUPPORTED_TX_KIND", fmt.Sprintf("unsupported Coinbase tx kind %q", p.effectiveKind))
	}

	fpAsset := p.assetSym
	if !p.isEURCash && p.assetNet != "" && p.assetNet != defaultCryptoNetwork(p.assetSym) {
		fpAsset = p.assetNet + ":" + p.assetSym
	}
	if p.effectiveKind == KindSwap && p.toAssetSym != "" {
		toKey := p.toAssetSym
		if p.toAssetNet != "" && p.toAssetNet != defaultCryptoNetwork(p.toAssetSym) {
			toKey = p.toAssetNet + ":" + p.toAssetSym
		}
		fpAsset = fpAsset + "->" + toKey
	}
	fp := domain.SemanticFingerprint(primaryAcct, string(evType), p.tradeDate, fpAsset, fpQty, grossCanon, "EUR", fpNet, "EUR")

	return ledger.PostEventInput{
		EventType:         evType,
		TradeDate:         p.tradeDate,
		BookingDate:       p.tradeDate,
		PrimaryAccountID:  primaryAcct,
		SourceType:        provider,
		ExternalReference: extRefPtr,
		TransferGroupID:   tgPtr,
		Notes:             notesPtr,
		Legs:              legs,
	}, fp, nil
}

func (s *Service) findOrCreateCoinbaseAccounts(ctx context.Context) (cryptoAcct, cashAcct account.Account, err error) {
	accts, err := s.accounts.ListAccounts(ctx)
	if err != nil {
		return account.Account{}, account.Account{}, err
	}
	var hasCrypto, hasCash bool
	for _, a := range accts {
		if a.Provider == account.ProviderCoinbase && a.AccountType == account.AccountTypeCrypto && !hasCrypto {
			cryptoAcct = a
			hasCrypto = true
		}
		if a.Provider == account.ProviderCoinbase && a.AccountType == account.AccountTypeCash && !hasCash {
			cashAcct = a
			hasCash = true
		}
	}
	if !hasCrypto {
		cryptoAcct, err = s.accounts.CreateAccount(ctx, account.CreateAccountInput{
			Name:               "Coinbase Krypto",
			Provider:           account.ProviderCoinbase,
			AccountType:        account.AccountTypeCrypto,
			Currency:           "EUR",
			CollateralEligible: false,
		})
		if err != nil {
			return account.Account{}, account.Account{}, err
		}
	}
	if !hasCash {
		cashAcct, err = s.accounts.CreateAccount(ctx, account.CreateAccountInput{
			Name:               "Coinbase EUR Cash",
			Provider:           account.ProviderCoinbase,
			AccountType:        account.AccountTypeCash,
			Currency:           "EUR",
			CollateralEligible: false,
		})
		if err != nil {
			return account.Account{}, account.Account{}, err
		}
	}
	return cryptoAcct, cashAcct, nil
}

// ensureCryptoInstrumentTx resolves or creates a crypto instrument INSIDE an active write transaction,
// matching strictly by normalized (crypto_network, crypto_asset_id) and preserving 12-decimal quantity scale (K15/K48).
func (s *Service) ensureCryptoInstrumentTx(ctx context.Context, tx *sql.Tx, symbol, name, network string) (account.Instrument, error) {
	sym := strings.ToUpper(strings.TrimSpace(symbol))
	net := strings.ToUpper(strings.TrimSpace(network))
	if net == "" {
		net = defaultCryptoNetwork(sym)
	}
	if strings.TrimSpace(name) == "" {
		name = defaultAssetName(sym)
	}

	var inst account.Instrument
	err := tx.QueryRowContext(ctx, `
		SELECT id, name, asset_class, isin, wkn, crypto_network, crypto_asset_id, quantity_scale, created_at
		FROM instruments
		WHERE UPPER(COALESCE(crypto_network, '')) = ? AND UPPER(COALESCE(crypto_asset_id, '')) = ?
		LIMIT 1
	`, net, sym).Scan(&inst.ID, &inst.Name, &inst.AssetClass, &inst.ISIN, &inst.WKN, &inst.CryptoNetwork, &inst.CryptoAssetID, &inst.QuantityScale, &inst.CreatedAt)
	if err == nil {
		return inst, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return account.Instrument{}, err
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	inst = account.Instrument{
		ID:            uuid.NewString(),
		Name:          strings.TrimSpace(name),
		AssetClass:    account.AssetClassCrypto,
		CryptoNetwork: &net,
		CryptoAssetID: &sym,
		QuantityScale: 12,
		CreatedAt:     now,
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO instruments (id, name, asset_class, isin, wkn, crypto_network, crypto_asset_id, quantity_scale, created_at)
		VALUES (?, ?, ?, NULL, NULL, ?, ?, ?, ?)
	`, inst.ID, inst.Name, string(inst.AssetClass), inst.CryptoNetwork, inst.CryptoAssetID, inst.QuantityScale, inst.CreatedAt); err != nil {
		return account.Instrument{}, err
	}
	if err := s.marketdata.UpsertListingTx(ctx, tx, marketdata.ListingInput{
		InstrumentID:   inst.ID,
		Venue:          marketdata.VenueCoinbaseSpot,
		Currency:       "EUR",
		ProviderSymbol: sym + "-EUR",
		Priority:       10,
		IsCrypto247:    true,
		ValidFrom:      "2020-01-01",
	}); err != nil {
		return account.Instrument{}, err
	}
	return inst, nil
}

func upsertPendingTransferTx(ctx context.Context, tx *sql.Tx, provider, acctID string, instID *string, p preparedTx, now string) error {
	dir := "IN"
	if p.effectiveKind == KindTransferOut || p.effectiveKind == KindWithdrawal {
		dir = "OUT"
	}
	qStr, _ := p.qtyDec.FormatQuantity12()
	var estPtr *string
	if p.grossDec.IsPositive() {
		g, _ := p.grossDec.FormatAmount4()
		estPtr = &g
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO pending_external_transfers (
			id, provider, external_reference, account_id, instrument_id, asset_symbol,
			direction, quantity, estimated_eur, observed_at, status, note, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'PENDING', ?, ?)
		ON CONFLICT(provider, external_reference) DO UPDATE SET
			account_id = excluded.account_id,
			instrument_id = COALESCE(excluded.instrument_id, pending_external_transfers.instrument_id),
			quantity = excluded.quantity,
			estimated_eur = excluded.estimated_eur,
			observed_at = CASE
				WHEN excluded.observed_at < pending_external_transfers.observed_at THEN excluded.observed_at
				ELSE pending_external_transfers.observed_at
			END,
			status = CASE WHEN pending_external_transfers.status = 'SETTLED' THEN 'SETTLED' ELSE 'PENDING' END,
			note = excluded.note,
			updated_at = excluded.updated_at
	`, uuid.NewString(), provider, p.extID, acctID, instID, p.assetSym,
		dir, qStr, estPtr, p.obsNorm, p.tx.Notes, now)
	return err
}

// markPendingStatusTx scopes pending transfer status transitions strictly to (provider, account_id, external_reference) (K17).
func markPendingStatusTx(ctx context.Context, tx *sql.Tx, provider, accountID, extRef, status string, settledEventID *string, now string) (bool, error) {
	if extRef == "" {
		return false, nil
	}
	res, err := tx.ExecContext(ctx, `
		UPDATE pending_external_transfers
		SET status = ?, settled_event_id = COALESCE(?, settled_event_id), updated_at = ?
		WHERE provider = ? AND account_id = ? AND external_reference = ? AND status = 'PENDING'
	`, status, settledEventID, now, provider, accountID, extRef)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Service) loadCheckpoint(ctx context.Context, provider, accountID string) (checkpointState, error) {
	var cp checkpointState
	var cur, floor sql.NullString
	err := s.store.ReadDB().QueryRowContext(ctx, `
		SELECT cursor_value, pending_floor_observed_at, version
		FROM sync_checkpoints
		WHERE provider = ? AND account_id = ?
	`, provider, accountID).Scan(&cur, &floor, &cp.version)
	if errors.Is(err, sql.ErrNoRows) {
		return checkpointState{exists: false}, nil
	}
	if err != nil {
		return checkpointState{}, err
	}
	cp.exists = true
	if cur.Valid {
		cp.cursorValue = cur.String
	}
	if floor.Valid {
		cp.pendingFloor = floor.String
	}
	return cp, nil
}

func effectiveFetchCursor(cp checkpointState) string {
	cur := strings.TrimSpace(cp.cursorValue)
	floor := strings.TrimSpace(cp.pendingFloor)
	if floor == "" {
		return cur
	}
	if cur == "" {
		return floor
	}
	tCur, _, err1 := NormalizeTimestampUTC(cur)
	tFloor, floorNorm, err2 := NormalizeTimestampUTC(floor)
	if err1 == nil && err2 == nil && tFloor.Before(tCur) {
		return floorNorm
	}
	return cur
}

func verifyCheckpointVersionTx(ctx context.Context, tx *sql.Tx, provider, accountID string, expected checkpointState) error {
	var curVer int64
	err := tx.QueryRowContext(ctx, `
		SELECT version FROM sync_checkpoints WHERE provider = ? AND account_id = ?
	`, provider, accountID).Scan(&curVer)
	if errors.Is(err, sql.ErrNoRows) {
		if expected.exists {
			return domain.ConflictError("SYNC_CHECKPOINT_CONFLICT", "sync checkpoint disappeared concurrently")
		}
		return nil
	}
	if err != nil {
		return err
	}
	if !expected.exists || curVer != expected.version {
		return domain.ConflictError("SYNC_CHECKPOINT_CONFLICT", "sync checkpoint was modified by a concurrent sync")
	}
	return nil
}

func advanceCheckpointTx(
	ctx context.Context,
	tx *sql.Tx,
	provider, cryptoAcctID, cashAcctID string,
	prev checkpointState,
	pageMaxTime time.Time,
	pageMaxNorm, pageMaxExtID string,
	pageNextTime time.Time,
	pageNextNorm string,
	now string,
) (checkpointState, error) {
	// Determine the chronological high-watermark from previous cursor, page items, and provider nextCursor.
	var bestTime time.Time
	var bestNorm string
	if prev.cursorValue != "" {
		if t, norm, err := NormalizeTimestampUTC(prev.cursorValue); err == nil {
			bestTime = t
			bestNorm = norm
		}
	}
	if !pageMaxTime.IsZero() && (bestTime.IsZero() || pageMaxTime.After(bestTime)) {
		bestTime = pageMaxTime
		bestNorm = pageMaxNorm
	}
	if !pageNextTime.IsZero() && (bestTime.IsZero() || pageNextTime.After(bestTime)) {
		bestTime = pageNextTime
		bestNorm = pageNextNorm
	}

	// K42 / R4: Check oldest remaining PENDING transfer across Coinbase accounts for this provider.
	var oldestPendingNull sql.NullString
	if err := tx.QueryRowContext(ctx, `
		SELECT MIN(observed_at)
		FROM pending_external_transfers
		WHERE provider = ? AND account_id IN (?, ?) AND status = 'PENDING'
	`, provider, cryptoAcctID, cashAcctID).Scan(&oldestPendingNull); err != nil {
		return prev, err
	}

	var floorPtr *string
	finalCursor := bestNorm
	if oldestPendingNull.Valid && strings.TrimSpace(oldestPendingNull.String) != "" {
		tPend, pendNorm, err := NormalizeTimestampUTC(oldestPendingNull.String)
		if err == nil {
			f := pendNorm
			floorPtr = &f
			if bestTime.IsZero() || !tPend.After(bestTime) {
				// Rewind durable cursor directly to oldest pending observed_at so inclusive >= fetch ALWAYS picks up settlement!
				finalCursor = pendNorm
			}
		}
	}

	var cursorPtr, lastObsPtr, lastExtPtr *string
	if finalCursor != "" {
		c := finalCursor
		cursorPtr = &c
	}
	if pageMaxNorm != "" {
		o := pageMaxNorm
		lastObsPtr = &o
	}
	if pageMaxExtID != "" {
		e := pageMaxExtID
		lastExtPtr = &e
	}

	var nextVer int64
	if !prev.exists {
		nextVer = 1
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO sync_checkpoints (
				provider, account_id, cursor_value, last_observed_at, last_external_id,
				pending_floor_observed_at, version, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		`, provider, cryptoAcctID, cursorPtr, lastObsPtr, lastExtPtr, floorPtr, nextVer, now); err != nil {
			return prev, err
		}
	} else {
		nextVer = prev.version + 1
		res, err := tx.ExecContext(ctx, `
			UPDATE sync_checkpoints
			SET cursor_value = ?,
			    last_observed_at = COALESCE(?, last_observed_at),
			    last_external_id = COALESCE(?, last_external_id),
			    pending_floor_observed_at = ?,
			    version = ?,
			    updated_at = ?
			WHERE provider = ? AND account_id = ? AND version = ?
		`, cursorPtr, lastObsPtr, lastExtPtr, floorPtr, nextVer, now, provider, cryptoAcctID, prev.version)
		if err != nil {
			return prev, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return prev, domain.ConflictError("SYNC_CHECKPOINT_CONFLICT", "sync checkpoint version changed concurrently")
		}
	}

	out := checkpointState{
		exists:      true,
		cursorValue: finalCursor,
		version:     nextVer,
	}
	if floorPtr != nil {
		out.pendingFloor = *floorPtr
	}
	return out, nil
}

func (s *Service) insertSyncRun(ctx context.Context, run SyncRun) error {
	return s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO sync_runs (
				id, provider, mode, status, cursor_from, cursor_to, coverage_start, coverage_end,
				items_seen, items_imported, items_duplicate, items_pending, items_conflict,
				error_code, error_message, started_at, finished_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, run.ID, run.Provider, run.Mode, run.Status, run.CursorFrom, run.CursorTo,
			run.CoverageStart, run.CoverageEnd, run.ItemsSeen, run.ItemsImported,
			run.ItemsDuplicate, run.ItemsPending, run.ItemsConflict, run.ErrorCode,
			run.ErrorMessage, run.StartedAt, run.FinishedAt)
		return err
	})
}

func (s *Service) updateSyncRun(ctx context.Context, run SyncRun) error {
	return s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE sync_runs SET
				status = ?, cursor_to = ?, coverage_start = ?, coverage_end = ?,
				items_seen = ?, items_imported = ?, items_duplicate = ?, items_pending = ?, items_conflict = ?,
				error_code = ?, error_message = ?, finished_at = ?
			WHERE id = ?
		`, run.Status, run.CursorTo, run.CoverageStart, run.CoverageEnd,
			run.ItemsSeen, run.ItemsImported, run.ItemsDuplicate, run.ItemsPending, run.ItemsConflict,
			run.ErrorCode, run.ErrorMessage, run.FinishedAt, run.ID)
		return err
	})
}

func (s *Service) failSyncRun(ctx context.Context, run *SyncRun, code, msg string) {
	run.Status = "FAILED"
	run.ErrorCode = &code
	run.ErrorMessage = &msg
	fin := time.Now().UTC().Format(time.RFC3339Nano)
	run.FinishedAt = &fin
	_ = s.updateSyncRun(ctx, *run)
}

func sanitizeSyncError(err error) string {
	if err == nil {
		return ""
	}
	var de *domain.Error
	if errors.As(err, &de) {
		msg := fmt.Sprintf("%s: %s", de.Code, de.Message)
		if len(msg) > 240 {
			return msg[:240]
		}
		return msg
	}
	return "internal sync processing error"
}

func (s *Service) listSyncRuns(ctx context.Context, limit int) ([]SyncRun, error) {
	rows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT id, provider, mode, status, cursor_from, cursor_to, coverage_start, coverage_end,
		       items_seen, items_imported, items_duplicate, items_pending, items_conflict,
		       error_code, error_message, started_at, finished_at
		FROM sync_runs
		ORDER BY started_at DESC
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SyncRun{}
	for rows.Next() {
		var r SyncRun
		if err := rows.Scan(&r.ID, &r.Provider, &r.Mode, &r.Status, &r.CursorFrom, &r.CursorTo,
			&r.CoverageStart, &r.CoverageEnd, &r.ItemsSeen, &r.ItemsImported,
			&r.ItemsDuplicate, &r.ItemsPending, &r.ItemsConflict, &r.ErrorCode,
			&r.ErrorMessage, &r.StartedAt, &r.FinishedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Service) listLatestReconciliation(ctx context.Context) ([]ReconciliationRow, error) {
	rows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT id, sync_run_id, account_id, instrument_id, asset_symbol, as_of,
		       ledger_quantity, external_quantity, pending_quantity, delta_quantity,
		       status, COALESCE(note, ''), created_at
		FROM balance_reconciliation_snapshots
		WHERE created_at = (SELECT MAX(created_at) FROM balance_reconciliation_snapshots)
		ORDER BY asset_symbol ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ReconciliationRow{}
	for rows.Next() {
		var r ReconciliationRow
		if err := rows.Scan(&r.ID, &r.SyncRunID, &r.AccountID, &r.InstrumentID, &r.AssetSymbol,
			&r.AsOf, &r.LedgerQuantity, &r.ExternalQuantity, &r.PendingQuantity,
			&r.DeltaQuantity, &r.Status, &r.Note, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Service) listPendingTransfers(ctx context.Context, onlyPending bool) ([]PendingTransfer, error) {
	q := `
		SELECT id, provider, external_reference, account_id, instrument_id, asset_symbol,
		       direction, quantity, estimated_eur, observed_at, status, settled_event_id, COALESCE(note, ''), updated_at
		FROM pending_external_transfers
	`
	if onlyPending {
		q += ` WHERE status = 'PENDING'`
	}
	q += ` ORDER BY observed_at DESC`
	rows, err := s.store.ReadDB().QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PendingTransfer{}
	for rows.Next() {
		var p PendingTransfer
		if err := rows.Scan(&p.ID, &p.Provider, &p.ExternalReference, &p.AccountID, &p.InstrumentID,
			&p.AssetSymbol, &p.Direction, &p.Quantity, &p.EstimatedEUR, &p.ObservedAt,
			&p.Status, &p.SettledEventID, &p.Note, &p.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Service) listOpenConflicts(ctx context.Context, limit int) ([]SyncConflict, error) {
	rows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT id, sync_run_id, provider, account_id, id_kind, external_id,
		       reason_code, reason_message, payload_hash, semantic_fingerprint,
		       existing_event_id, status, created_at, resolved_at
		FROM sync_conflicts
		WHERE status = 'OPEN'
		ORDER BY created_at DESC
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SyncConflict{}
	for rows.Next() {
		var c SyncConflict
		if err := rows.Scan(&c.ID, &c.SyncRunID, &c.Provider, &c.AccountID, &c.IDKind, &c.ExternalID,
			&c.ReasonCode, &c.ReasonMessage, &c.PayloadHash, &c.SemanticFingerprint,
			&c.ExistingEventID, &c.Status, &c.CreatedAt, &c.ResolvedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// formatQtyOrCash preserves full 12-decimal crypto quantity precision when digits beyond scale 8 are non-zero (K15),
// while keeping standard 8-decimal crypto and 2-decimal EUR cash formatting clean.
func formatQtyOrCash(d money.Decimal, isCash bool) string {
	if isCash {
		q2, err := d.Quantize(money.ScaleSettlement)
		if err == nil && d.Equal(q2) {
			if s, err := d.FormatAmount2(); err == nil {
				return s
			}
		}
		if s, err := d.FormatAmount4(); err == nil {
			return s
		}
		return d.CanonicalString()
	}
	q8, err := d.Quantize(8)
	if err == nil && d.Equal(q8) {
		return q8.CanonicalString()
	}
	if s12, err := d.FormatQuantity12(); err == nil {
		return s12
	}
	return d.CanonicalString()
}

func defaultZero(s string) string {
	if strings.TrimSpace(s) == "" {
		return "0"
	}
	return s
}
