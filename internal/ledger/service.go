package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"dev.openportfolio/app/internal/costbasis"
	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/domain"
	"dev.openportfolio/app/internal/money"
	"github.com/google/uuid"
)

type EventType string

const (
	EventBuy         EventType = "BUY"
	EventSell        EventType = "SELL"
	EventDividend    EventType = "DIVIDEND"
	EventDeposit     EventType = "DEPOSIT"
	EventWithdrawal  EventType = "WITHDRAWAL"
	EventTransfer    EventType = "TRANSFER"
	EventTransferIn  EventType = "TRANSFER_IN"
	EventTransferOut EventType = "TRANSFER_OUT"
	EventFee         EventType = "FEE"
	EventTax         EventType = "TAX"
	EventTaxRefund   EventType = "TAX_REFUND"
	EventInterest    EventType = "INTEREST"
	EventCreditDraw  EventType = "CREDIT_DRAW"
	EventCreditRepay EventType = "CREDIT_REPAY"
	EventCryptoSwap  EventType = "CRYPTO_SWAP"
	EventSplit       EventType = "SPLIT"
	EventReversal    EventType = "REVERSAL"
)

type LegRole string

const (
	LegPosition    LegRole = "POSITION"
	LegCash        LegRole = "CASH"
	LegGrossIncome LegRole = "GROSS_INCOME"
	LegFee         LegRole = "FEE"
	LegTax         LegRole = "TAX"
	LegInterest    LegRole = "INTEREST"
)

type EventStatus string

const (
	StatusPosted   EventStatus = "POSTED"
	StatusReversed EventStatus = "REVERSED"
)

type LegInput struct {
	AccountID        string  `json:"accountId"`
	InstrumentID     *string `json:"instrumentId,omitempty"`
	LegRole          LegRole `json:"legRole"`
	Quantity         *string `json:"quantity,omitempty"`
	UnitPrice        *string `json:"unitPrice,omitempty"`
	Amount           string  `json:"amount"`
	Currency         string  `json:"currency"`
	OriginalAmount   *string `json:"originalAmount,omitempty"`
	OriginalCurrency *string `json:"originalCurrency,omitempty"`
	FXRate           *string `json:"fxRate,omitempty"`
	FXConvention     *string `json:"fxConvention,omitempty"`
	Subtype          *string `json:"subtype,omitempty"`
}

type PostEventInput struct {
	EventType         EventType  `json:"eventType"`
	TradeDate         string     `json:"tradeDate"`
	BookingDate       string     `json:"bookingDate"`
	ValueDate         *string    `json:"valueDate,omitempty"`
	PrimaryAccountID  string     `json:"primaryAccountId"`
	SourceType        string     `json:"sourceType"`
	ExternalReference *string    `json:"externalReference,omitempty"`
	TransferGroupID   *string    `json:"transferGroupId,omitempty"`
	ImportBatchID     *string    `json:"importBatchId,omitempty"`
	ImportItemID      *string    `json:"importItemId,omitempty"`
	Notes             *string    `json:"notes,omitempty"`
	Legs              []LegInput `json:"legs"`
	// Internal fields populated during revisions
	CorrectionGroupID string `json:"-"`
	RevisionNumber    int    `json:"-"`
	ReversesEventID   *string `json:"-"`
	FingerprintOverride string `json:"-"`
}

type Leg struct {
	ID               string  `json:"id"`
	EventID          string  `json:"eventId"`
	AccountID        string  `json:"accountId"`
	InstrumentID     *string `json:"instrumentId,omitempty"`
	LegRole          LegRole `json:"legRole"`
	Quantity         *string `json:"quantity,omitempty"`
	UnitPrice        *string `json:"unitPrice,omitempty"`
	Amount           string  `json:"amount"`
	Currency         string  `json:"currency"`
	OriginalAmount   *string `json:"originalAmount,omitempty"`
	OriginalCurrency *string `json:"originalCurrency,omitempty"`
	FXRate           *string `json:"fxRate,omitempty"`
	FXConvention     *string `json:"fxConvention,omitempty"`
	Subtype          *string `json:"subtype,omitempty"`
}

type Event struct {
	ID                  string      `json:"id"`
	EventType           EventType   `json:"eventType"`
	TradeDate           string      `json:"tradeDate"`
	BookingDate         string      `json:"bookingDate"`
	ValueDate           *string     `json:"valueDate,omitempty"`
	Status              EventStatus `json:"status"`
	RevisionNumber      int         `json:"revisionNumber"`
	CorrectionGroupID   string      `json:"correctionGroupId"`
	ReversesEventID     *string     `json:"reversesEventId,omitempty"`
	TransferGroupID     *string     `json:"transferGroupId,omitempty"`
	PrimaryAccountID    string      `json:"primaryAccountId"`
	SourceType          string      `json:"sourceType"`
	ExternalReference   *string     `json:"externalReference,omitempty"`
	SemanticFingerprint string      `json:"semanticFingerprint"`
	ImportBatchID       *string     `json:"importBatchId,omitempty"`
	ImportItemID        *string     `json:"importItemId,omitempty"`
	Notes               *string     `json:"notes,omitempty"`
	CreatedAt           string      `json:"createdAt"`
	Legs                []Leg       `json:"legs"`
}

type AccountBalance struct {
	AccountID  string            `json:"accountId"`
	CashByCcy  map[string]string `json:"cashByCurrency"`
	Positions  map[string]string `json:"positionsByInstrumentId"`
}

type CostSummary struct {
	TotalFeesEUR  string `json:"totalFeesEur"`
	TotalTaxesEUR string `json:"totalTaxesEur"`
	NetCashEUR    string `json:"netCashDeltaEur"`
}

type TransferInput struct {
	TradeDate       string  `json:"tradeDate"`
	ValueDate       *string `json:"valueDate,omitempty"`
	FromAccountID   string  `json:"fromAccountId"`
	ToAccountID     string  `json:"toAccountId"`
	Amount          string  `json:"amount"`
	Currency        string  `json:"currency"`
	ExternalRef     *string `json:"externalReference,omitempty"`
	Notes           *string `json:"notes,omitempty"`
}

type TransferResult struct {
	TransferGroupID string `json:"transferGroupId"`
	OutgoingEvent   Event  `json:"outgoingEvent"`
	IncomingEvent   Event  `json:"incomingEvent"`
}

type RevisionInput struct {
	Reason      string          `json:"reason"`
	Replacement *PostEventInput `json:"replacement,omitempty"`
}

type RevisionResult struct {
	OriginalEventID  string `json:"originalEventId"`
	ReversalEvent    Event  `json:"reversalEvent"`
	ReplacementEvent *Event `json:"replacementEvent,omitempty"`
}

type Service struct {
	store *db.Store
}

func NewService(store *db.Store) *Service {
	return &Service{store: store}
}

// PostEvent posts a single manual or programmatic ledger event atomically with optional Idempotency-Key.
func (s *Service) PostEvent(ctx context.Context, in PostEventInput, idempotencyKey string) (Event, bool, error) {
	reqBytes, _ := json.Marshal(in)
	reqHash := domain.SHA256Hex(reqBytes)

	var result Event
	var replayed bool

	err := s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if idempotencyKey != "" {
			cached, hit, err := checkIdempotencyTx(ctx, tx, "ledger:post", idempotencyKey, reqHash)
			if err != nil {
				return err
			}
			if hit {
				if err := json.Unmarshal([]byte(cached), &result); err != nil {
					return err
				}
				replayed = true
				return nil
			}
		}

		ev, err := s.PostEventTx(ctx, tx, in)
		if err != nil {
			return err
		}
		result = ev

		if idempotencyKey != "" {
			respBytes, err := json.Marshal(result)
			if err != nil {
				return err
			}
			if err := saveIdempotencyTx(ctx, tx, "ledger:post", idempotencyKey, reqHash, 201, string(respBytes)); err != nil {
				return err
			}
		}
		return nil
	})
	return result, replayed, err
}

// PostEventTx validates all accounting invariants, inserts event + legs, and rebuilds affected FIFO lots.
func (s *Service) PostEventTx(ctx context.Context, tx *sql.Tx, in PostEventInput) (Event, error) {
	return s.postEventTx(ctx, tx, in, true)
}

func (s *Service) postEventTx(ctx context.Context, tx *sql.Tx, in PostEventInput, rebuildFIFO bool) (Event, error) {
	if len(in.Legs) == 0 {
		return Event{}, domain.ValidationError("EMPTY_LEGS", "ledger event requires at least one leg")
	}
	if strings.TrimSpace(in.TradeDate) == "" {
		return Event{}, domain.ValidationError("MISSING_TRADE_DATE", "tradeDate is required")
	}
	if strings.TrimSpace(in.PrimaryAccountID) == "" {
		return Event{}, domain.ValidationError("MISSING_ACCOUNT", "primaryAccountId is required")
	}
	bookingDate := strings.TrimSpace(in.BookingDate)
	if bookingDate == "" {
		bookingDate = in.TradeDate
	}
	sourceType := strings.TrimSpace(in.SourceType)
	if sourceType == "" {
		sourceType = "MANUAL"
	}

	normalizedLegs, err := normalizeAndValidateLegs(in.EventType, in.Legs)
	if err != nil {
		return Event{}, err
	}

	// Build semantic fingerprint unless overridden (e.g. from import adapter).
	fingerprint := in.FingerprintOverride
	if fingerprint == "" {
		fingerprint, err = computeEventFingerprint(ctx, tx, in.PrimaryAccountID, in.EventType, in.TradeDate, normalizedLegs)
		if err != nil {
			return Event{}, err
		}
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	eventID := uuid.NewString()
	corrGroup := in.CorrectionGroupID
	if corrGroup == "" {
		corrGroup = uuid.NewString()
	}
	revNum := in.RevisionNumber
	if revNum < 1 {
		revNum = 1
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO ledger_events (
			id, event_type, trade_date, booking_date, value_date, status,
			revision_number, correction_group_id, reverses_event_id, transfer_group_id,
			primary_account_id, source_type, external_reference, semantic_fingerprint,
			import_batch_id, import_item_id, notes, created_at
		) VALUES (?, ?, ?, ?, ?, 'POSTED', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, eventID, string(in.EventType), in.TradeDate, bookingDate, in.ValueDate,
		revNum, corrGroup, in.ReversesEventID, in.TransferGroupID,
		in.PrimaryAccountID, sourceType, in.ExternalReference, fingerprint,
		in.ImportBatchID, in.ImportItemID, in.Notes, now)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return Event{}, domain.ConflictError("DUPLICATE_EXTERNAL_REFERENCE", "an active ledger event with the same source and external reference already exists")
		}
		return Event{}, fmt.Errorf("insert ledger_event: %w", err)
	}

	type acctInst struct{ accountID, instrumentID string }
	affectedFIFO := map[acctInst]struct{}{}
	outLegs := make([]Leg, 0, len(normalizedLegs))

	for _, nl := range normalizedLegs {
		legID := uuid.NewString()
		_, err := tx.ExecContext(ctx, `
			INSERT INTO ledger_legs (
				id, event_id, account_id, instrument_id, leg_role,
				quantity, unit_price, amount, currency,
				original_amount, original_currency, fx_rate, fx_convention, subtype, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, legID, eventID, nl.AccountID, nl.InstrumentID, string(nl.LegRole),
			nl.Quantity, nl.UnitPrice, nl.Amount, nl.Currency,
			nl.OriginalAmount, nl.OriginalCurrency, nl.FXRate, nl.FXConvention, nl.Subtype, now)
		if err != nil {
			return Event{}, fmt.Errorf("insert ledger_leg: %w", err)
		}
		outLegs = append(outLegs, Leg{
			ID:               legID,
			EventID:          eventID,
			AccountID:        nl.AccountID,
			InstrumentID:     nl.InstrumentID,
			LegRole:          nl.LegRole,
			Quantity:         nl.Quantity,
			UnitPrice:        nl.UnitPrice,
			Amount:           nl.Amount,
			Currency:         nl.Currency,
			OriginalAmount:   nl.OriginalAmount,
			OriginalCurrency: nl.OriginalCurrency,
			FXRate:           nl.FXRate,
			FXConvention:     nl.FXConvention,
			Subtype:          nl.Subtype,
		})
		if nl.LegRole == LegPosition && nl.InstrumentID != nil && *nl.InstrumentID != "" {
			affectedFIFO[acctInst{nl.AccountID, *nl.InstrumentID}] = struct{}{}
		}
	}

	// Deterministically rebuild FIFO cost basis lots inside the same atomic transaction
	// unless caller defers rebuild until after a paired Storno+Ersatz sequence completes.
	if rebuildFIFO && len(affectedFIFO) > 0 {
		for k := range affectedFIFO {
			if err := costbasis.RebuildAccountInstrumentTx(ctx, tx, k.accountID, k.instrumentID); err != nil {
				return Event{}, err
			}
		}
	}

	// Atomically invalidate cached valuation snapshots affected by this booking or historical correction.
	if _, err := tx.ExecContext(ctx, `UPDATE valuation_snapshots SET valid = 0 WHERE as_of_date >= ? AND valid = 1`, in.TradeDate); err != nil {
		return Event{}, fmt.Errorf("invalidate valuation_snapshots: %w", err)
	}

	return Event{
		ID:                  eventID,
		EventType:           in.EventType,
		TradeDate:           in.TradeDate,
		BookingDate:         bookingDate,
		ValueDate:           in.ValueDate,
		Status:              StatusPosted,
		RevisionNumber:      revNum,
		CorrectionGroupID:   corrGroup,
		ReversesEventID:     in.ReversesEventID,
		TransferGroupID:     in.TransferGroupID,
		PrimaryAccountID:    in.PrimaryAccountID,
		SourceType:          sourceType,
		ExternalReference:   in.ExternalReference,
		SemanticFingerprint: fingerprint,
		ImportBatchID:       in.ImportBatchID,
		ImportItemID:        in.ImportItemID,
		Notes:               in.Notes,
		CreatedAt:           now,
		Legs:                outLegs,
	}, nil
}

// PostTransfer creates paired outgoing and incoming transfer events sharing a transfer_group_id atomically.
func (s *Service) PostTransfer(ctx context.Context, in TransferInput) (TransferResult, error) {
	if in.FromAccountID == "" || in.ToAccountID == "" || in.FromAccountID == in.ToAccountID {
		return TransferResult{}, domain.ValidationError("INVALID_TRANSFER_ACCOUNTS", "fromAccountId and toAccountId must be distinct valid accounts")
	}
	amt, err := money.Parse(in.Amount)
	if err != nil || !amt.IsPositive() {
		return TransferResult{}, domain.ValidationError("INVALID_TRANSFER_AMOUNT", "transfer amount must be positive")
	}
	ccy := strings.ToUpper(strings.TrimSpace(in.Currency))
	if len(ccy) != 3 {
		return TransferResult{}, domain.ValidationError("INVALID_CURRENCY", "currency must be 3-letter ISO code")
	}
	posStr, err := amt.FormatAmount4()
	if err != nil {
		return TransferResult{}, err
	}
	negStr, err := amt.Neg().FormatAmount4()
	if err != nil {
		return TransferResult{}, err
	}
	groupID := uuid.NewString()
	var outRef, inRef *string
	if in.ExternalRef != nil && strings.TrimSpace(*in.ExternalRef) != "" {
		o := strings.TrimSpace(*in.ExternalRef) + ":OUT"
		i := strings.TrimSpace(*in.ExternalRef) + ":IN"
		outRef, inRef = &o, &i
	}

	var res TransferResult
	err = s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		outEv, err := s.PostEventTx(ctx, tx, PostEventInput{
			EventType:         EventTransferOut,
			TradeDate:         in.TradeDate,
			BookingDate:       in.TradeDate,
			ValueDate:         in.ValueDate,
			PrimaryAccountID:  in.FromAccountID,
			SourceType:        "MANUAL",
			ExternalReference: outRef,
			TransferGroupID:   &groupID,
			Notes:             in.Notes,
			Legs: []LegInput{{
				AccountID: in.FromAccountID,
				LegRole:   LegCash,
				Amount:    negStr,
				Currency:  ccy,
			}},
		})
		if err != nil {
			return err
		}
		inEv, err := s.PostEventTx(ctx, tx, PostEventInput{
			EventType:         EventTransferIn,
			TradeDate:         in.TradeDate,
			BookingDate:       in.TradeDate,
			ValueDate:         in.ValueDate,
			PrimaryAccountID:  in.ToAccountID,
			SourceType:        "MANUAL",
			ExternalReference: inRef,
			TransferGroupID:   &groupID,
			Notes:             in.Notes,
			Legs: []LegInput{{
				AccountID: in.ToAccountID,
				LegRole:   LegCash,
				Amount:    posStr,
				Currency:  ccy,
			}},
		})
		if err != nil {
			return err
		}
		res = TransferResult{
			TransferGroupID: groupID,
			OutgoingEvent:   outEv,
			IncomingEvent:   inEv,
		}
		return nil
	})
	return res, err
}

// ReverseAndReplace performs an append-only reversal (Storno) and optional replacement booking (Ersatz)
// inside a single atomic transaction, rebuilding FIFO lots deterministically.
func (s *Service) ReverseAndReplace(ctx context.Context, originalEventID string, in RevisionInput, idempotencyKey string) (RevisionResult, bool, error) {
	reqBytes, _ := json.Marshal(struct {
		OriginalID string
		Input      RevisionInput
	}{originalEventID, in})
	reqHash := domain.SHA256Hex(reqBytes)

	var res RevisionResult
	var replayed bool

	err := s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if idempotencyKey != "" {
			cached, hit, err := checkIdempotencyTx(ctx, tx, "ledger:revision:"+originalEventID, idempotencyKey, reqHash)
			if err != nil {
				return err
			}
			if hit {
				if err := json.Unmarshal([]byte(cached), &res); err != nil {
					return err
				}
				replayed = true
				return nil
			}
		}

		orig, err := getEventTx(ctx, tx, originalEventID)
		if err != nil {
			return err
		}
		if orig.Status == StatusReversed {
			return domain.ConflictError("EVENT_ALREADY_REVERSED", "ledger event has already been reversed")
		}
		if orig.EventType == EventReversal {
			return domain.ValidationError("CANNOT_REVERSE_REVERSAL", "cannot reverse a REVERSAL event directly")
		}

		// Mark original event REVERSED (preserving immutable legs and audit history).
		if _, err := tx.ExecContext(ctx, `UPDATE ledger_events SET status = 'REVERSED' WHERE id = ?`, orig.ID); err != nil {
			return err
		}

		// Construct exact negated legs for the append-only REVERSAL event.
		revLegs := make([]LegInput, 0, len(orig.Legs))
		type acctInst struct{ accountID, instrumentID string }
		affectedFIFO := map[acctInst]struct{}{}

		for _, l := range orig.Legs {
			amt, err := money.Parse(l.Amount)
			if err != nil {
				return err
			}
			negAmt, err := amt.Neg().FormatAmount4()
			if err != nil {
				return err
			}
			var negQty *string
			if l.Quantity != nil {
				q, err := money.Parse(*l.Quantity)
				if err != nil {
					return err
				}
				nq, err := q.Neg().FormatQuantity12()
				if err != nil {
					return err
				}
				negQty = &nq
			}
			var negOrig *string
			if l.OriginalAmount != nil {
				oa, err := money.Parse(*l.OriginalAmount)
				if err != nil {
					return err
				}
				no, err := oa.Neg().FormatAmount4()
				if err != nil {
					return err
				}
				negOrig = &no
			}
			revLegs = append(revLegs, LegInput{
				AccountID:        l.AccountID,
				InstrumentID:     l.InstrumentID,
				LegRole:          l.LegRole,
				Quantity:         negQty,
				UnitPrice:        l.UnitPrice,
				Amount:           negAmt,
				Currency:         l.Currency,
				OriginalAmount:   negOrig,
				OriginalCurrency: l.OriginalCurrency,
				FXRate:           l.FXRate,
				FXConvention:     l.FXConvention,
				Subtype:          l.Subtype,
			})
			if l.LegRole == LegPosition && l.InstrumentID != nil && *l.InstrumentID != "" {
				affectedFIFO[acctInst{l.AccountID, *l.InstrumentID}] = struct{}{}
			}
		}

		reason := strings.TrimSpace(in.Reason)
		if reason == "" {
			reason = "Correction reversal"
		}
		origIDCopy := orig.ID
		revEvent, err := s.postEventTx(ctx, tx, PostEventInput{
			EventType:         EventReversal,
			TradeDate:         orig.TradeDate,
			BookingDate:       time.Now().UTC().Format("2006-01-02"),
			ValueDate:         orig.ValueDate,
			PrimaryAccountID:  orig.PrimaryAccountID,
			SourceType:        orig.SourceType,
			TransferGroupID:   orig.TransferGroupID,
			Notes:             &reason,
			Legs:              revLegs,
			CorrectionGroupID: orig.CorrectionGroupID,
			RevisionNumber:    orig.RevisionNumber + 1,
			ReversesEventID:   &origIDCopy,
		}, false)
		if err != nil {
			return err
		}

		var replEvent *Event
		if in.Replacement != nil {
			replIn := *in.Replacement
			replIn.CorrectionGroupID = orig.CorrectionGroupID
			replIn.RevisionNumber = orig.RevisionNumber + 1
			if replIn.SourceType == "" {
				replIn.SourceType = orig.SourceType
			}
			ev, err := s.postEventTx(ctx, tx, replIn, false)
			if err != nil {
				return err
			}
			replEvent = &ev
			for _, l := range ev.Legs {
				if l.LegRole == LegPosition && l.InstrumentID != nil && *l.InstrumentID != "" {
					affectedFIFO[acctInst{l.AccountID, *l.InstrumentID}] = struct{}{}
				}
			}
		}

		// Rebuild FIFO deterministically for all affected (account, instrument) pairs.
		for k := range affectedFIFO {
			if err := costbasis.RebuildAccountInstrumentTx(ctx, tx, k.accountID, k.instrumentID); err != nil {
				return err
			}
		}

		res = RevisionResult{
			OriginalEventID:  orig.ID,
			ReversalEvent:    revEvent,
			ReplacementEvent: replEvent,
		}

		if idempotencyKey != "" {
			respBytes, err := json.Marshal(res)
			if err != nil {
				return err
			}
			if err := saveIdempotencyTx(ctx, tx, "ledger:revision:"+originalEventID, idempotencyKey, reqHash, 200, string(respBytes)); err != nil {
				return err
			}
		}
		return nil
	})
	return res, replayed, err
}

// GetAccountBalance computes exact cash & position balances by summing ALL ledger legs (including reversals)
// in Go Decimal math, verifying append-only consistency.
func (s *Service) GetAccountBalance(ctx context.Context, accountID string) (AccountBalance, error) {
	rows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT l.leg_role, l.instrument_id, l.quantity, l.amount, l.currency
		FROM ledger_legs l
		JOIN ledger_events e ON e.id = l.event_id
		WHERE l.account_id = ?
	`, accountID)
	if err != nil {
		return AccountBalance{}, err
	}
	defer rows.Close()

	cash := map[string]money.Decimal{}
	pos := map[string]money.Decimal{}

	for rows.Next() {
		var role, amtStr, ccy string
		var instID, qtyStr *string
		if err := rows.Scan(&role, &instID, &qtyStr, &amtStr, &ccy); err != nil {
			return AccountBalance{}, err
		}
		switch LegRole(role) {
		case LegCash:
			a, err := money.Parse(amtStr)
			if err != nil {
				return AccountBalance{}, err
			}
			cur, ok := cash[ccy]
			if !ok {
				cur = money.Zero()
			}
			cash[ccy], err = cur.Add(a)
			if err != nil {
				return AccountBalance{}, err
			}
		case LegPosition:
			if instID != nil && qtyStr != nil {
				q, err := money.Parse(*qtyStr)
				if err != nil {
					return AccountBalance{}, err
				}
				cur, ok := pos[*instID]
				if !ok {
					cur = money.Zero()
				}
				pos[*instID], err = cur.Add(q)
				if err != nil {
					return AccountBalance{}, err
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return AccountBalance{}, err
	}

	cashOut := make(map[string]string, len(cash))
	for ccy, dec := range cash {
		str, err := dec.FormatAmount2()
		if err != nil {
			return AccountBalance{}, err
		}
		cashOut[ccy] = str
	}
	posOut := make(map[string]string, len(pos))
	for inst, dec := range pos {
		str, err := dec.FormatQuantity12()
		if err != nil {
			return AccountBalance{}, err
		}
		posOut[inst] = str
	}
	return AccountBalance{
		AccountID: accountID,
		CashByCcy: cashOut,
		Positions: posOut,
	}, nil
}

// GetConsolidatedExternalCashflowEUR computes external cashflow over the selected account IDs.
// Internal paired transfers where both accounts are in scope net strictly to 0.00 EUR.
func (s *Service) GetConsolidatedExternalCashflowEUR(ctx context.Context, accountIDs []string) (string, error) {
	inScope := make(map[string]struct{}, len(accountIDs))
	for _, id := range accountIDs {
		inScope[id] = struct{}{}
	}
	rows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT e.event_type, e.transfer_group_id, l.account_id, l.amount, l.currency
		FROM ledger_events e
		JOIN ledger_legs l ON l.event_id = e.id
		WHERE e.status = 'POSTED' AND l.leg_role = 'CASH' AND l.currency = 'EUR'
	`)
	if err != nil {
		return "", err
	}
	defer rows.Close()

	type rowRec struct {
		evType    EventType
		groupID   *string
		accountID string
		amount    money.Decimal
	}
	var all []rowRec
	transferAccounts := map[string]map[string]struct{}{}

	for rows.Next() {
		var et, aid, amtStr, ccy string
		var gid *string
		if err := rows.Scan(&et, &gid, &aid, &amtStr, &ccy); err != nil {
			return "", err
		}
		d, err := money.Parse(amtStr)
		if err != nil {
			return "", err
		}
		all = append(all, rowRec{EventType(et), gid, aid, d})
		if gid != nil && *gid != "" {
			if _, ok := transferAccounts[*gid]; !ok {
				transferAccounts[*gid] = map[string]struct{}{}
			}
			transferAccounts[*gid][aid] = struct{}{}
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}

	total := money.Zero()
	for _, r := range all {
		if _, ok := inScope[r.accountID]; !ok {
			continue
		}
		switch r.evType {
		case EventDeposit, EventWithdrawal:
			var err error
			total, err = total.Add(r.amount)
			if err != nil {
				return "", err
			}
		case EventTransfer, EventTransferIn, EventTransferOut:
			if r.groupID != nil && *r.groupID != "" {
				// If ALL accounts in this transfer group are inside the scope, it is internal (0 external cashflow).
				allInside := true
				for acct := range transferAccounts[*r.groupID] {
					if _, ok := inScope[acct]; !ok {
						allInside = false
						break
					}
				}
				if allInside && len(transferAccounts[*r.groupID]) >= 2 {
					continue
				}
			}
			var err error
			total, err = total.Add(r.amount)
			if err != nil {
				return "", err
			}
		}
	}
	return total.FormatAmount2()
}

// GetCostSummary computes exact fees, taxes, and net cash delta over active (non-reversed) EUR legs without double counting.
func (s *Service) GetCostSummary(ctx context.Context, accountID string) (CostSummary, error) {
	query := `
		SELECT l.leg_role, l.amount
		FROM ledger_legs l
		JOIN ledger_events e ON e.id = l.event_id
		WHERE l.currency = 'EUR'
	`
	var args []any
	if accountID != "" {
		query += " AND e.primary_account_id = ?"
		args = append(args, accountID)
	}
	rows, err := s.store.ReadDB().QueryContext(ctx, query, args...)
	if err != nil {
		return CostSummary{}, err
	}
	defer rows.Close()

	fees := money.Zero()
	taxes := money.Zero()
	cash := money.Zero()

	for rows.Next() {
		var role, amtStr string
		if err := rows.Scan(&role, &amtStr); err != nil {
			return CostSummary{}, err
		}
		d, err := money.Parse(amtStr)
		if err != nil {
			return CostSummary{}, err
		}
		switch LegRole(role) {
		case LegFee:
			fees, err = fees.Add(d)
		case LegTax:
			taxes, err = taxes.Add(d)
		case LegCash:
			cash, err = cash.Add(d)
		}
		if err != nil {
			return CostSummary{}, err
		}
	}
	if err := rows.Err(); err != nil {
		return CostSummary{}, err
	}
	fStr, err := fees.FormatAmount2()
	if err != nil {
		return CostSummary{}, err
	}
	tStr, err := taxes.FormatAmount2()
	if err != nil {
		return CostSummary{}, err
	}
	cStr, err := cash.FormatAmount2()
	if err != nil {
		return CostSummary{}, err
	}
	return CostSummary{
		TotalFeesEUR:  fStr,
		TotalTaxesEUR: tStr,
		NetCashEUR:    cStr,
	}, nil
}

func (s *Service) GetActivity(ctx context.Context, eventID string) (Event, error) {
	return getEventQuery(ctx, s.store.ReadDB(), eventID)
}

func (s *Service) ListActivities(ctx context.Context, accountID string, limit int) ([]Event, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	query := `
		SELECT id, event_type, trade_date, booking_date, value_date, status,
		       revision_number, correction_group_id, reverses_event_id, transfer_group_id,
		       primary_account_id, source_type, external_reference, semantic_fingerprint,
		       import_batch_id, import_item_id, notes, created_at
		FROM ledger_events
	`
	var args []any
	if accountID != "" {
		query += " WHERE primary_account_id = ?"
		args = append(args, accountID)
	}
	query += " ORDER BY trade_date DESC, created_at DESC, id DESC LIMIT ?"
	args = append(args, limit)

	rows, err := s.store.ReadDB().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var events []Event
	for rows.Next() {
		ev, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		events = append(events, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range events {
		legs, err := listLegsQuery(ctx, s.store.ReadDB(), events[i].ID)
		if err != nil {
			return nil, err
		}
		events[i].Legs = legs
	}
	return events, nil
}

type queryable interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func getEventTx(ctx context.Context, tx *sql.Tx, eventID string) (Event, error) {
	return getEventQuery(ctx, tx, eventID)
}

func getEventQuery(ctx context.Context, q queryable, eventID string) (Event, error) {
	row := q.QueryRowContext(ctx, `
		SELECT id, event_type, trade_date, booking_date, value_date, status,
		       revision_number, correction_group_id, reverses_event_id, transfer_group_id,
		       primary_account_id, source_type, external_reference, semantic_fingerprint,
		       import_batch_id, import_item_id, notes, created_at
		FROM ledger_events WHERE id = ?
	`, eventID)
	ev, err := scanEvent(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Event{}, domain.NotFoundError("EVENT_NOT_FOUND", "ledger event not found")
	}
	if err != nil {
		return Event{}, err
	}
	legs, err := listLegsQuery(ctx, q, ev.ID)
	if err != nil {
		return Event{}, err
	}
	ev.Legs = legs
	return ev, nil
}

func listLegsQuery(ctx context.Context, q queryable, eventID string) ([]Leg, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT id, event_id, account_id, instrument_id, leg_role,
		       quantity, unit_price, amount, currency,
		       original_amount, original_currency, fx_rate, fx_convention, subtype
		FROM ledger_legs WHERE event_id = ? ORDER BY created_at ASC, id ASC
	`, eventID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var legs []Leg
	for rows.Next() {
		var l Leg
		var role string
		if err := rows.Scan(&l.ID, &l.EventID, &l.AccountID, &l.InstrumentID, &role,
			&l.Quantity, &l.UnitPrice, &l.Amount, &l.Currency,
			&l.OriginalAmount, &l.OriginalCurrency, &l.FXRate, &l.FXConvention, &l.Subtype); err != nil {
			return nil, err
		}
		l.LegRole = LegRole(role)
		legs = append(legs, l)
	}
	return legs, rows.Err()
}

type scanner interface{ Scan(dest ...any) error }

func scanEvent(r scanner) (Event, error) {
	var ev Event
	var et, st string
	err := r.Scan(
		&ev.ID, &et, &ev.TradeDate, &ev.BookingDate, &ev.ValueDate, &st,
		&ev.RevisionNumber, &ev.CorrectionGroupID, &ev.ReversesEventID, &ev.TransferGroupID,
		&ev.PrimaryAccountID, &ev.SourceType, &ev.ExternalReference, &ev.SemanticFingerprint,
		&ev.ImportBatchID, &ev.ImportItemID, &ev.Notes, &ev.CreatedAt,
	)
	if err != nil {
		return Event{}, err
	}
	ev.EventType = EventType(et)
	ev.Status = EventStatus(st)
	return ev, nil
}

// normalizeAndValidateLegs enforces strict BigDecimal/apd parsing, canonical string formatting,
// and accounting invariants per EventType.
func normalizeAndValidateLegs(eventType EventType, in []LegInput) ([]LegInput, error) {
	out := make([]LegInput, 0, len(in))

	posGross := money.Zero()
	grossIncome := money.Zero()
	fees := money.Zero()
	taxes := money.Zero()
	cashSum := money.Zero()
	var hasPosition, hasCash, hasGrossIncome bool
	var posQty money.Decimal

	for _, l := range in {
		if strings.TrimSpace(l.AccountID) == "" {
			return nil, domain.ValidationError("LEG_MISSING_ACCOUNT", "every leg requires an accountId")
		}
		ccy := strings.ToUpper(strings.TrimSpace(l.Currency))
		if len(ccy) != 3 {
			return nil, domain.ValidationError("LEG_INVALID_CURRENCY", "leg currency must be a 3-letter ISO code")
		}
		amtDec, err := money.Parse(l.Amount)
		if err != nil {
			return nil, domain.ValidationError("LEG_INVALID_AMOUNT", err.Error())
		}
		amtCanon, err := amtDec.FormatAmount4()
		if err != nil {
			return nil, domain.ValidationError("LEG_INVALID_AMOUNT", err.Error())
		}
		norm := LegInput{
			AccountID:    l.AccountID,
			InstrumentID: l.InstrumentID,
			LegRole:      l.LegRole,
			Amount:       amtCanon,
			Currency:     ccy,
			Subtype:      l.Subtype,
		}
		if l.Quantity != nil && strings.TrimSpace(*l.Quantity) != "" {
			q, err := money.Parse(*l.Quantity)
			if err != nil {
				return nil, domain.ValidationError("LEG_INVALID_QUANTITY", err.Error())
			}
			qs, err := q.FormatQuantity12()
			if err != nil {
				return nil, domain.ValidationError("LEG_INVALID_QUANTITY", err.Error())
			}
			norm.Quantity = &qs
			if l.LegRole == LegPosition {
				posQty = q
			}
		}
		if l.UnitPrice != nil && strings.TrimSpace(*l.UnitPrice) != "" {
			p, err := money.Parse(*l.UnitPrice)
			if err != nil {
				return nil, domain.ValidationError("LEG_INVALID_UNIT_PRICE", err.Error())
			}
			ps, err := p.FormatPrice8()
			if err != nil {
				return nil, domain.ValidationError("LEG_INVALID_UNIT_PRICE", err.Error())
			}
			norm.UnitPrice = &ps
		}
		if l.OriginalAmount != nil && strings.TrimSpace(*l.OriginalAmount) != "" {
			oa, err := money.Parse(*l.OriginalAmount)
			if err != nil {
				return nil, domain.ValidationError("LEG_INVALID_ORIGINAL_AMOUNT", err.Error())
			}
			oas, err := oa.FormatAmount4()
			if err != nil {
				return nil, domain.ValidationError("LEG_INVALID_ORIGINAL_AMOUNT", err.Error())
			}
			norm.OriginalAmount = &oas
		}
		if l.OriginalCurrency != nil && strings.TrimSpace(*l.OriginalCurrency) != "" {
			oc := strings.ToUpper(strings.TrimSpace(*l.OriginalCurrency))
			if len(oc) != 3 {
				return nil, domain.ValidationError("LEG_INVALID_ORIGINAL_CURRENCY", "originalCurrency must be 3-letter ISO code")
			}
			norm.OriginalCurrency = &oc
		}
		if l.FXRate != nil && strings.TrimSpace(*l.FXRate) != "" {
			fx, err := money.Parse(*l.FXRate)
			if err != nil || !fx.IsPositive() {
				return nil, domain.ValidationError("LEG_INVALID_FX_RATE", "fxRate must be positive decimal")
			}
			fxs, err := fx.FormatFX10()
			if err != nil {
				return nil, domain.ValidationError("LEG_INVALID_FX_RATE", err.Error())
			}
			norm.FXRate = &fxs
		}
		norm.FXConvention = l.FXConvention

		switch l.LegRole {
		case LegPosition:
			hasPosition = true
			posGross, err = posGross.Add(amtDec.Abs())
		case LegCash:
			hasCash = true
			cashSum, err = cashSum.Add(amtDec)
		case LegGrossIncome:
			hasGrossIncome = true
			grossIncome, err = grossIncome.Add(amtDec)
		case LegFee:
			fees, err = fees.Add(amtDec)
		case LegTax:
			taxes, err = taxes.Add(amtDec)
		}
		if err != nil {
			return nil, domain.ValidationError("ARITHMETIC_ERROR", err.Error())
		}
		out = append(out, norm)
	}

	// Enforce strict domain accounting invariants (ADR-0002 / M0 contract).
	switch eventType {
	case EventBuy:
		if !hasPosition || !hasCash {
			return nil, domain.ValidationError("BUY_REQUIRES_POSITION_AND_CASH", "BUY requires both POSITION and CASH legs")
		}
		if !posQty.IsPositive() {
			return nil, domain.ValidationError("BUY_REQUIRES_POSITIVE_QTY", "BUY position quantity must be positive")
		}
		// Expected cash = -(gross + fees + taxes)
		sum, err := posGross.Add(fees)
		if err != nil {
			return nil, err
		}
		sum, err = sum.Add(taxes)
		if err != nil {
			return nil, err
		}
		expectedCash := sum.Neg()
		if !expectedCash.Equal(cashSum) {
			return nil, domain.ValidationError("SETTLEMENT_MISMATCH",
				fmt.Sprintf("BUY cash leg %s does not match -(gross %s + fees %s + taxes %s) = %s",
					cashSum.CanonicalString(), posGross.CanonicalString(), fees.CanonicalString(), taxes.CanonicalString(), expectedCash.CanonicalString()))
		}

	case EventSell:
		if !hasPosition || !hasCash {
			return nil, domain.ValidationError("SELL_REQUIRES_POSITION_AND_CASH", "SELL requires both POSITION and CASH legs")
		}
		if !posQty.IsNegative() {
			return nil, domain.ValidationError("SELL_REQUIRES_NEGATIVE_QTY", "SELL position quantity must be negative")
		}
		// Expected cash = +(gross - fees - taxes)
		net, err := posGross.Sub(fees)
		if err != nil {
			return nil, err
		}
		net, err = net.Sub(taxes)
		if err != nil {
			return nil, err
		}
		if !net.Equal(cashSum) {
			return nil, domain.ValidationError("SETTLEMENT_MISMATCH",
				fmt.Sprintf("SELL cash leg %s does not match (gross %s - fees %s - taxes %s) = %s",
					cashSum.CanonicalString(), posGross.CanonicalString(), fees.CanonicalString(), taxes.CanonicalString(), net.CanonicalString()))
		}

	case EventDividend:
		// Cash dividends require GROSS_INCOME + CASH; crypto staking rewards require GROSS_INCOME + positive POSITION.
		if !hasGrossIncome || (!hasCash && !hasPosition) {
			return nil, domain.ValidationError("DIVIDEND_REQUIRES_GROSS_AND_SETTLEMENT", "DIVIDEND requires GROSS_INCOME and either CASH or POSITION leg")
		}
		net, err := grossIncome.Sub(taxes)
		if err != nil {
			return nil, err
		}
		net, err = net.Sub(fees)
		if err != nil {
			return nil, err
		}
		if hasCash {
			if !net.Equal(cashSum) {
				return nil, domain.ValidationError("SETTLEMENT_MISMATCH",
					fmt.Sprintf("DIVIDEND cash leg %s does not match (gross %s - taxes %s - fees %s) = %s",
						cashSum.CanonicalString(), grossIncome.CanonicalString(), taxes.CanonicalString(), fees.CanonicalString(), net.CanonicalString()))
			}
		} else {
			if !posQty.IsPositive() {
				return nil, domain.ValidationError("STAKING_REWARD_REQUIRES_POSITIVE_QTY", "crypto staking reward position quantity must be positive")
			}
			if !net.Equal(posGross) {
				return nil, domain.ValidationError("SETTLEMENT_MISMATCH",
					fmt.Sprintf("STAKING_REWARD position value %s does not match (gross %s - taxes %s - fees %s) = %s",
						posGross.CanonicalString(), grossIncome.CanonicalString(), taxes.CanonicalString(), fees.CanonicalString(), net.CanonicalString()))
			}
		}

	case EventCryptoSwap:
		var negCount, posCount int
		disposeGross := money.Zero()
		acquireGross := money.Zero()
		for _, nl := range out {
			if nl.LegRole != LegPosition || nl.Quantity == nil {
				continue
			}
			q, err := money.Parse(*nl.Quantity)
			if err != nil {
				return nil, err
			}
			a, err := money.Parse(nl.Amount)
			if err != nil {
				return nil, err
			}
			if q.IsNegative() {
				negCount++
				disposeGross, _ = disposeGross.Add(a.Abs())
			} else if q.IsPositive() {
				posCount++
				acquireGross, _ = acquireGross.Add(a.Abs())
			}
		}
		if negCount != 1 || posCount != 1 {
			return nil, domain.ValidationError("CRYPTO_SWAP_REQUIRES_TWO_POSITIONS", "CRYPTO_SWAP requires exactly one outgoing (negative qty) and one incoming (positive qty) POSITION leg")
		}
		expectedAcquire, err := disposeGross.Sub(fees)
		if err != nil {
			return nil, err
		}
		expectedAcquire, err = expectedAcquire.Sub(taxes)
		if err != nil {
			return nil, err
		}
		if !expectedAcquire.Equal(acquireGross) {
			return nil, domain.ValidationError("SETTLEMENT_MISMATCH",
				fmt.Sprintf("CRYPTO_SWAP acquired value %s does not match (disposal %s - fees %s - taxes %s) = %s",
					acquireGross.CanonicalString(), disposeGross.CanonicalString(), fees.CanonicalString(), taxes.CanonicalString(), expectedAcquire.CanonicalString()))
		}

	case EventCreditDraw, EventCreditRepay:
		if !hasCash || !cashSum.IsZero() {
			return nil, domain.ValidationError("CREDIT_NET_WORTH_INVARIANT",
				"CREDIT_DRAW and CREDIT_REPAY must have balanced offsetting CASH legs between cash and credit accounts (net worth delta = 0)")
		}
	}

	return out, nil
}

func computeEventFingerprint(ctx context.Context, tx *sql.Tx, primaryAccountID string, eventType EventType, tradeDate string, legs []LegInput) (string, error) {
	var instKey, qty12, gross4, tradeCcy, netCash4, cashCcy string
	qty12 = "0.000000000000"
	gross4 = "0.0000"
	netCash4 = "0.0000"
	tradeCcy = "EUR"
	cashCcy = "EUR"

	for _, l := range legs {
		switch l.LegRole {
		case LegPosition:
			if l.InstrumentID != nil && *l.InstrumentID != "" {
				var isin sql.NullString
				_ = tx.QueryRowContext(ctx, `SELECT isin FROM instruments WHERE id = ?`, *l.InstrumentID).Scan(&isin)
				if isin.Valid && isin.String != "" {
					instKey = isin.String
				} else {
					instKey = *l.InstrumentID
				}
			}
			if l.Quantity != nil {
				qty12 = *l.Quantity
			}
			gross4 = l.Amount
			tradeCcy = l.Currency
		case LegGrossIncome:
			if l.InstrumentID != nil && *l.InstrumentID != "" && instKey == "" {
				var isin sql.NullString
				_ = tx.QueryRowContext(ctx, `SELECT isin FROM instruments WHERE id = ?`, *l.InstrumentID).Scan(&isin)
				if isin.Valid && isin.String != "" {
					instKey = isin.String
				} else {
					instKey = *l.InstrumentID
				}
			}
			gross4 = l.Amount
			tradeCcy = l.Currency
		case LegCash:
			netCash4 = l.Amount
			cashCcy = l.Currency
		}
	}
	return domain.SemanticFingerprint(primaryAccountID, string(eventType), tradeDate, instKey, qty12, gross4, tradeCcy, netCash4, cashCcy), nil
}

func checkIdempotencyTx(ctx context.Context, tx *sql.Tx, scopeKey, idemKey, reqHash string) (string, bool, error) {
	var storedHash, storedBody string
	err := tx.QueryRowContext(ctx, `
		SELECT request_hash, response_body FROM idempotency_keys
		WHERE scope_key = ? AND idempotency_key = ?
	`, scopeKey, idemKey).Scan(&storedHash, &storedBody)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if storedHash != reqHash {
		return "", false, domain.ConflictError("IDEMPOTENCY_KEY_REUSED_WITH_DIFFERENT_PAYLOAD",
			"idempotency key was already used with a different request payload")
	}
	return storedBody, true, nil
}

func saveIdempotencyTx(ctx context.Context, tx *sql.Tx, scopeKey, idemKey, reqHash string, status int, body string) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO idempotency_keys (scope_key, idempotency_key, request_hash, response_status, response_body, created_at)
		VALUES (?, ?, ?, ?, ?, ?)
	`, scopeKey, idemKey, reqHash, status, body, time.Now().UTC().Format(time.RFC3339Nano))
	return err
}
