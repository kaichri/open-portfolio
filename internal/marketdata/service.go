package marketdata

import (
	"context"
	"database/sql"
	"fmt"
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

func (s *Service) UpsertListing(ctx context.Context, in ListingInput) error {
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
	prio := in.Priority
	if prio <= 0 {
		prio = VenuePriority(in.Venue, ccy)
	}
	vf := in.ValidFrom
	if vf == "" {
		vf = "2000-01-01"
	}
	isCrypto := 0
	if in.IsCrypto247 {
		isCrypto = 1
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO instrument_listings (id, instrument_id, venue, currency, provider_symbol, priority, quote_kind, is_crypto_24_7, valid_from, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(instrument_id, venue, currency, quote_kind) DO UPDATE SET
				provider_symbol = excluded.provider_symbol,
				priority = excluded.priority,
				is_crypto_24_7 = excluded.is_crypto_24_7
		`, uuid.NewString(), in.InstrumentID, strings.ToUpper(strings.TrimSpace(in.Venue)), ccy, strings.TrimSpace(in.ProviderSymbol), prio, qk, isCrypto, vf, now)
		return err
	})
}

// UpsertPriceQuotes atomically inserts/updates historical price quotes and invalidates affected valuation snapshots.
func (s *Service) UpsertPriceQuotes(ctx context.Context, quotes []PriceQuoteInput) error {
	if len(quotes) == 0 {
		return nil
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	earliestDate := ""

	err := s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		for _, q := range quotes {
			pDec, err := money.Parse(q.Price)
			if err != nil || !pDec.IsPositive() {
				return domain.ValidationError("INVALID_QUOTE_PRICE", "quote price must be positive decimal")
			}
			pCanon, err := pDec.FormatPrice8()
			if err != nil {
				return err
			}
			ccy := strings.ToUpper(strings.TrimSpace(q.Currency))
			if len(ccy) != 3 {
				return domain.ValidationError("INVALID_CURRENCY", "quote currency must be 3-letter ISO code")
			}
			qk := q.QuoteKind
			if qk == "" {
				qk = "RAW_CLOSE"
			}
			rev := q.Revision
			if rev < 1 {
				rev = 1
			}
			obs := q.ObservedAt
			if obs == "" {
				obs = q.QuoteDate + "T17:30:00Z"
			}
			venue := strings.ToUpper(strings.TrimSpace(q.Venue))
			src := strings.TrimSpace(q.Source)

			if _, err := tx.ExecContext(ctx, `
				INSERT INTO price_quotes (id, instrument_id, venue, source, quote_date, observed_at, fetched_at, currency, price, quote_kind, revision)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(instrument_id, venue, source, quote_date, quote_kind, revision) DO UPDATE SET
					price = excluded.price,
					observed_at = excluded.observed_at,
					fetched_at = excluded.fetched_at
			`, uuid.NewString(), q.InstrumentID, venue, src, q.QuoteDate, obs, now, ccy, pCanon, qk, rev); err != nil {
				return err
			}
			if earliestDate == "" || q.QuoteDate < earliestDate {
				earliestDate = q.QuoteDate
			}
		}
		if earliestDate != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE valuation_snapshots SET valid = 0 WHERE as_of_date >= ? AND valid = 1`, earliestDate); err != nil {
				return err
			}
		}
		return nil
	})
	return err
}

// UpsertFXQuotes atomically stores historical FX rates and invalidates affected valuation snapshots.
func (s *Service) UpsertFXQuotes(ctx context.Context, quotes []FXQuoteInput) error {
	if len(quotes) == 0 {
		return nil
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	earliestDate := ""

	return s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		for _, q := range quotes {
			rDec, err := money.Parse(q.Rate)
			if err != nil || !rDec.IsPositive() {
				return domain.ValidationError("INVALID_FX_RATE", "fx rate must be positive decimal")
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
			conv := q.Convention
			if conv == "" {
				conv = string(money.FXQuotePerEUR)
			}
			rev := q.Revision
			if rev < 1 {
				rev = 1
			}
			obs := q.ObservedAt
			if obs == "" {
				obs = q.QuoteDate + "T16:00:00Z"
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO fx_quotes (id, base_currency, quote_currency, source, quote_date, observed_at, fetched_at, rate, convention, revision)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(base_currency, quote_currency, source, quote_date, revision) DO UPDATE SET
					rate = excluded.rate,
					observed_at = excluded.observed_at,
					fetched_at = excluded.fetched_at
			`, uuid.NewString(), base, quoteCcy, strings.TrimSpace(q.Source), q.QuoteDate, obs, now, rCanon, conv, rev); err != nil {
				return err
			}
			if earliestDate == "" || q.QuoteDate < earliestDate {
				earliestDate = q.QuoteDate
			}
		}
		if earliestDate != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE valuation_snapshots SET valid = 0 WHERE as_of_date >= ? AND valid = 1`, earliestDate); err != nil {
				return err
			}
		}
		return nil
	})
}

// ResolveEURPrice selects the highest-priority valid quote on or before asOfDate, preferring EUR venues
// (XETRA > Börse Stuttgart XSTU > other EUR > Foreign + historical FX). Never returns a silent zero.
func (s *Service) ResolveEURPrice(ctx context.Context, instrumentID, assetClass, asOfDate string) (ResolvedQuote, error) {
	rows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT p.venue, p.source, p.quote_date, p.observed_at, p.currency, p.price, p.revision,
		       COALESCE(l.priority, 999)
		FROM price_quotes p
		LEFT JOIN instrument_listings l
		  ON l.instrument_id = p.instrument_id AND l.venue = p.venue AND l.currency = p.currency AND l.quote_kind = p.quote_kind
		WHERE p.instrument_id = ?
		  AND p.quote_kind = 'RAW_CLOSE'
		  AND p.quote_date <= ?
		ORDER BY p.quote_date DESC, p.revision DESC
		LIMIT 30
	`, instrumentID, asOfDate)
	if err != nil {
		return ResolvedQuote{}, err
	}
	defer rows.Close()

	type cand struct {
		venue      string
		source     string
		quoteDate  string
		observedAt string
		currency   string
		priceStr   string
		revision   int
		prio       int
		ageDays    int
	}

	var best *cand
	asOfTime, err := time.Parse("2006-01-02", asOfDate)
	if err != nil {
		return ResolvedQuote{}, domain.ValidationError("INVALID_AS_OF_DATE", "asOf must be YYYY-MM-DD")
	}

	for rows.Next() {
		var c cand
		var listingPrio int
		if err := rows.Scan(&c.venue, &c.source, &c.quoteDate, &c.observedAt, &c.currency, &c.priceStr, &c.revision, &listingPrio); err != nil {
			return ResolvedQuote{}, err
		}
		qTime, err := time.Parse("2006-01-02", c.quoteDate)
		if err != nil {
			continue
		}
		c.ageDays = int(asOfTime.Sub(qTime).Hours() / 24)
		if listingPrio < 999 {
			c.prio = listingPrio
		} else {
			c.prio = VenuePriority(c.venue, c.currency)
		}

		if best == nil {
			copyC := c
			best = &copyC
			continue
		}
		// Prefer fresher quote within same freshness class, or higher venue priority on same/near date (<= 3 days).
		if c.quoteDate == best.quoteDate {
			if c.prio < best.prio || (c.prio == best.prio && c.revision > best.revision) {
				copyC := c
				best = &copyC
			}
		} else if c.ageDays <= 4 && best.ageDays <= 4 && c.prio < best.prio && c.currency == "EUR" && best.currency != "EUR" {
			// Prefer EUR venue (XETRA/XSTU) over foreign venue when both are fresh.
			copyC := c
			best = &copyC
		}
	}
	if err := rows.Err(); err != nil {
		return ResolvedQuote{}, err
	}

	if best == nil {
		return ResolvedQuote{
			Quality:    QualityMissing,
			ReasonCode: "NO_QUOTE_ON_OR_BEFORE_DATE",
		}, nil
	}

	origPrice, err := money.Parse(best.priceStr)
	if err != nil {
		return ResolvedQuote{}, err
	}

	// Determine freshness quality based on asset class trading calendar.
	maxFreshDays := 4 // Securities: weekend + bank holiday buffer
	if strings.EqualFold(assetClass, "CRYPTO") {
		maxFreshDays = 1 // Crypto: 24/7 UTC close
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

	// Foreign currency quote requires historical FX on or before asOfDate.
	fxRate, fxConv, fxSrc, fxDate, fxAge, ok, err := s.ResolveFX(ctx, best.currency, asOfDate)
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

// ResolveFX returns the most recent FX quote for quoteCurrency against EUR on or before asOfDate.
func (s *Service) ResolveFX(ctx context.Context, quoteCurrency, asOfDate string) (money.Decimal, money.FXConvention, string, string, int, bool, error) {
	ccy := strings.ToUpper(strings.TrimSpace(quoteCurrency))
	if ccy == "EUR" {
		return money.MustParse("1.0000000000"), money.FXQuotePerEUR, "NATIVE_EUR", asOfDate, 0, true, nil
	}
	var rateStr, convStr, src, qDate string
	err := s.store.ReadDB().QueryRowContext(ctx, `
		SELECT rate, convention, source, quote_date
		FROM fx_quotes
		WHERE quote_currency = ? AND quote_date <= ?
		ORDER BY quote_date DESC, revision DESC
		LIMIT 1
	`, ccy, asOfDate).Scan(&rateStr, &convStr, &src, &qDate)
	if err == sql.ErrNoRows {
		return money.Zero(), "", "", "", 0, false, nil
	}
	if err != nil {
		return money.Zero(), "", "", "", 0, false, err
	}
	rDec, err := money.Parse(rateStr)
	if err != nil {
		return money.Zero(), "", "", "", 0, false, err
	}
	tAsOf, _ := time.Parse("2006-01-02", asOfDate)
	tQ, _ := time.Parse("2006-01-02", qDate)
	age := int(tAsOf.Sub(tQ).Hours() / 24)
	return rDec, money.FXConvention(convStr), src, qDate, age, true, nil
}

// ListPriceSeries returns historical quotes for a single instrument up to asOfDate.
func (s *Service) ListPriceSeries(ctx context.Context, instrumentID, fromDate, toDate string) ([]PriceQuoteInput, error) {
	rows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT instrument_id, venue, source, quote_date, observed_at, currency, price, quote_kind, revision
		FROM price_quotes
		WHERE instrument_id = ? AND quote_kind = 'RAW_CLOSE' AND quote_date >= ? AND quote_date <= ?
		ORDER BY quote_date ASC, revision DESC
	`, instrumentID, fromDate, toDate)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	seenDate := map[string]bool{}
	var out []PriceQuoteInput
	for rows.Next() {
		var q PriceQuoteInput
		if err := rows.Scan(&q.InstrumentID, &q.Venue, &q.Source, &q.QuoteDate, &q.ObservedAt, &q.Currency, &q.Price, &q.QuoteKind, &q.Revision); err != nil {
			return nil, err
		}
		if seenDate[q.QuoteDate] {
			continue
		}
		seenDate[q.QuoteDate] = true
		out = append(out, q)
	}
	return out, rows.Err()
}
