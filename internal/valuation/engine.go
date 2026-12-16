package valuation

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"dev.openportfolio/app/internal/account"
	"dev.openportfolio/app/internal/costbasis"
	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/domain"
	"dev.openportfolio/app/internal/ledger"
	"dev.openportfolio/app/internal/marketdata"
	"dev.openportfolio/app/internal/money"
	"github.com/google/uuid"
)

const MethodVersion = "OPENPORTFOLIO_VAL_V2"

type ValuedPosition struct {
	InstrumentID       string                  `json:"instrumentId"`
	Name               string                  `json:"name"`
	ShortTicker        string                  `json:"shortTicker"`
	ISIN               *string                 `json:"isin,omitempty"`
	CryptoID           *string                 `json:"cryptoId,omitempty"`
	AccountID          string                  `json:"accountId"`
	AccountName        string                  `json:"accountName"`
	Provider           account.Provider        `json:"provider"`
	Scope              string                  `json:"scope"` // flatex | coinbase | manual
	AssetClass         string                  `json:"assetClass"`
	Status             string                  `json:"status"` // OPEN | CLOSED
	Quantity           string                  `json:"quantity"`
	QuantityScale      int                     `json:"quantityScale"`
	PriceEUR           *string                 `json:"priceEur"`
	PriceOriginal      *string                 `json:"priceOriginal"`
	PriceCurrency      string                  `json:"priceCurrency"`
	Venue              string                  `json:"venue,omitempty"`
	QuoteSource        string                  `json:"quoteSource"`
	QuoteDate          string                  `json:"quoteDate,omitempty"`
	QuoteObservedAt    string                  `json:"quoteObservedAt,omitempty"`
	QuoteQuality       marketdata.QuoteQuality `json:"quoteQuality"`
	QuoteReasonCode    string                  `json:"quoteReasonCode,omitempty"`
	MarketValueEUR     *string                 `json:"marketValueEur"`
	CostBasisEUR       string                  `json:"costBasisEur"`
	AverageUnitCostEUR string                  `json:"averageUnitCostEur"`
	UnrealizedPnLEUR   *string                 `json:"unrealizedPnlEur"`
	UnrealizedPnLPct   *string                 `json:"unrealizedPnlPct"`
	RealizedPnLEUR     string                  `json:"realizedPnlEur"`
	DividendsNetEUR    string                  `json:"dividendsNetEur"`
	WeightPct          *string                 `json:"weightPct"`
	CollateralEligible bool                    `json:"collateralEligible"`
	LendingRatioPct    string                  `json:"lendingRatioPct"`
}

type CreditSummary struct {
	PreviewOnly             bool   `json:"previewOnly"`
	RuleVersion             string `json:"ruleVersion"`
	CreditIncluded          bool   `json:"creditIncluded"`
	CreditStatus            string `json:"creditStatus,omitempty"` // COMPUTED | AMBIGUOUS_CREDIT_FACILITY | NO_FACILITY | OUT_OF_SCOPE
	FacilityID              string `json:"facilityId,omitempty"`
	FacilityCount           int    `json:"facilityCount,omitempty"`
	AmbiguousFacility       bool   `json:"ambiguousFacility,omitempty"`
	CreditLimitEUR          string `json:"creditLimitEur"`
	CreditUsedEUR           string `json:"creditUsedEur"`
	OpenOrdersReservedEUR   string `json:"openOrdersReservedEur,omitempty"`
	OtherRestrictionsEUR    string `json:"otherRestrictionsEur,omitempty"`
	EligibleCollateralEUR   string `json:"eligibleCollateralEur"`
	AvailableCoverageEUR    string `json:"availableCoverageEur"`
	CreditHeadroomEUR       string `json:"creditHeadroomEur"`
	CreditUtilizationPct    string `json:"creditUtilizationPct"`
	CommittedUtilizationPct string `json:"committedUtilizationPct,omitempty"`
	MissingFactorCount      int    `json:"missingFactorCount,omitempty"`
}

type SummaryResponse struct {
	Scope             string        `json:"scope"`
	Label             string        `json:"label"`
	Subtitle          string        `json:"subtitle"`
	Accounts          []string      `json:"accounts"`
	AsOf              string        `json:"asOf"`
	MethodVersion     string        `json:"methodVersion"`
	ValuationRevision string        `json:"valuationRevision"`
	Status            string        `json:"status"` // COMPLETE | PARTIAL | MISSING
	MissingCount      int           `json:"missingCount"`
	StaleCount        int           `json:"staleCount"`
	AssetsEUR         string        `json:"assetsEur"`
	CashEUR           string        `json:"cashEur"`
	GrossEUR          string        `json:"grossEur"`
	LiabilitiesEUR    string        `json:"liabilitiesEur"`
	NetEUR            string        `json:"netEur"`
	InvestedEUR       string        `json:"investedEur"`
	UnrealizedPnLEUR  string        `json:"unrealizedPnlEur"`
	UnrealizedPnLPct  *string       `json:"unrealizedPnlPct"`
	RealizedPnLEUR    string        `json:"realizedPnlEur"`
	DividendsNetEUR   string        `json:"dividendsNetEur"`
	FeesEUR           string        `json:"feesEur"`
	TaxesEUR          string        `json:"taxesEur"`
	Credit            CreditSummary `json:"credit"`
}

type AllocationGroup struct {
	Name      string  `json:"name"`
	ValueEUR  string  `json:"valueEur"`
	WeightPct *string `json:"weightPct"`
}

type AllocationResponse struct {
	Scope          string            `json:"scope"`
	AsOf           string            `json:"asOf"`
	MethodVersion  string            `json:"methodVersion"`
	Status         string            `json:"status"`
	MissingCount   int               `json:"missingCount"`
	GrossEUR       string            `json:"grossEur"`
	AssetsEUR      string            `json:"assetsEur"`
	CashEUR        string            `json:"cashEur"`
	LiabilitiesEUR string            `json:"liabilitiesEur"`
	NetEUR         string            `json:"netEur"`
	ByAssetClass   []AllocationGroup `json:"byAssetClass"`
	ByAccount      []AllocationGroup `json:"byAccount"`
	Positions      []ValuedPosition  `json:"positions"`
}

type PerformanceResponse struct {
	Scope             string        `json:"scope"`
	From              string        `json:"from"`
	To                string        `json:"to"`
	MethodVersion     string        `json:"methodVersion"`
	ValuationRevision string        `json:"valuationRevision,omitempty"`
	Status            string        `json:"status"`
	ReasonCode        string        `json:"reasonCode,omitempty"`
	TWRPct            *string       `json:"twrPct"`
	IZFPct            *string       `json:"izfPct"`
	IZFStatus         string        `json:"izfStatus"`
	IZFReasonCode     string        `json:"izfReasonCode,omitempty"`
	MaxDrawdownPct    *string       `json:"maxDrawdownPct"`
	Series            []SeriesPoint `json:"series"`
}

type DividendYearRow struct {
	Year       int      `json:"year"`
	Months     []string `json:"months"` // 12 EUR net decimal strings
	GrossTotal string   `json:"grossTotalEur"`
	TaxTotal   string   `json:"taxTotalEur"`
	NetTotal   string   `json:"netTotalEur"`
}

type IncomeResponse struct {
	Scope         string            `json:"scope"`
	MethodVersion string            `json:"methodVersion"`
	Years         []DividendYearRow `json:"years"`
}

type CreditCollateralItem struct {
	InstrumentID       string `json:"instrumentId"`
	Name               string `json:"name"`
	AccountName        string `json:"accountName"`
	MarketValueEUR     string `json:"marketValueEur"`
	LendingRatioPct    string `json:"lendingRatioPct"`
	CollateralValueEUR string `json:"collateralValueEur"`
}

type ExcludedCollateralItem struct {
	Name        string `json:"name"`
	AccountName string `json:"accountName"`
	ValueEUR    string `json:"valueEur"`
	Reason      string `json:"reason"`
}

type CreditDetailResponse struct {
	Scope             string                   `json:"scope"`
	AsOf              string                   `json:"asOf"`
	Summary           CreditSummary            `json:"summary"`
	EligiblePositions []CreditCollateralItem   `json:"eligiblePositions"`
	ExcludedAssets    []ExcludedCollateralItem `json:"excludedAssets"`
}

type Engine struct {
	store      *db.Store
	accounts   *account.Service
	ledger     *ledger.Service
	costbasis  *costbasis.Service
	marketdata *marketdata.Service
	timezone   string
	clock      func() time.Time
}

func NewEngine(store *db.Store, accounts *account.Service, ledgerSvc *ledger.Service, cbSvc *costbasis.Service, mdSvc *marketdata.Service) *Engine {
	return &Engine{
		store:      store,
		accounts:   accounts,
		ledger:     ledgerSvc,
		costbasis:  cbSvc,
		marketdata: mdSvc,
		timezone:   "Europe/Vienna",
		clock:      time.Now,
	}
}

type scopeFilter struct {
	key        string
	scopeHash  string
	label      string
	subtitle   string
	accounts   []account.Account
	accountSet map[string]account.Account
}

func (e *Engine) defaultToday() string {
	nowFn := e.clock
	if nowFn == nil {
		nowFn = time.Now
	}
	return domain.TodayInTimezone(nowFn(), e.timezone)
}

func listAccountsTx(ctx context.Context, q marketdata.Queryable) ([]account.Account, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT id, name, provider, account_type, external_id, currency, collateral_eligible, opened_on, archived, version, created_at, updated_at
		FROM accounts
		ORDER BY created_at ASC, id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []account.Account
	for rows.Next() {
		var a account.Account
		var prov, acctType string
		var eligible, archived int
		if err := rows.Scan(&a.ID, &a.Name, &prov, &acctType, &a.ExternalID, &a.Currency, &eligible, &a.OpenedOn, &archived, &a.Version, &a.CreatedAt, &a.UpdatedAt); err != nil {
			return nil, err
		}
		a.Provider = account.Provider(prov)
		a.AccountType = account.AccountType(acctType)
		a.CollateralEligible = eligible == 1
		a.Archived = archived == 1
		out = append(out, a)
	}
	return out, rows.Err()
}

func listInstrumentsTx(ctx context.Context, q marketdata.Queryable) ([]account.Instrument, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT id, name, asset_class, isin, wkn, crypto_network, crypto_asset_id, quantity_scale, created_at
		FROM instruments ORDER BY created_at ASC, id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []account.Instrument
	for rows.Next() {
		var i account.Instrument
		if err := rows.Scan(&i.ID, &i.Name, &i.AssetClass, &i.ISIN, &i.WKN, &i.CryptoNetwork, &i.CryptoAssetID, &i.QuantityScale, &i.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

func resolveScopeTx(ctx context.Context, q marketdata.Queryable, rawScope string) (scopeFilter, error) {
	sc := strings.ToLower(strings.TrimSpace(rawScope))
	if sc == "" {
		sc = "all"
	}
	allAccts, err := listAccountsTx(ctx, q)
	if err != nil {
		return scopeFilter{}, err
	}
	sf := scopeFilter{
		key:        sc,
		accountSet: map[string]account.Account{},
	}
	switch sc {
	case "all":
		sf.label = "Gesamtvermögen"
		sf.subtitle = "Flatex AT + Coinbase konsolidiert"
		sf.accounts = allAccts
	case "flatex":
		sf.label = "Flatex AT"
		sf.subtitle = "Wertpapierdepot, Cash & Kreditrahmen"
		for _, a := range allAccts {
			if a.Provider == account.ProviderFlatex {
				sf.accounts = append(sf.accounts, a)
			}
		}
	case "coinbase":
		sf.label = "Coinbase"
		sf.subtitle = "Krypto-Bestände & EUR-Cash (keine Flatex-Sicherheit)"
		for _, a := range allAccts {
			if a.Provider == account.ProviderCoinbase {
				sf.accounts = append(sf.accounts, a)
			}
		}
	default:
		if strings.HasPrefix(sc, "view:") {
			viewID := strings.TrimSpace(rawScope)[5:]
			var svName string
			if err := q.QueryRowContext(ctx, `SELECT name FROM saved_views WHERE id = ?`, viewID).Scan(&svName); err != nil {
				if err == sql.ErrNoRows {
					return scopeFilter{}, domain.NotFoundError("VIEW_NOT_FOUND", "saved portfolio view not found")
				}
				return scopeFilter{}, err
			}
			vRows, err := q.QueryContext(ctx, `SELECT account_id FROM saved_view_accounts WHERE view_id = ? ORDER BY account_id ASC`, viewID)
			if err != nil {
				return scopeFilter{}, err
			}
			var svAcctIDs []string
			for vRows.Next() {
				var aid string
				if err := vRows.Scan(&aid); err != nil {
					vRows.Close()
					return scopeFilter{}, err
				}
				svAcctIDs = append(svAcctIDs, aid)
			}
			vRows.Close()
			if err := vRows.Err(); err != nil {
				return scopeFilter{}, err
			}

			sf.key = "view:" + viewID
			sf.label = svName
			acctByID := make(map[string]account.Account, len(allAccts))
			for _, a := range allAccts {
				acctByID[a.ID] = a
			}
			seen := map[string]bool{}
			for _, aid := range svAcctIDs {
				if seen[aid] {
					continue
				}
				if a, ok := acctByID[aid]; ok {
					seen[aid] = true
					sf.accounts = append(sf.accounts, a)
				}
			}
			sf.subtitle = fmt.Sprintf("%d Konten · Benutzerdefinierte Ansicht", len(sf.accounts))
		} else {
			return scopeFilter{}, domain.ValidationError("INVALID_SCOPE", "scope must be all, flatex, coinbase, or view:<id>")
		}
	}
	ids := make([]string, 0, len(sf.accounts))
	for _, a := range sf.accounts {
		sf.accountSet[a.ID] = a
		ids = append(ids, a.ID)
	}
	sort.Strings(ids)
	sf.scopeHash = domain.SHA256Hex([]byte(sf.key + "|" + strings.Join(ids, ",")))[:12]
	return sf, nil
}

// formatDisplayPrice preserves up to 8 decimal places for sub-unit crypto/penny prices
// while keeping standard >= 1.00 prices formatted cleanly to 2 decimal places.
func formatDisplayPrice(d money.Decimal) string {
	s2, err := d.FormatAmount2()
	if err != nil {
		return d.CanonicalString()
	}
	q2, err := d.Quantize(money.ScaleSettlement)
	if err == nil && d.Equal(q2) {
		return s2
	}
	// If value is < 1.00 and rounding to 2 decimals alters it (e.g. 0.00020000 -> 0.00), preserve exact price precision (up to 8 decimals).
	if d.Abs().Compare(money.MustParse("1")) < 0 {
		s8, err := d.FormatPrice8()
		if err == nil {
			trimmed := strings.TrimRight(s8, "0")
			if dot := strings.IndexByte(trimmed, '.'); dot >= 0 {
				for len(trimmed)-dot-1 < 2 {
					trimmed += "0"
				}
			}
			return trimmed
		}
	}
	return s2
}

// formatPositionQuantity formats position quantities without ever losing 12-decimal crypto precision (K15):
// when qty fits exactly in displayScale (8 for crypto, or inst.QuantityScale), it formats cleanly to displayScale;
// when qty carries non-zero digits beyond displayScale (e.g. 0.123456789012 ETH), it preserves full 12-decimal precision.
func formatPositionQuantity(qty money.Decimal, quantityScale int) string {
	displayScale := int32(quantityScale)
	if displayScale > 8 {
		displayScale = 8
	}
	if q, err := qty.Quantize(displayScale); err == nil && qty.Equal(q) {
		if s, err := qty.FixedString(displayScale); err == nil {
			return s
		}
	}
	if s12, err := qty.FormatQuantity12(); err == nil {
		return s12
	}
	return qty.CanonicalString()
}

// EvaluatePositions evaluates all open and closed positions in scope as of asOfDate using exact apd/v3 arithmetic,
// a single consistent read transaction, historical as-of FIFO (K01), EUR FX resolution (K18/K19),
// event-attributed net dividends (K45), and revision-guarded snapshot publication (K11/R9).
func (e *Engine) EvaluatePositions(ctx context.Context, rawScope, asOfDate string) ([]ValuedPosition, SummaryResponse, error) {
	return e.EvaluatePositionsWithFacility(ctx, rawScope, asOfDate, "")
}

// EvaluatePositionsWithFacility behaves like EvaluatePositions with an optional explicit Flatex facilityId
// for unambiguous credit summary selection when multiple Flatex credit facilities exist (N-06).
func (e *Engine) EvaluatePositionsWithFacility(ctx context.Context, rawScope, asOfDate, facilityID string) ([]ValuedPosition, SummaryResponse, error) {
	facilityID = strings.TrimSpace(facilityID)
	if strings.TrimSpace(asOfDate) == "" {
		asOfDate = e.defaultToday()
	} else {
		t, err := domain.ParseISODate(asOfDate)
		if err != nil {
			return nil, SummaryResponse{}, err
		}
		asOfDate = t.Format("2006-01-02")
	}

	const maxAttempts = 2
	for attempt := 0; attempt < maxAttempts; attempt++ {
		var (
			inputRev      int64
			scopeHash     string
			cacheScopeKey string
			cacheHit      bool
			valued        []ValuedPosition
			summary       SummaryResponse
		)

		err := e.store.WithReadTx(ctx, func(ctx context.Context, rtx *sql.Tx) error {
			var err error
			inputRev, err = db.InputRevisionTx(ctx, rtx)
			if err != nil {
				return err
			}
			sf, err := resolveScopeTx(ctx, rtx, rawScope)
			if err != nil {
				return err
			}
			scopeHash = sf.scopeHash
			cacheScopeKey = sf.key
			if facilityID != "" {
				cacheScopeKey = sf.key + "|facility:" + facilityID
				scopeHash = domain.SHA256Hex([]byte(sf.scopeHash + "|facility:" + facilityID))[:12]
			}
			revKey := fmt.Sprintf("%d:%s", inputRev, scopeHash)

			// Fast path: return valid cached snapshot ONLY if both input_revision and scopeHash+facility match (K11/N-06).
			if cachedPos, cachedSum, ok := loadSnapshotTx(ctx, rtx, cacheScopeKey, asOfDate, revKey); ok {
				valued, summary, cacheHit = cachedPos, cachedSum, true
				return nil
			}

			valued, summary, err = e.computePositionsInReadTx(ctx, rtx, sf, asOfDate, inputRev, facilityID)
			return err
		})
		if err != nil {
			return nil, SummaryResponse{}, err
		}
		if cacheHit {
			return valued, summary, nil
		}

		// K11 / R9: Publish ONLY if input_revision is still identical inside the writer transaction!
		revKey := fmt.Sprintf("%d:%s", inputRev, scopeHash)
		published, pubErr := e.publishSnapshotIfCurrent(ctx, inputRev, cacheScopeKey, revKey, valued, summary)
		if pubErr != nil {
			slog.Warn("valuation snapshot cache publish failed", "errorType", fmt.Sprintf("%T", pubErr))
			return valued, summary, nil
		}
		if published || attempt == maxAttempts-1 {
			return valued, summary, nil
		}
		// input_revision advanced while we were reading -> retry once to return and cache the fresh state!
	}
	return nil, SummaryResponse{}, domain.ValidationError("VALUATION_RETRY_EXHAUSTED", "concurrent state changed during valuation")
}

func (e *Engine) computePositionsInReadTx(ctx context.Context, rtx *sql.Tx, sf scopeFilter, asOfDate string, inputRev int64, facilityID string) ([]ValuedPosition, SummaryResponse, error) {
	instruments, err := listInstrumentsTx(ctx, rtx)
	if err != nil {
		return nil, SummaryResponse{}, err
	}
	instByID := make(map[string]account.Instrument, len(instruments))
	for _, inst := range instruments {
		instByID[inst.ID] = inst
	}

	// K01 / R1 / R1b: Historical FIFO strictly up to asOfDate inside the SAME read transaction!
	cbAsOf, err := costbasis.ComputeAsOfTx(ctx, rtx, asOfDate)
	if err != nil {
		return nil, SummaryResponse{}, err
	}

	// Query all ledger legs up to asOfDate on rtx and read fully into slice before issuing any FX/quote queries on rtx!
	rows, err := rtx.QueryContext(ctx, `
		SELECT e.id, e.event_type, e.trade_date, e.status, e.transfer_group_id,
		       l.account_id, l.instrument_id, l.leg_role, l.quantity, l.amount, l.currency
		FROM ledger_legs l
		JOIN ledger_events e ON e.id = l.event_id
		WHERE e.trade_date <= ?
		ORDER BY e.trade_date ASC, e.created_at ASC, e.id ASC, l.id ASC
	`, asOfDate)
	if err != nil {
		return nil, SummaryResponse{}, err
	}

	type legRec struct {
		evID      string
		evType    ledger.EventType
		tradeDate string
		status    string
		groupID   string
		acctID    string
		instID    string
		legRole   ledger.LegRole
		qtyStr    string
		amt       money.Decimal
		ccy       string
	}
	var allLegs []legRec
	for rows.Next() {
		var r legRec
		var evTypeStr, legRoleStr, amtStr string
		var groupID, instID, qtyStr sql.NullString
		if err := rows.Scan(&r.evID, &evTypeStr, &r.tradeDate, &r.status, &groupID, &r.acctID, &instID, &legRoleStr, &qtyStr, &amtStr, &r.ccy); err != nil {
			rows.Close()
			return nil, SummaryResponse{}, err
		}
		amt, err := money.Parse(amtStr)
		if err != nil {
			rows.Close()
			return nil, SummaryResponse{}, err
		}
		r.evType = ledger.EventType(evTypeStr)
		r.legRole = ledger.LegRole(legRoleStr)
		r.amt = amt
		if groupID.Valid {
			r.groupID = groupID.String
		}
		if instID.Valid {
			r.instID = instID.String
		}
		if qtyStr.Valid {
			r.qtyStr = qtyStr.String
		}
		allLegs = append(allLegs, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, SummaryResponse{}, err
	}
	rows.Close()

	// Helper converting foreign amounts on a given date via historical FX inside rtx (cached per date+ccy in local map).
	type fxCacheKey struct{ ccy, date string }
	type fxCacheVal struct {
		rate money.Decimal
		conv money.FXConvention
		age  int
		ok   bool
	}
	fxMemo := map[fxCacheKey]fxCacheVal{}
	getFX := func(ccy, dt string) (fxCacheVal, error) {
		if ccy == "EUR" {
			return fxCacheVal{rate: money.MustParse("1"), conv: money.FXQuotePerEUR, age: 0, ok: true}, nil
		}
		k := fxCacheKey{ccy, dt}
		if v, ok := fxMemo[k]; ok {
			return v, nil
		}
		r, conv, _, _, age, ok, err := marketdata.ResolveFXTx(ctx, rtx, ccy, dt)
		if err != nil {
			return fxCacheVal{}, err
		}
		v := fxCacheVal{rate: r, conv: conv, age: age, ok: ok}
		fxMemo[k] = v
		return v, nil
	}

	type posKey = costbasis.PositionKey
	qtyByPos := map[posKey]money.Decimal{}
	divByPos := map[posKey]money.Decimal{}
	cashByAcctCcy := map[string]map[string]money.Decimal{}
	feesTotal := money.Zero()
	taxesTotal := money.Zero()
	divNetTotal := money.Zero()
	missingCount := 0
	staleCount := 0

	type cashEventRow struct {
		evType    ledger.EventType
		tradeDate string
		groupID   string
		acctID    string
		amount    money.Decimal
		currency  string
	}
	var cashEvents []cashEventRow
	transferGroups := map[string]map[string]struct{}{}

	// Group active (POSTED) DIVIDEND events for K45 per-position net dividend attribution!
	type divEventAcc struct {
		tradeDate string
		posKey    posKey
		hasPos    bool
		inScope   bool
		hasCash   bool
		cashEUR   money.Decimal
		posEUR    money.Decimal
	}
	divEvents := map[string]*divEventAcc{}

	for _, r := range allLegs {
		if r.groupID != "" && r.legRole == ledger.LegCash {
			if _, ok := transferGroups[r.groupID]; !ok {
				transferGroups[r.groupID] = map[string]struct{}{}
			}
			transferGroups[r.groupID][r.acctID] = struct{}{}
		}

		// Collect event-level DIVIDEND attribution across depot + cash accounts (K45 / R14)
		if r.status == "POSTED" && r.evType == ledger.EventDividend {
			da, ok := divEvents[r.evID]
			if !ok {
				da = &divEventAcc{tradeDate: r.tradeDate, cashEUR: money.Zero(), posEUR: money.Zero()}
				divEvents[r.evID] = da
			}
			if _, acctInScope := sf.accountSet[r.acctID]; acctInScope {
				da.inScope = true
			}
			switch r.legRole {
			case ledger.LegGrossIncome:
				if r.instID != "" {
					da.posKey = posKey{AccountID: r.acctID, InstrumentID: r.instID}
					da.hasPos = true
				}
			case ledger.LegPosition:
				if r.instID != "" {
					da.posKey = posKey{AccountID: r.acctID, InstrumentID: r.instID}
					da.hasPos = true
					amtEUR := r.amt.Abs()
					if r.ccy != "EUR" {
						fv, err := getFX(r.ccy, r.tradeDate)
						if err != nil {
							return nil, SummaryResponse{}, err
						}
						if fv.ok {
							amtEUR, err = money.ConvertToEUR(amtEUR, fv.rate, fv.conv, money.ScaleAmount)
							if err != nil {
								return nil, SummaryResponse{}, err
							}
						}
					}
					da.posEUR, _ = da.posEUR.Add(amtEUR)
				}
			case ledger.LegCash:
				da.hasCash = true
				amtEUR := r.amt
				if r.ccy != "EUR" {
					fv, err := getFX(r.ccy, r.tradeDate)
					if err != nil {
						return nil, SummaryResponse{}, err
					}
					if fv.ok {
						amtEUR, err = money.ConvertToEUR(r.amt, fv.rate, fv.conv, money.ScaleAmount)
						if err != nil {
							return nil, SummaryResponse{}, err
						}
					}
				}
				da.cashEUR, _ = da.cashEUR.Add(amtEUR)
			}
		}

		if _, inScope := sf.accountSet[r.acctID]; !inScope {
			continue
		}

		switch r.legRole {
		case ledger.LegPosition:
			if r.instID != "" && r.qtyStr != "" {
				q, err := money.Parse(r.qtyStr)
				if err != nil {
					return nil, SummaryResponse{}, err
				}
				k := posKey{AccountID: r.acctID, InstrumentID: r.instID}
				cur, ok := qtyByPos[k]
				if !ok {
					cur = money.Zero()
				}
				qtyByPos[k], err = cur.Add(q)
				if err != nil {
					return nil, SummaryResponse{}, err
				}
			}
		case ledger.LegCash:
			if _, ok := cashByAcctCcy[r.acctID]; !ok {
				cashByAcctCcy[r.acctID] = map[string]money.Decimal{}
			}
			cur, ok := cashByAcctCcy[r.acctID][r.ccy]
			if !ok {
				cur = money.Zero()
			}
			cashByAcctCcy[r.acctID][r.ccy], err = cur.Add(r.amt)
			if err != nil {
				return nil, SummaryResponse{}, err
			}
			if r.status == "POSTED" {
				cashEvents = append(cashEvents, cashEventRow{
					evType:    r.evType,
					tradeDate: r.tradeDate,
					groupID:   r.groupID,
					acctID:    r.acctID,
					amount:    r.amt,
					currency:  r.ccy,
				})
			}
		case ledger.LegFee:
			amtEUR := r.amt
			if r.ccy != "EUR" {
				fv, err := getFX(r.ccy, r.tradeDate)
				if err != nil {
					return nil, SummaryResponse{}, err
				}
				if fv.ok {
					amtEUR, err = money.ConvertToEUR(r.amt, fv.rate, fv.conv, money.ScaleAmount)
					if err != nil {
						return nil, SummaryResponse{}, err
					}
				} else {
					continue
				}
			}
			feesTotal, err = feesTotal.Add(amtEUR)
			if err != nil {
				return nil, SummaryResponse{}, err
			}
		case ledger.LegTax:
			amtEUR := r.amt
			if r.ccy != "EUR" {
				fv, err := getFX(r.ccy, r.tradeDate)
				if err != nil {
					return nil, SummaryResponse{}, err
				}
				if fv.ok {
					amtEUR, err = money.ConvertToEUR(r.amt, fv.rate, fv.conv, money.ScaleAmount)
					if err != nil {
						return nil, SummaryResponse{}, err
					}
				} else {
					continue
				}
			}
			taxesTotal, err = taxesTotal.Add(amtEUR)
			if err != nil {
				return nil, SummaryResponse{}, err
			}
		}
	}

	// Finalize K45 event-level net dividends (per position & scope total strictly agree: gross - tax - fee = net!).
	for _, da := range divEvents {
		if !da.inScope {
			continue
		}
		netDiv := da.posEUR
		if da.hasCash {
			netDiv = da.cashEUR
		}
		divNetTotal, err = divNetTotal.Add(netDiv)
		if err != nil {
			return nil, SummaryResponse{}, err
		}
		if da.hasPos {
			if _, ok := sf.accountSet[da.posKey.AccountID]; ok {
				cur, ok := divByPos[da.posKey]
				if !ok {
					cur = money.Zero()
				}
				divByPos[da.posKey], err = cur.Add(netDiv)
				if err != nil {
					return nil, SummaryResponse{}, err
				}
			}
		}
	}

	// Compute net external invested capital in scope (converting foreign-currency flows via historical FX on tradeDate, K18).
	investedEUR := money.Zero()
	for _, ce := range cashEvents {
		isExt := false
		switch ce.evType {
		case ledger.EventDeposit, ledger.EventWithdrawal:
			isExt = true
		case ledger.EventTransfer, ledger.EventTransferIn, ledger.EventTransferOut:
			if ce.groupID == "" || !isInternalTransfer(transferGroups[ce.groupID], sf.accountSet) {
				isExt = true
			}
		}
		if !isExt {
			continue
		}
		amtEUR := ce.amount
		if ce.currency != "EUR" {
			fv, err := getFX(ce.currency, ce.tradeDate)
			if err != nil {
				return nil, SummaryResponse{}, err
			}
			if !fv.ok {
				continue
			}
			amtEUR, err = money.ConvertToEUR(ce.amount, fv.rate, fv.conv, money.ScaleAmount)
			if err != nil {
				return nil, SummaryResponse{}, err
			}
		}
		investedEUR, err = investedEUR.Add(amtEUR)
		if err != nil {
			return nil, SummaryResponse{}, err
		}
	}

	// Evaluate cash and liabilities across accounts in scope with strict K18/K19 FX handling!
	positiveCashEUR := money.Zero()
	liabilitiesEUR := money.Zero()
	for _, acct := range sf.accounts {
		ccyMap := cashByAcctCcy[acct.ID]
		for ccy, bal := range ccyMap {
			if bal.IsZero() {
				continue
			}
			balEUR := bal
			if ccy != "EUR" {
				fv, err := getFX(ccy, asOfDate)
				if err != nil {
					return nil, SummaryResponse{}, err
				}
				if !fv.ok {
					// K18 / R13: Non-zero foreign-currency cash without EUR FX MUST mark valuation incomplete!
					missingCount++
					continue
				}
				if fv.age > 4 {
					staleCount++
				}
				balEUR, err = money.ConvertToEUR(bal, fv.rate, fv.conv, money.ScaleAmount)
				if err != nil {
					return nil, SummaryResponse{}, err
				}
			}
			if acct.AccountType == account.AccountTypeCreditFacility {
				if balEUR.IsNegative() {
					liabilitiesEUR, err = liabilitiesEUR.Add(balEUR.Abs())
					if err != nil {
						return nil, SummaryResponse{}, err
					}
				}
			} else {
				if balEUR.IsPositive() {
					positiveCashEUR, err = positiveCashEUR.Add(balEUR)
					if err != nil {
						return nil, SummaryResponse{}, err
					}
				} else if balEUR.IsNegative() {
					liabilitiesEUR, err = liabilitiesEUR.Add(balEUR.Abs())
					if err != nil {
						return nil, SummaryResponse{}, err
					}
				}
			}
		}
	}

	// Build valued positions list using historical asOf FIFO state (K01).
	assetsEUR := money.Zero()
	unrealizedTotalEUR := money.Zero()
	costBasisValuedEUR := money.Zero()
	realizedTotalEUR := money.Zero()

	var valued []ValuedPosition
	var mvByIdx []*money.Decimal

	for k, qty := range qtyByPos {
		acct := sf.accountSet[k.AccountID]
		inst, ok := instByID[k.InstrumentID]
		if !ok {
			continue
		}
		cb := cbAsOf[k]
		costBasisDec := cb.CostBasisEUR
		realizedDec := cb.RealizedPnLEUR
		realizedTotalEUR, _ = realizedTotalEUR.Add(realizedDec)

		posStatus := "OPEN"
		if qty.IsZero() {
			posStatus = "CLOSED"
		}

		qResolved, err := marketdata.ResolveEURPriceTx(ctx, rtx, inst.ID, string(inst.AssetClass), asOfDate)
		if err != nil {
			return nil, SummaryResponse{}, err
		}

		var priceEURStr, priceOrigStr, mvStr, unrealEURStr, unrealPctStr *string
		var mvDecPtr *money.Decimal

		if qResolved.PriceOriginal != nil {
			s := formatDisplayPrice(*qResolved.PriceOriginal)
			priceOrigStr = &s
		}
		if qResolved.PriceEUR != nil {
			s := formatDisplayPrice(*qResolved.PriceEUR)
			priceEURStr = &s
		}

		if posStatus == "OPEN" {
			if qResolved.Quality == marketdata.QualityMissing || qResolved.PriceEUR == nil {
				missingCount++
			} else {
				if qResolved.Quality == marketdata.QualityStale {
					staleCount++
				}
				mv, err := qty.Mul(*qResolved.PriceEUR)
				if err != nil {
					return nil, SummaryResponse{}, err
				}
				mv, err = mv.Quantize(money.ScaleSettlement)
				if err != nil {
					return nil, SummaryResponse{}, err
				}
				mvCopy := mv
				mvDecPtr = &mvCopy
				s, _ := mv.FormatAmount2()
				mvStr = &s
				assetsEUR, _ = assetsEUR.Add(mv)

				pnl, _ := mv.Sub(costBasisDec)
				pnl, _ = pnl.Quantize(money.ScaleSettlement)
				pStr, _ := pnl.FormatAmount2()
				unrealEURStr = &pStr
				unrealizedTotalEUR, _ = unrealizedTotalEUR.Add(pnl)
				costBasisValuedEUR, _ = costBasisValuedEUR.Add(costBasisDec)

				if costBasisDec.IsPositive() {
					pct, _ := pnl.Div(costBasisDec)
					pct, _ = pct.Mul(money.MustParse("100"))
					ps, _ := pct.FormatAmount2()
					unrealPctStr = &ps
				}
			}
		} else {
			zeroStr := "0.00"
			mvStr = &zeroStr
			unrealEURStr = &zeroStr
			unrealPctStr = &zeroStr
		}

		qtyStr := formatPositionQuantity(qty, inst.QuantityScale)
		cbStr, _ := costBasisDec.FormatAmount2()
		avgStr := "0.00"
		if qty.IsPositive() {
			avg, _ := costBasisDec.Div(qty)
			avgStr = formatDisplayPrice(avg)
		}
		realStr, _ := realizedDec.FormatAmount2()
		divStr := "0.00"
		if d, ok := divByPos[k]; ok {
			divStr, _ = d.FormatAmount2()
		}

		var cryptoID *string
		if inst.CryptoNetwork != nil && inst.CryptoAssetID != nil {
			cid := strings.ToLower(*inst.CryptoNetwork) + ":" + *inst.CryptoAssetID
			cryptoID = &cid
		}

		lendingRatio := "0.00"
		isCollat := acct.Provider == account.ProviderFlatex && acct.CollateralEligible && inst.AssetClass != account.AssetClassCrypto && posStatus == "OPEN" && qResolved.Quality != marketdata.QualityMissing
		if isCollat {
			if fDec, ok := resolveLendingFactorValTx(ctx, rtx, inst.ID, qResolved.Venue, asOfDate); ok {
				pctDec, _ := fDec.Mul(money.MustParse("100"))
				lendingRatio, _ = pctDec.FormatAmount2()
			}
		}

		srcLabel := qResolved.Source
		if qResolved.Venue != "" && qResolved.Source != "" {
			srcLabel = qResolved.Venue + " · " + qResolved.Source
		}
		if qResolved.FXRate != nil && qResolved.FXSource != "" {
			fxShort, _ := qResolved.FXRate.FixedString(4)
			srcLabel = fmt.Sprintf("%s + %s %s", srcLabel, qResolved.FXSource, fxShort)
		}
		if srcLabel == "" {
			srcLabel = "Kein aktueller Kurs (Lücke)"
		}

		ticker := deriveShortTicker(inst)
		scopeStr := strings.ToLower(string(acct.Provider))

		valued = append(valued, ValuedPosition{
			InstrumentID:       inst.ID,
			Name:               inst.Name,
			ShortTicker:        ticker,
			ISIN:               inst.ISIN,
			CryptoID:           cryptoID,
			AccountID:          acct.ID,
			AccountName:        acct.Name,
			Provider:           acct.Provider,
			Scope:              scopeStr,
			AssetClass:         displayAssetClass(inst.AssetClass),
			Status:             posStatus,
			Quantity:           qtyStr,
			QuantityScale:      inst.QuantityScale,
			PriceEUR:           priceEURStr,
			PriceOriginal:      priceOrigStr,
			PriceCurrency:      defaultCurrency(qResolved.Currency),
			Venue:              qResolved.Venue,
			QuoteSource:        srcLabel,
			QuoteDate:          qResolved.QuoteDate,
			QuoteObservedAt:    qResolved.ObservedAt,
			QuoteQuality:       qResolved.Quality,
			QuoteReasonCode:    qResolved.ReasonCode,
			MarketValueEUR:     mvStr,
			CostBasisEUR:       cbStr,
			AverageUnitCostEUR: avgStr,
			UnrealizedPnLEUR:   unrealEURStr,
			UnrealizedPnLPct:   unrealPctStr,
			RealizedPnLEUR:     realStr,
			DividendsNetEUR:    divStr,
			CollateralEligible: isCollat,
			LendingRatioPct:    lendingRatio,
		})
		mvByIdx = append(mvByIdx, mvDecPtr)
	}

	grossEUR, _ := assetsEUR.Add(positiveCashEUR)
	netEUR, _ := grossEUR.Sub(liabilitiesEUR)

	for i := range valued {
		if mvByIdx[i] != nil && grossEUR.IsPositive() {
			w, _ := mvByIdx[i].Div(grossEUR)
			w, _ = w.Mul(money.MustParse("100"))
			ws, _ := w.FormatAmount2()
			valued[i].WeightPct = &ws
		}
	}

	sort.SliceStable(valued, func(i, j int) bool {
		vi, vj := valued[i].MarketValueEUR, valued[j].MarketValueEUR
		if vi == nil && vj == nil {
			return valued[i].Name < valued[j].Name
		}
		if vi == nil {
			return false
		}
		if vj == nil {
			return true
		}
		di, _ := money.Parse(*vi)
		dj, _ := money.Parse(*vj)
		cmp := di.Compare(dj)
		if cmp != 0 {
			return cmp > 0
		}
		return valued[i].Name < valued[j].Name
	})

	creditSummary, err := computeCreditSummaryTx(ctx, rtx, sf, asOfDate, facilityID)
	if err != nil {
		return nil, SummaryResponse{}, err
	}

	valStatus := "COMPLETE"
	if missingCount > 0 {
		if assetsEUR.IsZero() && positiveCashEUR.IsZero() && liabilitiesEUR.IsZero() {
			valStatus = "MISSING"
		} else {
			valStatus = "PARTIAL"
		}
	}

	var unrealPctTotal *string
	if costBasisValuedEUR.IsPositive() {
		p, _ := unrealizedTotalEUR.Div(costBasisValuedEUR)
		p, _ = p.Mul(money.MustParse("100"))
		ps, _ := p.FormatAmount2()
		unrealPctTotal = &ps
	}

	acctNames := make([]string, 0, len(sf.accounts))
	for _, a := range sf.accounts {
		acctNames = append(acctNames, a.Name)
	}

	assetsStr, _ := assetsEUR.FormatAmount2()
	cashStr, _ := positiveCashEUR.FormatAmount2()
	grossStr, _ := grossEUR.FormatAmount2()
	liabStr, _ := liabilitiesEUR.FormatAmount2()
	netStr, _ := netEUR.FormatAmount2()
	invStr, _ := investedEUR.FormatAmount2()
	unrealStr, _ := unrealizedTotalEUR.FormatAmount2()
	realStr, _ := realizedTotalEUR.FormatAmount2()
	divStr, _ := divNetTotal.FormatAmount2()
	feeStr, _ := feesTotal.FormatAmount2()
	taxStr, _ := taxesTotal.FormatAmount2()

	// K11: Revision embeds persistent monotonic input_revision + scopeHash + exact composition digest!
	revHash := domain.SHA256Hex([]byte(fmt.Sprintf("%d|%s|%s|%s|%s|%s|%d|%d|%s|%s",
		inputRev, sf.scopeHash, asOfDate, assetsStr, cashStr, netStr, missingCount, staleCount, facilityID, creditSummary.CreditStatus)))[:10]

	summary := SummaryResponse{
		Scope:             sf.key,
		Label:             sf.label,
		Subtitle:          sf.subtitle,
		Accounts:          acctNames,
		AsOf:              asOfDate,
		MethodVersion:     MethodVersion,
		ValuationRevision: fmt.Sprintf("rev-%d-%s", inputRev, revHash),
		Status:            valStatus,
		MissingCount:      missingCount,
		StaleCount:        staleCount,
		AssetsEUR:         assetsStr,
		CashEUR:           cashStr,
		GrossEUR:          grossStr,
		LiabilitiesEUR:    liabStr,
		NetEUR:            netStr,
		InvestedEUR:       invStr,
		UnrealizedPnLEUR:  unrealStr,
		UnrealizedPnLPct:  unrealPctTotal,
		RealizedPnLEUR:    realStr,
		DividendsNetEUR:   divStr,
		FeesEUR:           feeStr,
		TaxesEUR:          taxStr,
		Credit:            creditSummary,
	}

	return valued, summary, nil
}

type snapshotPayload struct {
	Positions []ValuedPosition `json:"positions"`
	Summary   SummaryResponse  `json:"summary"`
}

func loadSnapshotTx(ctx context.Context, q marketdata.Queryable, scopeKey, asOfDate, expectedRevKey string) ([]ValuedPosition, SummaryResponse, bool) {
	var raw string
	err := q.QueryRowContext(ctx, `
		SELECT payload_json FROM valuation_snapshots
		WHERE scope_key = ? AND as_of_date = ? AND method_version = ? AND input_revision = ? AND valid = 1
		LIMIT 1
	`, scopeKey, asOfDate, MethodVersion, expectedRevKey).Scan(&raw)
	if err != nil || raw == "" {
		return nil, SummaryResponse{}, false
	}
	var snap snapshotPayload
	if err := json.Unmarshal([]byte(raw), &snap); err != nil || snap.Summary.AsOf == "" {
		return nil, SummaryResponse{}, false
	}
	return snap.Positions, snap.Summary, true
}

// publishSnapshotIfCurrent atomically checks persistent input_revision inside WithWriteTx BEFORE writing (K11/R9).
// If any concurrent commit advanced input_revision, publication is aborted cleanly and false is returned!
func (e *Engine) publishSnapshotIfCurrent(ctx context.Context, readRev int64, cacheScopeKey, revKey string, positions []ValuedPosition, s SummaryResponse) (bool, error) {
	payload, err := json.Marshal(snapshotPayload{Positions: positions, Summary: s})
	if err != nil {
		return false, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	published := false
	err = e.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		latestRev, err := db.InputRevisionTx(ctx, tx)
		if err != nil {
			return err
		}
		if latestRev != readRev {
			// Concurrent mutation occurred after our read transaction began -> NEVER publish stale snapshot!
			published = false
			return nil
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE valuation_snapshots SET valid = 0
			WHERE scope_key = ? AND as_of_date = ? AND method_version = ? AND valid = 1
		`, cacheScopeKey, s.AsOf, s.MethodVersion); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO valuation_snapshots (
				id, scope_key, as_of_date, method_version, input_revision,
				status, missing_count, stale_count,
				assets_eur, cash_eur, gross_eur, liabilities_eur, net_eur,
				payload_json, valid, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?)
		`, uuid.NewString(), cacheScopeKey, s.AsOf, s.MethodVersion, revKey,
			s.Status, s.MissingCount, s.StaleCount,
			s.AssetsEUR, s.CashEUR, s.GrossEUR, s.LiabilitiesEUR, s.NetEUR,
			string(payload), now); err != nil {
			return err
		}
		// Keep cache storage bounded: prune old invalid snapshots beyond 250 entries.
		_, _ = tx.ExecContext(ctx, `
			DELETE FROM valuation_snapshots
			WHERE valid = 0 AND id NOT IN (
				SELECT id FROM valuation_snapshots ORDER BY created_at DESC LIMIT 250
			)
		`)
		published = true
		return nil
	})
	return published, err
}

// GetValidSnapshotCount returns how many valid cached snapshots exist on or after minDate (used in invalidation tests).
func (e *Engine) GetValidSnapshotCount(ctx context.Context, minDate string) (int, error) {
	var count int
	err := e.store.ReadDB().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM valuation_snapshots WHERE valid = 1 AND as_of_date >= ?
	`, minDate).Scan(&count)
	return count, err
}

func computeCreditSummaryTx(ctx context.Context, q marketdata.Queryable, sf scopeFilter, asOfDate, facilityID string) (CreditSummary, error) {
	zero := CreditSummary{
		PreviewOnly:           true,
		RuleVersion:           "SYNTHETIC_M2_PREVIEW",
		CreditIncluded:        false,
		CreditStatus:          "OUT_OF_SCOPE",
		CreditLimitEUR:        "0.00",
		CreditUsedEUR:         "0.00",
		EligibleCollateralEUR: "0.00",
		AvailableCoverageEUR:  "0.00",
		CreditHeadroomEUR:     "0.00",
		CreditUtilizationPct:  "0.00",
	}
	if sf.key == "coinbase" {
		return zero, nil
	}

	type facRow struct {
		id, creditAcctID, limitStr, ruleVer, contractCurrency string
	}
	var (
		rows *sql.Rows
		err  error
	)
	if facilityID != "" {
		rows, err = q.QueryContext(ctx, `
			SELECT id, credit_account_id, credit_limit, rule_version, contract_currency
			FROM credit_facilities WHERE id = ? AND provider = 'FLATEX'
		`, facilityID)
	} else {
		rows, err = q.QueryContext(ctx, `
			SELECT id, credit_account_id, credit_limit, rule_version, contract_currency
			FROM credit_facilities WHERE provider = 'FLATEX' ORDER BY created_at ASC, id ASC
		`)
	}
	if err != nil {
		return zero, err
	}
	var facs []facRow
	for rows.Next() {
		var f facRow
		if err := rows.Scan(&f.id, &f.creditAcctID, &f.limitStr, &f.ruleVer, &f.contractCurrency); err != nil {
			_ = rows.Close()
			return zero, err
		}
		facs = append(facs, f)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return zero, err
	}
	_ = rows.Close()

	if facilityID != "" && len(facs) == 0 {
		return zero, domain.NotFoundError("CREDIT_FACILITY_NOT_FOUND", "specified Flatex credit facility not found")
	}
	if len(facs) == 0 {
		zero.CreditStatus = "NO_FACILITY"
		return zero, nil
	}

	// For saved views (view:<id>), filter strictly to facilities whose credit account is inside the view scope.
	if strings.HasPrefix(sf.key, "view:") {
		var inView []facRow
		for _, f := range facs {
			if _, ok := sf.accountSet[f.creditAcctID]; ok {
				inView = append(inView, f)
			}
		}
		if len(inView) == 0 {
			zero.CreditStatus = "OUT_OF_SCOPE"
			return zero, nil
		}
		facs = inView
	}

	// N-06: NEVER silently pick the first facility when multiple Flatex facilities match!
	if len(facs) > 1 {
		zero.CreditStatus = "AMBIGUOUS_CREDIT_FACILITY"
		zero.AmbiguousFacility = true
		zero.FacilityCount = len(facs)
		return zero, nil
	}

	selected := facs[0]
	if strings.ToUpper(strings.TrimSpace(selected.contractCurrency)) != "EUR" {
		return zero, domain.ValidationError("UNSUPPORTED_CONTRACT_CURRENCY",
			fmt.Sprintf("credit facility contract currency %s is not supported (EUR only)", selected.contractCurrency))
	}
	facID, creditAcctID, limitStr, ruleVer := selected.id, selected.creditAcctID, selected.limitStr, selected.ruleVer

	limitDec, _ := money.Parse(limitStr)

	usedDec := money.Zero()
	cRows, err := q.QueryContext(ctx, `
		SELECT l.amount FROM ledger_legs l
		JOIN ledger_events e ON e.id = l.event_id
		WHERE l.account_id = ? AND l.leg_role = 'CASH' AND l.currency = 'EUR' AND e.trade_date <= ?
	`, creditAcctID, asOfDate)
	if err != nil {
		return zero, err
	}
	for cRows.Next() {
		var a string
		if err := cRows.Scan(&a); err != nil {
			cRows.Close()
			return zero, err
		}
		d, _ := money.Parse(a)
		usedDec, _ = usedDec.Add(d)
	}
	cRows.Close()
	if err := cRows.Err(); err != nil {
		return zero, err
	}
	if usedDec.IsNegative() {
		usedDec = usedDec.Abs()
	} else {
		usedDec = money.Zero()
	}

	colRows, err := q.QueryContext(ctx, `
		SELECT l.instrument_id, i.asset_class, l.quantity
		FROM credit_facility_collateral_accounts cfa
		JOIN accounts a ON a.id = cfa.account_id
		JOIN ledger_legs l ON l.account_id = cfa.account_id
		JOIN ledger_events e ON e.id = l.event_id
		JOIN instruments i ON i.id = l.instrument_id
		WHERE cfa.facility_id = ?
		  AND a.provider = 'FLATEX'
		  AND a.collateral_eligible = 1
		  AND a.account_type IN ('DEPOT', 'CASH')
		  AND l.leg_role = 'POSITION'
		  AND e.trade_date <= ?
	`, facID, asOfDate)
	if err != nil {
		return zero, err
	}
	qtyByInst := map[string]money.Decimal{}
	clsByInst := map[string]string{}
	for colRows.Next() {
		var iid, cls, qStr string
		if err := colRows.Scan(&iid, &cls, &qStr); err != nil {
			colRows.Close()
			return zero, err
		}
		qd, _ := money.Parse(qStr)
		cur, ok := qtyByInst[iid]
		if !ok {
			cur = money.Zero()
		}
		qtyByInst[iid], _ = cur.Add(qd)
		clsByInst[iid] = cls
	}
	colRows.Close()
	if err := colRows.Err(); err != nil {
		return zero, err
	}

	// K12 / R10: NEVER use a fallback lending factor (e.g. 60%) when lending rules are absent!
	// Missing lending factors conservatively contribute 0.00 EUR collateral.
	eligibleCollat := money.Zero()
	missingFactors := 0
	for iid, qty := range qtyByInst {
		if !qty.IsPositive() {
			continue
		}
		if strings.EqualFold(clsByInst[iid], string(account.AssetClassCrypto)) {
			continue
		}
		rq, err := marketdata.ResolveEURPriceTx(ctx, q, iid, clsByInst[iid], asOfDate)
		if err != nil || rq.PriceEUR == nil || rq.Quality == marketdata.QualityMissing {
			continue
		}
		mv, _ := qty.Mul(*rq.PriceEUR)
		mv, _ = mv.Quantize(money.ScaleSettlement)

		ratio, found := resolveLendingFactorValTx(ctx, q, iid, rq.Venue, asOfDate)
		if !found {
			missingFactors++
			continue
		}
		lv, _ := mv.Mul(ratio)
		lv, _ = lv.Quantize(money.ScaleSettlement)
		eligibleCollat, _ = eligibleCollat.Add(lv)
	}
	eligibleCollat, _ = eligibleCollat.Quantize(money.ScaleSettlement)

	availCov := limitDec
	if eligibleCollat.Compare(availCov) < 0 {
		availCov = eligibleCollat
	}
	openRes := money.Zero()
	otherRestr := money.Zero()
	hasReported := false
	var openResStr, otherRestrStr string
	if err := q.QueryRowContext(ctx, `
		SELECT open_orders_reserved_eur, other_restrictions_eur
		FROM credit_facility_external_snapshots
		WHERE facility_id = ? AND as_of <= ?
		ORDER BY as_of DESC, created_at DESC LIMIT 1
	`, facID, asOfDate).Scan(&openResStr, &otherRestrStr); err == nil {
		openRes, _ = money.Parse(openResStr)
		otherRestr, _ = money.Parse(otherRestrStr)
		hasReported = true
	}

	totRestr, _ := openRes.Add(otherRestr)
	obligation, _ := usedDec.Add(totRestr)
	headroom, _ := availCov.Sub(obligation)

	computeUtil := func(num, den money.Decimal) string {
		if !den.IsPositive() {
			if num.IsPositive() {
				return "100.00"
			}
			return "0.00"
		}
		u, _ := num.Div(den)
		u, _ = u.Mul(money.MustParse("100"))
		s, _ := u.FormatAmount2()
		return s
	}

	lStr, _ := limitDec.FormatAmount2()
	uStr, _ := usedDec.FormatAmount2()
	orStr, _ := openRes.FormatAmount2()
	otStr, _ := otherRestr.FormatAmount2()
	ecStr, _ := eligibleCollat.FormatAmount2()
	acStr, _ := availCov.FormatAmount2()
	hrStr, _ := headroom.FormatAmount2()

	return CreditSummary{
		PreviewOnly:             !hasReported,
		RuleVersion:             ruleVer,
		CreditIncluded:          true,
		CreditStatus:            "COMPUTED",
		FacilityID:              facID,
		FacilityCount:           1,
		CreditLimitEUR:          lStr,
		CreditUsedEUR:           uStr,
		OpenOrdersReservedEUR:   orStr,
		OtherRestrictionsEUR:    otStr,
		EligibleCollateralEUR:   ecStr,
		AvailableCoverageEUR:    acStr,
		CreditHeadroomEUR:       hrStr,
		CreditUtilizationPct:    computeUtil(usedDec, availCov),
		CommittedUtilizationPct: computeUtil(obligation, availCov),
		MissingFactorCount:      missingFactors,
	}, nil
}

func resolveLendingFactorValTx(ctx context.Context, q marketdata.Queryable, instrumentID, venue, asOfDate string) (money.Decimal, bool) {
	v := strings.ToUpper(strings.TrimSpace(venue))
	var fStr string
	err := q.QueryRowContext(ctx, `
		SELECT lending_factor FROM instrument_lending_factors
		WHERE instrument_id = ?
		  AND valid_from <= ?
		  AND (valid_to IS NULL OR valid_to = '' OR valid_to >= ?)
		  AND (venue = ? OR venue = '')
		ORDER BY CASE WHEN venue = ? AND venue != '' THEN 0 ELSE 1 END ASC, valid_from DESC
		LIMIT 1
	`, instrumentID, asOfDate, asOfDate, v, v).Scan(&fStr)
	if err != nil || fStr == "" {
		return money.Zero(), false
	}
	d, err := money.Parse(fStr)
	if err != nil {
		return money.Zero(), false
	}
	return d, true
}

// GetAllocation builds gross asset-class and account breakdowns with explicit denominator & missing count.
func (e *Engine) GetAllocation(ctx context.Context, scope, asOfDate string) (AllocationResponse, error) {
	positions, summary, err := e.EvaluatePositions(ctx, scope, asOfDate)
	if err != nil {
		return AllocationResponse{}, err
	}
	grossDec, _ := money.Parse(summary.GrossEUR)
	cashDec, _ := money.Parse(summary.CashEUR)

	byClass := map[string]money.Decimal{}
	byAcct := map[string]money.Decimal{}
	for _, p := range positions {
		if p.Status != "OPEN" || p.MarketValueEUR == nil {
			continue
		}
		mv, _ := money.Parse(*p.MarketValueEUR)
		c, ok := byClass[p.AssetClass]
		if !ok {
			c = money.Zero()
		}
		byClass[p.AssetClass], _ = c.Add(mv)

		a, ok := byAcct[p.AccountName]
		if !ok {
			a = money.Zero()
		}
		byAcct[p.AccountName], _ = a.Add(mv)
	}
	if cashDec.IsPositive() {
		byClass["Cash"] = cashDec
	}

	toGroups := func(m map[string]money.Decimal) []AllocationGroup {
		out := make([]AllocationGroup, 0, len(m))
		for k, v := range m {
			vs, _ := v.FormatAmount2()
			var ws *string
			if grossDec.IsPositive() {
				w, _ := v.Div(grossDec)
				w, _ = w.Mul(money.MustParse("100"))
				s, _ := w.FormatAmount2()
				ws = &s
			}
			out = append(out, AllocationGroup{Name: k, ValueEUR: vs, WeightPct: ws})
		}
		sort.Slice(out, func(i, j int) bool {
			di, _ := money.Parse(out[i].ValueEUR)
			dj, _ := money.Parse(out[j].ValueEUR)
			return di.Compare(dj) > 0
		})
		return out
	}

	return AllocationResponse{
		Scope:          summary.Scope,
		AsOf:           summary.AsOf,
		MethodVersion:  MethodVersion,
		Status:         summary.Status,
		MissingCount:   summary.MissingCount,
		GrossEUR:       summary.GrossEUR,
		AssetsEUR:      summary.AssetsEUR,
		CashEUR:        summary.CashEUR,
		LiabilitiesEUR: summary.LiabilitiesEUR,
		NetEUR:         summary.NetEUR,
		ByAssetClass:   toGroups(byClass),
		ByAccount:      toGroups(byAcct),
		Positions:      positions,
	}, nil
}

// GetPerformance computes deterministic historical EUR series, TWR, IZF/XIRR, and Drawdown over EVERY calendar day
// in [fromDate..toDate] BEFORE any chart downsampling (K06/K07/K10/K11/K18/K19), using revision-keyed caching.
func (e *Engine) GetPerformance(ctx context.Context, rawScope, fromDate, toDate string) (PerformanceResponse, error) {
	if strings.TrimSpace(toDate) == "" {
		toDate = e.defaultToday()
	}
	tTo, err := domain.ParseISODate(toDate)
	if err != nil {
		return PerformanceResponse{}, err
	}
	toDate = tTo.Format("2006-01-02")

	if strings.TrimSpace(fromDate) == "" {
		fromDate = tTo.AddDate(-1, 0, 0).Format("2006-01-02")
	}
	tFrom, tTo, err := domain.ValidateDateRange(fromDate, toDate)
	if err != nil {
		return PerformanceResponse{}, err
	}
	fromDate = tFrom.Format("2006-01-02")
	toDate = tTo.Format("2006-01-02")

	type perfLeg struct {
		evType    ledger.EventType
		tradeDate string
		status    string
		groupID   string
		acctID    string
		instID    string
		legRole   ledger.LegRole
		qty       money.Decimal
		amt       money.Decimal
		ccy       string
	}

	const maxAttempts = 2
	for attempt := 0; attempt < maxAttempts; attempt++ {
		var (
			inputRev       int64
			sf             scopeFilter
			cacheHit       bool
			cachedResp     PerformanceResponse
			instByID       map[string]account.Instrument
			transferGroups map[string]map[string]struct{}
			legs           []perfLeg
			pm             *marketdata.PreloadedMarketData
		)

		err := e.store.WithReadTx(ctx, func(ctx context.Context, rtx *sql.Tx) error {
			var err error
			inputRev, err = db.InputRevisionTx(ctx, rtx)
			if err != nil {
				return err
			}
			sf, err = resolveScopeTx(ctx, rtx, rawScope)
			if err != nil {
				return err
			}
			if cached, ok := loadPerformanceSnapshotTx(ctx, rtx, sf.key, sf.scopeHash, fromDate, toDate, inputRev); ok {
				cachedResp, cacheHit = cached, true
				return nil
			}

			instruments, err := listInstrumentsTx(ctx, rtx)
			if err != nil {
				return err
			}
			instByID = make(map[string]account.Instrument, len(instruments))
			for _, inst := range instruments {
				instByID[inst.ID] = inst
			}

			transferGroups = map[string]map[string]struct{}{}
			tgRows, err := rtx.QueryContext(ctx, `
				SELECT e.transfer_group_id, l.account_id
				FROM ledger_legs l
				JOIN ledger_events e ON e.id = l.event_id
				WHERE e.trade_date <= ? AND e.transfer_group_id IS NOT NULL AND e.transfer_group_id != '' AND l.leg_role = 'CASH'
			`, toDate)
			if err != nil {
				return err
			}
			for tgRows.Next() {
				var gid, acctID string
				if err := tgRows.Scan(&gid, &acctID); err == nil {
					if _, ok := transferGroups[gid]; !ok {
						transferGroups[gid] = map[string]struct{}{}
					}
					transferGroups[gid][acctID] = struct{}{}
				}
			}
			tgRows.Close()
			if err := tgRows.Err(); err != nil {
				return err
			}

			legRows, err := rtx.QueryContext(ctx, `
				SELECT e.event_type, e.trade_date, e.status, e.transfer_group_id,
				       l.account_id, l.instrument_id, l.leg_role, l.quantity, l.amount, l.currency
				FROM ledger_legs l
				JOIN ledger_events e ON e.id = l.event_id
				WHERE e.trade_date <= ? AND l.leg_role IN ('POSITION', 'CASH')
				ORDER BY e.trade_date ASC, e.created_at ASC, e.id ASC, l.id ASC
			`, toDate)
			if err != nil {
				return err
			}
			for legRows.Next() {
				var r perfLeg
				var evTypeStr, legRoleStr, amtStr string
				var gid, iid, qtyStr sql.NullString
				if err := legRows.Scan(&evTypeStr, &r.tradeDate, &r.status, &gid, &r.acctID, &iid, &legRoleStr, &qtyStr, &amtStr, &r.ccy); err != nil {
					legRows.Close()
					return err
				}
				if _, inScope := sf.accountSet[r.acctID]; !inScope {
					continue
				}
				r.evType = ledger.EventType(evTypeStr)
				r.legRole = ledger.LegRole(legRoleStr)
				if gid.Valid {
					r.groupID = gid.String
				}
				if iid.Valid {
					r.instID = iid.String
				}
				if r.legRole == ledger.LegPosition && qtyStr.Valid {
					q, err := money.Parse(qtyStr.String)
					if err != nil {
						legRows.Close()
						return err
					}
					r.qty = q
				}
				if r.legRole == ledger.LegCash {
					a, err := money.Parse(amtStr)
					if err != nil {
						legRows.Close()
						return err
					}
					r.amt = a
				}
				legs = append(legs, r)
			}
			legRows.Close()
			if err := legRows.Err(); err != nil {
				return err
			}

			pm, err = marketdata.LoadMarketDataUpToTx(ctx, rtx, toDate)
			return err
		})
		if err != nil {
			return PerformanceResponse{}, err
		}
		if cacheHit {
			return cachedResp, nil
		}

		// Build EVERY calendar day in [fromDate..toDate] (K06: zero pre-sampling!).
		totalDays := int(tTo.Sub(tFrom).Hours()/24) + 1
		if totalDays < 1 {
			totalDays = 1
		}

		type posKey struct{ accountID, instrumentID string }
		qtyByPos := map[posKey]money.Decimal{}
		cashByAcctCcy := map[string]map[string]money.Decimal{}
		investedRunning := money.Zero()

		days := make([]ValuationDayInput, 0, totalDays)
		var xirrFlows []XIRRCashflow
		var initialInvested money.Decimal

		legIdx := 0
		for dayOffset := 0; dayOffset < totalDays; dayOffset++ {
			curTime := tFrom.AddDate(0, 0, dayOffset)
			d := curTime.Format("2006-01-02")

			dayInflow := money.Zero()
			dayOutflow := money.Zero()
			flowMissingFX := false

			for legIdx < len(legs) && legs[legIdx].tradeDate <= d {
				r := legs[legIdx]
				legIdx++

				switch r.legRole {
				case ledger.LegPosition:
					if r.instID != "" {
						k := posKey{r.acctID, r.instID}
						cur, ok := qtyByPos[k]
						if !ok {
							cur = money.Zero()
						}
						qtyByPos[k], _ = cur.Add(r.qty)
					}
				case ledger.LegCash:
					if _, ok := cashByAcctCcy[r.acctID]; !ok {
						cashByAcctCcy[r.acctID] = map[string]money.Decimal{}
					}
					cur, ok := cashByAcctCcy[r.acctID][r.ccy]
					if !ok {
						cur = money.Zero()
					}
					cashByAcctCcy[r.acctID][r.ccy], _ = cur.Add(r.amt)

					if r.status == "POSTED" {
						isExternal := false
						switch r.evType {
						case ledger.EventDeposit, ledger.EventWithdrawal:
							isExternal = true
						case ledger.EventTransfer, ledger.EventTransferIn, ledger.EventTransferOut:
							if r.groupID == "" || !isInternalTransfer(transferGroups[r.groupID], sf.accountSet) {
								isExternal = true
							}
						}
						if isExternal {
							amtEUR := r.amt
							fxOK := true
							if r.ccy != "EUR" {
								tLeg, _ := domain.ParseISODate(r.tradeDate)
								fx, conv, _, _, _, ok, err := pm.ResolveFX(r.ccy, r.tradeDate, tLeg)
								if err != nil {
									return PerformanceResponse{}, err
								}
								if !ok {
									fxOK = false
									if r.tradeDate == d && dayOffset > 0 {
										flowMissingFX = true
									}
								} else {
									amtEUR, err = money.ConvertToEUR(r.amt, fx, conv, money.ScaleAmount)
									if err != nil {
										return PerformanceResponse{}, err
									}
								}
							}
							if fxOK {
								investedRunning, _ = investedRunning.Add(amtEUR)
								if r.tradeDate == d && dayOffset > 0 {
									if amtEUR.IsPositive() {
										dayInflow, _ = dayInflow.Add(amtEUR)
									} else if amtEUR.IsNegative() {
										dayOutflow, _ = dayOutflow.Add(amtEUR.Abs())
									}
								}
							}
						}
					}
				}
			}

			// Value all cash & liabilities on day d using preloaded EUR FX (K18/K19).
			positiveCashEUR := money.Zero()
			liabilitiesEUR := money.Zero()
			gapReason := ""
			for _, acct := range sf.accounts {
				for ccy, bal := range cashByAcctCcy[acct.ID] {
					if bal.IsZero() {
						continue
					}
					balEUR := bal
					if ccy != "EUR" {
						fx, conv, _, _, fxAge, ok, err := pm.ResolveFX(ccy, d, curTime)
						if err != nil {
							return PerformanceResponse{}, err
						}
						if !ok {
							gapReason = "MISSING_FX_RATE_" + ccy
							continue
						}
						if fxAge > 4 && gapReason == "" {
							gapReason = "STALE_FX_RATE_" + ccy
						}
						balEUR, err = money.ConvertToEUR(bal, fx, conv, money.ScaleAmount)
						if err != nil {
							return PerformanceResponse{}, err
						}
					}
					if acct.AccountType == account.AccountTypeCreditFacility {
						if balEUR.IsNegative() {
							liabilitiesEUR, _ = liabilitiesEUR.Add(balEUR.Abs())
						}
					} else if balEUR.IsPositive() {
						positiveCashEUR, _ = positiveCashEUR.Add(balEUR)
					} else if balEUR.IsNegative() {
						liabilitiesEUR, _ = liabilitiesEUR.Add(balEUR.Abs())
					}
				}
			}

			// Value all open positions on day d (K07: MISSING or STALE excludes day from complete period!).
			assetsEUR := money.Zero()
			for k, qty := range qtyByPos {
				if qty.IsZero() {
					continue
				}
				inst, ok := instByID[k.instrumentID]
				if !ok {
					continue
				}
				qResolved, err := pm.ResolveEURPrice(inst.ID, string(inst.AssetClass), d, curTime)
				if err != nil {
					return PerformanceResponse{}, err
				}
				if qResolved.Quality == marketdata.QualityMissing || qResolved.PriceEUR == nil {
					if gapReason == "" {
						gapReason = qResolved.ReasonCode
						if gapReason == "" {
							gapReason = "MISSING_QUOTE"
						}
					}
					continue
				}
				if qResolved.Quality == marketdata.QualityStale {
					if gapReason == "" {
						gapReason = qResolved.ReasonCode
						if gapReason == "" {
							gapReason = "STALE_QUOTE"
						}
					}
					continue
				}
				mv, err := qty.Mul(*qResolved.PriceEUR)
				if err != nil {
					return PerformanceResponse{}, err
				}
				mv, err = mv.Quantize(money.ScaleSettlement)
				if err != nil {
					return PerformanceResponse{}, err
				}
				assetsEUR, _ = assetsEUR.Add(mv)
			}

			if flowMissingFX && gapReason == "" {
				gapReason = "MISSING_FLOW_FX"
			}

			grossEUR, _ := assetsEUR.Add(positiveCashEUR)
			netEUR, _ := grossEUR.Sub(liabilitiesEUR)

			var netPtr *money.Decimal
			if gapReason == "" {
				nd := netEUR
				netPtr = &nd
			}

			if dayOffset == 0 {
				initialInvested = investedRunning
				// Day 0 starts at closing net value (flows on day 0 are already included in closing value, never double-counted).
				if netPtr != nil && !netPtr.IsZero() {
					xirrFlows = append(xirrFlows, XIRRCashflow{Date: d, AmountEUR: netPtr.Neg()})
				}
			} else {
				if dayInflow.IsPositive() {
					xirrFlows = append(xirrFlows, XIRRCashflow{Date: d, AmountEUR: dayInflow.Neg()})
				}
				if dayOutflow.IsPositive() {
					xirrFlows = append(xirrFlows, XIRRCashflow{Date: d, AmountEUR: dayOutflow})
				}
			}
			if dayOffset == totalDays-1 && netPtr != nil && !netPtr.IsZero() {
				// K07: ONLY attach actual ending day's complete net value (NEVER carry an earlier day onto toDate!).
				xirrFlows = append(xirrFlows, XIRRCashflow{Date: d, AmountEUR: *netPtr})
			}

			days = append(days, ValuationDayInput{
				Date:            d,
				NetValueEUR:     netPtr,
				ExternalInflow:  dayInflow,
				ExternalOutflow: dayOutflow,
				GapReason:       gapReason,
			})
		}

		// Compute full daily TWR, Drawdown & XIRR BEFORE chart downsampling (K06/K07/K10).
		twrRes, err := ComputeTWRAndDrawdown(days, initialInvested)
		if err != nil {
			return PerformanceResponse{}, err
		}

		var xirrRes XIRRResult
		if twrRes.Status != "COMPUTED" {
			// K07: Incomplete/gapped valuation period must NOT emit a deceptive XIRR!
			xirrRes = XIRRResult{
				Status:     "UNCOMPUTABLE",
				ReasonCode: "INCOMPLETE_VALUATION_PERIOD",
			}
		} else {
			xirrRes, err = ComputeXIRRContext(ctx, xirrFlows)
			if err != nil {
				return PerformanceResponse{}, err
			}
		}

		// Downsample ONLY display chart series while preserving endpoints, peaks, troughs & gaps (K06).
		chartSeries := DownsampleSeriesPreservingExtremes(twrRes.Series, 180)

		resp := PerformanceResponse{
			Scope:             sf.key,
			From:              fromDate,
			To:                toDate,
			MethodVersion:     MethodVersion,
			ValuationRevision: fmt.Sprintf("rev-%d-%s", inputRev, sf.scopeHash),
			Status:            twrRes.Status,
			ReasonCode:        twrRes.ReasonCode,
			TWRPct:            twrRes.TWRPct,
			IZFPct:            xirrRes.IZFPct,
			IZFStatus:         xirrRes.Status,
			IZFReasonCode:     xirrRes.ReasonCode,
			MaxDrawdownPct:    twrRes.MaxDrawdownPct,
			Series:            chartSeries,
		}

		published, pubErr := e.publishPerformanceSnapshotIfCurrent(ctx, sf.key, sf.scopeHash, fromDate, toDate, inputRev, resp)
		if pubErr != nil {
			slog.Warn("performance snapshot cache publish failed", "errorType", fmt.Sprintf("%T", pubErr))
			return resp, nil
		}
		if published || attempt == maxAttempts-1 {
			return resp, nil
		}
	}
	return PerformanceResponse{}, domain.ValidationError("PERFORMANCE_RETRY_EXHAUSTED", "concurrent state changed during performance calculation")
}

func loadPerformanceSnapshotTx(ctx context.Context, q marketdata.Queryable, scopeKey, scopeHash, fromDate, toDate string, inputRev int64) (PerformanceResponse, bool) {
	var raw string
	err := q.QueryRowContext(ctx, `
		SELECT payload_json FROM performance_snapshots
		WHERE scope_key = ? AND scope_hash = ? AND from_date = ? AND to_date = ? AND method_version = ? AND input_revision = ? AND valid = 1
		LIMIT 1
	`, scopeKey, scopeHash, fromDate, toDate, MethodVersion, inputRev).Scan(&raw)
	if err != nil || raw == "" {
		return PerformanceResponse{}, false
	}
	var resp PerformanceResponse
	if err := json.Unmarshal([]byte(raw), &resp); err != nil || resp.To == "" {
		return PerformanceResponse{}, false
	}
	return resp, true
}

func (e *Engine) publishPerformanceSnapshotIfCurrent(ctx context.Context, scopeKey, scopeHash, fromDate, toDate string, readRev int64, resp PerformanceResponse) (bool, error) {
	payload, err := json.Marshal(resp)
	if err != nil {
		return false, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	published := false
	err = e.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		latestRev, err := db.InputRevisionTx(ctx, tx)
		if err != nil {
			return err
		}
		if latestRev != readRev {
			published = false
			return nil
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO performance_snapshots (
				id, scope_key, scope_hash, from_date, to_date, method_version, input_revision, payload_json, valid, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1, ?)
			ON CONFLICT(scope_key, scope_hash, from_date, to_date, method_version, input_revision) DO UPDATE SET
				payload_json = excluded.payload_json,
				valid = 1,
				created_at = excluded.created_at
		`, uuid.NewString(), scopeKey, scopeHash, fromDate, toDate, MethodVersion, readRev, string(payload), now); err != nil {
			return err
		}
		// Keep performance cache bounded to at most 150 recent entries.
		_, _ = tx.ExecContext(ctx, `
			DELETE FROM performance_snapshots
			WHERE id NOT IN (
				SELECT id FROM performance_snapshots ORDER BY created_at DESC LIMIT 150
			)
		`)
		published = true
		return nil
	})
	return published, err
}

// GetIncome aggregates booked dividends (gross, tax, net) by year and month strictly in apd/v3
// with event-level scoping & historical FX conversion (K18/K45).
func (e *Engine) GetIncome(ctx context.Context, rawScope string) (IncomeResponse, error) {
	return e.GetIncomeAsOf(ctx, rawScope, "")
}

// GetIncomeAsOf aggregates booked dividends up to optional asOf date (K09/K18/K45).
func (e *Engine) GetIncomeAsOf(ctx context.Context, rawScope, rawAsOf string) (IncomeResponse, error) {
	asOf := strings.TrimSpace(rawAsOf)
	if asOf != "" {
		tAsOf, err := domain.ParseISODate(asOf)
		if err != nil {
			return IncomeResponse{}, err
		}
		asOf = tAsOf.Format("2006-01-02")
	}
	var resp IncomeResponse
	err := e.store.WithReadTx(ctx, func(ctx context.Context, rtx *sql.Tx) error {
		sf, err := resolveScopeTx(ctx, rtx, rawScope)
		if err != nil {
			return err
		}
		q := `
			SELECT e.id, e.trade_date, l.account_id, l.leg_role, l.amount, l.currency
			FROM ledger_events e
			JOIN ledger_legs l ON l.event_id = e.id
			WHERE e.status = 'POSTED'
			  AND e.event_type = 'DIVIDEND'
		`
		var args []any
		if asOf != "" {
			q += " AND e.trade_date <= ?"
			args = append(args, asOf)
		}
		rows, err := rtx.QueryContext(ctx, q, args...)
		if err != nil {
			return err
		}
		type incLeg struct {
			evID      string
			tradeDate string
			acctID    string
			role      ledger.LegRole
			amt       money.Decimal
			ccy       string
		}
		var legs []incLeg
		for rows.Next() {
			var r incLeg
			var roleStr, amtStr string
			if err := rows.Scan(&r.evID, &r.tradeDate, &r.acctID, &roleStr, &amtStr, &r.ccy); err != nil {
				rows.Close()
				return err
			}
			d, err := money.Parse(amtStr)
			if err != nil {
				rows.Close()
				return err
			}
			r.role = ledger.LegRole(roleStr)
			r.amt = d
			legs = append(legs, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}

		// Group by event_id so a dividend whose GROSS is on Depot and TAX/CASH are on Cash stays consistent.
		type evAgg struct {
			tradeDate string
			inScope   bool
			gross     money.Decimal
			tax       money.Decimal
			cashNet   money.Decimal
			posNet    money.Decimal
			hasCash   bool
		}
		byEvent := map[string]*evAgg{}
		for _, r := range legs {
			ea, ok := byEvent[r.evID]
			if !ok {
				ea = &evAgg{tradeDate: r.tradeDate, gross: money.Zero(), tax: money.Zero(), cashNet: money.Zero(), posNet: money.Zero()}
				byEvent[r.evID] = ea
			}
			if _, ok := sf.accountSet[r.acctID]; ok {
				ea.inScope = true
			}
			amtEUR := r.amt
			if r.ccy != "EUR" {
				fx, conv, _, _, _, ok, err := marketdata.ResolveFXTx(ctx, rtx, r.ccy, r.tradeDate)
				if err != nil {
					return err
				}
				if !ok {
					continue
				}
				amtEUR, err = money.ConvertToEUR(r.amt, fx, conv, money.ScaleAmount)
				if err != nil {
					return err
				}
			}
			switch r.role {
			case ledger.LegGrossIncome:
				ea.gross, _ = ea.gross.Add(amtEUR)
			case ledger.LegTax:
				ea.tax, _ = ea.tax.Add(amtEUR)
			case ledger.LegCash:
				ea.hasCash = true
				ea.cashNet, _ = ea.cashNet.Add(amtEUR)
			case ledger.LegPosition:
				ea.posNet, _ = ea.posNet.Add(amtEUR.Abs())
			}
		}

		type yrAgg struct {
			months [12]money.Decimal
			gross  money.Decimal
			tax    money.Decimal
			net    money.Decimal
		}
		byYear := map[int]*yrAgg{}
		for _, ea := range byEvent {
			if !ea.inScope {
				continue
			}
			t, err := domain.ParseISODate(ea.tradeDate)
			if err != nil {
				continue
			}
			y := t.Year()
			m := int(t.Month()) - 1
			agg, ok := byYear[y]
			if !ok {
				agg = &yrAgg{gross: money.Zero(), tax: money.Zero(), net: money.Zero()}
				for i := 0; i < 12; i++ {
					agg.months[i] = money.Zero()
				}
				byYear[y] = agg
			}
			netAmt := ea.posNet
			if ea.hasCash {
				netAmt = ea.cashNet
			}
			agg.gross, _ = agg.gross.Add(ea.gross)
			agg.tax, _ = agg.tax.Add(ea.tax)
			agg.net, _ = agg.net.Add(netAmt)
			agg.months[m], _ = agg.months[m].Add(netAmt)
		}

		years := make([]int, 0, len(byYear))
		for y := range byYear {
			years = append(years, y)
		}
		sort.Sort(sort.Reverse(sort.IntSlice(years)))

		out := make([]DividendYearRow, 0, len(years))
		for _, y := range years {
			a := byYear[y]
			ms := make([]string, 12)
			for i := 0; i < 12; i++ {
				ms[i], _ = a.months[i].FormatAmount2()
			}
			gStr, _ := a.gross.FormatAmount2()
			tStr, _ := a.tax.FormatAmount2()
			nStr, _ := a.net.FormatAmount2()
			out = append(out, DividendYearRow{
				Year:       y,
				Months:     ms,
				GrossTotal: gStr,
				TaxTotal:   tStr,
				NetTotal:   nStr,
			})
		}
		resp = IncomeResponse{Scope: sf.key, MethodVersion: MethodVersion, Years: out}
		return nil
	})
	return resp, err
}

// GetCreditDetail returns the Flatex credit overview scoped strictly to rawScope,
// using configured historical lending factors without any silent 60% fallback (K12)
// and refusing silent first-facility selection when multiple facilities exist (N-06).
func (e *Engine) GetCreditDetail(ctx context.Context, rawScope, asOfDate string) (CreditDetailResponse, error) {
	return e.GetCreditDetailWithFacility(ctx, rawScope, asOfDate, "")
}

func (e *Engine) GetCreditDetailWithFacility(ctx context.Context, rawScope, asOfDate, facilityID string) (CreditDetailResponse, error) {
	sc := strings.ToLower(strings.TrimSpace(rawScope))
	if sc == "" {
		sc = "all"
	}
	scopedPos, scopedSum, err := e.EvaluatePositionsWithFacility(ctx, sc, asOfDate, facilityID)
	if err != nil {
		return CreditDetailResponse{}, err
	}
	if scopedSum.Credit.AmbiguousFacility {
		return CreditDetailResponse{}, domain.ConflictError("AMBIGUOUS_CREDIT_FACILITY",
			fmt.Sprintf("%d Flatex credit facilities exist; specify explicit facilityId", scopedSum.Credit.FacilityCount))
	}

	eligible := []CreditCollateralItem{}
	excluded := []ExcludedCollateralItem{}
	hundred := money.MustParse("100")

	// N-12: Derive eligiblePositions strictly from the selected facility's assigned
	// Flatex collateral accounts (credit_facility_collateral_accounts), never from the
	// global account-level collateral_eligible flag across unrelated facilities or
	// view-truncated position lists.
	if scopedSum.Credit.CreditIncluded && scopedSum.Credit.FacilityID != "" {
		colAcctSet := map[string]struct{}{}
		cRows, err := e.store.ReadDB().QueryContext(ctx, `
			SELECT cfa.account_id
			FROM credit_facility_collateral_accounts cfa
			JOIN accounts a ON a.id = cfa.account_id
			WHERE cfa.facility_id = ?
			  AND a.provider = 'FLATEX'
			  AND a.collateral_eligible = 1
			  AND a.account_type IN ('DEPOT', 'CASH')
		`, scopedSum.Credit.FacilityID)
		if err != nil {
			return CreditDetailResponse{}, err
		}
		for cRows.Next() {
			var aid string
			if err := cRows.Scan(&aid); err != nil {
				_ = cRows.Close()
				return CreditDetailResponse{}, err
			}
			colAcctSet[aid] = struct{}{}
		}
		if err := cRows.Err(); err != nil {
			_ = cRows.Close()
			return CreditDetailResponse{}, err
		}
		_ = cRows.Close()

		// Fast path: for scope=all/flatex, scopedPos is already snapshot-cached and contains every collateral account.
		allColAcctsInScope := !strings.HasPrefix(sc, "view:")

		if allColAcctsInScope {
			for _, p := range scopedPos {
				if p.Status != "OPEN" || p.MarketValueEUR == nil {
					continue
				}
				if _, ok := colAcctSet[p.AccountID]; !ok {
					continue
				}
				if !p.CollateralEligible || p.Provider != account.ProviderFlatex {
					continue
				}
				mv, _ := money.Parse(*p.MarketValueEUR)
				pct, _ := money.Parse(p.LendingRatioPct)
				ratio, _ := pct.Div(hundred)
				cv, _ := mv.Mul(ratio)
				cv, _ = cv.Quantize(money.ScaleSettlement)
				cvStr, _ := cv.FormatAmount2()
				eligible = append(eligible, CreditCollateralItem{
					InstrumentID:       p.InstrumentID,
					Name:               p.Name,
					AccountName:        p.AccountName,
					MarketValueEUR:     *p.MarketValueEUR,
					LendingRatioPct:    p.LendingRatioPct,
					CollateralValueEUR: cvStr,
				})
			}
		} else if len(colAcctSet) > 0 {
			// Fallback for saved views that include the credit account but omit one or more collateral depots.
			type facPosKey struct {
				accountID    string
				instrumentID string
			}
			type facPosAccum struct {
				accountName    string
				instrumentID   string
				instrumentName string
				assetClass     string
				qty            money.Decimal
			}
			if err := e.store.WithReadTx(ctx, func(ctx context.Context, rtx *sql.Tx) error {
				colRows, err := rtx.QueryContext(ctx, `
					SELECT cfa.account_id, a.name, l.instrument_id, i.name, i.asset_class, l.quantity
					FROM credit_facility_collateral_accounts cfa
					JOIN accounts a ON a.id = cfa.account_id
					JOIN ledger_legs l ON l.account_id = cfa.account_id
					JOIN ledger_events e ON e.id = l.event_id
					JOIN instruments i ON i.id = l.instrument_id
					WHERE cfa.facility_id = ?
					  AND a.provider = 'FLATEX'
					  AND a.collateral_eligible = 1
					  AND a.account_type IN ('DEPOT', 'CASH')
					  AND l.leg_role = 'POSITION'
					  AND e.trade_date <= ?
				`, scopedSum.Credit.FacilityID, scopedSum.AsOf)
				if err != nil {
					return err
				}
				byPos := map[facPosKey]*facPosAccum{}
				for colRows.Next() {
					var aid, aName, iid, iName, cls, qStr string
					if err := colRows.Scan(&aid, &aName, &iid, &iName, &cls, &qStr); err != nil {
						_ = colRows.Close()
						return err
					}
					qd, err := money.Parse(qStr)
					if err != nil {
						continue
					}
					k := facPosKey{accountID: aid, instrumentID: iid}
					acc, ok := byPos[k]
					if !ok {
						acc = &facPosAccum{
							accountName:    aName,
							instrumentID:   iid,
							instrumentName: iName,
							assetClass:     cls,
							qty:            money.Zero(),
						}
						byPos[k] = acc
					}
					acc.qty, _ = acc.qty.Add(qd)
				}
				if err := colRows.Err(); err != nil {
					_ = colRows.Close()
					return err
				}
				_ = colRows.Close()

				for _, acc := range byPos {
					if !acc.qty.IsPositive() {
						continue
					}
					if strings.EqualFold(acc.assetClass, string(account.AssetClassCrypto)) {
						continue
					}
					rq, err := marketdata.ResolveEURPriceTx(ctx, rtx, acc.instrumentID, acc.assetClass, scopedSum.AsOf)
					if err != nil || rq.PriceEUR == nil || rq.Quality == marketdata.QualityMissing {
						continue
					}
					mv, _ := acc.qty.Mul(*rq.PriceEUR)
					mv, _ = mv.Quantize(money.ScaleSettlement)
					mvStr, _ := mv.FormatAmount2()

					lendingRatioStr := "0.00"
					cv := money.Zero()
					if ratio, found := resolveLendingFactorValTx(ctx, rtx, acc.instrumentID, rq.Venue, scopedSum.AsOf); found {
						pctDec, _ := ratio.Mul(hundred)
						lendingRatioStr, _ = pctDec.FormatAmount2()
						cv, _ = mv.Mul(ratio)
						cv, _ = cv.Quantize(money.ScaleSettlement)
					}
					cvStr, _ := cv.FormatAmount2()
					eligible = append(eligible, CreditCollateralItem{
						InstrumentID:       acc.instrumentID,
						Name:               acc.instrumentName,
						AccountName:        acc.accountName,
						MarketValueEUR:     mvStr,
						LendingRatioPct:    lendingRatioStr,
						CollateralValueEUR: cvStr,
					})
				}
				return nil
			}); err != nil {
				return CreditDetailResponse{}, err
			}
		}

		sort.SliceStable(eligible, func(i, j int) bool {
			ci, _ := money.Parse(eligible[i].CollateralValueEUR)
			cj, _ := money.Parse(eligible[j].CollateralValueEUR)
			if cmp := ci.Compare(cj); cmp != 0 {
				return cmp > 0
			}
			mi, _ := money.Parse(eligible[i].MarketValueEUR)
			mj, _ := money.Parse(eligible[j].MarketValueEUR)
			if cmp := mi.Compare(mj); cmp != 0 {
				return cmp > 0
			}
			if eligible[i].Name != eligible[j].Name {
				return eligible[i].Name < eligible[j].Name
			}
			return eligible[i].AccountName < eligible[j].AccountName
		})
	}

	for _, p := range scopedPos {
		if p.Status != "OPEN" || p.MarketValueEUR == nil {
			continue
		}
		if p.Provider == account.ProviderCoinbase {
			excluded = append(excluded, ExcludedCollateralItem{
				Name:        p.Name,
				AccountName: p.AccountName,
				ValueEUR:    *p.MarketValueEUR,
				Reason:      "Coinbase · Nicht beleihbar",
			})
		}
	}
	if sc == "all" || sc == "coinbase" {
		if _, cbSum, err := e.EvaluatePositions(ctx, "coinbase", asOfDate); err == nil {
			cbCash, _ := money.Parse(cbSum.CashEUR)
			if cbCash.IsPositive() {
				excluded = append(excluded, ExcludedCollateralItem{
					Name:        "Coinbase EUR Cash",
					AccountName: "Coinbase",
					ValueEUR:    cbSum.CashEUR,
					Reason:      "Coinbase · Nicht beleihbar",
				})
			}
		}
	}

	return CreditDetailResponse{
		Scope:             scopedSum.Scope,
		AsOf:              scopedSum.AsOf,
		Summary:           scopedSum.Credit,
		EligiblePositions: eligible,
		ExcludedAssets:    excluded,
	}, nil
}

func isInternalTransfer(groupAccounts map[string]struct{}, scopeAccounts map[string]account.Account) bool {
	if len(groupAccounts) < 2 {
		return false
	}
	for acctID := range groupAccounts {
		if _, ok := scopeAccounts[acctID]; !ok {
			return false
		}
	}
	return true
}

func displayAssetClass(c account.AssetClass) string {
	switch c {
	case account.AssetClassETF:
		return "ETF"
	case account.AssetClassEquity:
		return "Aktie"
	case account.AssetClassCrypto:
		return "Krypto"
	case account.AssetClassETC:
		return "Rohstoff"
	case account.AssetClassBond:
		return "Anleihe"
	default:
		return "Sonstige"
	}
}

func deriveShortTicker(inst account.Instrument) string {
	if inst.CryptoAssetID != nil && *inst.CryptoAssetID != "" {
		return *inst.CryptoAssetID
	}
	if inst.ISIN != nil {
		switch *inst.ISIN {
		case "IE00B4L5Y983":
			return "ACWI"
		case "US0000000001":
			return "SNAC"
		case "IE000SYN0003":
			return "EUDV"
		case "DE000SYN0099":
			return "SGLD"
		}
		if len(*inst.ISIN) >= 4 {
			return (*inst.ISIN)[len(*inst.ISIN)-4:]
		}
	}
	words := strings.Fields(inst.Name)
	if len(words) > 0 && len(words[0]) <= 6 {
		return strings.ToUpper(words[0])
	}
	return "INST"
}

func defaultCurrency(c string) string {
	if c == "" {
		return "EUR"
	}
	return c
}
