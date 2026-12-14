package coinbase

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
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
	store      *db.Store
	accounts   *account.Service
	ledger     *ledger.Service
	marketdata *marketdata.Service
	client     ReadOnlyClient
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
	if c != nil {
		s.client = c
	}
}

// GetStatus returns the complete Coinbase sync & balance reconciliation status for the UI and REST API.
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

	var latestRun *SyncRun
	var lastCursor *string
	if len(runs) > 0 {
		r := runs[0]
		latestRun = &r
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
	}, nil
}

// Sync runs a read-only Coinbase API sync (INCREMENTAL, BACKFILL, or RECONCILE) idempotently,
// updating pending transfers and running per-asset balance reconciliation.
func (s *Service) Sync(ctx context.Context, mode string) (SyncResult, error) {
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

	var cursorFrom string
	if m == "INCREMENTAL" {
		_ = s.store.ReadDB().QueryRowContext(ctx, `
			SELECT cursor_to FROM sync_runs
			WHERE provider = ? AND status IN ('COMPLETED', 'PARTIAL') AND cursor_to IS NOT NULL AND cursor_to != ''
			ORDER BY started_at DESC LIMIT 1
		`, ProviderAPI).Scan(&cursorFrom)
	}

	startedAt := time.Now().UTC().Format(time.RFC3339Nano)
	run := SyncRun{
		ID:        uuid.NewString(),
		Provider:  ProviderAPI,
		Mode:      m,
		Status:    "RUNNING",
		StartedAt: startedAt,
	}
	if cursorFrom != "" {
		cf := cursorFrom
		run.CursorFrom = &cf
	}

	if err := s.insertSyncRun(ctx, run); err != nil {
		return SyncResult{}, err
	}

	var txs []ExternalTransaction
	var nextCursor string
	if m != "RECONCILE" {
		txs, nextCursor, err = s.client.FetchTransactions(ctx, cursorFrom)
		if err != nil {
			s.failSyncRun(ctx, &run, "FETCH_FAILED", err.Error())
			return SyncResult{Run: run}, err
		}
	}

	if err := s.ingestTransactions(ctx, ProviderAPI, cryptoAcct, cashAcct, txs, &run); err != nil {
		s.failSyncRun(ctx, &run, "INGEST_FAILED", err.Error())
		return SyncResult{Run: run}, err
	}

	if nextCursor != "" {
		// Never advance the incremental watermark past an unsettled pending transfer,
		// so pending -> completed status transitions are guaranteed to be picked up on the next sync.
		var oldestPendingObs string
		_ = s.store.ReadDB().QueryRowContext(ctx, `
			SELECT MIN(observed_at) FROM pending_external_transfers WHERE status = 'PENDING' AND provider = ?
		`, ProviderAPI).Scan(&oldestPendingObs)
		if oldestPendingObs != "" && oldestPendingObs <= nextCursor {
			if cursorFrom != "" && cursorFrom < oldestPendingObs {
				nc := cursorFrom
				run.CursorTo = &nc
			} else {
				// Keep cursor empty/unadvanced before oldest pending until it settles (idempotency protects replays)
				run.CursorTo = nil
			}
		} else {
			nc := nextCursor
			run.CursorTo = &nc
		}
	}

	reconciliations, err := s.ReconcileBalances(ctx, run.ID)
	if err != nil {
		s.failSyncRun(ctx, &run, "RECONCILE_FAILED", err.Error())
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
	return SyncResult{
		Run:            run,
		Reconciliation: reconciliations,
		Pending:        pending,
	}, nil
}

// ImportCSVFallback parses a Coinbase CSV statement and ingests it idempotently with cross-source deduplication.
func (s *Service) ImportCSVFallback(ctx context.Context, filename string, csvBytes []byte) (SyncResult, error) {
	txs, err := ParseCoinbaseCSV(csvBytes, filename)
	if err != nil {
		return SyncResult{}, err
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

	if err := s.ingestTransactions(ctx, ProviderCSV, cryptoAcct, cashAcct, txs, &run); err != nil {
		s.failSyncRun(ctx, &run, "CSV_INGEST_FAILED", err.Error())
		return SyncResult{Run: run}, err
	}

	var reconciliations []ReconciliationRow
	if s.client.IsConfigured() {
		reconciliations, _ = s.ReconcileBalances(ctx, run.ID)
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
	return SyncResult{
		Run:            run,
		Reconciliation: reconciliations,
		Pending:        pending,
	}, nil
}

// ReconcileBalances compares OpenPortfolio's deterministic SQLite ledger balances per asset against
// the external Coinbase balances (accounting transparently for open pending transfers).
func (s *Service) ReconcileBalances(ctx context.Context, syncRunID string) ([]ReconciliationRow, error) {
	if !s.client.IsConfigured() {
		return nil, domain.PreconditionError("COINBASE_LIVE_MODE_DISABLED",
			"Coinbase live API balance reconciliation is disabled pending IN-05 verification")
	}
	cryptoAcct, cashAcct, err := s.findOrCreateCoinbaseAccounts(ctx)
	if err != nil {
		return nil, err
	}
	extBalances, asOf, err := s.client.FetchBalances(ctx)
	if err != nil {
		return nil, err
	}
	if asOf == "" {
		asOf = time.Now().UTC().Format(time.RFC3339)
	}

	// Build symbol -> instrument map and exact ledger quantities in apd/v3 (never SQL SUM).
	instruments, err := s.accounts.ListInstruments(ctx)
	if err != nil {
		return nil, err
	}
	instByID := map[string]account.Instrument{}
	instBySym := map[string]account.Instrument{}
	for _, inst := range instruments {
		instByID[inst.ID] = inst
		if inst.CryptoAssetID != nil && *inst.CryptoAssetID != "" {
			instBySym[strings.ToUpper(*inst.CryptoAssetID)] = inst
		}
	}

	ledgerCryptoQty := map[string]money.Decimal{}
	rows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT l.instrument_id, l.quantity
		FROM ledger_legs l
		JOIN ledger_events e ON e.id = l.event_id
		WHERE l.account_id = ? AND l.leg_role = 'POSITION' AND l.quantity IS NOT NULL
	`, cryptoAcct.ID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var iid, qStr string
		if err := rows.Scan(&iid, &qStr); err != nil {
			rows.Close()
			return nil, err
		}
		inst, ok := instByID[iid]
		if !ok || inst.CryptoAssetID == nil {
			continue
		}
		sym := strings.ToUpper(*inst.CryptoAssetID)
		q, _ := money.Parse(qStr)
		cur, ok := ledgerCryptoQty[sym]
		if !ok {
			cur = money.Zero()
		}
		ledgerCryptoQty[sym], _ = cur.Add(q)
	}
	rows.Close()

	ledgerCashEUR := money.Zero()
	cRows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT l.amount
		FROM ledger_legs l
		JOIN ledger_events e ON e.id = l.event_id
		WHERE l.account_id = ? AND l.leg_role = 'CASH' AND l.currency = 'EUR'
	`, cashAcct.ID)
	if err != nil {
		return nil, err
	}
	for cRows.Next() {
		var aStr string
		if err := cRows.Scan(&aStr); err != nil {
			cRows.Close()
			return nil, err
		}
		d, _ := money.Parse(aStr)
		ledgerCashEUR, _ = ledgerCashEUR.Add(d)
	}
	cRows.Close()

	// Collect active pending transfers per symbol.
	pendingBySym := map[string]money.Decimal{}
	pRows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT asset_symbol, direction, quantity
		FROM pending_external_transfers
		WHERE status = 'PENDING' AND account_id IN (?, ?)
	`, cryptoAcct.ID, cashAcct.ID)
	if err != nil {
		return nil, err
	}
	for pRows.Next() {
		var sym, dir, qStr string
		if err := pRows.Scan(&sym, &dir, &qStr); err != nil {
			pRows.Close()
			return nil, err
		}
		sym = strings.ToUpper(sym)
		q, _ := money.Parse(qStr)
		if dir == "OUT" {
			q = q.Neg()
		}
		cur, ok := pendingBySym[sym]
		if !ok {
			cur = money.Zero()
		}
		pendingBySym[sym], _ = cur.Add(q)
	}
	pRows.Close()

	// Union of all symbols present in external balances, ledger, or pending transfers.
	symSet := map[string]bool{"EUR": true}
	extBySym := map[string]ExternalBalance{}
	for _, eb := range extBalances {
		sym := strings.ToUpper(eb.AssetSymbol)
		symSet[sym] = true
		extBySym[sym] = eb
	}
	for sym := range ledgerCryptoQty {
		symSet[sym] = true
	}
	for sym := range pendingBySym {
		symSet[sym] = true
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
			} else if inst, ok := instBySym[sym]; ok {
				id := inst.ID
				instIDPtr = &id
			}

			ledgerDec := ledgerCryptoQty[sym]
			if isCash {
				ledgerDec = ledgerCashEUR
			}
			extDec := money.Zero()
			if eb, ok := extBySym[sym]; ok {
				extDec, _ = money.Parse(eb.Quantity)
			}
			pendDec, ok := pendingBySym[sym]
			if !ok {
				pendDec = money.Zero()
			}

			// Delta = external - ledger
			deltaDec, _ := extDec.Sub(ledgerDec)
			// Unexplained delta after accounting for pending transfers = (external - ledger) - pending
			unexplainedDec, _ := deltaDec.Sub(pendDec)

			status := "MATCHED"
			note := "Ledger- und Coinbase-Bestand stimmen exakt überein."
			if !deltaDec.IsZero() || !pendDec.IsZero() {
				if unexplainedDec.IsZero() && !pendDec.IsZero() {
					status = "PENDING_TRANSFER"
					note = fmt.Sprintf("Differenz vollständig durch offenen Transfer (%s %s) erklärt.", strings.ReplaceAll(formatQtyOrCash(pendDec, isCash), ".", ","), sym)
				} else if !deltaDec.IsZero() {
					status = "DISCREPANCY"
					note = fmt.Sprintf("Ungeklärte Abweichung von %s %s zwischen Coinbase und Ledger.", strings.ReplaceAll(formatQtyOrCash(unexplainedDec, isCash), ".", ","), sym)
				}
			}

			lStr := formatQtyOrCash(ledgerDec, isCash)
			eStr := formatQtyOrCash(extDec, isCash)
			pStr := formatQtyOrCash(pendDec, isCash)
			dStr := formatQtyOrCash(deltaDec, isCash)

			row := ReconciliationRow{
				ID:               uuid.NewString(),
				SyncRunID:        runIDPtr,
				AccountID:        acctID,
				InstrumentID:     instIDPtr,
				AssetSymbol:      sym,
				AsOf:             asOf,
				LedgerQuantity:   lStr,
				ExternalQuantity: eStr,
				PendingQuantity:  pStr,
				DeltaQuantity:    dStr,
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

func (s *Service) ingestTransactions(ctx context.Context, provider string, cryptoAcct, cashAcct account.Account, txs []ExternalTransaction, run *SyncRun) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var covStart, covEnd string

	for _, txRec := range txs {
		run.ItemsSeen++
		if txRec.TradeDate != "" {
			if covStart == "" || txRec.TradeDate < covStart {
				covStart = txRec.TradeDate
			}
			if covEnd == "" || txRec.TradeDate > covEnd {
				covEnd = txRec.TradeDate
			}
		}

		// Handle PENDING external transfers without booking premature ledger events.
		if txRec.Status == TxStatusPending {
			if err := s.upsertPendingTransfer(ctx, provider, cryptoAcct, cashAcct, txRec, now); err != nil {
				return err
			}
			run.ItemsPending++
			continue
		}
		if txRec.Status == TxStatusCancelled {
			_ = s.markPendingStatus(ctx, provider, txRec.ExternalID, "CANCELLED", nil, now)
			continue
		}

		// Ensure instruments + EUR spot quotes exist for crypto assets.
		var primaryInst *account.Instrument
		if strings.ToUpper(txRec.AssetSymbol) != "EUR" {
			inst, err := s.ensureCryptoInstrument(ctx, txRec.AssetSymbol, txRec.AssetName, txRec.CryptoNetwork)
			if err != nil {
				return err
			}
			primaryInst = &inst
			s.upsertSpotQuoteIfPositive(ctx, inst.ID, txRec.TradeDate, txRec.ObservedAt, txRec.UnitPriceEUR)
		}
		var targetInst *account.Instrument
		if txRec.Kind == KindSwap && txRec.ToAssetSymbol != "" {
			inst, err := s.ensureCryptoInstrument(ctx, txRec.ToAssetSymbol, txRec.ToAssetName, txRec.ToCryptoNetwork)
			if err != nil {
				return err
			}
			targetInst = &inst
			s.upsertSpotQuoteIfPositive(ctx, inst.ID, txRec.TradeDate, txRec.ObservedAt, txRec.ToUnitPriceEUR)
		}

		postIn, fp, err := buildLedgerEventInput(provider, cryptoAcct.ID, cashAcct.ID, primaryInst, targetInst, txRec)
		if err != nil {
			return err
		}
		postIn.FingerprintOverride = fp

		// Idempotency & Cross-Source Deduplication:
		// 1. Exact external reference match (same provider OR across COINBASE_API / COINBASE_CSV).
		// 2. Semantic fingerprint match on the primary account (catches CSV fallback over API sync & vice versa).
		var existingID string
		if txRec.ExternalID != "" {
			if err := s.store.ReadDB().QueryRowContext(ctx, `
				SELECT id FROM ledger_events
				WHERE status = 'POSTED' AND primary_account_id = ? AND external_reference = ?
				LIMIT 1
			`, postIn.PrimaryAccountID, txRec.ExternalID).Scan(&existingID); err == nil && existingID != "" {
				run.ItemsDuplicate++
				_ = s.markPendingStatus(ctx, provider, txRec.ExternalID, "SETTLED", &existingID, now)
				continue
			}
		}
		if err := s.store.ReadDB().QueryRowContext(ctx, `
			SELECT id FROM ledger_events
			WHERE status = 'POSTED' AND primary_account_id = ? AND semantic_fingerprint = ?
			LIMIT 1
		`, postIn.PrimaryAccountID, fp).Scan(&existingID); err == nil && existingID != "" {
			run.ItemsDuplicate++
			_ = s.markPendingStatus(ctx, provider, txRec.ExternalID, "SETTLED", &existingID, now)
			continue
		}

		// Atomic ledger booking + FIFO rebuild + snapshot invalidation + settle pending transfer if previously pending.
		var bookedEvent ledger.Event
		err = s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
			ev, err := s.ledger.PostEventTx(ctx, tx, postIn)
			if err != nil {
				return err
			}
			bookedEvent = ev
			if txRec.ExternalID != "" {
				_, _ = tx.ExecContext(ctx, `
					UPDATE pending_external_transfers
					SET status = 'SETTLED', settled_event_id = ?, updated_at = ?
					WHERE external_reference = ? AND status = 'PENDING'
				`, ev.ID, now, txRec.ExternalID)
			}
			return nil
		})
		if err != nil {
			var de *domain.Error
			if errors.As(err, &de) && de.Code == "DUPLICATE_EXTERNAL_REFERENCE" {
				run.ItemsDuplicate++
				continue
			}
			return err
		}
		if bookedEvent.ID != "" {
			run.ItemsImported++
		}
	}

	if covStart != "" {
		run.CoverageStart = &covStart
	}
	if covEnd != "" {
		run.CoverageEnd = &covEnd
	}
	return nil
}

func buildLedgerEventInput(provider, cryptoAcctID, cashAcctID string, inst, toInst *account.Instrument, tx ExternalTransaction) (ledger.PostEventInput, string, error) {
	qtyDec, err := money.Parse(tx.Quantity)
	if err != nil {
		return ledger.PostEventInput{}, "", err
	}
	grossDec, err := money.Parse(defaultZero(tx.GrossEUR))
	if err != nil {
		return ledger.PostEventInput{}, "", err
	}
	feeDec, err := money.Parse(defaultZero(tx.FeeEUR))
	if err != nil {
		return ledger.PostEventInput{}, "", err
	}
	netDec, err := money.Parse(defaultZero(tx.NetEUR))
	if err != nil {
		return ledger.PostEventInput{}, "", err
	}
	unitDec, _ := money.Parse(defaultZero(tx.UnitPriceEUR))

	extRef := tx.ExternalID
	var extRefPtr *string
	if extRef != "" {
		extRefPtr = &extRef
	}
	var notesPtr *string
	if tx.Notes != "" {
		n := tx.Notes
		notesPtr = &n
	}
	var tgPtr *string
	if tx.TransferGroupID != "" {
		tg := tx.TransferGroupID
		tgPtr = &tg
	}

	qtyCanon, _ := qtyDec.Abs().FormatQuantity12()
	negQtyCanon, _ := qtyDec.Abs().Neg().FormatQuantity12()
	unitCanon, _ := unitDec.FormatPrice8()
	grossCanon, _ := grossDec.Abs().FormatAmount4()
	feeCanon, _ := feeDec.Abs().FormatAmount4()

	var evType ledger.EventType
	primaryAcct := cryptoAcctID
	var legs []ledger.LegInput
	fpQty := qtyCanon
	fpNet := grossCanon

	switch tx.Kind {
	case KindBuy, KindRecurringBuy:
		evType = ledger.EventBuy
		sub := "COINBASE_BUY"
		if tx.Kind == KindRecurringBuy {
			sub = "RECURRING_BUY"
		}
		expectedCash, _ := grossDec.Abs().Add(feeDec.Abs())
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
		if feeDec.Abs().IsPositive() {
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
		expectedCash, _ := grossDec.Abs().Sub(feeDec.Abs())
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
		if feeDec.Abs().IsPositive() {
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
		if toInst == nil {
			return ledger.PostEventInput{}, "", domain.ValidationError("SWAP_MISSING_TARGET", "CRYPTO_SWAP requires target instrument")
		}
		toQtyDec, err := money.Parse(tx.ToQuantity)
		if err != nil || !toQtyDec.IsPositive() {
			return ledger.PostEventInput{}, "", domain.ValidationError("SWAP_INVALID_TARGET_QTY", "CRYPTO_SWAP requires positive target quantity")
		}
		toQtyCanon, _ := toQtyDec.FormatQuantity12()
		toUnitDec, _ := money.Parse(defaultZero(tx.ToUnitPriceEUR))
		toUnitCanon, _ := toUnitDec.FormatPrice8()
		acqEUR, _ := grossDec.Abs().Sub(feeDec.Abs())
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
		if feeDec.Abs().IsPositive() {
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
		fairEUR, _ := grossDec.Abs().Sub(feeDec.Abs())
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
		if feeDec.Abs().IsPositive() {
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
		amtPos, _ := netDec.Abs().FormatAmount4()
		if netDec.IsZero() {
			amtPos = grossCanon
		}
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
		amtNeg, _ := netDec.Abs().Neg().FormatAmount4()
		if netDec.IsZero() {
			amtNeg, _ = grossDec.Abs().Neg().FormatAmount4()
		}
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
		if strings.ToUpper(tx.AssetSymbol) == "EUR" {
			primaryAcct = cashAcctID
			amtPos, _ := netDec.Abs().FormatAmount4()
			if netDec.IsZero() {
				amtPos = grossCanon
			}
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
		}

	case KindTransferOut:
		evType = ledger.EventTransferOut
		if strings.ToUpper(tx.AssetSymbol) == "EUR" {
			primaryAcct = cashAcctID
			amtNeg, _ := netDec.Abs().Neg().FormatAmount4()
			if netDec.IsZero() {
				amtNeg, _ = grossDec.Abs().Neg().FormatAmount4()
			}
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
		}

	default:
		return ledger.PostEventInput{}, "", domain.ValidationError("UNSUPPORTED_TX_KIND", fmt.Sprintf("unsupported Coinbase tx kind %q", tx.Kind))
	}

	// Deterministic cross-source fingerprint so API sync & CSV fallback never duplicate each other.
	fpAsset := strings.ToUpper(tx.AssetSymbol)
	if tx.Kind == KindSwap && tx.ToAssetSymbol != "" {
		fpAsset = fpAsset + "->" + strings.ToUpper(tx.ToAssetSymbol)
	}
	fp := domain.SemanticFingerprint(primaryAcct, string(evType), tx.TradeDate, fpAsset, fpQty, grossCanon, "EUR", fpNet, "EUR")

	return ledger.PostEventInput{
		EventType:         evType,
		TradeDate:         tx.TradeDate,
		BookingDate:       tx.TradeDate,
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

func (s *Service) ensureCryptoInstrument(ctx context.Context, symbol, name, network string) (account.Instrument, error) {
	sym := strings.ToUpper(strings.TrimSpace(symbol))
	net := strings.ToUpper(strings.TrimSpace(network))
	if net == "" {
		net = defaultCryptoNetwork(sym)
	}
	if strings.TrimSpace(name) == "" {
		name = defaultAssetName(sym)
	}
	list, err := s.accounts.ListInstruments(ctx)
	if err != nil {
		return account.Instrument{}, err
	}
	for _, inst := range list {
		if inst.CryptoAssetID != nil && strings.EqualFold(*inst.CryptoAssetID, sym) {
			return inst, nil
		}
	}
	inst, err := s.accounts.CreateInstrument(ctx, account.CreateInstrumentInput{
		Name:          name,
		AssetClass:    account.AssetClassCrypto,
		CryptoNetwork: &net,
		CryptoAssetID: &sym,
		QuantityScale: 8,
	})
	if err != nil {
		return account.Instrument{}, err
	}
	_ = s.marketdata.UpsertListing(ctx, marketdata.ListingInput{
		InstrumentID:   inst.ID,
		Venue:          marketdata.VenueCoinbaseSpot,
		Currency:       "EUR",
		ProviderSymbol: sym + "-EUR",
		Priority:       10,
		IsCrypto247:    true,
		ValidFrom:      "2020-01-01",
	})
	return inst, nil
}

func (s *Service) upsertSpotQuoteIfPositive(ctx context.Context, instID, tradeDate, observedAt, unitPriceEUR string) {
	p, err := money.Parse(unitPriceEUR)
	if err != nil || !p.IsPositive() || tradeDate == "" {
		return
	}
	pStr, _ := p.FormatAmount2()
	_ = s.marketdata.UpsertPriceQuotes(ctx, []marketdata.PriceQuoteInput{{
		InstrumentID: instID,
		Venue:        marketdata.VenueCoinbaseSpot,
		Source:       "COINBASE_SPOT",
		QuoteDate:    tradeDate,
		ObservedAt:   observedAt,
		Currency:     "EUR",
		Price:        pStr,
	}})
}

func (s *Service) upsertPendingTransfer(ctx context.Context, provider string, cryptoAcct, cashAcct account.Account, txRec ExternalTransaction, now string) error {
	acctID := cryptoAcct.ID
	var instID *string
	if strings.ToUpper(txRec.AssetSymbol) == "EUR" {
		acctID = cashAcct.ID
	} else {
		inst, err := s.ensureCryptoInstrument(ctx, txRec.AssetSymbol, txRec.AssetName, txRec.CryptoNetwork)
		if err != nil {
			return err
		}
		instID = &inst.ID
	}
	dir := "IN"
	if txRec.Kind == KindTransferOut || txRec.Kind == KindWithdrawal {
		dir = "OUT"
	}
	qDec, _ := money.Parse(txRec.Quantity)
	qStr, _ := qDec.Abs().FormatQuantity12()
	var estPtr *string
	if txRec.GrossEUR != "" {
		g := txRec.GrossEUR
		estPtr = &g
	}
	return s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO pending_external_transfers (
				id, provider, external_reference, account_id, instrument_id, asset_symbol,
				direction, quantity, estimated_eur, observed_at, status, note, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'PENDING', ?, ?)
			ON CONFLICT(provider, external_reference) DO UPDATE SET
				quantity = excluded.quantity,
				estimated_eur = excluded.estimated_eur,
				status = CASE WHEN pending_external_transfers.status = 'SETTLED' THEN 'SETTLED' ELSE 'PENDING' END,
				note = excluded.note,
				updated_at = excluded.updated_at
		`, uuid.NewString(), provider, txRec.ExternalID, acctID, instID, strings.ToUpper(txRec.AssetSymbol),
			dir, qStr, estPtr, txRec.ObservedAt, txRec.Notes, now)
		return err
	})
}

func (s *Service) markPendingStatus(ctx context.Context, provider, extRef, status string, settledEventID *string, now string) error {
	if extRef == "" {
		return nil
	}
	return s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE pending_external_transfers
			SET status = ?, settled_event_id = COALESCE(?, settled_event_id), updated_at = ?
			WHERE external_reference = ? AND status = 'PENDING'
		`, status, settledEventID, now, extRef)
		return err
	})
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

func formatQtyOrCash(d money.Decimal, isCash bool) string {
	if isCash {
		s, err := d.FormatAmount2()
		if err == nil {
			return s
		}
	}
	q, err := d.Quantize(8)
	if err == nil {
		return q.CanonicalString()
	}
	return d.CanonicalString()
}

func defaultZero(s string) string {
	if strings.TrimSpace(s) == "" {
		return "0"
	}
	return s
}
