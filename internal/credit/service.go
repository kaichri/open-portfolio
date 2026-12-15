package credit

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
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

const (
	snapshotStaleDaysThreshold = 7
	maxCreditCacheEntries      = 32
)

type Service struct {
	store      *db.Store
	accounts   *account.Service
	marketdata *marketdata.Service

	cacheMu   sync.RWMutex
	colCache  map[string][]byte
	riskCache map[string][]byte
}

func NewService(store *db.Store, acctSvc *account.Service, mdSvc *marketdata.Service) *Service {
	return &Service{
		store:      store,
		accounts:   acctSvc,
		marketdata: mdSvc,
		colCache:   map[string][]byte{},
		riskCache:  map[string][]byte{},
	}
}

func creditCacheKey(facilityID, normDate string, rev int64) string {
	return fmt.Sprintf("%s|%s|%d", strings.TrimSpace(facilityID), normDate, rev)
}

func (s *Service) getCachedCol(key string) (CollateralResponse, bool) {
	s.cacheMu.RLock()
	raw, ok := s.colCache[key]
	s.cacheMu.RUnlock()
	if !ok {
		return CollateralResponse{}, false
	}
	var out CollateralResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return CollateralResponse{}, false
	}
	return out, true
}

func (s *Service) putCachedCol(key string, val CollateralResponse) {
	raw, err := json.Marshal(val)
	if err != nil {
		return
	}
	s.cacheMu.Lock()
	if len(s.colCache) >= maxCreditCacheEntries {
		clear(s.colCache)
	}
	s.colCache[key] = raw
	s.cacheMu.Unlock()
}

func (s *Service) getCachedRisk(key string) (CreditRiskResponse, bool) {
	s.cacheMu.RLock()
	raw, ok := s.riskCache[key]
	s.cacheMu.RUnlock()
	if !ok {
		return CreditRiskResponse{}, false
	}
	var out CreditRiskResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return CreditRiskResponse{}, false
	}
	return out, true
}

func (s *Service) putCachedRisk(key string, val CreditRiskResponse) {
	raw, err := json.Marshal(val)
	if err != nil {
		return
	}
	s.cacheMu.Lock()
	if len(s.riskCache) >= maxCreditCacheEntries {
		clear(s.riskCache)
	}
	s.riskCache[key] = raw
	s.cacheMu.Unlock()
}

func validateRuleSource(src RuleSource) (RuleSource, error) {
	if src == "" {
		return RuleSourceUserConfigured, nil
	}
	if src != RuleSourceContractConfirmed && src != RuleSourceUserConfigured && src != RuleSourceUnconfirmedModel {
		return "", domain.ValidationError("INVALID_RULE_SOURCE", "ruleSource must be CONTRACT_CONFIRMED, USER_CONFIGURED, or UNCONFIRMED_MODEL")
	}
	return src, nil
}

func normalizeDateInterval(validFromRaw string, validToRaw *string) (string, *string, error) {
	tFrom, err := domain.ParseISODate(validFromRaw)
	if err != nil {
		return "", nil, domain.ValidationError("INVALID_VALID_FROM", "validFrom must be a valid YYYY-MM-DD calendar date")
	}
	validFrom := tFrom.Format("2006-01-02")
	var validTo *string
	if validToRaw != nil && strings.TrimSpace(*validToRaw) != "" {
		tTo, err := domain.ParseISODate(*validToRaw)
		if err != nil {
			return "", nil, domain.ValidationError("INVALID_VALID_TO", "validTo must be a valid YYYY-MM-DD calendar date")
		}
		vt := tTo.Format("2006-01-02")
		if vt < validFrom {
			return "", nil, domain.ValidationError("INVALID_DATE_RANGE", "validTo must not be before validFrom")
		}
		validTo = &vt
	}
	return validFrom, validTo, nil
}

func intervalsOverlap(aFrom string, aTo *string, bFrom string, bTo *string) bool {
	// [aFrom..aTo] overlaps [bFrom..bTo] iff aFrom <= bTo (or bTo==nil) AND bFrom <= aTo (or aTo==nil).
	aLeB := bTo == nil || *bTo == "" || aFrom <= *bTo
	bLeA := aTo == nil || *aTo == "" || bFrom <= *aTo
	return aLeB && bLeA
}

func shiftISODate(iso string, days int) string {
	t, err := domain.ParseISODate(iso)
	if err != nil {
		return iso
	}
	return t.AddDate(0, 0, days).Format("2006-01-02")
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
	pctDec, err := money.ParseMaxScale(in.LendingPct, 4)
	if err != nil || pctDec.IsNegative() || pctDec.Compare(money.MustParse("100")) > 0 {
		return LendingFactorRule{}, domain.ValidationError("INVALID_LENDING_PCT", "lendingPct must be a decimal between 0 and 100")
	}
	factorDec, err := pctDec.Div(money.MustParse("100"))
	if err != nil {
		return LendingFactorRule{}, err
	}
	factorDec, err = factorDec.Quantize(4)
	if err != nil {
		return LendingFactorRule{}, err
	}
	validFrom, validTo, err := normalizeDateInterval(in.ValidFrom, in.ValidTo)
	if err != nil {
		return LendingFactorRule{}, err
	}
	src, err := validateRuleSource(in.RuleSource)
	if err != nil {
		return LendingFactorRule{}, err
	}
	venue := strings.ToUpper(strings.TrimSpace(in.Venue))
	now := time.Now().UTC().Format(time.RFC3339Nano)
	candidateID := uuid.NewString()
	factorStr := factorDec.CanonicalString()
	notes := strings.TrimSpace(in.Notes)

	var persistedID, persistedCreatedAt string
	err = s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		invalFrom := validFrom

		// K22: Auto-close open-ended predecessor rule (valid_from < validFrom AND valid_to IS NULL)
		// without overwriting historical periods.
		prevDay := shiftISODate(validFrom, -1)
		var predID, predFrom string
		predErr := tx.QueryRowContext(ctx, `
			SELECT id, valid_from FROM instrument_lending_factors
			WHERE instrument_id = ? AND venue = ? AND valid_from < ? AND (valid_to IS NULL OR valid_to = '')
			ORDER BY valid_from DESC LIMIT 1
		`, inst.ID, venue, validFrom).Scan(&predID, &predFrom)
		if predErr == nil && predID != "" {
			if _, err := tx.ExecContext(ctx, `
				UPDATE instrument_lending_factors SET valid_to = ? WHERE id = ?
			`, prevDay, predID); err != nil {
				return err
			}
			if predFrom < invalFrom {
				invalFrom = predFrom
			}
		} else if predErr != nil && !errors.Is(predErr, sql.ErrNoRows) {
			return predErr
		}

		// K22: Reject any overlapping validity interval on the same (instrument_id, venue).
		ovRows, err := tx.QueryContext(ctx, `
			SELECT valid_from, valid_to FROM instrument_lending_factors
			WHERE instrument_id = ? AND venue = ? AND valid_from != ?
		`, inst.ID, venue, validFrom)
		if err != nil {
			return err
		}
		for ovRows.Next() {
			var ef string
			var et sql.NullString
			if err := ovRows.Scan(&ef, &et); err != nil {
				ovRows.Close()
				return err
			}
			var etPtr *string
			if et.Valid && strings.TrimSpace(et.String) != "" {
				v := et.String
				etPtr = &v
			}
			if intervalsOverlap(validFrom, validTo, ef, etPtr) {
				ovRows.Close()
				return domain.ConflictError("OVERLAPPING_RULE_INTERVAL",
					fmt.Sprintf("lending factor interval starting %s overlaps existing rule starting %s", validFrom, ef))
			}
		}
		if err := ovRows.Err(); err != nil {
			ovRows.Close()
			return err
		}
		ovRows.Close()

		// K22: RETURNING id, created_at ensures the actual persisted primary key is always returned on conflict update.
		if err := tx.QueryRowContext(ctx, `
			INSERT INTO instrument_lending_factors (
				id, instrument_id, venue, lending_factor, rule_source, valid_from, valid_to, notes, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(instrument_id, venue, valid_from) DO UPDATE SET
				lending_factor = excluded.lending_factor,
				rule_source = excluded.rule_source,
				valid_to = excluded.valid_to,
				notes = excluded.notes
			RETURNING id, created_at
		`, candidateID, inst.ID, venue, factorStr, string(src), validFrom, validTo, notes, now).Scan(&persistedID, &persistedCreatedAt); err != nil {
			return err
		}

		if _, err := tx.ExecContext(ctx, `UPDATE valuation_snapshots SET valid = 0 WHERE as_of_date >= ? AND valid = 1`, invalFrom); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE performance_snapshots SET valid = 0 WHERE valid = 1`); err != nil {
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
		ID:            persistedID,
		InstrumentID:  inst.ID,
		ISIN:          inst.ISIN,
		Instrument:    inst.Name,
		Venue:         venue,
		LendingFactor: factorStr,
		LendingPct:    pctStr,
		RuleSource:    src,
		ValidFrom:     validFrom,
		ValidTo:       validTo,
		Notes:         notes,
		CreatedAt:     persistedCreatedAt,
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
	fac, err := s.getFlatexFacility(ctx, strings.TrimSpace(in.FacilityID))
	if err != nil {
		return InterestRateRule{}, err
	}
	rateDec, err := money.ParseMaxScale(in.AnnualRatePct, 4)
	if err != nil || rateDec.IsNegative() || rateDec.Compare(money.MustParse("50")) > 0 {
		return InterestRateRule{}, domain.ValidationError("INVALID_INTEREST_RATE", "annualRatePct must be a decimal between 0 and 50")
	}
	validFrom, validTo, err := normalizeDateInterval(in.ValidFrom, in.ValidTo)
	if err != nil {
		return InterestRateRule{}, err
	}
	src, err := validateRuleSource(in.RuleSource)
	if err != nil {
		return InterestRateRule{}, err
	}
	rateStr, _ := rateDec.FormatAmount2()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	candidateID := uuid.NewString()
	notes := strings.TrimSpace(in.Notes)

	var persistedID, persistedCreatedAt string
	err = s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		invalFrom := validFrom

		// K22: Auto-close open predecessor rate on the same facility.
		prevDay := shiftISODate(validFrom, -1)
		var predID, predFrom string
		predErr := tx.QueryRowContext(ctx, `
			SELECT id, valid_from FROM credit_facility_rates
			WHERE facility_id = ? AND valid_from < ? AND (valid_to IS NULL OR valid_to = '')
			ORDER BY valid_from DESC LIMIT 1
		`, fac.id, validFrom).Scan(&predID, &predFrom)
		if predErr == nil && predID != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE credit_facility_rates SET valid_to = ? WHERE id = ?`, prevDay, predID); err != nil {
				return err
			}
			if predFrom < invalFrom {
				invalFrom = predFrom
			}
		} else if predErr != nil && !errors.Is(predErr, sql.ErrNoRows) {
			return predErr
		}

		// K22: Reject overlapping intervals on the same facility.
		ovRows, err := tx.QueryContext(ctx, `
			SELECT valid_from, valid_to FROM credit_facility_rates
			WHERE facility_id = ? AND valid_from != ?
		`, fac.id, validFrom)
		if err != nil {
			return err
		}
		for ovRows.Next() {
			var ef string
			var et sql.NullString
			if err := ovRows.Scan(&ef, &et); err != nil {
				ovRows.Close()
				return err
			}
			var etPtr *string
			if et.Valid && strings.TrimSpace(et.String) != "" {
				v := et.String
				etPtr = &v
			}
			if intervalsOverlap(validFrom, validTo, ef, etPtr) {
				ovRows.Close()
				return domain.ConflictError("OVERLAPPING_RULE_INTERVAL",
					fmt.Sprintf("interest rate interval starting %s overlaps existing rate starting %s", validFrom, ef))
			}
		}
		if err := ovRows.Err(); err != nil {
			ovRows.Close()
			return err
		}
		ovRows.Close()

		if err := tx.QueryRowContext(ctx, `
			INSERT INTO credit_facility_rates (id, facility_id, annual_rate_pct, rate_source, valid_from, valid_to, notes, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(facility_id, valid_from) DO UPDATE SET
				annual_rate_pct = excluded.annual_rate_pct,
				rate_source = excluded.rate_source,
				valid_to = excluded.valid_to,
				notes = excluded.notes
			RETURNING id, created_at
		`, candidateID, fac.id, rateStr, string(src), validFrom, validTo, notes, now).Scan(&persistedID, &persistedCreatedAt); err != nil {
			return err
		}

		if _, err := tx.ExecContext(ctx, `UPDATE valuation_snapshots SET valid = 0 WHERE as_of_date >= ? AND valid = 1`, invalFrom); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE performance_snapshots SET valid = 0 WHERE valid = 1`); err != nil {
			return err
		}
		_, err = db.BumpInputRevisionTx(ctx, tx)
		return err
	})
	if err != nil {
		return InterestRateRule{}, err
	}
	return InterestRateRule{
		ID: persistedID, FacilityID: fac.id, AnnualRatePct: rateStr, RuleSource: src,
		ValidFrom: validFrom, ValidTo: validTo, Notes: notes, CreatedAt: persistedCreatedAt,
	}, nil
}

// ListInterestRates returns configured interest rate rules (backing GET /api/v1/credit/rates, K47).
func (s *Service) ListInterestRates(ctx context.Context, facilityID string) ([]InterestRateRule, error) {
	q := `
		SELECT id, facility_id, annual_rate_pct, rate_source, valid_from, valid_to, COALESCE(notes, ''), created_at
		FROM credit_facility_rates
	`
	var args []any
	if strings.TrimSpace(facilityID) != "" {
		q += ` WHERE facility_id = ?`
		args = append(args, strings.TrimSpace(facilityID))
	}
	q += ` ORDER BY facility_id ASC, valid_from DESC`
	rows, err := s.store.ReadDB().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []InterestRateRule{}
	for rows.Next() {
		var r InterestRateRule
		var src string
		if err := rows.Scan(&r.ID, &r.FacilityID, &r.AnnualRatePct, &src, &r.ValidFrom, &r.ValidTo, &r.Notes, &r.CreatedAt); err != nil {
			return nil, err
		}
		r.RuleSource = RuleSource(src)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Service) UpsertReportedSnapshot(ctx context.Context, in UpsertReportedSnapshotInput) (BrokerReportedSnapshot, error) {
	fac, err := s.getFlatexFacility(ctx, strings.TrimSpace(in.FacilityID))
	if err != nil {
		return BrokerReportedSnapshot{}, err
	}
	repDec, err := money.ParseMaxScale(in.ReportedAvailableEUR, 4)
	if err != nil {
		return BrokerReportedSnapshot{}, domain.ValidationError("INVALID_REPORTED_AMOUNT", "reportedAvailableEur must be a valid decimal")
	}

	// K22: Reject malformed optional reserve/restriction decimals instead of silently defaulting to 0.00!
	openDec := money.Zero()
	if strings.TrimSpace(in.OpenOrdersReservedEUR) != "" {
		openDec, err = money.ParseMaxScale(in.OpenOrdersReservedEUR, 4)
		if err != nil || openDec.IsNegative() {
			return BrokerReportedSnapshot{}, domain.ValidationError("INVALID_RESTRICTIONS", "openOrdersReservedEur must be a non-negative decimal")
		}
	}
	otherDec := money.Zero()
	if strings.TrimSpace(in.OtherRestrictionsEUR) != "" {
		otherDec, err = money.ParseMaxScale(in.OtherRestrictionsEUR, 4)
		if err != nil || otherDec.IsNegative() {
			return BrokerReportedSnapshot{}, domain.ValidationError("INVALID_RESTRICTIONS", "otherRestrictionsEur must be a non-negative decimal")
		}
	}

	// K22: Strict calendar date validation — NEVER silently fall back to today on invalid date input!
	asOfRaw := strings.TrimSpace(in.AsOf)
	var asOf string
	if asOfRaw == "" {
		asOf = time.Now().UTC().Format("2006-01-02")
	} else {
		tAsOf, err := domain.ParseISODate(asOfRaw)
		if err != nil {
			return BrokerReportedSnapshot{}, domain.ValidationError("INVALID_AS_OF", "asOf must be a valid YYYY-MM-DD calendar date")
		}
		asOf = tAsOf.Format("2006-01-02")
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
	notes := strings.TrimSpace(in.Notes)

	err = s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO credit_facility_external_snapshots (
				id, facility_id, as_of, reported_available_eur, open_orders_reserved_eur,
				other_restrictions_eur, source_label, notes, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, id, fac.id, asOf, repStr, openStr, otherStr, label, notes, now)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE valuation_snapshots SET valid = 0 WHERE as_of_date >= ? AND valid = 1`, asOf); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE performance_snapshots SET valid = 0 WHERE valid = 1`); err != nil {
			return err
		}
		_, err = db.BumpInputRevisionTx(ctx, tx)
		return err
	})
	if err != nil {
		return BrokerReportedSnapshot{}, err
	}
	return BrokerReportedSnapshot{
		ID: id, FacilityID: fac.id, Available: true, AsOf: asOf,
		ReportedAvailableEUR: &repStr, OpenOrdersReservedEUR: openStr, OtherRestrictionsEUR: otherStr,
		SourceLabel: label, Notes: notes, CreatedAt: now,
	}, nil
}

// ListReportedSnapshots returns broker-reported credit availability snapshots (backing GET /api/v1/credit/reported-snapshots, K47).
func (s *Service) ListReportedSnapshots(ctx context.Context, facilityID string) ([]BrokerReportedSnapshot, error) {
	q := `
		SELECT id, facility_id, as_of, reported_available_eur, open_orders_reserved_eur,
		       other_restrictions_eur, source_label, COALESCE(notes, ''), created_at
		FROM credit_facility_external_snapshots
	`
	var args []any
	if strings.TrimSpace(facilityID) != "" {
		q += ` WHERE facility_id = ?`
		args = append(args, strings.TrimSpace(facilityID))
	}
	q += ` ORDER BY as_of DESC, created_at DESC LIMIT 100`
	rows, err := s.store.ReadDB().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []BrokerReportedSnapshot{}
	for rows.Next() {
		var snap BrokerReportedSnapshot
		var repStr string
		if err := rows.Scan(&snap.ID, &snap.FacilityID, &snap.AsOf, &repStr,
			&snap.OpenOrdersReservedEUR, &snap.OtherRestrictionsEUR, &snap.SourceLabel, &snap.Notes, &snap.CreatedAt); err != nil {
			return nil, err
		}
		snap.Available = true
		snap.ReportedAvailableEUR = &repStr
		out = append(out, snap)
	}
	return out, rows.Err()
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
		if !in.IsPreset {
			var existingPreset int
			qErr := tx.QueryRowContext(ctx, `SELECT is_preset FROM credit_stress_scenarios WHERE name = ?`, name).Scan(&existingPreset)
			if qErr == nil && existingPreset == 1 {
				return domain.ConflictError("PRESET_NAME_RESERVED", "preset scenario name is reserved and cannot be overwritten")
			}
			if qErr != nil && !errors.Is(qErr, sql.ErrNoRows) {
				return qErr
			}
		}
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
	id               string
	name             string
	creditAccountID  string
	contractCurrency string
	creditLimit      money.Decimal
	ruleVersion      string
	collateralAccts  map[string]bool
}

func (s *Service) getFlatexFacility(ctx context.Context, facilityID string) (flatexFacilityRow, error) {
	var fac flatexFacilityRow
	err := s.store.WithReadTx(ctx, func(ctx context.Context, rtx *sql.Tx) error {
		var e error
		fac, e = getFlatexFacilityTx(ctx, rtx, facilityID)
		return e
	})
	return fac, err
}

// getFlatexFacilityTx resolves a Flatex credit facility unambiguously (K23):
// - Explicit facilityID must exist (404 otherwise).
// - Implicit selection requires exactly 1 Flatex facility (404 if none, 409 AMBIGUOUS_CREDIT_FACILITY if >1).
// - Rejects unsupported non-EUR contract currencies.
func getFlatexFacilityTx(ctx context.Context, q marketdata.Queryable, facilityID string) (flatexFacilityRow, error) {
	var rows *sql.Rows
	var err error
	if strings.TrimSpace(facilityID) != "" {
		rows, err = q.QueryContext(ctx, `
			SELECT id, name, credit_account_id, contract_currency, credit_limit, rule_version
			FROM credit_facilities
			WHERE id = ? AND provider = 'FLATEX'
		`, strings.TrimSpace(facilityID))
	} else {
		rows, err = q.QueryContext(ctx, `
			SELECT id, name, credit_account_id, contract_currency, credit_limit, rule_version
			FROM credit_facilities
			WHERE provider = 'FLATEX'
			ORDER BY created_at ASC, id ASC
		`)
	}
	if err != nil {
		return flatexFacilityRow{}, err
	}
	var facs []flatexFacilityRow
	for rows.Next() {
		var f flatexFacilityRow
		var limitStr string
		if err := rows.Scan(&f.id, &f.name, &f.creditAccountID, &f.contractCurrency, &limitStr, &f.ruleVersion); err != nil {
			rows.Close()
			return flatexFacilityRow{}, err
		}
		f.creditLimit, _ = money.Parse(limitStr)
		facs = append(facs, f)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return flatexFacilityRow{}, err
	}
	rows.Close()

	if len(facs) == 0 {
		return flatexFacilityRow{}, domain.NotFoundError("CREDIT_FACILITY_NOT_FOUND", "no Flatex credit facility configured")
	}
	if len(facs) > 1 {
		return flatexFacilityRow{}, domain.ConflictError("AMBIGUOUS_CREDIT_FACILITY",
			fmt.Sprintf("%d Flatex credit facilities exist; specify explicit facilityId", len(facs)))
	}
	f := facs[0]
	if strings.ToUpper(strings.TrimSpace(f.contractCurrency)) != "EUR" {
		return flatexFacilityRow{}, domain.ValidationError("UNSUPPORTED_CONTRACT_CURRENCY",
			fmt.Sprintf("credit facility contract currency %s is not supported (EUR only)", f.contractCurrency))
	}

	f.collateralAccts = map[string]bool{}
	cRows, err := q.QueryContext(ctx, `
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
	defer cRows.Close()
	for cRows.Next() {
		var aid string
		if err := cRows.Scan(&aid); err == nil {
			f.collateralAccts[aid] = true
		}
	}
	return f, cRows.Err()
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
	return resolveLendingFactorAtTx(ctx, s.store.ReadDB(), instrumentID, venue, asOfDate)
}

func resolveLendingFactorAtTx(ctx context.Context, q marketdata.Queryable, instrumentID, venue, asOfDate string) (resolvedFactor, error) {
	v := strings.ToUpper(strings.TrimSpace(venue))
	rows, err := q.QueryContext(ctx, `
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

func loadAccountsAndInstrumentsTx(ctx context.Context, q marketdata.Queryable) (map[string]account.Account, map[string]account.Instrument, error) {
	acctByID := map[string]account.Account{}
	aRows, err := q.QueryContext(ctx, `
		SELECT id, name, provider, account_type, external_id, currency, collateral_eligible, opened_on, archived, version, created_at, updated_at
		FROM accounts ORDER BY created_at ASC, id ASC
	`)
	if err != nil {
		return nil, nil, err
	}
	for aRows.Next() {
		var a account.Account
		var prov, at string
		var elig, arch int
		if err := aRows.Scan(&a.ID, &a.Name, &prov, &at, &a.ExternalID, &a.Currency, &elig, &a.OpenedOn, &arch, &a.Version, &a.CreatedAt, &a.UpdatedAt); err != nil {
			aRows.Close()
			return nil, nil, err
		}
		a.Provider = account.Provider(prov)
		a.AccountType = account.AccountType(at)
		a.CollateralEligible = elig == 1
		a.Archived = arch == 1
		acctByID[a.ID] = a
	}
	if err := aRows.Err(); err != nil {
		aRows.Close()
		return nil, nil, err
	}
	aRows.Close()

	instByID := map[string]account.Instrument{}
	iRows, err := q.QueryContext(ctx, `
		SELECT id, name, asset_class, isin, wkn, crypto_network, crypto_asset_id, quantity_scale, created_at
		FROM instruments ORDER BY created_at ASC, id ASC
	`)
	if err != nil {
		return nil, nil, err
	}
	for iRows.Next() {
		var i account.Instrument
		if err := iRows.Scan(&i.ID, &i.Name, &i.AssetClass, &i.ISIN, &i.WKN, &i.CryptoNetwork, &i.CryptoAssetID, &i.QuantityScale, &i.CreatedAt); err != nil {
			iRows.Close()
			return nil, nil, err
		}
		instByID[i.ID] = i
	}
	if err := iRows.Err(); err != nil {
		iRows.Close()
		return nil, nil, err
	}
	iRows.Close()

	return acctByID, instByID, nil
}

// GetCollateral returns the per-position Flatex collateral valuation and strictly separated Coinbase exclusions.
func (s *Service) GetCollateral(ctx context.Context, asOfDate string) (CollateralResponse, error) {
	return s.GetCollateralForFacility(ctx, "", asOfDate)
}

func (s *Service) GetCollateralForFacility(ctx context.Context, facilityID, asOfDate string) (CollateralResponse, error) {
	normDate, err := normalizeOptionalAsOfDate(asOfDate)
	if err != nil {
		return CollateralResponse{}, err
	}
	if curRev, err := s.store.InputRevision(ctx); err == nil {
		if cached, ok := s.getCachedCol(creditCacheKey(facilityID, normDate, curRev)); ok {
			return cached, nil
		}
	}
	var resp CollateralResponse
	var snapRev int64
	err = s.store.WithReadTx(ctx, func(ctx context.Context, rtx *sql.Tx) error {
		var revErr error
		snapRev, revErr = db.InputRevisionTx(ctx, rtx)
		if revErr != nil {
			return revErr
		}
		fac, err := getFlatexFacilityTx(ctx, rtx, facilityID)
		if err != nil {
			return err
		}
		acctByID, instByID, err := loadAccountsAndInstrumentsTx(ctx, rtx)
		if err != nil {
			return err
		}
		resp, err = getCollateralTx(ctx, rtx, fac, acctByID, instByID, normDate)
		return err
	})
	if err == nil && snapRev > 0 {
		s.putCachedCol(creditCacheKey(facilityID, normDate, snapRev), resp)
	}
	return resp, err
}

func getCollateralTx(
	ctx context.Context,
	q marketdata.Queryable,
	fac flatexFacilityRow,
	acctByID map[string]account.Account,
	instByID map[string]account.Instrument,
	asOfDate string,
) (CollateralResponse, error) {
	type posKey struct{ accountID, instrumentID string }
	type cashKey struct{ accountID, currency string }

	qtyByPos := map[posKey]money.Decimal{}
	cashByAcctCcy := map[cashKey]money.Decimal{}

	rows, err := q.QueryContext(ctx, `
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
		if _, ok := acctByID[aid]; !ok {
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
		} else if ledger.LegRole(role) == ledger.LegCash {
			d, _ := money.Parse(amtStr)
			ck := cashKey{aid, strings.ToUpper(strings.TrimSpace(ccy))}
			cur, ok := cashByAcctCcy[ck]
			if !ok {
				cur = money.Zero()
			}
			cashByAcctCcy[ck], _ = cur.Add(d)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return CollateralResponse{}, err
	}
	rows.Close()

	// Convert Coinbase positive cash (EUR + foreign currencies with historical FX) & inspect assigned Flatex Cash (K18/K23).
	cbCashEUR := money.Zero()
	missingQuotes := 0
	staleQuotes := 0
	missingFactors := 0
	unconfirmedRules := 0
	var warnings []string
	var excludedList []CollateralPosition

	flatexAssignedCashByAcct := map[string]money.Decimal{}
	for ck, bal := range cashByAcctCcy {
		if !bal.IsPositive() {
			continue
		}
		acct := acctByID[ck.accountID]
		valEUR := bal
		if ck.currency != "EUR" {
			fxRate, fxConv, _, _, _, ok, err := marketdata.ResolveFXTx(ctx, q, ck.currency, asOfDate)
			if err != nil {
				return CollateralResponse{}, err
			}
			if !ok {
				missingQuotes++
				warnings = append(warnings, fmt.Sprintf("%s: Fehlender FX-Kurs für %s-Guthaben am %s.", acct.Name, ck.currency, asOfDate))
				continue
			}
			valEUR, err = money.ConvertToEUR(bal, fxRate, fxConv, money.ScaleSettlement)
			if err != nil {
				return CollateralResponse{}, err
			}
		}
		if acct.Provider == account.ProviderCoinbase {
			cbCashEUR, _ = cbCashEUR.Add(valEUR)
		} else if acct.Provider == account.ProviderFlatex && acct.AccountType == account.AccountTypeCash && fac.collateralAccts[acct.ID] {
			cur, ok := flatexAssignedCashByAcct[acct.ID]
			if !ok {
				cur = money.Zero()
			}
			flatexAssignedCashByAcct[acct.ID], _ = cur.Add(valEUR)
		}
	}

	// K23: Assigned Flatex CASH accounts without confirmed contract cash-collateral rule are transparently listed as excluded (0.00 EUR)!
	for aid, cashVal := range flatexAssignedCashByAcct {
		if !cashVal.IsPositive() {
			continue
		}
		acct := acctByID[aid]
		mvStr, _ := cashVal.FormatAmount2()
		zeroPct := "0.00"
		excludedList = append(excludedList, CollateralPosition{
			InstrumentID:        "cash:" + acct.ID,
			Name:                acct.Name + " (Guthaben · ohne bestätigte Cash-Beleihungsregel)",
			ShortTicker:         "EUR",
			AccountID:           acct.ID,
			AccountName:         acct.Name,
			Provider:            string(acct.Provider),
			AssetClass:          "CASH",
			Quantity:            mvStr,
			QuantityScale:       2,
			QuoteDate:           asOfDate,
			QuoteQuality:        marketdata.QualityCurrent,
			MarketValueEUR:      &mvStr,
			LendingFactorStatus: "EXCLUDED",
			LendingFactorPct:    &zeroPct,
			CollateralValueEUR:  "0.00",
			CollateralSharePct:  "0.00",
			Eligible:            false,
			ExclusionReason:     "FLATEX_CASH_COLLATERAL_UNCONFIRMED_IN04",
		})
		warnings = append(warnings, fmt.Sprintf("%s (%s €): Zugeordnetes Flatex-Cashkonto wird ohne vertraglich bestätigte Cash-Beleihungsregel (IN-04) konservativ mit 0,00 € Sicherheit angesetzt.", acct.Name, mvStr))
	}

	eligibleMarketTotal := money.Zero()
	totalCollateral := money.Zero()
	excludedCoinbaseAssets := money.Zero()

	var eligibleList []CollateralPosition

	for k, qty := range qtyByPos {
		if qty.IsZero() || qty.IsNegative() {
			continue
		}
		acct := acctByID[k.accountID]
		inst, ok := instByID[k.instrumentID]
		if !ok {
			continue
		}
		qRes, err := marketdata.ResolveEURPriceTx(ctx, q, inst.ID, string(inst.AssetClass), asOfDate)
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
		qtyStr := formatCreditQty(qty, inst.QuantityScale)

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
				Quantity:            qtyStr,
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

		// Eligible Flatex position: resolve versioned lending factor strictly without inventing defaults (K12).
		rf, err := resolveLendingFactorAtTx(ctx, q, inst.ID, qRes.Venue, asOfDate)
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
			// K47: Never present USER_CONFIGURED as contract-confirmed!
			switch rf.ruleSource {
			case RuleSourceContractConfirmed:
				factorStatus = "CONTRACT_CONFIRMED"
			case RuleSourceUserConfigured:
				factorStatus = "USER_CONFIGURED"
				unconfirmedRules++
			default:
				factorStatus = "UNCONFIRMED"
				unconfirmedRules++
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
			Quantity:             qtyStr,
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

// GetCreditRisk computes the complete deterministic 3-layer credit risk report inside ONE consistent read transaction:
// Calculated Model vs. Broker-Reported Availability vs. Interest & Cost Projection.
func (s *Service) GetCreditRisk(ctx context.Context, asOfDate string) (CreditRiskResponse, error) {
	return s.GetCreditRiskForFacility(ctx, "", asOfDate)
}

func (s *Service) GetCreditRiskForFacility(ctx context.Context, facilityID, asOfDate string) (CreditRiskResponse, error) {
	normDate, err := normalizeOptionalAsOfDate(asOfDate)
	if err != nil {
		return CreditRiskResponse{}, err
	}
	if curRev, err := s.store.InputRevision(ctx); err == nil {
		if cached, ok := s.getCachedRisk(creditCacheKey(facilityID, normDate, curRev)); ok {
			return cached, nil
		}
	}
	var resp CreditRiskResponse
	var snapRev int64
	err = s.store.WithReadTx(ctx, func(ctx context.Context, rtx *sql.Tx) error {
		var revErr error
		snapRev, revErr = db.InputRevisionTx(ctx, rtx)
		if revErr != nil {
			return revErr
		}
		fac, err := getFlatexFacilityTx(ctx, rtx, facilityID)
		if err != nil {
			return err
		}
		acctByID, instByID, err := loadAccountsAndInstrumentsTx(ctx, rtx)
		if err != nil {
			return err
		}
		col, err := getCollateralTx(ctx, rtx, fac, acctByID, instByID, normDate)
		if err != nil {
			return err
		}
		bookedCredit, bookedInterest, bookedFees, err := queryCreditBalancesAndCostsTx(ctx, rtx, fac.creditAccountID, normDate)
		if err != nil {
			return err
		}
		grossPortfolio, netPortfolio, fxMissingCount, fxWarnings, err := queryPortfolioGrossAndNetTx(ctx, rtx, acctByID, normDate, col)
		if err != nil {
			return err
		}
		reported, err := latestReportedSnapshotTx(ctx, rtx, fac.id, normDate)
		if err != nil {
			return err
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

		rate, rateFound, err := activeInterestRateTx(ctx, rtx, fac.id, normDate)
		if err != nil {
			return err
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
				fmt.Sprintf("%d Beleihungsfaktor(en) sind nicht vertraglich bestätigt (USER_CONFIGURED / UNCONFIRMED_MODEL · IN-04) — kein bestätigter Flatex-Vertrag.", col.UnconfirmedRuleCount))
		}
		if rateFound {
			rStr := rate.AnnualRatePct
			ic.ConfiguredAnnualRatePct = &rStr
			ic.RateSource = rate.RuleSource
			ic.RateValidFrom = rate.ValidFrom
			ann, mon := projectInterest(bookedCredit, rate.AnnualRatePct)
			ic.ProjectedAnnualInterestEUR = &ann
			ic.ProjectedMonthlyInterestEUR = &mon
			if rate.RuleSource != RuleSourceContractConfirmed {
				unconfirmedNotices = append(unconfirmedNotices,
					fmt.Sprintf("Kreditzinssatz (%s %% p.a., Quelle %s) ist nicht vertraglich bestätigt (IN-04) — kein bestätigter Flatex-Vertragszins.",
						strings.ReplaceAll(rate.AnnualRatePct, ".", ","), rate.RuleSource))
			}
		} else {
			unconfirmedNotices = append(unconfirmedNotices, "Kein Kreditzinssatz hinterlegt — Zinskostenprojektion nicht berechnet.")
		}
		if !reported.Available {
			unconfirmedNotices = append(unconfirmedNotices, "Kein von Flatex gemeldeter verfügbarer Kreditbetrag hinterlegt (offene Orders/Reserven derzeit nicht aus Flatex-Meldung bekannt).")
		}

		warnings := append([]string{}, col.Warnings...)
		warnings = append(warnings, fxWarnings...)
		if reported.Available && reported.SnapshotStale {
			warnings = append(warnings, fmt.Sprintf("Externe Flatex-Meldung vom %s ist %d Tage alt — Reserven/Einschränkungen ggf. nicht mehr aktuell.", reported.AsOf, reported.SnapshotAgeDays))
		}
		if calc.LimitingFactor == "CONTRACT_LIMIT_BOUND" {
			warnings = append(warnings, fmt.Sprintf("Effektiver Kreditrahmen ist durch die vertragliche Kreditlinie (%s €) gedeckelt (Beleihungswert %s € liegt höher).", calc.ContractCreditLimitEUR, calc.TotalCollateralValueEUR))
		}
		if calc.RiskStatus == "SHORTFALL" {
			warnings = append(warnings, fmt.Sprintf("ACHTUNG: Rechnerische Unterdeckung von %s €!", calc.ShortfallEUR))
		}
		if unconfirmedNotices == nil {
			unconfirmedNotices = []string{}
		}

		dataStatus := col.DataStatus
		missingQuotes := col.MissingQuoteCount + fxMissingCount
		if fxMissingCount > 0 {
			dataStatus = "PARTIAL"
		}

		resp = CreditRiskResponse{
			AsOf:                   normDate,
			MethodVersion:          MethodVersion,
			FacilityID:             fac.id,
			FacilityName:           fac.name,
			RuleVersion:            fac.ruleVersion,
			DataStatus:             dataStatus,
			CalculatedModel:        calc,
			BrokerReported:         reported,
			InterestAndCosts:       ic,
			MissingQuoteCount:      missingQuotes,
			StaleQuoteCount:        col.StaleQuoteCount,
			MissingFactorCount:     col.MissingLendingFactorCnt,
			UnconfirmedRuleNotices: unconfirmedNotices,
			Warnings:               warnings,
		}
		return nil
	})
	if err == nil && snapRev > 0 {
		s.putCachedRisk(creditCacheKey(facilityID, normDate, snapRev), resp)
	}
	return resp, err
}

// GetCreditHistory computes historical credit balance, collateral value (with historically valid lending factors!),
// effective credit line, reserves-consistent available headroom, and active booked interest/fee events over [fromDate..toDate] (K16).
func (s *Service) GetCreditHistory(ctx context.Context, fromDate, toDate string) (CreditHistoryResponse, error) {
	return s.GetCreditHistoryForFacility(ctx, "", fromDate, toDate)
}

func (s *Service) GetCreditHistoryForFacility(ctx context.Context, facilityID, fromDate, toDate string) (CreditHistoryResponse, error) {
	toNorm, err := normalizeOptionalAsOfDate(toDate)
	if err != nil {
		return CreditHistoryResponse{}, err
	}
	var fromNorm string
	if strings.TrimSpace(fromDate) == "" {
		tTo, _ := domain.ParseISODate(toNorm)
		fromNorm = tTo.AddDate(-1, 0, 0).Format("2006-01-02")
	} else {
		tFrom, err := domain.ParseISODate(fromDate)
		if err != nil {
			return CreditHistoryResponse{}, domain.ValidationError("INVALID_FROM_DATE", "from must be a valid YYYY-MM-DD calendar date")
		}
		fromNorm = tFrom.Format("2006-01-02")
	}
	if fromNorm > toNorm {
		return CreditHistoryResponse{}, domain.ValidationError("INVALID_DATE_RANGE", "from must not be after to")
	}

	var resp CreditHistoryResponse
	err = s.store.WithReadTx(ctx, func(ctx context.Context, rtx *sql.Tx) error {
		fac, err := getFlatexFacilityTx(ctx, rtx, facilityID)
		if err != nil {
			return err
		}
		acctByID, instByID, err := loadAccountsAndInstrumentsTx(ctx, rtx)
		if err != nil {
			return err
		}

		// K16: Collect ALL meaningful transition dates: quotes, ledger events, lending factor valid_from / valid_to / day-after-expiry, and external snapshot dates.
		dateSet := map[string]struct{}{fromNorm: {}, toNorm: {}}
		transitionSet := map[string]struct{}{fromNorm: {}, toNorm: {}}

		dRows, err := rtx.QueryContext(ctx, `
			SELECT DISTINCT quote_date FROM price_quotes WHERE quote_date >= ? AND quote_date <= ?
			UNION
			SELECT DISTINCT trade_date FROM ledger_events WHERE trade_date >= ? AND trade_date <= ?
		`, fromNorm, toNorm, fromNorm, toNorm)
		if err != nil {
			return err
		}
		for dRows.Next() {
			var d string
			if err := dRows.Scan(&d); err == nil && d != "" {
				dateSet[d] = struct{}{}
			}
		}
		dRows.Close()

		tRows, err := rtx.QueryContext(ctx, `
			SELECT valid_from, COALESCE(valid_to, '') FROM instrument_lending_factors
			WHERE (valid_from >= ? AND valid_from <= ?) OR (valid_to >= ? AND valid_to <= ?)
		`, fromNorm, toNorm, fromNorm, toNorm)
		if err != nil {
			return err
		}
		for tRows.Next() {
			var vf, vt string
			if err := tRows.Scan(&vf, &vt); err == nil {
				if vf >= fromNorm && vf <= toNorm {
					dateSet[vf] = struct{}{}
					transitionSet[vf] = struct{}{}
				}
				if vt != "" && vt >= fromNorm && vt <= toNorm {
					dateSet[vt] = struct{}{}
					transitionSet[vt] = struct{}{}
					nextDay := shiftISODate(vt, 1)
					if nextDay >= fromNorm && nextDay <= toNorm {
						dateSet[nextDay] = struct{}{}
						transitionSet[nextDay] = struct{}{}
					}
				}
			}
		}
		tRows.Close()

		sRows, err := rtx.QueryContext(ctx, `
			SELECT DISTINCT as_of FROM credit_facility_external_snapshots
			WHERE facility_id = ? AND as_of >= ? AND as_of <= ?
		`, fac.id, fromNorm, toNorm)
		if err != nil {
			return err
		}
		for sRows.Next() {
			var d string
			if err := sRows.Scan(&d); err == nil && d != "" {
				dateSet[d] = struct{}{}
				transitionSet[d] = struct{}{}
			}
		}
		sRows.Close()

		dates := make([]string, 0, len(dateSet))
		for d := range dateSet {
			dates = append(dates, d)
		}
		sort.Strings(dates)

		// Preserve EVERY date for ranges up to 400 dates (covers full 366-day year without dropping 61+ day transitions!);
		// for multi-year ranges (>400 dates), always retain all rule/snapshot transition dates plus evenly spaced points.
		if len(dates) > 400 {
			keep := map[string]struct{}{}
			for d := range transitionSet {
				keep[d] = struct{}{}
			}
			step := float64(len(dates)-1) / 365.0
			for i := 0; i < 366; i++ {
				idx := int(float64(i)*step + 0.5)
				if idx >= len(dates) {
					idx = len(dates) - 1
				}
				keep[dates[idx]] = struct{}{}
			}
			reduced := make([]string, 0, len(keep))
			for d := range keep {
				reduced = append(reduced, d)
			}
			sort.Strings(reduced)
			dates = reduced
		}

		// K16 / R10: Query ONLY active non-reversal INTEREST and FEE legs on the credit account
		// (NEVER double-count the offsetting CASH leg, and NEVER count REVERSAL counter-legs as fees or interest!).
		evRows, err := rtx.QueryContext(ctx, `
			SELECT e.id, e.trade_date, e.event_type, l.leg_role, l.amount, l.currency, COALESCE(e.notes, '')
			FROM ledger_events e
			JOIN ledger_legs l ON l.event_id = e.id
			WHERE e.status = 'POSTED'
			  AND e.event_type != 'REVERSAL'
			  AND l.account_id = ?
			  AND l.leg_role IN ('INTEREST', 'FEE')
			  AND e.trade_date >= ? AND e.trade_date <= ?
			ORDER BY e.trade_date DESC, e.created_at DESC
		`, fac.creditAccountID, fromNorm, toNorm)
		if err != nil {
			return err
		}
		interestEvents := []CreditInterestEvent{}
		totInterest := money.Zero()
		totFees := money.Zero()
		for evRows.Next() {
			var id, dt, et, role, amtStr, ccy, notes string
			if err := evRows.Scan(&id, &dt, &et, &role, &amtStr, &ccy, &notes); err != nil {
				evRows.Close()
				return err
			}
			d, _ := money.Parse(amtStr)
			valEUR := d.Abs()
			ccyU := strings.ToUpper(strings.TrimSpace(ccy))
			if ccyU != "EUR" {
				if fxRate, fxConv, _, _, _, ok, err := marketdata.ResolveFXTx(ctx, rtx, ccyU, dt); err == nil && ok {
					valEUR, _ = money.ConvertToEUR(valEUR, fxRate, fxConv, money.ScaleSettlement)
				}
			}
			if ledger.LegRole(role) == ledger.LegInterest {
				totInterest, _ = totInterest.Add(valEUR)
			} else {
				totFees, _ = totFees.Add(valEUR)
			}
			fStr, _ := valEUR.FormatAmount2()
			interestEvents = append(interestEvents, CreditInterestEvent{
				ID: id, Date: dt, EventType: et, AmountEUR: fStr, Notes: notes,
			})
		}
		if err := evRows.Err(); err != nil {
			evRows.Close()
			return err
		}
		evRows.Close()

		// Evaluate each historical date with the EXACT SAME formula (including reserves!) as GetCreditRisk (K16).
		series := make([]CreditHistoryPoint, 0, len(dates))
		for _, d := range dates {
			col, err := getCollateralTx(ctx, rtx, fac, acctByID, instByID, d)
			if err != nil {
				return err
			}
			bookedCredit, _, _, err := queryCreditBalancesAndCostsTx(ctx, rtx, fac.creditAccountID, d)
			if err != nil {
				return err
			}
			grossWorth, netWorth, fxMissing, _, err := queryPortfolioGrossAndNetTx(ctx, rtx, acctByID, d, col)
			if err != nil {
				return err
			}
			reported, err := latestReportedSnapshotTx(ctx, rtx, fac.id, d)
			if err != nil {
				return err
			}
			openRes := parseZeroable(reported.OpenOrdersReservedEUR)
			otherRestr := parseZeroable(reported.OtherRestrictionsEUR)
			totCol, _ := money.Parse(col.TotalCollateralValueEUR)
			eligMV, _ := money.Parse(col.EligibleMarketValueEUR)
			calc := buildCalculatedModel(fac.creditLimit, eligMV, totCol, bookedCredit, openRes, otherRestr, reported.Available, col.WeightedAvgLendingPct, grossWorth, netWorth, col.ExcludedCoinbaseValueEUR, col.ExcludedCoinbaseCashEUR)

			st := "COMPLETE"
			if col.MissingQuoteCount > 0 || col.MissingLendingFactorCnt > 0 || fxMissing > 0 {
				st = "PARTIAL"
			}
			series = append(series, CreditHistoryPoint{
				Date:                    d,
				BookedCreditEUR:         calc.BookedCreditBalanceEUR,
				EligibleMarketValueEUR:  calc.EligibleMarketValueEUR,
				TotalCollateralValueEUR: calc.TotalCollateralValueEUR,
				EffectiveCreditLineEUR:  calc.EffectiveCreditLineEUR,
				AvailableCreditEUR:      calc.AvailableCreditEUR,
				CreditUtilizationPct:    calc.CreditUtilizationPct,
				PortfolioNetWorthEUR:    calc.PortfolioNetWorthEUR,
				DataStatus:              st,
			})
		}

		tiStr, _ := totInterest.FormatAmount2()
		tfStr, _ := totFees.FormatAmount2()
		resp = CreditHistoryResponse{
			From:                 fromNorm,
			To:                   toNorm,
			MethodVersion:        MethodVersion,
			FacilityID:           fac.id,
			TotalBookedInterest:  tiStr,
			TotalBookedFees:      tfStr,
			Series:               series,
			InterestAndFeeEvents: interestEvents,
		}
		return nil
	})
	return resp, err
}

// --- Internal Helpers ---

// queryCreditBalancesAndCostsTx computes booked credit debt (from all signed CASH legs so reversals cancel cleanly)
// and booked interest / credit fees strictly from active POSTED non-REVERSAL INTEREST/FEE legs (K16 / R10).
func queryCreditBalancesAndCostsTx(ctx context.Context, q marketdata.Queryable, creditAcctID, asOfDate string) (used, interest, fees money.Decimal, err error) {
	used = money.Zero()
	interest = money.Zero()
	fees = money.Zero()

	rows, err := q.QueryContext(ctx, `
		SELECT e.status, e.event_type, e.trade_date, l.leg_role, l.amount, l.currency
		FROM ledger_legs l
		JOIN ledger_events e ON e.id = l.event_id
		WHERE l.account_id = ? AND e.trade_date <= ?
	`, creditAcctID, asOfDate)
	if err != nil {
		return used, interest, fees, err
	}
	defer rows.Close()
	for rows.Next() {
		var st, et, dt, role, amtStr, ccy string
		if err := rows.Scan(&st, &et, &dt, &role, &amtStr, &ccy); err != nil {
			return used, interest, fees, err
		}
		d, _ := money.Parse(amtStr)
		ccyU := strings.ToUpper(strings.TrimSpace(ccy))
		valEUR := d
		if ccyU != "EUR" {
			if fxRate, fxConv, _, _, _, ok, fxErr := marketdata.ResolveFXTx(ctx, q, ccyU, dt); fxErr == nil && ok {
				valEUR, _ = money.ConvertToEUR(d, fxRate, fxConv, money.ScaleAmount)
			}
		}
		switch ledger.LegRole(role) {
		case ledger.LegCash:
			// Signed sum across all legs (original + reversal cancel out cleanly).
			used, _ = used.Add(valEUR)
		case ledger.LegInterest:
			// K16/R10: Count ONLY active POSTED non-REVERSAL interest legs!
			if st == string(ledger.StatusPosted) && et != string(ledger.EventReversal) {
				interest, _ = interest.Add(valEUR.Abs())
			}
		case ledger.LegFee:
			// K16/R10: Count ONLY active POSTED non-REVERSAL fee legs!
			if st == string(ledger.StatusPosted) && et != string(ledger.EventReversal) {
				fees, _ = fees.Add(valEUR.Abs())
			}
		}
	}
	if used.IsNegative() {
		used = used.Abs()
	} else {
		used = money.Zero()
	}
	return used, interest, fees, rows.Err()
}

// queryPortfolioGrossAndNetTx aggregates all open assets + EUR and FX-converted cash - liabilities as of asOfDate (K18/K23).
func queryPortfolioGrossAndNetTx(
	ctx context.Context,
	q marketdata.Queryable,
	acctByID map[string]account.Account,
	asOfDate string,
	col CollateralResponse,
) (gross, net money.Decimal, fxMissingCount int, fxWarnings []string, err error) {
	assets := money.Zero()
	if em, err := money.Parse(col.EligibleMarketValueEUR); err == nil {
		assets, _ = assets.Add(em)
	}
	for _, ep := range col.ExcludedPositions {
		if ep.AssetClass == "CASH" {
			// Flatex Cash is counted via cashByAcctCcy below — never double-count!
			continue
		}
		if ep.MarketValueEUR != nil {
			if mv, err := money.Parse(*ep.MarketValueEUR); err == nil {
				assets, _ = assets.Add(mv)
			}
		}
	}

	type acctCcy struct{ accountID, currency string }
	cashByAcctCcy := map[acctCcy]money.Decimal{}
	rows, err := q.QueryContext(ctx, `
		SELECT l.account_id, l.currency, l.amount
		FROM ledger_legs l
		JOIN ledger_events e ON e.id = l.event_id
		WHERE l.leg_role = 'CASH' AND e.trade_date <= ?
	`, asOfDate)
	if err != nil {
		return money.Zero(), money.Zero(), 0, nil, err
	}
	for rows.Next() {
		var aid, ccy, amtStr string
		if err := rows.Scan(&aid, &ccy, &amtStr); err != nil {
			rows.Close()
			return money.Zero(), money.Zero(), 0, nil, err
		}
		d, _ := money.Parse(amtStr)
		k := acctCcy{aid, strings.ToUpper(strings.TrimSpace(ccy))}
		cur, ok := cashByAcctCcy[k]
		if !ok {
			cur = money.Zero()
		}
		cashByAcctCcy[k], _ = cur.Add(d)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return money.Zero(), money.Zero(), 0, nil, err
	}
	rows.Close()

	posCash := money.Zero()
	liab := money.Zero()
	for k, bal := range cashByAcctCcy {
		if bal.IsZero() {
			continue
		}
		balEUR := bal
		if k.currency != "EUR" {
			fxRate, fxConv, _, _, _, ok, fxErr := marketdata.ResolveFXTx(ctx, q, k.currency, asOfDate)
			if fxErr != nil {
				return money.Zero(), money.Zero(), 0, nil, fxErr
			}
			if !ok {
				fxMissingCount++
				acctName := k.accountID
				if a, ok := acctByID[k.accountID]; ok {
					acctName = a.Name
				}
				fxWarnings = append(fxWarnings, fmt.Sprintf("%s: Fehlender FX-Kurs für %s-Saldo am %s — im Gesamtvermögen unvollständig.", acctName, k.currency, asOfDate))
				continue
			}
			balEUR, err = money.ConvertToEUR(bal, fxRate, fxConv, money.ScaleSettlement)
			if err != nil {
				return money.Zero(), money.Zero(), 0, nil, err
			}
		}
		if acctByID[k.accountID].AccountType == account.AccountTypeCreditFacility {
			if balEUR.IsNegative() {
				liab, _ = liab.Add(balEUR.Abs())
			}
		} else if balEUR.IsPositive() {
			posCash, _ = posCash.Add(balEUR)
		} else if balEUR.IsNegative() {
			liab, _ = liab.Add(balEUR.Abs())
		}
	}
	gross, _ = assets.Add(posCash)
	net, _ = gross.Sub(liab)
	return gross, net, fxMissingCount, fxWarnings, nil
}

func latestReportedSnapshotTx(ctx context.Context, q marketdata.Queryable, facilityID, asOfDate string) (BrokerReportedSnapshot, error) {
	var snap BrokerReportedSnapshot
	var repStr string
	err := q.QueryRowContext(ctx, `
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
	if tAsOf, err1 := domain.ParseISODate(asOfDate); err1 == nil {
		if tSnap, err2 := domain.ParseISODate(snap.AsOf); err2 == nil {
			age := int(tAsOf.Sub(tSnap).Hours() / 24)
			if age < 0 {
				age = 0
			}
			snap.SnapshotAgeDays = age
			snap.SnapshotStale = age > snapshotStaleDaysThreshold
		}
	}
	return snap, nil
}

func activeInterestRateTx(ctx context.Context, q marketdata.Queryable, facilityID, asOfDate string) (InterestRateRule, bool, error) {
	var r InterestRateRule
	var src string
	err := q.QueryRowContext(ctx, `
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
	committedUtilPct := computeUtilizationPct(usedPlusRestr, effLine)
	critDrop := computeCriticalDropPct(totalCollateral, usedPlusRestr)
	riskStatus := classifyRiskStatus(available, usedPlusRestr, utilPct, committedUtilPct)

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
		CommittedUtilizationPct:  committedUtilPct,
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

// classifyRiskStatus distinguishes zero-obligation 0/0 facilities (SAFE) from actual credit stress (K23).
func classifyRiskStatus(available, obligation money.Decimal, bookedUtilStr, committedUtilStr string) string {
	if available.IsNegative() {
		return "SHORTFALL"
	}
	if !obligation.IsPositive() {
		return "SAFE"
	}
	bookedUtil, _ := money.Parse(bookedUtilStr)
	committedUtil, _ := money.Parse(committedUtilStr)
	maxUtil := bookedUtil
	if committedUtil.Compare(maxUtil) > 0 {
		maxUtil = committedUtil
	}
	if available.IsZero() || maxUtil.Compare(money.MustParse("85")) >= 0 {
		return "CRITICAL"
	}
	if maxUtil.Compare(money.MustParse("65")) >= 0 {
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

func normalizeOptionalAsOfDate(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Now().UTC().Format("2006-01-02"), nil
	}
	t, err := domain.ParseISODate(s)
	if err != nil {
		return "", domain.ValidationError("INVALID_AS_OF", "asOf must be a valid YYYY-MM-DD calendar date")
	}
	return t.Format("2006-01-02"), nil
}

func formatCreditQty(qty money.Decimal, quantityScale int) string {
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
