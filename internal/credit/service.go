package credit

import (
	"context"
	"database/sql"
	"encoding/json"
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
	marketdata *marketdata.Service
}

func NewService(store *db.Store, acctSvc *account.Service, mdSvc *marketdata.Service) *Service {
	return &Service{
		store:      store,
		accounts:   acctSvc,
		marketdata: mdSvc,
	}
}

// --- Configuration CRUD (Lending Factors, Interest Rates, Broker-Reported Snapshots, Scenarios) ---

func (s *Service) UpsertLendingFactor(ctx context.Context, in UpsertLendingFactorInput) (LendingFactorRule, error) {
	if strings.TrimSpace(in.InstrumentID) == "" {
		return LendingFactorRule{}, domain.ValidationError("MISSING_INSTRUMENT_ID", "instrumentId is required")
	}
	inst, err := s.accounts.GetInstrument(ctx, in.InstrumentID)
	if err != nil {
		return LendingFactorRule{}, err
	}
	if inst.AssetClass == account.AssetClassCrypto {
		return LendingFactorRule{}, domain.ValidationError("COINBASE_COLLATERAL_FORBIDDEN",
			"Crypto assets cannot receive a Flatex collateral lending factor")
	}
	pctDec, err := money.Parse(in.LendingPct)
	if err != nil || pctDec.IsNegative() || pctDec.Compare(money.MustParse("100")) > 0 {
		return LendingFactorRule{}, domain.ValidationError("INVALID_LENDING_PCT", "lendingPct must be between 0 and 100")
	}
	factorDec, err := pctDec.Div(money.MustParse("100"))
	if err != nil {
		return LendingFactorRule{}, err
	}
	factorDec, err = factorDec.Quantize(4)
	if err != nil {
		return LendingFactorRule{}, err
	}
	validFrom := strings.TrimSpace(in.ValidFrom)
	if len(validFrom) != 10 {
		return LendingFactorRule{}, domain.ValidationError("INVALID_VALID_FROM", "validFrom must be YYYY-MM-DD")
	}
	src := in.RuleSource
	if src == "" {
		src = RuleSourceUserConfigured
	}
	if src != RuleSourceContractConfirmed && src != RuleSourceUserConfigured && src != RuleSourceUnconfirmedModel {
		return LendingFactorRule{}, domain.ValidationError("INVALID_RULE_SOURCE", "invalid ruleSource")
	}
	venue := strings.ToUpper(strings.TrimSpace(in.Venue))
	now := time.Now().UTC().Format(time.RFC3339Nano)
	id := uuid.NewString()
	factorStr := factorDec.CanonicalString()

	err = s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO instrument_lending_factors (
				id, instrument_id, venue, lending_factor, rule_source, valid_from, valid_to, notes, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(instrument_id, venue, valid_from) DO UPDATE SET
				lending_factor = excluded.lending_factor,
				rule_source = excluded.rule_source,
				valid_to = excluded.valid_to,
				notes = excluded.notes
		`, id, inst.ID, venue, factorStr, string(src), validFrom, in.ValidTo, strings.TrimSpace(in.Notes), now)
		if err != nil {
			return err
		}
		// Invalidate valuation snapshots from validFrom onward and bump persistent input_revision (K11).
		if _, err := tx.ExecContext(ctx, `UPDATE valuation_snapshots SET valid = 0 WHERE as_of_date >= ? AND valid = 1`, validFrom); err != nil {
			return err
		}
		_, err = db.BumpInputRevisionTx(ctx, tx)
		return err
	})
	if err != nil {
		return LendingFactorRule{}, err
	}
	pctStr, _ := pctDec.FormatAmount2()
	return LendingFactorRule{
		ID:            id,
		InstrumentID:  inst.ID,
		ISIN:          inst.ISIN,
		Instrument:    inst.Name,
		Venue:         venue,
		LendingFactor: factorStr,
		LendingPct:    pctStr,
		RuleSource:    src,
		ValidFrom:     validFrom,
		ValidTo:       in.ValidTo,
		Notes:         strings.TrimSpace(in.Notes),
		CreatedAt:     now,
	}, nil
}

func (s *Service) ListLendingFactors(ctx context.Context) ([]LendingFactorRule, error) {
	rows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT lf.id, lf.instrument_id, i.isin, i.name, lf.venue, lf.lending_factor,
		       lf.rule_source, lf.valid_from, lf.valid_to, COALESCE(lf.notes, ''), lf.created_at
		FROM instrument_lending_factors lf
		JOIN instruments i ON i.id = lf.instrument_id
		ORDER BY i.name ASC, lf.valid_from DESC, lf.venue ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LendingFactorRule{}
	for rows.Next() {
		var r LendingFactorRule
		var src string
		if err := rows.Scan(&r.ID, &r.InstrumentID, &r.ISIN, &r.Instrument, &r.Venue, &r.LendingFactor,
			&src, &r.ValidFrom, &r.ValidTo, &r.Notes, &r.CreatedAt); err != nil {
			return nil, err
		}
		r.RuleSource = RuleSource(src)
		fd, _ := money.Parse(r.LendingFactor)
		pd, _ := fd.Mul(money.MustParse("100"))
		r.LendingPct, _ = pd.FormatAmount2()
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Service) UpsertInterestRate(ctx context.Context, in UpsertInterestRateInput) (InterestRateRule, error) {
	facID := strings.TrimSpace(in.FacilityID)
	if facID == "" {
		f, err := s.getPrimaryFlatexFacility(ctx)
		if err != nil {
			return InterestRateRule{}, err
		}
		facID = f.id
	}
	rateDec, err := money.Parse(in.AnnualRatePct)
	if err != nil || rateDec.IsNegative() || rateDec.Compare(money.MustParse("50")) > 0 {
		return InterestRateRule{}, domain.ValidationError("INVALID_INTEREST_RATE", "annualRatePct must be between 0 and 50")
	}
	validFrom := strings.TrimSpace(in.ValidFrom)
	if len(validFrom) != 10 {
		return InterestRateRule{}, domain.ValidationError("INVALID_VALID_FROM", "validFrom must be YYYY-MM-DD")
	}
	src := in.RuleSource
	if src == "" {
		src = RuleSourceUserConfigured
	}
	rateStr, _ := rateDec.FormatAmount2()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	id := uuid.NewString()

	err = s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO credit_facility_rates (id, facility_id, annual_rate_pct, rate_source, valid_from, valid_to, notes, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(facility_id, valid_from) DO UPDATE SET
				annual_rate_pct = excluded.annual_rate_pct,
				rate_source = excluded.rate_source,
				valid_to = excluded.valid_to,
				notes = excluded.notes
		`, id, facID, rateStr, string(src), validFrom, in.ValidTo, strings.TrimSpace(in.Notes), now)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE valuation_snapshots SET valid = 0 WHERE as_of_date >= ? AND valid = 1`, validFrom); err != nil {
			return err
		}
		_, err = db.BumpInputRevisionTx(ctx, tx)
		return err
	})
	if err != nil {
		return InterestRateRule{}, err
	}
	return InterestRateRule{
		ID: id, FacilityID: facID, AnnualRatePct: rateStr, RuleSource: src,
		ValidFrom: validFrom, ValidTo: in.ValidTo, Notes: strings.TrimSpace(in.Notes), CreatedAt: now,
	}, nil
}

func (s *Service) UpsertReportedSnapshot(ctx context.Context, in UpsertReportedSnapshotInput) (BrokerReportedSnapshot, error) {
	facID := strings.TrimSpace(in.FacilityID)
	if facID == "" {
		f, err := s.getPrimaryFlatexFacility(ctx)
		if err != nil {
			return BrokerReportedSnapshot{}, err
		}
		facID = f.id
	}
	repDec, err := money.Parse(in.ReportedAvailableEUR)
	if err != nil {
		return BrokerReportedSnapshot{}, domain.ValidationError("INVALID_REPORTED_AMOUNT", "reportedAvailableEur must be valid decimal")
	}
	openDec := parseZeroable(in.OpenOrdersReservedEUR)
	otherDec := parseZeroable(in.OtherRestrictionsEUR)
	if openDec.IsNegative() || otherDec.IsNegative() {
		return BrokerReportedSnapshot{}, domain.ValidationError("INVALID_RESTRICTIONS", "reserved and restriction amounts cannot be negative")
	}
	asOf := strings.TrimSpace(in.AsOf)
	if len(asOf) != 10 {
		asOf = time.Now().UTC().Format("2006-01-02")
	}
	label := strings.TrimSpace(in.SourceLabel)
	if label == "" {
		label = "Flatex Web/App Meldung (manuell erfasst)"
	}
	repStr, _ := repDec.FormatAmount2()
	openStr, _ := openDec.FormatAmount2()
	otherStr, _ := otherDec.FormatAmount2()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	id := uuid.NewString()

	err = s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO credit_facility_external_snapshots (
				id, facility_id, as_of, reported_available_eur, open_orders_reserved_eur,
				other_restrictions_eur, source_label, notes, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, id, facID, asOf, repStr, openStr, otherStr, label, strings.TrimSpace(in.Notes), now)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE valuation_snapshots SET valid = 0 WHERE as_of_date >= ? AND valid = 1`, asOf); err != nil {
			return err
		}
		_, err = db.BumpInputRevisionTx(ctx, tx)
		return err
	})
	if err != nil {
		return BrokerReportedSnapshot{}, err
	}
	return BrokerReportedSnapshot{
		ID: id, FacilityID: facID, Available: true, AsOf: asOf,
		ReportedAvailableEUR: &repStr, OpenOrdersReservedEUR: openStr, OtherRestrictionsEUR: otherStr,
		SourceLabel: label, Notes: strings.TrimSpace(in.Notes), CreatedAt: now,
	}, nil
}

func (s *Service) ListScenarios(ctx context.Context) ([]SavedStressScenario, error) {
	rows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT id, name, COALESCE(description, ''), config_json, is_preset, created_at, updated_at
		FROM credit_stress_scenarios
		ORDER BY is_preset DESC, created_at ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SavedStressScenario{}
	for rows.Next() {
		var sc SavedStressScenario
		var cfgRaw string
		var isPreset int
		if err := rows.Scan(&sc.ID, &sc.Name, &sc.Description, &cfgRaw, &isPreset, &sc.CreatedAt, &sc.UpdatedAt); err != nil {
			return nil, err
		}
		sc.IsPreset = isPreset == 1
		_ = json.Unmarshal([]byte(cfgRaw), &sc.Config)
		out = append(out, sc)
	}
	return out, rows.Err()
}

func (s *Service) UpsertScenario(ctx context.Context, in UpsertStressScenarioInput) (SavedStressScenario, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return SavedStressScenario{}, domain.ValidationError("INVALID_SCENARIO_NAME", "scenario name is required")
	}
	cfgBytes, err := json.Marshal(in.Config)
	if err != nil {
		return SavedStressScenario{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	id := uuid.NewString()
	presetInt := 0
	if in.IsPreset {
		presetInt = 1
	}
	err = s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO credit_stress_scenarios (id, name, description, config_json, is_preset, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(name) DO UPDATE SET
				description = excluded.description,
				config_json = excluded.config_json,
				updated_at = excluded.updated_at
		`, id, name, strings.TrimSpace(in.Description), string(cfgBytes), presetInt, now, now)
		return err
	})
	if err != nil {
		return SavedStressScenario{}, err
	}
	var out SavedStressScenario
	var cfgRaw string
	var pInt int
	err = s.store.ReadDB().QueryRowContext(ctx, `
		SELECT id, name, COALESCE(description, ''), config_json, is_preset, created_at, updated_at
		FROM credit_stress_scenarios WHERE name = ?
	`, name).Scan(&out.ID, &out.Name, &out.Description, &cfgRaw, &pInt, &out.CreatedAt, &out.UpdatedAt)
	out.IsPreset = pInt == 1
	_ = json.Unmarshal([]byte(cfgRaw), &out.Config)
	return out, err
}

func (s *Service) DeleteScenario(ctx context.Context, id string) error {
	return s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM credit_stress_scenarios WHERE id = ? AND is_preset = 0`, id)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return domain.NotFoundError("SCENARIO_NOT_FOUND", "custom stress scenario not found (presets cannot be deleted)")
		}
		return nil
	})
}

// --- Core Deterministic Credit, Collateral & History Engine (ReadDB only!) ---

type flatexFacilityRow struct {
	id              string
	name            string
	creditAccountID string
	creditLimit     money.Decimal
	ruleVersion     string
	collateralAccts map[string]bool
}

func (s *Service) getPrimaryFlatexFacility(ctx context.Context) (flatexFacilityRow, error) {
	var f flatexFacilityRow
	var limitStr string
	err := s.store.ReadDB().QueryRowContext(ctx, `
		SELECT id, name, credit_account_id, credit_limit, rule_version
		FROM credit_facilities WHERE provider = 'FLATEX' LIMIT 1
	`).Scan(&f.id, &f.name, &f.creditAccountID, &limitStr, &f.ruleVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return flatexFacilityRow{}, domain.NotFoundError("CREDIT_FACILITY_NOT_FOUND", "no Flatex credit facility configured")
	}
	if err != nil {
		return flatexFacilityRow{}, err
	}
	f.creditLimit, _ = money.Parse(limitStr)
	f.collateralAccts = map[string]bool{}
	rows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT cfa.account_id
		FROM credit_facility_collateral_accounts cfa
		JOIN accounts a ON a.id = cfa.account_id
		WHERE cfa.facility_id = ?
		  AND a.provider = 'FLATEX'
		  AND a.collateral_eligible = 1
		  AND a.account_type IN ('DEPOT', 'CASH')
	`, f.id)
	if err != nil {
		return flatexFacilityRow{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var aid string
		if err := rows.Scan(&aid); err == nil {
			f.collateralAccts[aid] = true
		}
	}
	return f, rows.Err()
}

type resolvedFactor struct {
	found      bool
	factor     money.Decimal // 0..1
	pct        money.Decimal // 0..100
	ruleSource RuleSource
	validFrom  string
	venue      string
}

// ResolveLendingFactorAt looks up the active lending factor for an instrument (+ optional venue) on asOfDate.
// Venue-specific rules take priority over instrument-wide rules (venue = '').
// NEVER invents a default lending factor if none is configured!
func (s *Service) ResolveLendingFactorAt(ctx context.Context, instrumentID, venue, asOfDate string) (resolvedFactor, error) {
	v := strings.ToUpper(strings.TrimSpace(venue))
	rows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT venue, lending_factor, rule_source, valid_from
		FROM instrument_lending_factors
		WHERE instrument_id = ?
		  AND valid_from <= ?
		  AND (valid_to IS NULL OR valid_to = '' OR valid_to >= ?)
		  AND (venue = ? OR venue = '')
		ORDER BY CASE WHEN venue = ? AND venue != '' THEN 0 ELSE 1 END ASC, valid_from DESC
		LIMIT 1
	`, instrumentID, asOfDate, asOfDate, v, v)
	if err != nil {
		return resolvedFactor{}, err
	}
	defer rows.Close()
	if !rows.Next() {
		return resolvedFactor{found: false}, nil
	}
	var rv, fStr, src, vf string
	if err := rows.Scan(&rv, &fStr, &src, &vf); err != nil {
		return resolvedFactor{}, err
	}
	fDec, err := money.Parse(fStr)
	if err != nil {
		return resolvedFactor{}, err
	}
	pDec, _ := fDec.Mul(money.MustParse("100"))
	return resolvedFactor{
		found:      true,
		factor:     fDec,
		pct:        pDec,
		ruleSource: RuleSource(src),
		validFrom:  vf,
		venue:      rv,
	}, nil
}

// GetCollateral returns the per-position Flatex collateral valuation and strictly separated Coinbase exclusions.
func (s *Service) GetCollateral(ctx context.Context, asOfDate string) (CollateralResponse, error) {
	if strings.TrimSpace(asOfDate) == "" {
		asOfDate = time.Now().UTC().Format("2006-01-02")
	}
	fac, err := s.getPrimaryFlatexFacility(ctx)
	if err != nil {
		return CollateralResponse{}, err
	}

	accts, err := s.accounts.ListAccounts(ctx)
	if err != nil {
		return CollateralResponse{}, err
	}
	acctByID := map[string]account.Account{}
	for _, a := range accts {
		acctByID[a.ID] = a
	}

	insts, err := s.accounts.ListInstruments(ctx)
	if err != nil {
		return CollateralResponse{}, err
	}
	instByID := map[string]account.Instrument{}
	for _, i := range insts {
		instByID[i.ID] = i
	}

	// Aggregate exact quantities and Coinbase cash up to asOfDate using apd/v3 (never SQL SUM).
	type posKey struct{ accountID, instrumentID string }
	qtyByPos := map[posKey]money.Decimal{}
	cbCashEUR := money.Zero()

	rows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT l.account_id, l.instrument_id, l.leg_role, l.quantity, l.amount, l.currency
		FROM ledger_legs l
		JOIN ledger_events e ON e.id = l.event_id
		WHERE e.trade_date <= ? AND l.leg_role IN ('POSITION', 'CASH')
	`, asOfDate)
	if err != nil {
		return CollateralResponse{}, err
	}
	for rows.Next() {
		var aid, role, amtStr, ccy string
		var iid, qStr sql.NullString
		if err := rows.Scan(&aid, &iid, &role, &qStr, &amtStr, &ccy); err != nil {
			rows.Close()
			return CollateralResponse{}, err
		}
		acct, ok := acctByID[aid]
		if !ok {
			continue
		}
		if ledger.LegRole(role) == ledger.LegPosition && iid.Valid && qStr.Valid {
			q, _ := money.Parse(qStr.String)
			k := posKey{aid, iid.String}
			cur, ok := qtyByPos[k]
			if !ok {
				cur = money.Zero()
			}
			qtyByPos[k], _ = cur.Add(q)
		} else if ledger.LegRole(role) == ledger.LegCash && acct.Provider == account.ProviderCoinbase && ccy == "EUR" {
			d, _ := money.Parse(amtStr)
			cbCashEUR, _ = cbCashEUR.Add(d)
		}
	}
	rows.Close()
	if cbCashEUR.IsNegative() {
		cbCashEUR = money.Zero()
	}

	eligibleMarketTotal := money.Zero()
	totalCollateral := money.Zero()
	excludedCoinbaseAssets := money.Zero()
	missingQuotes := 0
	staleQuotes := 0
	missingFactors := 0
	unconfirmedRules := 0

	var eligibleList []CollateralPosition
	var excludedList []CollateralPosition
	var warnings []string

	for k, qty := range qtyByPos {
		if qty.IsZero() || qty.IsNegative() {
			continue
		}
		acct := acctByID[k.accountID]
		inst, ok := instByID[k.instrumentID]
		if !ok {
			continue
		}
		qRes, err := s.marketdata.ResolveEURPrice(ctx, inst.ID, string(inst.AssetClass), asOfDate)
		if err != nil {
			return CollateralResponse{}, err
		}

		var priceStr, mvStr *string
		var mvDec money.Decimal
		hasMV := false
		if qRes.PriceEUR != nil && qRes.Quality != marketdata.QualityMissing {
			ps, _ := qRes.PriceEUR.FormatAmount2()
			priceStr = &ps
			mv, _ := qty.Mul(*qRes.PriceEUR)
			mv, _ = mv.Quantize(money.ScaleSettlement)
			mvDec = mv
			ms, _ := mv.FormatAmount2()
			mvStr = &ms
			hasMV = true
		}

		ticker := shortTickerOf(inst)
		var cryptoID *string
		if inst.CryptoNetwork != nil && inst.CryptoAssetID != nil {
			cid := strings.ToLower(*inst.CryptoNetwork) + ":" + *inst.CryptoAssetID
			cryptoID = &cid
		}
		qtyFmt, _ := qty.Quantize(int32(inst.QuantityScale))

		// Strict Flatex-only collateral check (both account provider & facility collateral assignment).
		isEligibleAccount := acct.Provider == account.ProviderFlatex &&
			acct.CollateralEligible &&
			fac.collateralAccts[acct.ID] &&
			inst.AssetClass != account.AssetClassCrypto

		if !isEligibleAccount {
			if acct.Provider == account.ProviderCoinbase && hasMV {
				excludedCoinbaseAssets, _ = excludedCoinbaseAssets.Add(mvDec)
			}
			zeroPct := "0.00"
			reason := "ACCOUNT_NOT_ASSIGNED_AS_COLLATERAL"
			if acct.Provider == account.ProviderCoinbase || inst.AssetClass == account.AssetClassCrypto {
				reason = "COINBASE_EXCLUDED_BY_CONTRACT_AND_DB"
			}
			excludedList = append(excludedList, CollateralPosition{
				InstrumentID:        inst.ID,
				Name:                inst.Name,
				ShortTicker:         ticker,
				ISIN:                inst.ISIN,
				CryptoID:            cryptoID,
				AccountID:           acct.ID,
				AccountName:         acct.Name,
				Provider:            string(acct.Provider),
				AssetClass:          string(inst.AssetClass),
				Venue:               qRes.Venue,
				Quantity:            qtyFmt.CanonicalString(),
				QuantityScale:       inst.QuantityScale,
				PriceEUR:            priceStr,
				QuoteDate:           qRes.QuoteDate,
				QuoteQuality:        qRes.Quality,
				MarketValueEUR:      mvStr,
				LendingFactorStatus: "EXCLUDED",
				LendingFactorPct:    &zeroPct,
				CollateralValueEUR:  "0.00",
				CollateralSharePct:  "0.00",
				Eligible:            false,
				ExclusionReason:     reason,
			})
			continue
		}

		// Eligible Flatex position: resolve versioned lending factor strictly without inventing defaults.
		rf, err := s.ResolveLendingFactorAt(ctx, inst.ID, qRes.Venue, asOfDate)
		if err != nil {
			return CollateralResponse{}, err
		}

		factorStatus := "MISSING"
		var factorPctStr *string
		var factorSrc, factorVF string
		colVal := money.Zero()

		if qRes.Quality == marketdata.QualityMissing || !hasMV {
			missingQuotes++
			warnings = append(warnings, fmt.Sprintf("%s: Kurs fehlt am %s — Beleihungswert konservativ 0,00 €.", inst.Name, asOfDate))
		} else {
			if qRes.Quality == marketdata.QualityStale {
				staleQuotes++
				warnings = append(warnings, fmt.Sprintf("%s: Kurs veraltet (Stand %s) — Beleihungswert unter Vorbehalt.", inst.Name, qRes.QuoteDate))
			}
			eligibleMarketTotal, _ = eligibleMarketTotal.Add(mvDec)
		}

		if !rf.found {
			missingFactors++
			warnings = append(warnings, fmt.Sprintf("%s: Kein Beleihungsfaktor konfiguriert — Position wird mit 0,00 € angesetzt.", inst.Name))
		} else {
			fp, _ := rf.pct.FormatAmount2()
			factorPctStr = &fp
			factorSrc = string(rf.ruleSource)
			factorVF = rf.validFrom
			if rf.ruleSource == RuleSourceUnconfirmedModel {
				factorStatus = "UNCONFIRMED"
				unconfirmedRules++
			} else {
				factorStatus = "CONFIGURED"
			}
			if hasMV {
				cv, _ := mvDec.Mul(rf.factor)
				cv, _ = cv.Quantize(money.ScaleSettlement)
				colVal = cv
				totalCollateral, _ = totalCollateral.Add(cv)
			}
		}

		cvStr, _ := colVal.FormatAmount2()
		eligibleList = append(eligibleList, CollateralPosition{
			InstrumentID:         inst.ID,
			Name:                 inst.Name,
			ShortTicker:          ticker,
			ISIN:                 inst.ISIN,
			AccountID:            acct.ID,
			AccountName:          acct.Name,
			Provider:             string(acct.Provider),
			AssetClass:           string(inst.AssetClass),
			Venue:                qRes.Venue,
			Quantity:             qtyFmt.CanonicalString(),
			QuantityScale:        inst.QuantityScale,
			PriceEUR:             priceStr,
			QuoteDate:            qRes.QuoteDate,
			QuoteQuality:         qRes.Quality,
			MarketValueEUR:       mvStr,
			LendingFactorStatus:  factorStatus,
			LendingFactorPct:     factorPctStr,
			LendingFactorSource:  factorSrc,
			LendingFactorValidAt: factorVF,
			CollateralValueEUR:   cvStr,
			CollateralSharePct:   "0.00",
			Eligible:             true,
		})
	}

	// Compute collateral shares & sort descending by collateral value then name.
	for i := range eligibleList {
		if totalCollateral.IsPositive() {
			cv, _ := money.Parse(eligibleList[i].CollateralValueEUR)
			sh, _ := cv.Div(totalCollateral)
			sh, _ = sh.Mul(money.MustParse("100"))
			eligibleList[i].CollateralSharePct, _ = sh.FormatAmount2()
		}
	}
	sort.Slice(eligibleList, func(i, j int) bool {
		ci, _ := money.Parse(eligibleList[i].CollateralValueEUR)
		cj, _ := money.Parse(eligibleList[j].CollateralValueEUR)
		if cmp := ci.Compare(cj); cmp != 0 {
			return cmp > 0
		}
		return eligibleList[i].Name < eligibleList[j].Name
	})
	sort.Slice(excludedList, func(i, j int) bool {
		return excludedList[i].Name < excludedList[j].Name
	})

	avgPct := "0.00"
	if eligibleMarketTotal.IsPositive() {
		r, _ := totalCollateral.Div(eligibleMarketTotal)
		r, _ = r.Mul(money.MustParse("100"))
		avgPct, _ = r.FormatAmount2()
	}

	dataStatus := "COMPLETE"
	if missingQuotes > 0 || missingFactors > 0 || staleQuotes > 0 {
		dataStatus = "PARTIAL"
	} else if unconfirmedRules > 0 {
		dataStatus = "UNCONFIRMED_RULES"
	}

	emStr, _ := eligibleMarketTotal.FormatAmount2()
	tcStr, _ := totalCollateral.FormatAmount2()
	cbAssetsStr, _ := excludedCoinbaseAssets.FormatAmount2()
	cbCashStr, _ := cbCashEUR.FormatAmount2()
	if eligibleList == nil {
		eligibleList = []CollateralPosition{}
	}
	if excludedList == nil {
		excludedList = []CollateralPosition{}
	}
	if warnings == nil {
		warnings = []string{}
	}

	return CollateralResponse{
		AsOf:                     asOfDate,
		MethodVersion:            MethodVersion,
		FacilityID:               fac.id,
		FacilityName:             fac.name,
		DataStatus:               dataStatus,
		MissingQuoteCount:        missingQuotes,
		StaleQuoteCount:          staleQuotes,
		MissingLendingFactorCnt:  missingFactors,
		UnconfirmedRuleCount:     unconfirmedRules,
		EligibleMarketValueEUR:   emStr,
		TotalCollateralValueEUR:  tcStr,
		WeightedAvgLendingPct:    avgPct,
		ExcludedCoinbaseValueEUR: cbAssetsStr,
		ExcludedCoinbaseCashEUR:  cbCashStr,
		EligiblePositions:        eligibleList,
		ExcludedPositions:        excludedList,
		Warnings:                 warnings,
	}, nil
}

// GetCreditRisk computes the complete deterministic 3-layer credit risk report:
// Calculated Model vs. Broker-Reported Availability vs. Interest & Cost Projection.
func (s *Service) GetCreditRisk(ctx context.Context, asOfDate string) (CreditRiskResponse, error) {
	if strings.TrimSpace(asOfDate) == "" {
		asOfDate = time.Now().UTC().Format("2006-01-02")
	}
	fac, err := s.getPrimaryFlatexFacility(ctx)
	if err != nil {
		return CreditRiskResponse{}, err
	}
	col, err := s.GetCollateral(ctx, asOfDate)
	if err != nil {
		return CreditRiskResponse{}, err
	}

	bookedCredit, bookedInterest, bookedFees, err := s.queryCreditBalancesAndCosts(ctx, fac.creditAccountID, asOfDate)
	if err != nil {
		return CreditRiskResponse{}, err
	}

	grossPortfolio, netPortfolio, err := s.queryPortfolioGrossAndNet(ctx, asOfDate, col)
	if err != nil {
		return CreditRiskResponse{}, err
	}

	reported, err := s.latestReportedSnapshot(ctx, fac.id, asOfDate)
	if err != nil {
		return CreditRiskResponse{}, err
	}

	openReserved := parseZeroable(reported.OpenOrdersReservedEUR)
	otherRestr := parseZeroable(reported.OtherRestrictionsEUR)
	totalCollateral, _ := money.Parse(col.TotalCollateralValueEUR)
	eligibleMV, _ := money.Parse(col.EligibleMarketValueEUR)

	calc := buildCalculatedModel(fac.creditLimit, eligibleMV, totalCollateral, bookedCredit, openReserved, otherRestr, reported.Available, col.WeightedAvgLendingPct, grossPortfolio, netPortfolio, col.ExcludedCoinbaseValueEUR, col.ExcludedCoinbaseCashEUR)

	if reported.Available && reported.ReportedAvailableEUR != nil {
		repDec, _ := money.Parse(*reported.ReportedAvailableEUR)
		calcAvail, _ := money.Parse(calc.AvailableCreditEUR)
		delta, _ := repDec.Sub(calcAvail)
		dStr, _ := delta.FormatAmount2()
		reported.DeltaToCalculatedEUR = &dStr
	}

	rate, rateFound, err := s.activeInterestRate(ctx, fac.id, asOfDate)
	if err != nil {
		return CreditRiskResponse{}, err
	}
	biStr, _ := bookedInterest.FormatAmount2()
	bfStr, _ := bookedFees.FormatAmount2()
	ic := InterestAndCostSummary{
		BookedInterestEUR:   biStr,
		BookedCreditFeesEUR: bfStr,
	}
	var unconfirmedNotices []string
	if col.UnconfirmedRuleCount > 0 {
		unconfirmedNotices = append(unconfirmedNotices,
			fmt.Sprintf("%d Beleihungsfaktor(en) sind als unverbindliches Modell (UNCONFIRMED_MODEL / IN-04) markiert — kein bestätigter Flatex-Vertrag.", col.UnconfirmedRuleCount))
	}
	if rateFound {
		rStr := rate.AnnualRatePct
		ic.ConfiguredAnnualRatePct = &rStr
		ic.RateSource = rate.RuleSource
		ic.RateValidFrom = rate.ValidFrom
		ann, mon := projectInterest(bookedCredit, rate.AnnualRatePct)
		ic.ProjectedAnnualInterestEUR = &ann
		ic.ProjectedMonthlyInterestEUR = &mon
		if rate.RuleSource == RuleSourceUnconfirmedModel {
			unconfirmedNotices = append(unconfirmedNotices,
				fmt.Sprintf("Kreditzinssatz (%s %% p.a.) ist ein konfigurierter Modellwert (UNCONFIRMED_MODEL / IN-04) — kein bestätigter Flatex-Vertragszins.", strings.ReplaceAll(rate.AnnualRatePct, ".", ",")))
		}
	} else {
		unconfirmedNotices = append(unconfirmedNotices, "Kein Kreditzinssatz hinterlegt — Zinskostenprojektion nicht berechnet.")
	}
	if !reported.Available {
		unconfirmedNotices = append(unconfirmedNotices, "Kein von Flatex gemeldeter verfügbarer Kreditbetrag hinterlegt (offene Orders/Reserven derzeit nicht aus Flatex-Meldung bekannt).")
	}

	warnings := append([]string{}, col.Warnings...)
	if calc.LimitingFactor == "CONTRACT_LIMIT_BOUND" {
		warnings = append(warnings, fmt.Sprintf("Effektiver Kreditrahmen ist durch die vertragliche Kreditlinie (%s €) gedeckelt (Beleihungswert %s € liegt höher).", calc.ContractCreditLimitEUR, calc.TotalCollateralValueEUR))
	}
	if calc.RiskStatus == "SHORTFALL" {
		warnings = append(warnings, fmt.Sprintf("ACHTUNG: Rechnerische Unterdeckung von %s €!", calc.ShortfallEUR))
	}
	if unconfirmedNotices == nil {
		unconfirmedNotices = []string{}
	}

	return CreditRiskResponse{
		AsOf:                   asOfDate,
		MethodVersion:          MethodVersion,
		FacilityID:             fac.id,
		FacilityName:           fac.name,
		RuleVersion:            fac.ruleVersion,
		DataStatus:             col.DataStatus,
		CalculatedModel:        calc,
		BrokerReported:         reported,
		InterestAndCosts:       ic,
		MissingQuoteCount:      col.MissingQuoteCount,
		StaleQuoteCount:        col.StaleQuoteCount,
		MissingFactorCount:     col.MissingLendingFactorCnt,
		UnconfirmedRuleNotices: unconfirmedNotices,
		Warnings:               warnings,
	}, nil
}

// GetCreditHistory computes historical credit balance, collateral value (with historically valid lending factors!),
// effective credit line, available headroom, and booked interest/fee events over [fromDate..toDate].
func (s *Service) GetCreditHistory(ctx context.Context, fromDate, toDate string) (CreditHistoryResponse, error) {
	if strings.TrimSpace(toDate) == "" {
		toDate = time.Now().UTC().Format("2006-01-02")
	}
	if strings.TrimSpace(fromDate) == "" {
		tTo, _ := time.Parse("2006-01-02", toDate)
		fromDate = tTo.AddDate(-1, 0, 0).Format("2006-01-02")
	}
	fac, err := s.getPrimaryFlatexFacility(ctx)
	if err != nil {
		return CreditHistoryResponse{}, err
	}

	// Collect meaningful evaluation dates: quote dates, credit events, lending factor valid_from dates, plus fromDate & toDate.
	dateSet := map[string]struct{}{fromDate: {}, toDate: {}}
	dRows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT DISTINCT quote_date FROM price_quotes WHERE quote_date >= ? AND quote_date <= ?
		UNION
		SELECT DISTINCT trade_date FROM ledger_events WHERE trade_date >= ? AND trade_date <= ?
		UNION
		SELECT DISTINCT valid_from FROM instrument_lending_factors WHERE valid_from >= ? AND valid_from <= ?
	`, fromDate, toDate, fromDate, toDate, fromDate, toDate)
	if err != nil {
		return CreditHistoryResponse{}, err
	}
	for dRows.Next() {
		var d string
		if err := dRows.Scan(&d); err == nil && d != "" {
			dateSet[d] = struct{}{}
		}
	}
	dRows.Close()

	dates := make([]string, 0, len(dateSet))
	for d := range dateSet {
		dates = append(dates, d)
	}
	sort.Strings(dates)
	if len(dates) > 60 {
		sampled := make([]string, 0, 60)
		step := float64(len(dates)-1) / 59.0
		for i := 0; i < 60; i++ {
			idx := int(float64(i)*step + 0.5)
			if idx >= len(dates) {
				idx = len(dates) - 1
			}
			sampled = append(sampled, dates[idx])
		}
		dates = sampled
	}

	// Query booked interest & credit fee events on the credit account.
	evRows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT e.id, e.trade_date, e.event_type, l.amount, COALESCE(e.notes, '')
		FROM ledger_events e
		JOIN ledger_legs l ON l.event_id = e.id
		WHERE e.status = 'POSTED'
		  AND l.account_id = ?
		  AND (e.event_type = 'INTEREST' OR l.leg_role IN ('INTEREST', 'FEE'))
		  AND e.trade_date >= ? AND e.trade_date <= ?
		ORDER BY e.trade_date DESC, e.created_at DESC
	`, fac.creditAccountID, fromDate, toDate)
	if err != nil {
		return CreditHistoryResponse{}, err
	}
	interestEvents := []CreditInterestEvent{}
	totInterest := money.Zero()
	totFees := money.Zero()
	for evRows.Next() {
		var id, dt, et, amtStr, notes string
		if err := evRows.Scan(&id, &dt, &et, &amtStr, &notes); err != nil {
			evRows.Close()
			return CreditHistoryResponse{}, err
		}
		d, _ := money.Parse(amtStr)
		absD := d.Abs()
		if et == "INTEREST" {
			totInterest, _ = totInterest.Add(absD)
		} else {
			totFees, _ = totFees.Add(absD)
		}
		fStr, _ := absD.FormatAmount2()
		interestEvents = append(interestEvents, CreditInterestEvent{
			ID: id, Date: dt, EventType: et, AmountEUR: fStr, Notes: notes,
		})
	}
	evRows.Close()

	// Evaluate each historical date deterministically (including historical lending factors!).
	series := make([]CreditHistoryPoint, 0, len(dates))
	for _, d := range dates {
		col, err := s.GetCollateral(ctx, d)
		if err != nil {
			return CreditHistoryResponse{}, err
		}
		bookedCredit, _, _, err := s.queryCreditBalancesAndCosts(ctx, fac.creditAccountID, d)
		if err != nil {
			return CreditHistoryResponse{}, err
		}
		_, netWorth, err := s.queryPortfolioGrossAndNet(ctx, d, col)
		if err != nil {
			return CreditHistoryResponse{}, err
		}
		totCol, _ := money.Parse(col.TotalCollateralValueEUR)
		effLine := minDec(fac.creditLimit, totCol)
		avail, _ := effLine.Sub(bookedCredit)
		util := computeUtilizationPct(bookedCredit, effLine)

		bcStr, _ := bookedCredit.FormatAmount2()
		effStr, _ := effLine.FormatAmount2()
		avStr, _ := avail.FormatAmount2()
		nwStr, _ := netWorth.FormatAmount2()
		st := "COMPLETE"
		if col.MissingQuoteCount > 0 || col.MissingLendingFactorCnt > 0 {
			st = "PARTIAL"
		}
		series = append(series, CreditHistoryPoint{
			Date:                    d,
			BookedCreditEUR:         bcStr,
			EligibleMarketValueEUR:  col.EligibleMarketValueEUR,
			TotalCollateralValueEUR: col.TotalCollateralValueEUR,
			EffectiveCreditLineEUR:  effStr,
			AvailableCreditEUR:      avStr,
			CreditUtilizationPct:    util,
			PortfolioNetWorthEUR:    nwStr,
			DataStatus:              st,
		})
	}

	tiStr, _ := totInterest.FormatAmount2()
	tfStr, _ := totFees.FormatAmount2()
	return CreditHistoryResponse{
		From:                 fromDate,
		To:                   toDate,
		MethodVersion:        MethodVersion,
		FacilityID:           fac.id,
		TotalBookedInterest:  tiStr,
		TotalBookedFees:      tfStr,
		Series:               series,
		InterestAndFeeEvents: interestEvents,
	}, nil
}

// --- Internal Helpers ---

func (s *Service) queryCreditBalancesAndCosts(ctx context.Context, creditAcctID, asOfDate string) (used, interest, fees money.Decimal, err error) {
	used = money.Zero()
	interest = money.Zero()
	fees = money.Zero()

	rows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT e.event_type, l.leg_role, l.amount
		FROM ledger_legs l
		JOIN ledger_events e ON e.id = l.event_id
		WHERE l.account_id = ? AND l.currency = 'EUR' AND e.trade_date <= ?
	`, creditAcctID, asOfDate)
	if err != nil {
		return used, interest, fees, err
	}
	defer rows.Close()
	for rows.Next() {
		var et, role, amtStr string
		if err := rows.Scan(&et, &role, &amtStr); err != nil {
			return used, interest, fees, err
		}
		d, _ := money.Parse(amtStr)
		switch ledger.LegRole(role) {
		case ledger.LegCash:
			used, _ = used.Add(d)
		case ledger.LegInterest:
			interest, _ = interest.Add(d.Abs())
		case ledger.LegFee:
			fees, _ = fees.Add(d.Abs())
		}
	}
	if used.IsNegative() {
		used = used.Abs()
	} else {
		used = money.Zero()
	}
	return used, interest, fees, rows.Err()
}

func (s *Service) queryPortfolioGrossAndNet(ctx context.Context, asOfDate string, col CollateralResponse) (gross, net money.Decimal, err error) {
	// Sum all open assets (Flatex eligible + excluded/Coinbase) + positive cash - liabilities up to asOfDate.
	assets := money.Zero()
	if em, err := money.Parse(col.EligibleMarketValueEUR); err == nil {
		assets, _ = assets.Add(em)
	}
	for _, ep := range col.ExcludedPositions {
		if ep.MarketValueEUR != nil {
			if mv, err := money.Parse(*ep.MarketValueEUR); err == nil {
				assets, _ = assets.Add(mv)
			}
		}
	}

	accts, err := s.accounts.ListAccounts(ctx)
	if err != nil {
		return money.Zero(), money.Zero(), err
	}
	acctTypeByID := map[string]account.AccountType{}
	for _, a := range accts {
		acctTypeByID[a.ID] = a.AccountType
	}
	cashByAcct := map[string]money.Decimal{}
	rows, err := s.store.ReadDB().QueryContext(ctx, `
		SELECT l.account_id, l.amount
		FROM ledger_legs l
		JOIN ledger_events e ON e.id = l.event_id
		WHERE l.leg_role = 'CASH' AND l.currency = 'EUR' AND e.trade_date <= ?
	`, asOfDate)
	if err != nil {
		return money.Zero(), money.Zero(), err
	}
	for rows.Next() {
		var aid, amtStr string
		if err := rows.Scan(&aid, &amtStr); err != nil {
			rows.Close()
			return money.Zero(), money.Zero(), err
		}
		d, _ := money.Parse(amtStr)
		cur, ok := cashByAcct[aid]
		if !ok {
			cur = money.Zero()
		}
		cashByAcct[aid], _ = cur.Add(d)
	}
	rows.Close()

	posCash := money.Zero()
	liab := money.Zero()
	for aid, bal := range cashByAcct {
		if acctTypeByID[aid] == account.AccountTypeCreditFacility {
			if bal.IsNegative() {
				liab, _ = liab.Add(bal.Abs())
			}
		} else if bal.IsPositive() {
			posCash, _ = posCash.Add(bal)
		} else if bal.IsNegative() {
			liab, _ = liab.Add(bal.Abs())
		}
	}
	gross, _ = assets.Add(posCash)
	net, _ = gross.Sub(liab)
	return gross, net, nil
}

func (s *Service) latestReportedSnapshot(ctx context.Context, facilityID, asOfDate string) (BrokerReportedSnapshot, error) {
	var snap BrokerReportedSnapshot
	var repStr string
	err := s.store.ReadDB().QueryRowContext(ctx, `
		SELECT id, facility_id, as_of, reported_available_eur, open_orders_reserved_eur,
		       other_restrictions_eur, source_label, COALESCE(notes, ''), created_at
		FROM credit_facility_external_snapshots
		WHERE facility_id = ? AND as_of <= ?
		ORDER BY as_of DESC, created_at DESC
		LIMIT 1
	`, facilityID, asOfDate).Scan(&snap.ID, &snap.FacilityID, &snap.AsOf, &repStr,
		&snap.OpenOrdersReservedEUR, &snap.OtherRestrictionsEUR, &snap.SourceLabel, &snap.Notes, &snap.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return BrokerReportedSnapshot{
			Available:             false,
			OpenOrdersReservedEUR: "0.00",
			OtherRestrictionsEUR:  "0.00",
		}, nil
	}
	if err != nil {
		return BrokerReportedSnapshot{}, err
	}
	snap.Available = true
	snap.ReportedAvailableEUR = &repStr
	return snap, nil
}

func (s *Service) activeInterestRate(ctx context.Context, facilityID, asOfDate string) (InterestRateRule, bool, error) {
	var r InterestRateRule
	var src string
	err := s.store.ReadDB().QueryRowContext(ctx, `
		SELECT id, facility_id, annual_rate_pct, rate_source, valid_from, valid_to, COALESCE(notes, ''), created_at
		FROM credit_facility_rates
		WHERE facility_id = ?
		  AND valid_from <= ?
		  AND (valid_to IS NULL OR valid_to = '' OR valid_to >= ?)
		ORDER BY valid_from DESC
		LIMIT 1
	`, facilityID, asOfDate, asOfDate).Scan(&r.ID, &r.FacilityID, &r.AnnualRatePct, &src, &r.ValidFrom, &r.ValidTo, &r.Notes, &r.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return InterestRateRule{}, false, nil
	}
	if err != nil {
		return InterestRateRule{}, false, err
	}
	r.RuleSource = RuleSource(src)
	return r, true, nil
}

func buildCalculatedModel(
	contractLimit, eligibleMV, totalCollateral, bookedCredit, openReserved, otherRestr money.Decimal,
	restrictionsAvail bool,
	weightedAvgPct string,
	grossPortfolio, netPortfolio money.Decimal,
	cbAssetsStr, cbCashStr string,
) CalculatedCreditModel {
	effLine := minDec(contractLimit, totalCollateral)
	limiting := "EQUAL"
	if cmp := totalCollateral.Compare(contractLimit); cmp < 0 {
		limiting = "COLLATERAL_BOUND"
	} else if cmp > 0 {
		limiting = "CONTRACT_LIMIT_BOUND"
	}

	totalRestr, _ := openReserved.Add(otherRestr)
	usedPlusRestr, _ := bookedCredit.Add(totalRestr)
	available, _ := effLine.Sub(usedPlusRestr)
	safetyBuffer, _ := totalCollateral.Sub(usedPlusRestr)
	contractHeadroom, _ := contractLimit.Sub(usedPlusRestr)

	shortfall := money.Zero()
	if available.IsNegative() {
		shortfall = available.Abs()
	}

	utilPct := computeUtilizationPct(bookedCredit, effLine)
	critDrop := computeCriticalDropPct(totalCollateral, usedPlusRestr)
	riskStatus := classifyRiskStatus(available, utilPct)

	cbA, _ := money.Parse(cbAssetsStr)
	cbC, _ := money.Parse(cbCashStr)
	cbTot, _ := cbA.Add(cbC)

	clStr, _ := contractLimit.FormatAmount2()
	emStr, _ := eligibleMV.FormatAmount2()
	tcStr, _ := totalCollateral.FormatAmount2()
	elStr, _ := effLine.FormatAmount2()
	bcStr, _ := bookedCredit.FormatAmount2()
	orStr, _ := openReserved.FormatAmount2()
	otStr, _ := otherRestr.FormatAmount2()
	avStr, _ := available.FormatAmount2()
	sbStr, _ := safetyBuffer.FormatAmount2()
	chStr, _ := contractHeadroom.FormatAmount2()
	sfStr, _ := shortfall.FormatAmount2()
	gpStr, _ := grossPortfolio.FormatAmount2()
	npStr, _ := netPortfolio.FormatAmount2()
	cbTotStr, _ := cbTot.FormatAmount2()

	return CalculatedCreditModel{
		ContractCreditLimitEUR:   clStr,
		EligibleMarketValueEUR:   emStr,
		TotalCollateralValueEUR:  tcStr,
		EffectiveCreditLineEUR:   elStr,
		LimitingFactor:           limiting,
		BookedCreditBalanceEUR:   bcStr,
		OpenOrdersReservedEUR:    orStr,
		OtherRestrictionsEUR:     otStr,
		RestrictionsDataAvail:    restrictionsAvail,
		AvailableCreditEUR:       avStr,
		SafetyBufferEUR:          sbStr,
		ContractHeadroomEUR:      chStr,
		ShortfallEUR:             sfStr,
		CreditUtilizationPct:     utilPct,
		CriticalDropPct:          critDrop,
		RiskStatus:               riskStatus,
		WeightedAvgLendingPct:    weightedAvgPct,
		GrossPortfolioAssetsEUR:  gpStr,
		PortfolioNetWorthEUR:     npStr,
		ExcludedCoinbaseTotalEUR: cbTotStr,
	}
}

func computeUtilizationPct(used, effectiveLine money.Decimal) string {
	if !effectiveLine.IsPositive() {
		if used.IsPositive() {
			return "100.00"
		}
		return "0.00"
	}
	r, _ := used.Div(effectiveLine)
	r, _ = r.Mul(money.MustParse("100"))
	s, _ := r.FormatAmount2()
	return s
}

// computeCriticalDropPct computes d* = max(0, (1 - obligation / collateral) * 100),
// the exact uniform price drop % at which collateral value hits the booked credit + restrictions.
func computeCriticalDropPct(totalCollateral, obligation money.Decimal) *string {
	if !obligation.IsPositive() {
		s := "100.00"
		return &s
	}
	if !totalCollateral.IsPositive() || totalCollateral.Compare(obligation) <= 0 {
		s := "0.00"
		return &s
	}
	ratio, _ := obligation.Div(totalCollateral)
	dropFrac, _ := money.MustParse("1").Sub(ratio)
	dropPct, _ := dropFrac.Mul(money.MustParse("100"))
	if dropPct.IsNegative() {
		dropPct = money.Zero()
	}
	s, _ := dropPct.FormatAmount2()
	return &s
}

func classifyRiskStatus(available money.Decimal, utilPctStr string) string {
	if available.IsNegative() {
		return "SHORTFALL"
	}
	util, _ := money.Parse(utilPctStr)
	if available.IsZero() || util.Compare(money.MustParse("85")) >= 0 {
		return "CRITICAL"
	}
	if util.Compare(money.MustParse("65")) >= 0 {
		return "WARNING"
	}
	return "SAFE"
}

func projectInterest(creditBalance money.Decimal, annualRatePctStr string) (annualStr, monthlyStr string) {
	rate, err := money.Parse(annualRatePctStr)
	if err != nil || !creditBalance.IsPositive() || !rate.IsPositive() {
		return "0.00", "0.00"
	}
	frac, _ := rate.Div(money.MustParse("100"))
	ann, _ := creditBalance.Mul(frac)
	ann, _ = ann.Quantize(money.ScaleSettlement)
	mon, _ := ann.Div(money.MustParse("12"))
	mon, _ = mon.Quantize(money.ScaleSettlement)
	annualStr, _ = ann.FormatAmount2()
	monthlyStr, _ = mon.FormatAmount2()
	return annualStr, monthlyStr
}

func minDec(a, b money.Decimal) money.Decimal {
	if a.Compare(b) <= 0 {
		return a
	}
	return b
}

func parseZeroable(s string) money.Decimal {
	if strings.TrimSpace(s) == "" {
		return money.Zero()
	}
	d, err := money.Parse(s)
	if err != nil {
		return money.Zero()
	}
	return d
}

func shortTickerOf(inst account.Instrument) string {
	if inst.CryptoAssetID != nil && *inst.CryptoAssetID != "" {
		return strings.ToUpper(*inst.CryptoAssetID)
	}
	if inst.ISIN != nil && len(*inst.ISIN) >= 6 {
		return (*inst.ISIN)[len(*inst.ISIN)-6:]
	}
	parts := strings.Fields(inst.Name)
	if len(parts) > 0 {
		return strings.ToUpper(parts[0])
	}
	return "INST"
}
