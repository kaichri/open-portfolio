package marketdata

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/domain"
	"dev.openportfolio/app/internal/money"
	"github.com/google/uuid"
)

// Explicit EUR venue priorities per M2b specification (XETRA > Börse Stuttgart XSTU > other EUR > Foreign+FX).
const (
	VenueXetra           = "XETRA"
	VenueBoerseStuttgart = "XSTU"
	VenueGettex          = "GETTEX"
	VenueCoinbaseSpot    = "COINBASE_SPOT"
	VenueNASDAQ          = "NASDAQ"
	VenueNYSE            = "NYSE"
)

// QuoteQuality classifies freshness / availability without silent zero fallback.
type QuoteQuality string

const (
	QualityCurrent QuoteQuality = "CURRENT"
	QualityStale   QuoteQuality = "STALE"
	QualityMissing QuoteQuality = "MISSING"
)

// Queryable matches *sql.DB and *sql.Tx so market data resolution can run inside a caller's read snapshot (K11).
type Queryable interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// QuoteProvider is the decoupled interface for optional market data adapters
// (e.g. deterministic local seed, ECB FX, or an optional future read-only OpenClaw Market Monitor adapter).
type QuoteProvider interface {
	Name() string
	FetchDailyPrice(ctx context.Context, isinOrID, venue, fromDate, toDate string) ([]PriceQuoteInput, error)
}

type ListingInput struct {
	InstrumentID   string
	Venue          string
	Currency       string
	ProviderSymbol string
	Priority       int
	QuoteKind      string
	IsCrypto247    bool
	ValidFrom      string
	ValidTo        *string
}

type PriceQuoteInput struct {
	InstrumentID string `json:"instrumentId"`
	Venue        string `json:"venue"`
	Source       string `json:"source"`
	QuoteDate    string `json:"quoteDate"`
	ObservedAt   string `json:"observedAt"`
	Currency     string `json:"currency"`
	Price        string `json:"price"`
	QuoteKind    string `json:"quoteKind"`
	Revision     int    `json:"revision"`
}

type FXQuoteInput struct {
	BaseCurrency  string `json:"baseCurrency"`
	QuoteCurrency string `json:"quoteCurrency"`
	Source        string `json:"source"`
	QuoteDate     string `json:"quoteDate"`
	ObservedAt    string `json:"observedAt"`
	Rate          string `json:"rate"`
	Convention    string `json:"convention"`
	Revision      int    `json:"revision"`
}

type ResolvedQuote struct {
	Quality       QuoteQuality
	ReasonCode    string
	PriceEUR      *money.Decimal
	PriceOriginal *money.Decimal
	Currency      string
	Venue         string
	Source        string
	QuoteDate     string
	ObservedAt    string
	FXRate        *money.Decimal
	FXSource      string
	FXDate        string
	AgeDays       int
}

type Service struct {
	store *db.Store
}

func NewService(store *db.Store) *Service {
	return &Service{store: store}
}

// VenuePriority returns deterministic precedence favoring EUR venues (XETRA, Börse Stuttgart XSTU).
func VenuePriority(venue, currency string) int {
	v := strings.ToUpper(strings.TrimSpace(venue))
	c := strings.ToUpper(strings.TrimSpace(currency))
	switch v {
	case VenueXetra, "XETR":
		if c == "EUR" {
			return 10
		}
	case VenueBoerseStuttgart, "STUTTGART", "STU":
		if c == "EUR" {
			return 20
		}
	case VenueGettex:
		if c == "EUR" {
			return 30
		}
	case VenueCoinbaseSpot:
		if c == "EUR" {
			return 15
		}
		return 45
	}
	if c == "EUR" {
		return 35
	}
	return 50
}

func fxSourcePriority(source string) int {
	switch strings.ToUpper(strings.TrimSpace(source)) {
	case "ECB_FX", "ECB":
		return 10
	case "SYN_ECB", "SYN_FEED":
		return 20
	default:
		return 50
	}
}

func maxFreshDaysForAsset(assetClass string) int {
	if strings.EqualFold(strings.TrimSpace(assetClass), "CRYPTO") {
		return 1 // Crypto: 24/7 UTC close
	}
	return 4 // Securities: weekend + bank holiday buffer
}

// isObservedAfterDate checks whether an RFC3339 observed_at timestamp's UTC date lies strictly after asOfDate.
func isObservedAfterDate(observedAt, asOfDate string) bool {
	obs := strings.TrimSpace(observedAt)
	if len(obs) < 10 {
		return false
	}
	if t, err := time.Parse(time.RFC3339Nano, obs); err == nil {
		return t.UTC().Format("2006-01-02") > asOfDate
	}
	if t, err := time.Parse(time.RFC3339, obs); err == nil {
		return t.UTC().Format("2006-01-02") > asOfDate
	}
	return obs[:10] > asOfDate
}

func (s *Service) UpsertListing(ctx context.Context, in ListingInput) error {
	return s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return s.UpsertListingTx(ctx, tx, in)
	})
}

// UpsertListingTx upserts an instrument listing inside an existing write transaction,
// invalidating cached snapshots and bumping input_revision atomically.
func (s *Service) UpsertListingTx(ctx context.Context, tx *sql.Tx, in ListingInput) error {
	if strings.TrimSpace(in.InstrumentID) == "" || strings.TrimSpace(in.Venue) == "" {
		return domain.ValidationError("INVALID_LISTING", "instrumentId and venue are required")
	}
	ccy := strings.ToUpper(strings.TrimSpace(in.Currency))
	if len(ccy) != 3 {
		return domain.ValidationError("INVALID_CURRENCY", "listing currency must be 3-letter ISO code")
	}
	qk := in.QuoteKind
	if qk == "" {
		qk = "RAW_CLOSE"
	}
	if qk != "RAW_CLOSE" && qk != "ADJUSTED_BENCHMARK" {
		return domain.ValidationError("INVALID_QUOTE_KIND", "quoteKind must be RAW_CLOSE or ADJUSTED_BENCHMARK")
	}
	prio := in.Priority
	if prio <= 0 {
		prio = VenuePriority(in.Venue, ccy)
	}
	vf := strings.TrimSpace(in.ValidFrom)
	if vf == "" {
		vf = "2000-01-01"
	} else {
		t, err := domain.ParseISODate(vf)
		if err != nil {
			return err
		}
		vf = t.Format("2006-01-02")
	}
	var vt *string
	if in.ValidTo != nil && strings.TrimSpace(*in.ValidTo) != "" {
		t, err := domain.ParseISODate(*in.ValidTo)
		if err != nil {
			return err
		}
		s := t.Format("2006-01-02")
		if s < vf {
			return domain.ValidationError("INVALID_DATE_RANGE", "listing validTo must not be before validFrom")
		}
		vt = &s
	}
	isCrypto := 0
	if in.IsCrypto247 {
		isCrypto = 1
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO instrument_listings (id, instrument_id, venue, currency, provider_symbol, priority, quote_kind, is_crypto_24_7, valid_from, valid_to, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(instrument_id, venue, currency, quote_kind) DO UPDATE SET
			provider_symbol = excluded.provider_symbol,
			priority = excluded.priority,
			is_crypto_24_7 = excluded.is_crypto_24_7,
			valid_from = excluded.valid_from,
			valid_to = excluded.valid_to
	`, uuid.NewString(), in.InstrumentID, strings.ToUpper(strings.TrimSpace(in.Venue)), ccy, strings.TrimSpace(in.ProviderSymbol), prio, qk, isCrypto, vf, vt, now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE valuation_snapshots SET valid = 0 WHERE valid = 1`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE performance_snapshots SET valid = 0 WHERE valid = 1`); err != nil {
		return err
	}
	_, err := db.BumpInputRevisionTx(ctx, tx)
	return err
}

// UpsertPriceQuotes atomically inserts historical price quotes with 8-decimal precision,
// rejects conflicting overwrites of the same revision (K19), invalidates snapshots, and bumps input_revision (K11).
func (s *Service) UpsertPriceQuotes(ctx context.Context, quotes []PriceQuoteInput) error {
	if len(quotes) == 0 {
		return nil
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	earliestDate := ""
	mutated := false

	err := s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		for _, q := range quotes {
			if strings.TrimSpace(q.InstrumentID) == "" {
				return domain.ValidationError("INVALID_INSTRUMENT", "instrumentId is required")
			}
			tDate, err := domain.ParseISODate(q.QuoteDate)
			if err != nil {
				return domain.ValidationError("INVALID_QUOTE_DATE", "quoteDate must be a valid YYYY-MM-DD calendar date")
			}
			qDate := tDate.Format("2006-01-02")

			// Preserve full 8-decimal price precision (never truncated to 4 decimals).
			pDec, err := money.ParseMaxScale(q.Price, money.ScalePrice)
			if err != nil || !pDec.IsPositive() {
				return domain.ValidationError("INVALID_QUOTE_PRICE", "quote price must be a positive decimal with at most 8 decimal places")
			}
			pCanon, err := pDec.FormatPrice8()
			if err != nil {
				return err
			}
			ccy := strings.ToUpper(strings.TrimSpace(q.Currency))
			if len(ccy) != 3 {
				return domain.ValidationError("INVALID_CURRENCY", "quote currency must be 3-letter ISO code")
			}
			qk := strings.TrimSpace(q.QuoteKind)
			if qk == "" {
				qk = "RAW_CLOSE"
			}
			if qk != "RAW_CLOSE" && qk != "ADJUSTED_BENCHMARK" {
				return domain.ValidationError("INVALID_QUOTE_KIND", "quoteKind must be RAW_CLOSE or ADJUSTED_BENCHMARK")
			}
			rev := q.Revision
			if rev < 1 {
				rev = 1
			}
			obs := strings.TrimSpace(q.ObservedAt)
			if obs == "" {
				obs = qDate + "T17:30:00Z"
			}
			venue := strings.ToUpper(strings.TrimSpace(q.Venue))
			src := strings.TrimSpace(q.Source)
			if venue == "" || src == "" {
				return domain.ValidationError("INVALID_QUOTE_METADATA", "venue and source are required")
			}

			// K19: Same revision with identical price is an idempotent no-op; different price MUST fail with conflict.
			var existingPrice, existingCcy string
			err = tx.QueryRowContext(ctx, `
				SELECT price, currency FROM price_quotes
				WHERE instrument_id = ? AND venue = ? AND source = ? AND quote_date = ? AND quote_kind = ? AND revision = ?
			`, q.InstrumentID, venue, src, qDate, qk, rev).Scan(&existingPrice, &existingCcy)
			if err == nil {
				exDec, parseErr := money.Parse(existingPrice)
				if parseErr == nil && exDec.Equal(pDec) && existingCcy == ccy {
					continue // Idempotent identical quote revision
				}
				return domain.ConflictError("QUOTE_REVISION_CONFLICT",
					fmt.Sprintf("quote revision %d for %s/%s on %s already exists with a different price or currency; increment revision", rev, venue, src, qDate))
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}

			if _, err := tx.ExecContext(ctx, `
				INSERT INTO price_quotes (id, instrument_id, venue, source, quote_date, observed_at, fetched_at, currency, price, quote_kind, revision)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			`, uuid.NewString(), q.InstrumentID, venue, src, qDate, obs, now, ccy, pCanon, qk, rev); err != nil {
				return err
			}
			mutated = true
			if earliestDate == "" || qDate < earliestDate {
				earliestDate = qDate
			}
		}
		if mutated && earliestDate != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE valuation_snapshots SET valid = 0 WHERE as_of_date >= ? AND valid = 1`, earliestDate); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE performance_snapshots SET valid = 0 WHERE to_date >= ? AND valid = 1`, earliestDate); err != nil {
				return err
			}
			if _, err := db.BumpInputRevisionTx(ctx, tx); err != nil {
				return err
			}
		}
		return nil
	})
	return err
}

// UpsertFXQuotes atomically stores historical FX rates with 10-decimal precision,
// rejects conflicting overwrites of the same revision (K19), invalidates snapshots, and bumps input_revision (K11).
func (s *Service) UpsertFXQuotes(ctx context.Context, quotes []FXQuoteInput) error {
	if len(quotes) == 0 {
		return nil
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	earliestDate := ""
	mutated := false

	return s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		for _, q := range quotes {
			tDate, err := domain.ParseISODate(q.QuoteDate)
			if err != nil {
				return domain.ValidationError("INVALID_FX_DATE", "quoteDate must be a valid YYYY-MM-DD calendar date")
			}
			qDate := tDate.Format("2006-01-02")

			// Preserve full 10-decimal FX precision (never truncated to 4 decimals).
			rDec, err := money.ParseMaxScale(q.Rate, money.ScaleFX)
			if err != nil || !rDec.IsPositive() {
				return domain.ValidationError("INVALID_FX_RATE", "fx rate must be a positive decimal with at most 10 decimal places")
			}
			rCanon, err := rDec.FormatFX10()
			if err != nil {
				return err
			}
			base := strings.ToUpper(strings.TrimSpace(q.BaseCurrency))
			if base == "" {
				base = "EUR"
			}
			quoteCcy := strings.ToUpper(strings.TrimSpace(q.QuoteCurrency))
			if len(base) != 3 || len(quoteCcy) != 3 || base == quoteCcy {
				return domain.ValidationError("INVALID_FX_PAIR", "baseCurrency and quoteCurrency must be distinct 3-letter ISO codes")
			}
			conv := strings.TrimSpace(q.Convention)
			if conv == "" {
				conv = string(money.FXQuotePerEUR)
			}
			if conv != string(money.FXQuotePerEUR) && conv != string(money.FXEURPerQuote) {
				return domain.ValidationError("INVALID_FX_CONVENTION", "convention must be QUOTE_PER_EUR or EUR_PER_QUOTE")
			}
			src := strings.TrimSpace(q.Source)
			if src == "" {
				return domain.ValidationError("INVALID_FX_SOURCE", "FX quote source is required")
			}
			rev := q.Revision
			if rev < 1 {
				rev = 1
			}
			obs := strings.TrimSpace(q.ObservedAt)
			if obs == "" {
				obs = qDate + "T16:00:00Z"
			}

			var existingRate, existingConv string
			err = tx.QueryRowContext(ctx, `
				SELECT rate, convention FROM fx_quotes
				WHERE base_currency = ? AND quote_currency = ? AND source = ? AND quote_date = ? AND revision = ?
			`, base, quoteCcy, src, qDate, rev).Scan(&existingRate, &existingConv)
			if err == nil {
				exDec, parseErr := money.Parse(existingRate)
				if parseErr == nil && exDec.Equal(rDec) && existingConv == conv {
					continue // Idempotent identical FX revision
				}
				return domain.ConflictError("FX_REVISION_CONFLICT",
					fmt.Sprintf("FX revision %d for %s/%s (%s) on %s already exists with a different rate or convention; increment revision", rev, base, quoteCcy, src, qDate))
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}

			if _, err := tx.ExecContext(ctx, `
				INSERT INTO fx_quotes (id, base_currency, quote_currency, source, quote_date, observed_at, fetched_at, rate, convention, revision)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			`, uuid.NewString(), base, quoteCcy, src, qDate, obs, now, rCanon, conv, rev); err != nil {
				return err
			}
			mutated = true
			if earliestDate == "" || qDate < earliestDate {
				earliestDate = qDate
			}
		}
		if mutated && earliestDate != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE valuation_snapshots SET valid = 0 WHERE as_of_date >= ? AND valid = 1`, earliestDate); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE performance_snapshots SET valid = 0 WHERE to_date >= ? AND valid = 1`, earliestDate); err != nil {
				return err
			}
			if _, err := db.BumpInputRevisionTx(ctx, tx); err != nil {
				return err
			}
		}
		return nil
	})
}

type priceCandidate struct {
	id         string
	venue      string
	source     string
	quoteDate  string
	observedAt string
	currency   string
	priceStr   string
	revision   int
	prio       int
	ageDays    int
	isFresh    bool
}

// isBetterPriceCandidate implements deterministic, total-order ranking across all eligible quotes (K19):
// 1. Fresh (within asset-class calendar window) beats Stale.
// 2. When both are Fresh: EUR venue beats foreign-currency venue (XETRA > XSTU > GETTEX > other EUR > Foreign+FX).
// 3. Newer quote_date beats older quote_date (within same freshness & currency tier).
// 4. On same quote_date: lower venue/listing priority wins; then higher revision; then stable (venue, source, id).
func isBetterPriceCandidate(a, b priceCandidate) bool {
	if a.isFresh != b.isFresh {
		return a.isFresh
	}
	if a.isFresh && b.isFresh {
		aEUR := a.currency == "EUR"
		bEUR := b.currency == "EUR"
		if aEUR != bEUR {
			return aEUR
		}
	}
	if a.quoteDate != b.quoteDate {
		return a.quoteDate > b.quoteDate
	}
	if a.prio != b.prio {
		return a.prio < b.prio
	}
	if a.revision != b.revision {
		return a.revision > b.revision
	}
	if a.venue != b.venue {
		return a.venue < b.venue
	}
	if a.source != b.source {
		return a.source < b.source
	}
	return a.id < b.id
}

type fxCandidate struct {
	id         string
	baseCcy    string
	quoteCcy   string
	source     string
	quoteDate  string
	observedAt string
	rateStr    string
	convStr    string
	revision   int
	srcPrio    int
}

func isBetterFXCandidate(a, b fxCandidate) bool {
	if a.quoteDate != b.quoteDate {
		return a.quoteDate > b.quoteDate
	}
	if a.srcPrio != b.srcPrio {
		return a.srcPrio < b.srcPrio
	}
	if a.revision != b.revision {
		return a.revision > b.revision
	}
	if a.source != b.source {
		return a.source < b.source
	}
	return a.id < b.id
}

// ResolveEURPrice selects the highest-priority valid quote on or before asOfDate, preferring EUR venues
// (XETRA > Börse Stuttgart XSTU > other EUR > Foreign + historical FX). Never returns a silent zero.
func (s *Service) ResolveEURPrice(ctx context.Context, instrumentID, assetClass, asOfDate string) (ResolvedQuote, error) {
	return ResolveEURPriceTx(ctx, s.store.ReadDB(), instrumentID, assetClass, asOfDate)
}

// ResolveEURPriceTx runs deterministic quote + FX resolution inside a caller's consistent read transaction (K11/K19).
func ResolveEURPriceTx(ctx context.Context, q Queryable, instrumentID, assetClass, asOfDate string) (ResolvedQuote, error) {
	asOfTime, err := domain.ParseISODate(asOfDate)
	if err != nil {
		return ResolvedQuote{}, domain.ValidationError("INVALID_AS_OF_DATE", "asOf must be a valid YYYY-MM-DD calendar date")
	}
	asOfNorm := asOfTime.Format("2006-01-02")

	// K19: No premature LIMIT 30 — evaluate all eligible candidates with deterministic ranking.
	rows, err := q.QueryContext(ctx, `
		SELECT p.id, p.venue, p.source, p.quote_date, p.observed_at, p.currency, p.price, p.revision,
		       COALESCE(l.priority, 999)
		FROM price_quotes p
		LEFT JOIN instrument_listings l
		  ON l.instrument_id = p.instrument_id
		 AND l.venue = p.venue
		 AND l.currency = p.currency
		 AND l.quote_kind = p.quote_kind
		 AND l.valid_from <= ?
		 AND (l.valid_to IS NULL OR l.valid_to = '' OR l.valid_to >= ?)
		WHERE p.instrument_id = ?
		  AND p.quote_kind = 'RAW_CLOSE'
		  AND p.quote_date <= ?
	`, asOfNorm, asOfNorm, instrumentID, asOfNorm)
	if err != nil {
		return ResolvedQuote{}, err
	}

	maxFreshDays := maxFreshDaysForAsset(assetClass)
	var best *priceCandidate

	for rows.Next() {
		var c priceCandidate
		var listingPrio int
		if err := rows.Scan(&c.id, &c.venue, &c.source, &c.quoteDate, &c.observedAt, &c.currency, &c.priceStr, &c.revision, &listingPrio); err != nil {
			rows.Close()
			return ResolvedQuote{}, err
		}
		if isObservedAfterDate(c.observedAt, asOfNorm) {
			continue
		}
		qTime, err := domain.ParseISODate(c.quoteDate)
		if err != nil {
			continue
		}
		c.ageDays = int(asOfTime.Sub(qTime).Hours() / 24)
		if c.ageDays < 0 {
			continue
		}
		c.isFresh = c.ageDays <= maxFreshDays
		if listingPrio < 999 {
			c.prio = listingPrio
		} else {
			c.prio = VenuePriority(c.venue, c.currency)
		}
		if best == nil || isBetterPriceCandidate(c, *best) {
			copyC := c
			best = &copyC
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return ResolvedQuote{}, err
	}
	rows.Close()

	if best == nil {
		return ResolvedQuote{
			Quality:    QualityMissing,
			ReasonCode: "NO_QUOTE_ON_OR_BEFORE_DATE",
		}, nil
	}

	return finalizeResolvedPrice(ctx, q, *best, asOfNorm, maxFreshDays)
}

func finalizeResolvedPrice(ctx context.Context, q Queryable, best priceCandidate, asOfNorm string, maxFreshDays int) (ResolvedQuote, error) {
	origPrice, err := money.Parse(best.priceStr)
	if err != nil {
		return ResolvedQuote{}, err
	}
	quality := QualityCurrent
	reason := ""
	if best.ageDays > maxFreshDays {
		quality = QualityStale
		reason = fmt.Sprintf("STALE_QUOTE_AGE_%dD", best.ageDays)
	}

	if best.currency == "EUR" {
		eurCopy := origPrice
		return ResolvedQuote{
			Quality:       quality,
			ReasonCode:    reason,
			PriceEUR:      &eurCopy,
			PriceOriginal: &origPrice,
			Currency:      "EUR",
			Venue:         best.venue,
			Source:        best.source,
			QuoteDate:     best.quoteDate,
			ObservedAt:    best.observedAt,
			AgeDays:       best.ageDays,
		}, nil
	}

	// Foreign currency quote requires historical EUR FX on or before asOfDate (never future FX).
	fxRate, fxConv, fxSrc, fxDate, fxAge, ok, err := ResolveFXTx(ctx, q, best.currency, asOfNorm)
	if err != nil {
		return ResolvedQuote{}, err
	}
	if !ok {
		return ResolvedQuote{
			Quality:       QualityMissing,
			ReasonCode:    "MISSING_FX_RATE_" + best.currency,
			PriceOriginal: &origPrice,
			Currency:      best.currency,
			Venue:         best.venue,
			Source:        best.source,
			QuoteDate:     best.quoteDate,
			ObservedAt:    best.observedAt,
			AgeDays:       best.ageDays,
		}, nil
	}
	eurPrice, err := money.ConvertToEUR(origPrice, fxRate, fxConv, money.ScalePrice)
	if err != nil {
		return ResolvedQuote{}, err
	}
	if fxAge > 4 && quality == QualityCurrent {
		quality = QualityStale
		reason = fmt.Sprintf("STALE_FX_AGE_%dD", fxAge)
	}
	return ResolvedQuote{
		Quality:       quality,
		ReasonCode:    reason,
		PriceEUR:      &eurPrice,
		PriceOriginal: &origPrice,
		Currency:      best.currency,
		Venue:         best.venue,
		Source:        best.source,
		QuoteDate:     best.quoteDate,
		ObservedAt:    best.observedAt,
		FXRate:        &fxRate,
		FXSource:      fxSrc,
		FXDate:        fxDate,
		AgeDays:       best.ageDays,
	}, nil
}

// ResolveFX returns the most recent valid EUR FX quote for quoteCurrency on or before asOfDate.
func (s *Service) ResolveFX(ctx context.Context, quoteCurrency, asOfDate string) (money.Decimal, money.FXConvention, string, string, int, bool, error) {
	return ResolveFXTx(ctx, s.store.ReadDB(), quoteCurrency, asOfDate)
}

// ResolveFXTx resolves historical EUR FX strictly matching EUR pairs (K19 / R13) inside a caller's read snapshot.
func ResolveFXTx(ctx context.Context, q Queryable, quoteCurrency, asOfDate string) (money.Decimal, money.FXConvention, string, string, int, bool, error) {
	ccy := strings.ToUpper(strings.TrimSpace(quoteCurrency))
	if ccy == "EUR" {
		return money.MustParse("1.0000000000"), money.FXQuotePerEUR, "NATIVE_EUR", asOfDate, 0, true, nil
	}
	asOfTime, err := domain.ParseISODate(asOfDate)
	if err != nil {
		return money.Zero(), "", "", "", 0, false, domain.ValidationError("INVALID_AS_OF_DATE", "asOf must be a valid YYYY-MM-DD calendar date")
	}
	asOfNorm := asOfTime.Format("2006-01-02")

	// K19 / R13: Strictly require EUR as one side of the currency pair so unrelated pairs (e.g. GBP/USD) can NEVER match!
	rows, err := q.QueryContext(ctx, `
		SELECT id, base_currency, quote_currency, source, quote_date, observed_at, rate, convention, revision
		FROM fx_quotes
		WHERE ((base_currency = 'EUR' AND quote_currency = ?) OR (base_currency = ? AND quote_currency = 'EUR'))
		  AND quote_date <= ?
	`, ccy, ccy, asOfNorm)
	if err != nil {
		return money.Zero(), "", "", "", 0, false, err
	}

	var best *fxCandidate
	for rows.Next() {
		var c fxCandidate
		if err := rows.Scan(&c.id, &c.baseCcy, &c.quoteCcy, &c.source, &c.quoteDate, &c.observedAt, &c.rateStr, &c.convStr, &c.revision); err != nil {
			rows.Close()
			return money.Zero(), "", "", "", 0, false, err
		}
		if isObservedAfterDate(c.observedAt, asOfNorm) {
			continue
		}
		c.srcPrio = fxSourcePriority(c.source)
		if best == nil || isBetterFXCandidate(c, *best) {
			copyC := c
			best = &copyC
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return money.Zero(), "", "", "", 0, false, err
	}
	rows.Close()

	if best == nil {
		return money.Zero(), "", "", "", 0, false, nil
	}
	return finalizeFXCandidate(*best, asOfTime)
}

func finalizeFXCandidate(best fxCandidate, asOfTime time.Time) (money.Decimal, money.FXConvention, string, string, int, bool, error) {
	rDec, err := money.Parse(best.rateStr)
	if err != nil {
		return money.Zero(), "", "", "", 0, false, err
	}
	conv := money.FXConvention(best.convStr)
	// If stored as (base=USD, quote=EUR), QUOTE_PER_EUR means EUR per 1 USD (multiply), and EUR_PER_QUOTE means EUR per 1 USD as well.
	// Respect explicit pair semantics: base='EUR', quote=ccy uses stored convention directly; base=ccy, quote='EUR' uses EUR_PER_QUOTE.
	if best.baseCcy != "EUR" && best.quoteCcy == "EUR" {
		conv = money.FXEURPerQuote
	}
	tQ, err := domain.ParseISODate(best.quoteDate)
	if err != nil {
		return money.Zero(), "", "", "", 0, false, err
	}
	age := int(asOfTime.Sub(tQ).Hours() / 24)
	return rDec, conv, best.source, best.quoteDate, age, true, nil
}

// PreloadedMarketData holds all RAW_CLOSE price quotes and EUR FX quotes up to toDate in memory
// so multi-year daily performance sweeps run in O(days) with the EXACT same resolution rules as ResolveEURPriceTx/ResolveFXTx.
type PreloadedMarketData struct {
	pricesByInst map[string][]priceCandidate // sorted by quoteDate ASC
	fxByCcy      map[string][]fxCandidate    // sorted by quoteDate ASC
}

// LoadMarketDataUpToTx bulk-loads all RAW_CLOSE quotes and EUR FX quotes <= toDate inside a single read transaction.
func LoadMarketDataUpToTx(ctx context.Context, q Queryable, toDate string) (*PreloadedMarketData, error) {
	pm := &PreloadedMarketData{
		pricesByInst: map[string][]priceCandidate{},
		fxByCcy:      map[string][]fxCandidate{},
	}

	// Load listing priorities once
	type listKey struct{ instID, venue, ccy string }
	type listRec struct {
		prio      int
		validFrom string
		validTo   string
	}
	listings := map[listKey][]listRec{}
	lRows, err := q.QueryContext(ctx, `
		SELECT instrument_id, venue, currency, priority, valid_from, COALESCE(valid_to, '')
		FROM instrument_listings
		WHERE quote_kind = 'RAW_CLOSE'
	`)
	if err != nil {
		return nil, err
	}
	for lRows.Next() {
		var iid, venue, ccy, vf, vt string
		var prio int
		if err := lRows.Scan(&iid, &venue, &ccy, &prio, &vf, &vt); err != nil {
			lRows.Close()
			return nil, err
		}
		k := listKey{iid, venue, ccy}
		listings[k] = append(listings[k], listRec{prio: prio, validFrom: vf, validTo: vt})
	}
	if err := lRows.Err(); err != nil {
		lRows.Close()
		return nil, err
	}
	lRows.Close()

	pRows, err := q.QueryContext(ctx, `
		SELECT id, instrument_id, venue, source, quote_date, observed_at, currency, price, revision
		FROM price_quotes
		WHERE quote_kind = 'RAW_CLOSE' AND quote_date <= ?
		ORDER BY instrument_id ASC, quote_date ASC
	`, toDate)
	if err != nil {
		return nil, err
	}
	for pRows.Next() {
		var instID string
		var c priceCandidate
		if err := pRows.Scan(&c.id, &instID, &c.venue, &c.source, &c.quoteDate, &c.observedAt, &c.currency, &c.priceStr, &c.revision); err != nil {
			pRows.Close()
			return nil, err
		}
		c.prio = VenuePriority(c.venue, c.currency)
		for _, lr := range listings[listKey{instID, c.venue, c.currency}] {
			if lr.validFrom <= c.quoteDate && (lr.validTo == "" || lr.validTo >= c.quoteDate) {
				c.prio = lr.prio
				break
			}
		}
		pm.pricesByInst[instID] = append(pm.pricesByInst[instID], c)
	}
	if err := pRows.Err(); err != nil {
		pRows.Close()
		return nil, err
	}
	pRows.Close()

	fRows, err := q.QueryContext(ctx, `
		SELECT id, base_currency, quote_currency, source, quote_date, observed_at, rate, convention, revision
		FROM fx_quotes
		WHERE (base_currency = 'EUR' OR quote_currency = 'EUR') AND quote_date <= ?
		ORDER BY quote_date ASC
	`, toDate)
	if err != nil {
		return nil, err
	}
	for fRows.Next() {
		var c fxCandidate
		if err := fRows.Scan(&c.id, &c.baseCcy, &c.quoteCcy, &c.source, &c.quoteDate, &c.observedAt, &c.rateStr, &c.convStr, &c.revision); err != nil {
			fRows.Close()
			return nil, err
		}
		c.srcPrio = fxSourcePriority(c.source)
		ccy := c.quoteCcy
		if c.baseCcy != "EUR" {
			ccy = c.baseCcy
		}
		pm.fxByCcy[ccy] = append(pm.fxByCcy[ccy], c)
	}
	if err := fRows.Err(); err != nil {
		fRows.Close()
		return nil, err
	}
	fRows.Close()

	return pm, nil
}

// ResolveFX evaluates the exact same EUR FX selection rules as ResolveFXTx against preloaded data.
func (pm *PreloadedMarketData) ResolveFX(quoteCurrency, asOfDate string, asOfTime time.Time) (money.Decimal, money.FXConvention, string, string, int, bool, error) {
	ccy := strings.ToUpper(strings.TrimSpace(quoteCurrency))
	if ccy == "EUR" {
		return money.MustParse("1.0000000000"), money.FXQuotePerEUR, "NATIVE_EUR", asOfDate, 0, true, nil
	}
	list := pm.fxByCcy[ccy]
	if len(list) == 0 {
		return money.Zero(), "", "", "", 0, false, nil
	}
	// Binary search upper bound where quoteDate <= asOfDate.
	endIdx := sort.Search(len(list), func(i int) bool { return list[i].quoteDate > asOfDate })
	if endIdx == 0 {
		return money.Zero(), "", "", "", 0, false, nil
	}
	// Walk backward across all candidates sharing the latest eligible date (and skip any with future observedAt).
	var best *fxCandidate
	for i := endIdx - 1; i >= 0; i-- {
		c := list[i]
		if best != nil && c.quoteDate < best.quoteDate {
			break
		}
		if isObservedAfterDate(c.observedAt, asOfDate) {
			continue
		}
		if best == nil || isBetterFXCandidate(c, *best) {
			copyC := c
			best = &copyC
		}
	}
	if best == nil {
		return money.Zero(), "", "", "", 0, false, nil
	}
	return finalizeFXCandidate(*best, asOfTime)
}

// ResolveEURPrice evaluates the exact same quote + FX selection rules as ResolveEURPriceTx against preloaded data.
func (pm *PreloadedMarketData) ResolveEURPrice(instrumentID, assetClass, asOfDate string, asOfTime time.Time) (ResolvedQuote, error) {
	list := pm.pricesByInst[instrumentID]
	if len(list) == 0 {
		return ResolvedQuote{Quality: QualityMissing, ReasonCode: "NO_QUOTE_ON_OR_BEFORE_DATE"}, nil
	}
	endIdx := sort.Search(len(list), func(i int) bool { return list[i].quoteDate > asOfDate })
	if endIdx == 0 {
		return ResolvedQuote{Quality: QualityMissing, ReasonCode: "NO_QUOTE_ON_OR_BEFORE_DATE"}, nil
	}

	maxFreshDays := maxFreshDaysForAsset(assetClass)
	freshCutoff := asOfTime.AddDate(0, 0, -maxFreshDays).Format("2006-01-02")

	var best *priceCandidate
	for i := endIdx - 1; i >= 0; i-- {
		c := list[i]
		// Once we have a fresh EUR candidate and moved past its date (or moved past freshCutoff while having any fresh candidate), stop!
		if best != nil {
			if best.isFresh && c.quoteDate < freshCutoff {
				break
			}
			if !best.isFresh && c.quoteDate < best.quoteDate {
				break
			}
			if best.isFresh && best.currency == "EUR" && c.quoteDate < best.quoteDate {
				break
			}
		}
		if isObservedAfterDate(c.observedAt, asOfDate) {
			continue
		}
		qTime, err := domain.ParseISODate(c.quoteDate)
		if err != nil {
			continue
		}
		c.ageDays = int(asOfTime.Sub(qTime).Hours() / 24)
		if c.ageDays < 0 {
			continue
		}
		c.isFresh = c.ageDays <= maxFreshDays
		if best == nil || isBetterPriceCandidate(c, *best) {
			copyC := c
			best = &copyC
		}
	}
	if best == nil {
		return ResolvedQuote{Quality: QualityMissing, ReasonCode: "NO_QUOTE_ON_OR_BEFORE_DATE"}, nil
	}

	origPrice, err := money.Parse(best.priceStr)
	if err != nil {
		return ResolvedQuote{}, err
	}
	quality := QualityCurrent
	reason := ""
	if best.ageDays > maxFreshDays {
		quality = QualityStale
		reason = fmt.Sprintf("STALE_QUOTE_AGE_%dD", best.ageDays)
	}
	if best.currency == "EUR" {
		eurCopy := origPrice
		return ResolvedQuote{
			Quality:       quality,
			ReasonCode:    reason,
			PriceEUR:      &eurCopy,
			PriceOriginal: &origPrice,
			Currency:      "EUR",
			Venue:         best.venue,
			Source:        best.source,
			QuoteDate:     best.quoteDate,
			ObservedAt:    best.observedAt,
			AgeDays:       best.ageDays,
		}, nil
	}
	fxRate, fxConv, fxSrc, fxDate, fxAge, ok, err := pm.ResolveFX(best.currency, asOfDate, asOfTime)
	if err != nil {
		return ResolvedQuote{}, err
	}
	if !ok {
		return ResolvedQuote{
			Quality:       QualityMissing,
			ReasonCode:    "MISSING_FX_RATE_" + best.currency,
			PriceOriginal: &origPrice,
			Currency:      best.currency,
			Venue:         best.venue,
			Source:        best.source,
			QuoteDate:     best.quoteDate,
			ObservedAt:    best.observedAt,
			AgeDays:       best.ageDays,
		}, nil
	}
	eurPrice, err := money.ConvertToEUR(origPrice, fxRate, fxConv, money.ScalePrice)
	if err != nil {
		return ResolvedQuote{}, err
	}
	if fxAge > 4 && quality == QualityCurrent {
		quality = QualityStale
		reason = fmt.Sprintf("STALE_FX_AGE_%dD", fxAge)
	}
	return ResolvedQuote{
		Quality:       quality,
		ReasonCode:    reason,
		PriceEUR:      &eurPrice,
		PriceOriginal: &origPrice,
		Currency:      best.currency,
		Venue:         best.venue,
		Source:        best.source,
		QuoteDate:     best.quoteDate,
		ObservedAt:    best.observedAt,
		FXRate:        &fxRate,
		FXSource:      fxSrc,
		FXDate:        fxDate,
		AgeDays:       best.ageDays,
	}, nil
}

// ListPriceSeries returns deterministic daily quotes for a single instrument in [fromDate..toDate],
// choosing the exact same winning venue/source/revision per quoteDate as ResolveEURPrice (K19).
func (s *Service) ListPriceSeries(ctx context.Context, instrumentID, fromDate, toDate string) ([]PriceQuoteInput, error) {
	rows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT p.id, p.instrument_id, p.venue, p.source, p.quote_date, p.observed_at, p.currency, p.price, p.quote_kind, p.revision,
		       COALESCE(l.priority, 999)
		FROM price_quotes p
		LEFT JOIN instrument_listings l
		  ON l.instrument_id = p.instrument_id
		 AND l.venue = p.venue
		 AND l.currency = p.currency
		 AND l.quote_kind = p.quote_kind
		 AND l.valid_from <= p.quote_date
		 AND (l.valid_to IS NULL OR l.valid_to = '' OR l.valid_to >= p.quote_date)
		WHERE p.instrument_id = ? AND p.quote_kind = 'RAW_CLOSE' AND p.quote_date >= ? AND p.quote_date <= ?
		ORDER BY p.quote_date ASC
	`, instrumentID, fromDate, toDate)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type dayWinner struct {
		cand priceCandidate
		out  PriceQuoteInput
	}
	bestByDate := map[string]dayWinner{}
	var dateOrder []string

	for rows.Next() {
		var q PriceQuoteInput
		var id string
		var listingPrio int
		if err := rows.Scan(&id, &q.InstrumentID, &q.Venue, &q.Source, &q.QuoteDate, &q.ObservedAt, &q.Currency, &q.Price, &q.QuoteKind, &q.Revision, &listingPrio); err != nil {
			return nil, err
		}
		if isObservedAfterDate(q.ObservedAt, toDate) {
			continue
		}
		prio := listingPrio
		if prio >= 999 {
			prio = VenuePriority(q.Venue, q.Currency)
		}
		c := priceCandidate{
			id:         id,
			venue:      q.Venue,
			source:     q.Source,
			quoteDate:  q.QuoteDate,
			observedAt: q.ObservedAt,
			currency:   q.Currency,
			priceStr:   q.Price,
			revision:   q.Revision,
			prio:       prio,
			ageDays:    0,
			isFresh:    true,
		}
		prev, ok := bestByDate[q.QuoteDate]
		if !ok {
			dateOrder = append(dateOrder, q.QuoteDate)
			bestByDate[q.QuoteDate] = dayWinner{cand: c, out: q}
		} else if isBetterPriceCandidate(c, prev.cand) {
			bestByDate[q.QuoteDate] = dayWinner{cand: c, out: q}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Strings(dateOrder)
	out := make([]PriceQuoteInput, 0, len(dateOrder))
	for _, d := range dateOrder {
		out = append(out, bestByDate[d].out)
	}
	return out, nil
}
