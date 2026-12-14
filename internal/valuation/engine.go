package valuation

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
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

const MethodVersion = "OPENPORTFOLIO_VAL_V1"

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
	PreviewOnly           bool   `json:"previewOnly"`
	RuleVersion           string `json:"ruleVersion"`
	CreditIncluded        bool   `json:"creditIncluded"`
	CreditLimitEUR        string `json:"creditLimitEur"`
	CreditUsedEUR         string `json:"creditUsedEur"`
	EligibleCollateralEUR string `json:"eligibleCollateralEur"`
	AvailableCoverageEUR  string `json:"availableCoverageEur"`
	CreditHeadroomEUR     string `json:"creditHeadroomEur"`
	CreditUtilizationPct  string `json:"creditUtilizationPct"`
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
	Name       string  `json:"name"`
	ValueEUR   string  `json:"valueEur"`
	WeightPct  *string `json:"weightPct"`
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
	Scope          string        `json:"scope"`
	From           string        `json:"from"`
	To             string        `json:"to"`
	MethodVersion  string        `json:"methodVersion"`
	Status         string        `json:"status"`
	TWRPct         *string       `json:"twrPct"`
	IZFPct         *string       `json:"izfPct"`
	IZFStatus      string        `json:"izfStatus"`
	IZFReasonCode  string        `json:"izfReasonCode,omitempty"`
	MaxDrawdownPct *string       `json:"maxDrawdownPct"`
	Series         []SeriesPoint `json:"series"`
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
}

func NewEngine(store *db.Store, accounts *account.Service, ledgerSvc *ledger.Service, cbSvc *costbasis.Service, mdSvc *marketdata.Service) *Engine {
	return &Engine{
		store:      store,
		accounts:   accounts,
		ledger:     ledgerSvc,
		costbasis:  cbSvc,
		marketdata: mdSvc,
	}
}

type scopeFilter struct {
	key        string
	label      string
	subtitle   string
	accounts   []account.Account
	accountSet map[string]account.Account
}

func (e *Engine) resolveScope(ctx context.Context, rawScope string) (scopeFilter, error) {
	sc := strings.ToLower(strings.TrimSpace(rawScope))
	if sc == "" {
		sc = "all"
	}
	allAccts, err := e.accounts.ListAccounts(ctx)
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
			sv, err := e.accounts.GetSavedView(ctx, viewID)
			if err != nil {
				return scopeFilter{}, err
			}
			sf.key = "view:" + sv.ID
			sf.label = sv.Name
			acctByID := make(map[string]account.Account, len(allAccts))
			for _, a := range allAccts {
				acctByID[a.ID] = a
			}
			seen := map[string]bool{}
			for _, aid := range sv.AccountIDs {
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
	for _, a := range sf.accounts {
		sf.accountSet[a.ID] = a
	}
	return sf, nil
}

// EvaluatePositions evaluates all open and closed positions in scope as of asOfDate using exact apd/v3 arithmetic.
func (e *Engine) EvaluatePositions(ctx context.Context, rawScope, asOfDate string) ([]ValuedPosition, SummaryResponse, error) {
	if strings.TrimSpace(asOfDate) == "" {
		asOfDate = time.Now().UTC().Format("2006-01-02")
	}
	sf, err := e.resolveScope(ctx, rawScope)
	if err != nil {
		return nil, SummaryResponse{}, err
	}

	// Fast path: return valid cached valuation snapshot (invalidated atomically on any ledger/quote/FX mutation).
	if cachedPos, cachedSum, ok := e.loadSnapshot(ctx, sf.key, asOfDate); ok {
		return cachedPos, cachedSum, nil
	}

	instruments, err := e.accounts.ListInstruments(ctx)
	if err != nil {
		return nil, SummaryResponse{}, err
	}
	instByID := make(map[string]account.Instrument, len(instruments))
	for _, inst := range instruments {
		instByID[inst.ID] = inst
	}

	// Query all ledger legs up to asOfDate (including reversals so balances & quantities are exact append-only sums).
	rows, err := e.store.ReadDB().QueryContext(ctx, `
		SELECT e.id, e.event_type, e.trade_date, e.status, e.transfer_group_id,
		       l.account_id, l.instrument_id, l.leg_role, l.quantity, l.amount, l.currency
		FROM ledger_legs l
		JOIN ledger_events e ON e.id = l.event_id
		WHERE e.trade_date <= ?
		ORDER BY e.trade_date ASC, e.created_at ASC, e.id ASC
	`, asOfDate)
	if err != nil {
		return nil, SummaryResponse{}, err
	}
	defer rows.Close()

	type posKey struct{ accountID, instrumentID string }
	qtyByPos := map[posKey]money.Decimal{}
	divByPos := map[posKey]money.Decimal{}
	cashByAcctCcy := map[string]map[string]money.Decimal{}
	feesTotal := money.Zero()
	taxesTotal := money.Zero()
	divNetTotal := money.Zero()

	type cashEventRow struct {
		evType   ledger.EventType
		groupID  string
		acctID   string
		amount   money.Decimal
		currency string
	}
	var cashEvents []cashEventRow
	transferGroups := map[string]map[string]struct{}{}

	for rows.Next() {
		var evID, evTypeStr, tradeDate, statusStr, acctID, legRoleStr, amtStr, ccy string
		var groupID, instID, qtyStr sql.NullString
		if err := rows.Scan(&evID, &evTypeStr, &tradeDate, &statusStr, &groupID, &acctID, &instID, &legRoleStr, &qtyStr, &amtStr, &ccy); err != nil {
			return nil, SummaryResponse{}, err
		}
		amt, err := money.Parse(amtStr)
		if err != nil {
			return nil, SummaryResponse{}, err
		}

		if groupID.Valid && groupID.String != "" && ledger.LegRole(legRoleStr) == ledger.LegCash {
			if _, ok := transferGroups[groupID.String]; !ok {
				transferGroups[groupID.String] = map[string]struct{}{}
			}
			transferGroups[groupID.String][acctID] = struct{}{}
		}

		if _, inScope := sf.accountSet[acctID]; !inScope {
			continue
		}

		switch ledger.LegRole(legRoleStr) {
		case ledger.LegPosition:
			if instID.Valid && qtyStr.Valid {
				q, err := money.Parse(qtyStr.String)
				if err != nil {
					return nil, SummaryResponse{}, err
				}
				k := posKey{acctID, instID.String}
				cur, ok := qtyByPos[k]
				if !ok {
					cur = money.Zero()
				}
				qtyByPos[k], err = cur.Add(q)
				if err != nil {
					return nil, SummaryResponse{}, err
				}
				// Crypto staking rewards are booked as DIVIDEND with a positive POSITION leg (no cash leg).
				if statusStr == "POSTED" && ledger.EventType(evTypeStr) == ledger.EventDividend && ccy == "EUR" && q.IsPositive() {
					divNetTotal, err = divNetTotal.Add(amt.Abs())
					if err != nil {
						return nil, SummaryResponse{}, err
					}
				}
			}
		case ledger.LegCash:
			if _, ok := cashByAcctCcy[acctID]; !ok {
				cashByAcctCcy[acctID] = map[string]money.Decimal{}
			}
			cur, ok := cashByAcctCcy[acctID][ccy]
			if !ok {
				cur = money.Zero()
			}
			cashByAcctCcy[acctID][ccy], err = cur.Add(amt)
			if err != nil {
				return nil, SummaryResponse{}, err
			}
			if statusStr == "POSTED" {
				gid := ""
				if groupID.Valid {
					gid = groupID.String
				}
				cashEvents = append(cashEvents, cashEventRow{
					evType:   ledger.EventType(evTypeStr),
					groupID:  gid,
					acctID:   acctID,
					amount:   amt,
					currency: ccy,
				})
				if ledger.EventType(evTypeStr) == ledger.EventDividend && ccy == "EUR" {
					divNetTotal, err = divNetTotal.Add(amt)
					if err != nil {
						return nil, SummaryResponse{}, err
					}
				}
			}
		case ledger.LegGrossIncome:
			if instID.Valid && ccy == "EUR" {
				k := posKey{acctID, instID.String}
				cur, ok := divByPos[k]
				if !ok {
					cur = money.Zero()
				}
				divByPos[k], err = cur.Add(amt)
				if err != nil {
					return nil, SummaryResponse{}, err
				}
			}
		case ledger.LegFee:
			if ccy == "EUR" {
				feesTotal, err = feesTotal.Add(amt)
				if err != nil {
					return nil, SummaryResponse{}, err
				}
			}
		case ledger.LegTax:
			if ccy == "EUR" {
				taxesTotal, err = taxesTotal.Add(amt)
				if err != nil {
					return nil, SummaryResponse{}, err
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, SummaryResponse{}, err
	}

	// Compute net external invested capital in scope (deposits - withdrawals + boundary transfers; internal paired transfers net to 0).
	investedEUR := money.Zero()
	for _, ce := range cashEvents {
		if ce.currency != "EUR" {
			continue
		}
		switch ce.evType {
		case ledger.EventDeposit, ledger.EventWithdrawal:
			investedEUR, err = investedEUR.Add(ce.amount)
			if err != nil {
				return nil, SummaryResponse{}, err
			}
		case ledger.EventTransfer, ledger.EventTransferIn, ledger.EventTransferOut:
			if ce.groupID != "" && isInternalTransfer(transferGroups[ce.groupID], sf.accountSet) {
				continue
			}
			investedEUR, err = investedEUR.Add(ce.amount)
			if err != nil {
				return nil, SummaryResponse{}, err
			}
		}
	}

	// Fetch FIFO lots & realized PnL from costbasis tables.
	cbPositions, err := e.costbasis.ListPositions(ctx, "")
	if err != nil {
		return nil, SummaryResponse{}, err
	}
	cbMap := map[posKey]costbasis.PositionSummary{}
	for _, p := range cbPositions {
		cbMap[posKey{p.AccountID, p.InstrumentID}] = p
	}

	// Evaluate cash and liabilities across accounts in scope.
	positiveCashEUR := money.Zero()
	liabilitiesEUR := money.Zero()
	for _, acct := range sf.accounts {
		ccyMap := cashByAcctCcy[acct.ID]
		for ccy, bal := range ccyMap {
			balEUR := bal
			if ccy != "EUR" {
				fx, conv, _, _, _, ok, err := e.marketdata.ResolveFX(ctx, ccy, asOfDate)
				if err != nil {
					return nil, SummaryResponse{}, err
				}
				if !ok {
					continue
				}
				balEUR, err = money.ConvertToEUR(bal, fx, conv, money.ScaleAmount)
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

	// Build valued positions list.
	assetsEUR := money.Zero()
	unrealizedTotalEUR := money.Zero()
	costBasisValuedEUR := money.Zero()
	realizedTotalEUR := money.Zero()
	missingCount := 0
	staleCount := 0

	var valued []ValuedPosition
	var mvByIdx []*money.Decimal

	for k, qty := range qtyByPos {
		acct := sf.accountSet[k.accountID]
		inst, ok := instByID[k.instrumentID]
		if !ok {
			continue
		}
		cb := cbMap[k]
		costBasisDec := money.Zero()
		if cb.CostBasisEUR != "" {
			costBasisDec, _ = money.Parse(cb.CostBasisEUR)
		}
		realizedDec := money.Zero()
		if cb.RealizedPnLEUR != "" {
			realizedDec, _ = money.Parse(cb.RealizedPnLEUR)
		}
		realizedTotalEUR, _ = realizedTotalEUR.Add(realizedDec)

		posStatus := "OPEN"
		if qty.IsZero() {
			posStatus = "CLOSED"
		}

		qResolved, err := e.marketdata.ResolveEURPrice(ctx, inst.ID, string(inst.AssetClass), asOfDate)
		if err != nil {
			return nil, SummaryResponse{}, err
		}

		var priceEURStr, priceOrigStr, mvStr, unrealEURStr, unrealPctStr *string
		var mvDecPtr *money.Decimal

		if qResolved.PriceOriginal != nil {
			s, _ := qResolved.PriceOriginal.FormatAmount2()
			priceOrigStr = &s
		}
		if qResolved.PriceEUR != nil {
			s, _ := qResolved.PriceEUR.FormatAmount2()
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

		qtyStr, _ := qty.FixedString(int32(inst.QuantityScale))
		cbStr, _ := costBasisDec.FormatAmount2()
		avgStr := "0.00"
		if qty.IsPositive() {
			avg, _ := costBasisDec.Div(qty)
			avgStr, _ = avg.FormatAmount2()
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
		isCollat := acct.Provider == account.ProviderFlatex && acct.CollateralEligible && posStatus == "OPEN" && qResolved.Quality != marketdata.QualityMissing
		if isCollat {
			lendingRatio = "60.00"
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

	// Populate gross exposure weightPct using exact decimal division over known grossEUR denominator.
	for i := range valued {
		if mvByIdx[i] != nil && grossEUR.IsPositive() {
			w, _ := mvByIdx[i].Div(grossEUR)
			w, _ = w.Mul(money.MustParse("100"))
			ws, _ := w.FormatAmount2()
			valued[i].WeightPct = &ws
		}
	}

	// Deterministic sort by market value descending (using exact Decimal Compare, never lexicographical!).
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

	// Compute credit status strictly from Flatex credit facility & eligible Flatex collateral accounts (Coinbase = 0!).
	creditSummary, err := e.computeCreditSummary(ctx, sf, asOfDate)
	if err != nil {
		return nil, SummaryResponse{}, err
	}

	valStatus := "COMPLETE"
	if missingCount > 0 {
		if assetsEUR.IsZero() && positiveCashEUR.IsZero() {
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

	revHash := domain.SHA256Hex([]byte(fmt.Sprintf("%s|%s|%s|%s|%d", sf.key, asOfDate, netStr, grossStr, missingCount)))[:12]

	summary := SummaryResponse{
		Scope:             sf.key,
		Label:             sf.label,
		Subtitle:          sf.subtitle,
		Accounts:          acctNames,
		AsOf:              asOfDate,
		MethodVersion:     MethodVersion,
		ValuationRevision: "val-" + revHash,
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

	// Persist/update active valuation snapshot cleanly so invalidation & fast reads are auditable.
	_ = e.saveSnapshot(ctx, valued, summary)

	return valued, summary, nil
}

type snapshotPayload struct {
	Positions []ValuedPosition `json:"positions"`
	Summary   SummaryResponse  `json:"summary"`
}

func (e *Engine) loadSnapshot(ctx context.Context, scopeKey, asOfDate string) ([]ValuedPosition, SummaryResponse, bool) {
	var raw string
	err := e.store.ReadDB().QueryRowContext(ctx, `
		SELECT payload_json FROM valuation_snapshots
		WHERE scope_key = ? AND as_of_date = ? AND method_version = ? AND valid = 1
		LIMIT 1
	`, scopeKey, asOfDate, MethodVersion).Scan(&raw)
	if err != nil || raw == "" {
		return nil, SummaryResponse{}, false
	}
	var snap snapshotPayload
	if err := json.Unmarshal([]byte(raw), &snap); err != nil || snap.Summary.AsOf == "" {
		return nil, SummaryResponse{}, false
	}
	return snap.Positions, snap.Summary, true
}

func (e *Engine) saveSnapshot(ctx context.Context, positions []ValuedPosition, s SummaryResponse) error {
	payload, err := json.Marshal(snapshotPayload{Positions: positions, Summary: s})
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return e.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			UPDATE valuation_snapshots SET valid = 0
			WHERE scope_key = ? AND as_of_date = ? AND method_version = ? AND valid = 1
		`, s.Scope, s.AsOf, s.MethodVersion); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO valuation_snapshots (
				id, scope_key, as_of_date, method_version, input_revision,
				status, missing_count, stale_count,
				assets_eur, cash_eur, gross_eur, liabilities_eur, net_eur,
				payload_json, valid, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?)
		`, uuid.NewString(), s.Scope, s.AsOf, s.MethodVersion, s.ValuationRevision,
			s.Status, s.MissingCount, s.StaleCount,
			s.AssetsEUR, s.CashEUR, s.GrossEUR, s.LiabilitiesEUR, s.NetEUR,
			string(payload), now)
		return err
	})
}

// GetValidSnapshotCount returns how many valid cached snapshots exist on or after minDate (used in invalidation tests).
func (e *Engine) GetValidSnapshotCount(ctx context.Context, minDate string) (int, error) {
	var count int
	err := e.store.ReadDB().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM valuation_snapshots WHERE valid = 1 AND as_of_date >= ?
	`, minDate).Scan(&count)
	return count, err
}

func (e *Engine) computeCreditSummary(ctx context.Context, sf scopeFilter, asOfDate string) (CreditSummary, error) {
	zero := CreditSummary{
		PreviewOnly:           true,
		RuleVersion:           "SYNTHETIC_M2_PREVIEW",
		CreditIncluded:        false,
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

	var facID, creditAcctID, limitStr, ruleVer string
	err := e.store.ReadDB().QueryRowContext(ctx, `
		SELECT id, credit_account_id, credit_limit, rule_version
		FROM credit_facilities WHERE provider = 'FLATEX' LIMIT 1
	`).Scan(&facID, &creditAcctID, &limitStr, &ruleVer)
	if err == sql.ErrNoRows {
		return zero, nil
	}
	if err != nil {
		return zero, err
	}
	// If this is a custom view that does not include the Flatex credit account, do not include credit.
	if strings.HasPrefix(sf.key, "view:") {
		if _, hasCredit := sf.accountSet[creditAcctID]; !hasCredit {
			return zero, nil
		}
	}

	limitDec, _ := money.Parse(limitStr)

	// Used balance from credit account legs up to asOfDate.
	usedDec := money.Zero()
	cRows, err := e.store.ReadDB().QueryContext(ctx, `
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
	if usedDec.IsNegative() {
		usedDec = usedDec.Abs()
	} else {
		usedDec = money.Zero()
	}

	// Collateral strictly from accounts assigned in credit_facility_collateral_accounts (DB trigger ensures Flatex-only!).
	colRows, err := e.store.ReadDB().QueryContext(ctx, `
		SELECT l.instrument_id, i.asset_class, l.quantity
		FROM credit_facility_collateral_accounts cfa
		JOIN ledger_legs l ON l.account_id = cfa.account_id
		JOIN ledger_events e ON e.id = l.event_id
		JOIN instruments i ON i.id = l.instrument_id
		WHERE cfa.facility_id = ? AND l.leg_role = 'POSITION' AND e.trade_date <= ?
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
		q, _ := money.Parse(qStr)
		cur, ok := qtyByInst[iid]
		if !ok {
			cur = money.Zero()
		}
		qtyByInst[iid], _ = cur.Add(q)
		clsByInst[iid] = cls
	}
	colRows.Close()

	var configuredFactorCount int
	_ = e.store.ReadDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM instrument_lending_factors`).Scan(&configuredFactorCount)

	fallbackRatio := money.MustParse("0.60")
	eligibleCollat := money.Zero()
	for iid, q := range qtyByInst {
		if !q.IsPositive() {
			continue
		}
		rq, err := e.marketdata.ResolveEURPrice(ctx, iid, clsByInst[iid], asOfDate)
		if err != nil || rq.PriceEUR == nil || rq.Quality == marketdata.QualityMissing {
			continue
		}
		mv, _ := q.Mul(*rq.PriceEUR)
		mv, _ = mv.Quantize(money.ScaleSettlement)

		ratio := money.Zero()
		if configuredFactorCount > 0 {
			var fStr string
			v := strings.ToUpper(strings.TrimSpace(rq.Venue))
			err := e.store.ReadDB().QueryRowContext(ctx, `
				SELECT lending_factor FROM instrument_lending_factors
				WHERE instrument_id = ?
				  AND valid_from <= ?
				  AND (valid_to IS NULL OR valid_to = '' OR valid_to >= ?)
				  AND (venue = ? OR venue = '')
				ORDER BY CASE WHEN venue = ? AND venue != '' THEN 0 ELSE 1 END ASC, valid_from DESC
				LIMIT 1
			`, iid, asOfDate, asOfDate, v, v).Scan(&fStr)
			if err == nil && fStr != "" {
				ratio, _ = money.Parse(fStr)
			}
		} else {
			ratio = fallbackRatio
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
	// Subtract latest broker-reported open orders & restrictions if available (keeps /summary aligned with /credit/risk).
	var openResStr, otherRestrStr string
	if err := e.store.ReadDB().QueryRowContext(ctx, `
		SELECT open_orders_reserved_eur, other_restrictions_eur
		FROM credit_facility_external_snapshots
		WHERE facility_id = ? AND as_of <= ?
		ORDER BY as_of DESC, created_at DESC LIMIT 1
	`, facID, asOfDate).Scan(&openResStr, &otherRestrStr); err == nil {
		openRes, _ := money.Parse(openResStr)
		otherRestr, _ := money.Parse(otherRestrStr)
		usedWithRestr, _ := usedDec.Add(openRes)
		usedWithRestr, _ = usedWithRestr.Add(otherRestr)
		headroom, _ := availCov.Sub(usedWithRestr)
		utilPct := money.Zero()
		if availCov.IsPositive() {
			u, _ := usedDec.Div(availCov)
			utilPct, _ = u.Mul(money.MustParse("100"))
		}
		lStr, _ := limitDec.FormatAmount2()
		uStr, _ := usedDec.FormatAmount2()
		ecStr, _ := eligibleCollat.FormatAmount2()
		acStr, _ := availCov.FormatAmount2()
		hrStr, _ := headroom.FormatAmount2()
		upStr, _ := utilPct.FormatAmount2()
		return CreditSummary{
			PreviewOnly:           false,
			RuleVersion:           ruleVer,
			CreditIncluded:        true,
			CreditLimitEUR:        lStr,
			CreditUsedEUR:         uStr,
			EligibleCollateralEUR: ecStr,
			AvailableCoverageEUR:  acStr,
			CreditHeadroomEUR:     hrStr,
			CreditUtilizationPct:  upStr,
		}, nil
	}
	headroom, _ := availCov.Sub(usedDec)
	utilPct := money.Zero()
	if availCov.IsPositive() {
		u, _ := usedDec.Div(availCov)
		utilPct, _ = u.Mul(money.MustParse("100"))
	}

	lStr, _ := limitDec.FormatAmount2()
	uStr, _ := usedDec.FormatAmount2()
	ecStr, _ := eligibleCollat.FormatAmount2()
	acStr, _ := availCov.FormatAmount2()
	hrStr, _ := headroom.FormatAmount2()
	upStr, _ := utilPct.FormatAmount2()

	return CreditSummary{
		PreviewOnly:           true,
		RuleVersion:           ruleVer,
		CreditIncluded:        true,
		CreditLimitEUR:        lStr,
		CreditUsedEUR:         uStr,
		EligibleCollateralEUR: ecStr,
		AvailableCoverageEUR:  acStr,
		CreditHeadroomEUR:     hrStr,
		CreditUtilizationPct:  upStr,
	}, nil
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

// GetPerformance computes deterministic historical EUR series, TWR, IZF/XIRR, and Drawdown over [fromDate..toDate].
func (e *Engine) GetPerformance(ctx context.Context, rawScope, fromDate, toDate string) (PerformanceResponse, error) {
	sf, err := e.resolveScope(ctx, rawScope)
	if err != nil {
		return PerformanceResponse{}, err
	}
	if toDate == "" {
		toDate = time.Now().UTC().Format("2006-01-02")
	}
	if fromDate == "" {
		tTo, _ := time.Parse("2006-01-02", toDate)
		fromDate = tTo.AddDate(-1, 0, 0).Format("2006-01-02")
	}

	// Collect all distinct dates where quotes or ledger events occurred within [fromDate..toDate], always including fromDate and toDate.
	dateSet := map[string]struct{}{fromDate: {}, toDate: {}}
	qRows, err := e.store.ReadDB().QueryContext(ctx, `
		SELECT DISTINCT quote_date FROM price_quotes WHERE quote_date >= ? AND quote_date <= ?
		UNION
		SELECT DISTINCT trade_date FROM ledger_events WHERE trade_date >= ? AND trade_date <= ?
	`, fromDate, toDate, fromDate, toDate)
	if err != nil {
		return PerformanceResponse{}, err
	}
	for qRows.Next() {
		var d string
		if err := qRows.Scan(&d); err == nil && d != "" {
			dateSet[d] = struct{}{}
		}
	}
	qRows.Close()

	dates := make([]string, 0, len(dateSet))
	for d := range dateSet {
		dates = append(dates, d)
	}
	sort.Strings(dates)

	// Cap series points cleanly (preserving first, last, and evenly spaced dates if > 120 dates).
	if len(dates) > 120 {
		sampled := make([]string, 0, 120)
		step := float64(len(dates)-1) / 119.0
		for i := 0; i < 120; i++ {
			idx := int(float64(i)*step + 0.5)
			if idx >= len(dates) {
				idx = len(dates) - 1
			}
			sampled = append(sampled, dates[idx])
		}
		dates = sampled
	}

	// Load external cashflows by date in scope (excluding paired internal transfers inside scope).
	inflowsByDate, outflowsByDate, err := e.externalFlowsByDate(ctx, sf, fromDate, toDate)
	if err != nil {
		return PerformanceResponse{}, err
	}

	// Single chronological pass over ledger legs up to toDate (O(N) instead of O(|dates| * N)) with zero DB writes.
	instruments, err := e.accounts.ListInstruments(ctx)
	if err != nil {
		return PerformanceResponse{}, err
	}
	instByID := make(map[string]account.Instrument, len(instruments))
	for _, inst := range instruments {
		instByID[inst.ID] = inst
	}

	// Pre-scan transfer groups up to toDate so internal transfers inside scope are identified accurately on every date.
	transferGroups := map[string]map[string]struct{}{}
	tgRows, err := e.store.ReadDB().QueryContext(ctx, `
		SELECT e.transfer_group_id, l.account_id
		FROM ledger_legs l
		JOIN ledger_events e ON e.id = l.event_id
		WHERE e.trade_date <= ? AND e.transfer_group_id IS NOT NULL AND e.transfer_group_id != '' AND l.leg_role = 'CASH'
	`, toDate)
	if err != nil {
		return PerformanceResponse{}, err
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

	legRows, err := e.store.ReadDB().QueryContext(ctx, `
		SELECT e.event_type, e.trade_date, e.status, e.transfer_group_id,
		       l.account_id, l.instrument_id, l.leg_role, l.quantity, l.amount, l.currency
		FROM ledger_legs l
		JOIN ledger_events e ON e.id = l.event_id
		WHERE e.trade_date <= ? AND l.leg_role IN ('POSITION', 'CASH')
		ORDER BY e.trade_date ASC, e.created_at ASC, e.id ASC
	`, toDate)
	if err != nil {
		return PerformanceResponse{}, err
	}
	defer legRows.Close()

	type posKey struct{ accountID, instrumentID string }
	qtyByPos := map[posKey]money.Decimal{}
	cashByAcctCcy := map[string]map[string]money.Decimal{}
	investedRunning := money.Zero()

	days := make([]ValuationDayInput, 0, len(dates))
	var xirrFlows []XIRRCashflow
	var initialInvested money.Decimal
	var lastValidNet *money.Decimal

	evalDate := func(i int, d string) error {
		positiveCashEUR := money.Zero()
		liabilitiesEUR := money.Zero()
		for _, acct := range sf.accounts {
			for ccy, bal := range cashByAcctCcy[acct.ID] {
				if bal.IsZero() {
					continue
				}
				balEUR := bal
				if ccy != "EUR" {
					fx, conv, _, _, _, ok, err := e.marketdata.ResolveFX(ctx, ccy, d)
					if err != nil {
						return err
					}
					if !ok {
						continue
					}
					balEUR, err = money.ConvertToEUR(bal, fx, conv, money.ScaleAmount)
					if err != nil {
						return err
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

		assetsEUR := money.Zero()
		openCount := 0
		missingCount := 0
		for k, qty := range qtyByPos {
			if qty.IsZero() {
				continue
			}
			inst, ok := instByID[k.instrumentID]
			if !ok {
				continue
			}
			openCount++
			qResolved, err := e.marketdata.ResolveEURPrice(ctx, inst.ID, string(inst.AssetClass), d)
			if err != nil {
				return err
			}
			if qResolved.Quality == marketdata.QualityMissing || qResolved.PriceEUR == nil {
				missingCount++
				continue
			}
			mv, err := qty.Mul(*qResolved.PriceEUR)
			if err != nil {
				return err
			}
			mv, err = mv.Quantize(money.ScaleSettlement)
			if err != nil {
				return err
			}
			assetsEUR, _ = assetsEUR.Add(mv)
		}

		grossEUR, _ := assetsEUR.Add(positiveCashEUR)
		netEUR, _ := grossEUR.Sub(liabilitiesEUR)

		valStatus := "COMPLETE"
		if openCount > 0 && missingCount == openCount && positiveCashEUR.IsZero() {
			valStatus = "MISSING"
		} else if missingCount > 0 {
			valStatus = "PARTIAL"
		}

		var netPtr *money.Decimal
		if valStatus != "MISSING" {
			nd := netEUR
			netPtr = &nd
			lastValidNet = &nd
		}
		if i == 0 {
			initialInvested = investedRunning
			if netPtr != nil && netPtr.IsPositive() {
				xirrFlows = append(xirrFlows, XIRRCashflow{Date: d, AmountEUR: netPtr.Neg()})
			}
		}

		inflow := inflowsByDate[d]
		outflow := outflowsByDate[d]
		if i == 0 {
			inflow = money.Zero()
			outflow = money.Zero()
		} else {
			if inflow.IsPositive() {
				xirrFlows = append(xirrFlows, XIRRCashflow{Date: d, AmountEUR: inflow.Neg()})
			}
			if outflow.IsPositive() {
				xirrFlows = append(xirrFlows, XIRRCashflow{Date: d, AmountEUR: outflow})
			}
		}

		days = append(days, ValuationDayInput{
			Date:            d,
			NetValueEUR:     netPtr,
			ExternalInflow:  inflow,
			ExternalOutflow: outflow,
		})
		return nil
	}

	dateIdx := 0
	for legRows.Next() {
		var evTypeStr, tradeDate, statusStr, acctID, legRoleStr, amtStr, ccy string
		var groupID, instID, qtyStr sql.NullString
		if err := legRows.Scan(&evTypeStr, &tradeDate, &statusStr, &groupID, &acctID, &instID, &legRoleStr, &qtyStr, &amtStr, &ccy); err != nil {
			return PerformanceResponse{}, err
		}
		for dateIdx < len(dates) && tradeDate > dates[dateIdx] {
			if err := evalDate(dateIdx, dates[dateIdx]); err != nil {
				return PerformanceResponse{}, err
			}
			dateIdx++
		}
		if _, inScope := sf.accountSet[acctID]; !inScope {
			continue
		}
		switch ledger.LegRole(legRoleStr) {
		case ledger.LegPosition:
			if instID.Valid && qtyStr.Valid {
				q, err := money.Parse(qtyStr.String)
				if err != nil {
					return PerformanceResponse{}, err
				}
				k := posKey{acctID, instID.String}
				cur, ok := qtyByPos[k]
				if !ok {
					cur = money.Zero()
				}
				qtyByPos[k], err = cur.Add(q)
				if err != nil {
					return PerformanceResponse{}, err
				}
			}
		case ledger.LegCash:
			amt, err := money.Parse(amtStr)
			if err != nil {
				return PerformanceResponse{}, err
			}
			if _, ok := cashByAcctCcy[acctID]; !ok {
				cashByAcctCcy[acctID] = map[string]money.Decimal{}
			}
			cur, ok := cashByAcctCcy[acctID][ccy]
			if !ok {
				cur = money.Zero()
			}
			cashByAcctCcy[acctID][ccy], err = cur.Add(amt)
			if err != nil {
				return PerformanceResponse{}, err
			}
			if statusStr == "POSTED" && ccy == "EUR" {
				evType := ledger.EventType(evTypeStr)
				switch evType {
				case ledger.EventDeposit, ledger.EventWithdrawal:
					investedRunning, _ = investedRunning.Add(amt)
				case ledger.EventTransfer, ledger.EventTransferIn, ledger.EventTransferOut:
					gid := ""
					if groupID.Valid {
						gid = groupID.String
					}
					if gid == "" || !isInternalTransfer(transferGroups[gid], sf.accountSet) {
						investedRunning, _ = investedRunning.Add(amt)
					}
				}
			}
		}
	}
	if err := legRows.Err(); err != nil {
		return PerformanceResponse{}, err
	}
	for dateIdx < len(dates) {
		if err := evalDate(dateIdx, dates[dateIdx]); err != nil {
			return PerformanceResponse{}, err
		}
		dateIdx++
	}
	if lastValidNet != nil && lastValidNet.IsPositive() {
		xirrFlows = append(xirrFlows, XIRRCashflow{Date: dates[len(dates)-1], AmountEUR: *lastValidNet})
	}

	twrRes, err := ComputeTWRAndDrawdown(days, initialInvested)
	if err != nil {
		return PerformanceResponse{}, err
	}
	xirrRes, err := ComputeXIRR(xirrFlows)
	if err != nil {
		return PerformanceResponse{}, err
	}

	return PerformanceResponse{
		Scope:          sf.key,
		From:           fromDate,
		To:             toDate,
		MethodVersion:  MethodVersion,
		Status:         twrRes.Status,
		TWRPct:         twrRes.TWRPct,
		IZFPct:         xirrRes.IZFPct,
		IZFStatus:      xirrRes.Status,
		IZFReasonCode:  xirrRes.ReasonCode,
		MaxDrawdownPct: twrRes.MaxDrawdownPct,
		Series:         twrRes.Series,
	}, nil
}

func (e *Engine) externalFlowsByDate(ctx context.Context, sf scopeFilter, fromDate, toDate string) (map[string]money.Decimal, map[string]money.Decimal, error) {
	inflows := map[string]money.Decimal{}
	outflows := map[string]money.Decimal{}

	rows, err := e.store.ReadDB().QueryContext(ctx, `
		SELECT e.event_type, e.trade_date, e.transfer_group_id, l.account_id, l.amount
		FROM ledger_events e
		JOIN ledger_legs l ON l.event_id = e.id
		WHERE e.status = 'POSTED'
		  AND l.leg_role = 'CASH'
		  AND l.currency = 'EUR'
		  AND e.trade_date >= ? AND e.trade_date <= ?
		  AND e.event_type IN ('DEPOSIT', 'WITHDRAWAL', 'TRANSFER', 'TRANSFER_IN', 'TRANSFER_OUT')
	`, fromDate, toDate)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	type rec struct {
		evType  ledger.EventType
		date    string
		groupID string
		acctID  string
		amt     money.Decimal
	}
	var list []rec
	groups := map[string]map[string]struct{}{}
	for rows.Next() {
		var et, dt, aid, amtStr string
		var gid sql.NullString
		if err := rows.Scan(&et, &dt, &gid, &aid, &amtStr); err != nil {
			return nil, nil, err
		}
		d, _ := money.Parse(amtStr)
		g := ""
		if gid.Valid {
			g = gid.String
			if _, ok := groups[g]; !ok {
				groups[g] = map[string]struct{}{}
			}
			groups[g][aid] = struct{}{}
		}
		list = append(list, rec{ledger.EventType(et), dt, g, aid, d})
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}

	for _, r := range list {
		if _, ok := sf.accountSet[r.acctID]; !ok {
			continue
		}
		if r.groupID != "" && isInternalTransfer(groups[r.groupID], sf.accountSet) {
			continue
		}
		if r.amt.IsPositive() {
			cur, ok := inflows[r.date]
			if !ok {
				cur = money.Zero()
			}
			inflows[r.date], _ = cur.Add(r.amt)
		} else if r.amt.IsNegative() {
			cur, ok := outflows[r.date]
			if !ok {
				cur = money.Zero()
			}
			outflows[r.date], _ = cur.Add(r.amt.Abs())
		}
	}
	return inflows, outflows, nil
}

// GetIncome aggregates booked dividends (gross, tax, net) by year and month strictly in apd/v3.
func (e *Engine) GetIncome(ctx context.Context, rawScope string) (IncomeResponse, error) {
	sf, err := e.resolveScope(ctx, rawScope)
	if err != nil {
		return IncomeResponse{}, err
	}
	rows, err := e.store.ReadDB().QueryContext(ctx, `
		SELECT e.trade_date, l.account_id, l.leg_role, l.amount
		FROM ledger_events e
		JOIN ledger_legs l ON l.event_id = e.id
		WHERE e.status = 'POSTED'
		  AND e.event_type = 'DIVIDEND'
		  AND l.currency = 'EUR'
	`)
	if err != nil {
		return IncomeResponse{}, err
	}
	defer rows.Close()

	type yrAgg struct {
		months [12]money.Decimal
		gross  money.Decimal
		tax    money.Decimal
		net    money.Decimal
	}
	byYear := map[int]*yrAgg{}

	for rows.Next() {
		var dt, aid, role, amtStr string
		if err := rows.Scan(&dt, &aid, &role, &amtStr); err != nil {
			return IncomeResponse{}, err
		}
		if _, ok := sf.accountSet[aid]; !ok {
			continue
		}
		t, err := time.Parse("2006-01-02", dt)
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
		d, _ := money.Parse(amtStr)
		switch ledger.LegRole(role) {
		case ledger.LegGrossIncome:
			agg.gross, _ = agg.gross.Add(d)
		case ledger.LegTax:
			agg.tax, _ = agg.tax.Add(d)
		case ledger.LegCash:
			agg.net, _ = agg.net.Add(d)
			agg.months[m], _ = agg.months[m].Add(d)
		case ledger.LegPosition:
			// Crypto staking rewards settled in crypto (EUR fair value on reward date)
			agg.net, _ = agg.net.Add(d.Abs())
			agg.months[m], _ = agg.months[m].Add(d.Abs())
		}
	}
	if err := rows.Err(); err != nil {
		return IncomeResponse{}, err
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
	return IncomeResponse{Scope: sf.key, MethodVersion: MethodVersion, Years: out}, nil
}

// GetCreditDetail returns the Flatex credit overview with eligible Flatex collateral vs excluded Coinbase assets.
func (e *Engine) GetCreditDetail(ctx context.Context, rawScope, asOfDate string) (CreditDetailResponse, error) {
	allPos, allSum, err := e.EvaluatePositions(ctx, "all", asOfDate)
	if err != nil {
		return CreditDetailResponse{}, err
	}
	_, cbSum, err := e.EvaluatePositions(ctx, "coinbase", asOfDate)
	if err != nil {
		return CreditDetailResponse{}, err
	}

	var eligible []CreditCollateralItem
	var excluded []ExcludedCollateralItem

	ratio := money.MustParse("0.60")
	for _, p := range allPos {
		if p.Status != "OPEN" || p.MarketValueEUR == nil {
			continue
		}
		if p.CollateralEligible && p.Provider == account.ProviderFlatex {
			mv, _ := money.Parse(*p.MarketValueEUR)
			cv, _ := mv.Mul(ratio)
			cvStr, _ := cv.FormatAmount2()
			eligible = append(eligible, CreditCollateralItem{
				InstrumentID:       p.InstrumentID,
				Name:               p.Name,
				AccountName:        p.AccountName,
				MarketValueEUR:     *p.MarketValueEUR,
				LendingRatioPct:    p.LendingRatioPct,
				CollateralValueEUR: cvStr,
			})
		} else if p.Provider == account.ProviderCoinbase {
			excluded = append(excluded, ExcludedCollateralItem{
				Name:        p.Name,
				AccountName: p.AccountName,
				ValueEUR:    *p.MarketValueEUR,
				Reason:      "Coinbase · Nicht beleihbar",
			})
		}
	}
	cbCash, _ := money.Parse(cbSum.CashEUR)
	if cbCash.IsPositive() {
		excluded = append(excluded, ExcludedCollateralItem{
			Name:        "Coinbase EUR Cash",
			AccountName: "Coinbase",
			ValueEUR:    cbSum.CashEUR,
			Reason:      "Coinbase · Nicht beleihbar",
		})
	}

	sc := strings.ToLower(strings.TrimSpace(rawScope))
	if sc == "" {
		sc = "all"
	}
	return CreditDetailResponse{
		Scope:             sc,
		AsOf:              allSum.AsOf,
		Summary:           allSum.Credit,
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
