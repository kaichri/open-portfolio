package credit

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"dev.openportfolio/app/internal/account"
	"dev.openportfolio/app/internal/domain"
	"dev.openportfolio/app/internal/marketdata"
	"dev.openportfolio/app/internal/money"
)

// SimulateStress runs a strictly read-only, non-binding combined price, lending-factor, credit-delta,
// and interest-rate stress simulation in exact apd/v3 arithmetic. It NEVER modifies SQLite state.
func (s *Service) SimulateStress(ctx context.Context, req StressRequest) (StressResponse, error) {
	asOf, err := normalizeOptionalAsOfDate(req.AsOf)
	if err != nil {
		return StressResponse{}, err
	}

	globalDrop, err := parseRangeDecimal(req.GlobalDropPct, "globalDropPct", "0", "70")
	if err != nil {
		return StressResponse{}, err
	}
	globalFactorRed, err := parseRangeDecimal(req.GlobalLendingReductionPct, "globalLendingReductionPct", "0", "100")
	if err != nil {
		return StressResponse{}, err
	}
	creditDelta := money.Zero()
	if strings.TrimSpace(req.CreditDeltaEUR) != "" {
		creditDelta, err = money.ParseMaxScale(req.CreditDeltaEUR, 4)
		if err != nil {
			return StressResponse{}, domain.ValidationError("INVALID_CREDIT_DELTA", "creditDeltaEur must be valid decimal")
		}
	}
	rateDelta := money.Zero()
	if strings.TrimSpace(req.InterestRateDeltaPct) != "" {
		rateDelta, err = money.ParseMaxScale(req.InterestRateDeltaPct, 4)
		if err != nil {
			return StressResponse{}, domain.ValidationError("INVALID_INTEREST_DELTA", "interestRateDeltaPct must be valid decimal")
		}
	}

	// Validate asset-class drops (0..70%) and per-instrument overrides (0..95%).
	classDrops := map[string]money.Decimal{}
	for k, v := range req.AssetClassDrops {
		if strings.TrimSpace(v) == "" {
			continue
		}
		d, err := parseRangeDecimal(v, "assetClassDrops."+k, "0", "70")
		if err != nil {
			return StressResponse{}, err
		}
		classDrops[strings.ToUpper(strings.TrimSpace(k))] = d
	}
	instDrops := map[string]money.Decimal{}
	for k, v := range req.InstrumentDrops {
		if strings.TrimSpace(v) == "" {
			continue
		}
		d, err := parseRangeDecimal(v, "instrumentDrops."+k, "0", "95")
		if err != nil {
			return StressResponse{}, err
		}
		instDrops[k] = d
	}
	instFactors := map[string]money.Decimal{}
	for k, v := range req.InstrumentLendingFactorsPct {
		if strings.TrimSpace(v) == "" {
			continue
		}
		d, err := parseRangeDecimal(v, "instrumentLendingFactorsPct."+k, "0", "100")
		if err != nil {
			return StressResponse{}, err
		}
		instFactors[k] = d
	}

	risk, err := s.GetCreditRiskForFacility(ctx, req.FacilityID, asOf)
	if err != nil {
		return StressResponse{}, err
	}
	col, err := s.GetCollateralForFacility(ctx, req.FacilityID, asOf)
	if err != nil {
		return StressResponse{}, err
	}

	contractLimit, _ := money.Parse(risk.CalculatedModel.ContractCreditLimitEUR)
	baseBooked, _ := money.Parse(risk.CalculatedModel.BookedCreditBalanceEUR)
	openRes, _ := money.Parse(risk.CalculatedModel.OpenOrdersReservedEUR)
	otherRestr, _ := money.Parse(risk.CalculatedModel.OtherRestrictionsEUR)

	baseline := buildStressSummary(
		parseZeroable(risk.CalculatedModel.EligibleMarketValueEUR),
		parseZeroable(risk.CalculatedModel.TotalCollateralValueEUR),
		contractLimit,
		baseBooked,
		openRes,
		otherRestr,
		risk.InterestAndCosts.ConfiguredAnnualRatePct,
	)

	// Apply deterministic stress to each eligible Flatex position (Coinbase strictly excluded!).
	stressedMVTotal := money.Zero()
	stressedColTotal := money.Zero()
	stressedPositions := make([]StressedPosition, 0, len(col.EligiblePositions))
	warnings := append([]string{}, risk.Warnings...)

	hundred := money.MustParse("100")

	for _, p := range col.EligiblePositions {
		dropPct := globalDrop
		if d, ok := classDrops[strings.ToUpper(p.AssetClass)]; ok {
			dropPct = d
		}
		if d, ok := instDrops[p.InstrumentID]; ok {
			dropPct = d
		}

		// Effective lending factor: per-instrument override > (base factor - global reduction, floored at 0).
		// Missing base factor without explicit override remains conservatively 0.00!
		var stressedFactorPct *money.Decimal
		if ov, ok := instFactors[p.InstrumentID]; ok {
			ovCopy := ov
			stressedFactorPct = &ovCopy
		} else if p.LendingFactorPct != nil {
			bf, _ := money.Parse(*p.LendingFactorPct)
			sf, _ := bf.Sub(globalFactorRed)
			if sf.IsNegative() {
				sf = money.Zero()
			}
			stressedFactorPct = &sf
		}

		var stressedMVPtr *string
		stressedColDec := money.Zero()

		if p.MarketValueEUR != nil && p.QuoteQuality != marketdata.QualityMissing {
			baseMV, _ := money.Parse(*p.MarketValueEUR)
			remPct, _ := hundred.Sub(dropPct)
			mult, _ := remPct.Div(hundred)
			sMV, _ := baseMV.Mul(mult)
			sMV, _ = sMV.Quantize(money.ScaleSettlement)
			sMVStr, _ := sMV.FormatAmount2()
			stressedMVPtr = &sMVStr
			stressedMVTotal, _ = stressedMVTotal.Add(sMV)

			if stressedFactorPct != nil {
				fFrac, _ := stressedFactorPct.Div(hundred)
				sCol, _ := sMV.Mul(fFrac)
				sCol, _ = sCol.Quantize(money.ScaleSettlement)
				stressedColDec = sCol
				stressedColTotal, _ = stressedColTotal.Add(sCol)
			}
		}

		baseColDec := parseZeroable(p.CollateralValueEUR)
		colDelta, _ := stressedColDec.Sub(baseColDec)

		dropStr, _ := dropPct.FormatAmount2()
		sColStr, _ := stressedColDec.FormatAmount2()
		deltaStr, _ := colDelta.FormatAmount2()
		var sFactorStr *string
		if stressedFactorPct != nil {
			fs, _ := stressedFactorPct.FormatAmount2()
			sFactorStr = &fs
		}

		stressedPositions = append(stressedPositions, StressedPosition{
			InstrumentID:           p.InstrumentID,
			Name:                   p.Name,
			ShortTicker:            p.ShortTicker,
			ISIN:                   p.ISIN,
			AssetClass:             p.AssetClass,
			AppliedPriceDropPct:    dropStr,
			BaseMarketValueEUR:     p.MarketValueEUR,
			StressedMarketValueEUR: stressedMVPtr,
			BaseLendingPct:         p.LendingFactorPct,
			StressedLendingPct:     sFactorStr,
			BaseCollateralEUR:      p.CollateralValueEUR,
			StressedCollateralEUR:  sColStr,
			CollateralDeltaEUR:     deltaStr,
			QuoteQuality:           string(p.QuoteQuality),
			LendingFactorStatus:    p.LendingFactorStatus,
		})
	}

	stressedBooked, _ := baseBooked.Add(creditDelta)
	if stressedBooked.IsNegative() {
		stressedBooked = money.Zero()
	}

	var stressedRatePtr *string
	if risk.InterestAndCosts.ConfiguredAnnualRatePct != nil {
		br, _ := money.Parse(*risk.InterestAndCosts.ConfiguredAnnualRatePct)
		sr, _ := br.Add(rateDelta)
		if sr.IsNegative() {
			sr = money.Zero()
		}
		srStr, _ := sr.FormatAmount2()
		stressedRatePtr = &srStr
	} else if rateDelta.IsPositive() {
		srStr, _ := rateDelta.FormatAmount2()
		stressedRatePtr = &srStr
	}

	stressed := buildStressSummary(
		stressedMVTotal,
		stressedColTotal,
		contractLimit,
		stressedBooked,
		openRes,
		otherRestr,
		stressedRatePtr,
	)

	if stressed.RiskStatus == "SHORTFALL" {
		warnings = append(warnings, fmt.Sprintf("Stressszenario führt zu einer Unterdeckung von %s €.", stressed.ShortfallEUR))
	} else if stressed.RiskStatus == "CRITICAL" {
		warnings = append(warnings, fmt.Sprintf("Stressszenario erreicht kritischen Bereich (Verfügbar: %s €, Auslastung %s %%).", stressed.AvailableCreditEUR, stressed.CreditUtilizationPct))
	}

	return StressResponse{
		SimulationOnly: true,
		NonBinding:     true,
		AsOf:           asOf,
		MethodVersion:  MethodVersion,
		ScenarioName:   req.ScenarioName,
		AppliedInput:   req,
		Baseline:       baseline,
		Stressed:       stressed,
		Positions:      stressedPositions,
		Warnings:       warnings,
	}, nil
}

// SimulateTrade runs a strictly read-only simulation of a Flatex BUY or SELL order (including fees and funding source),
// verifying actual Flatex EUR cash liquidity for CASH buys, actual held Flatex positions for SELL orders,
// credit repayment caps & excess cash proceeds, and zero DB mutation (K24 / R15).
func (s *Service) SimulateTrade(ctx context.Context, req TradeSimulationRequest) (TradeSimulationResponse, error) {
	asOf, err := normalizeOptionalAsOfDate(req.AsOf)
	if err != nil {
		return TradeSimulationResponse{}, err
	}
	side := strings.ToUpper(strings.TrimSpace(req.Side))
	if side != "BUY" && side != "SELL" {
		return TradeSimulationResponse{}, domain.ValidationError("INVALID_TRADE_SIDE", "side must be BUY or SELL")
	}
	if strings.TrimSpace(req.InstrumentID) == "" {
		return TradeSimulationResponse{}, domain.ValidationError("MISSING_INSTRUMENT_ID", "instrumentId is required")
	}
	inst, err := s.accounts.GetInstrument(ctx, req.InstrumentID)
	if err != nil {
		return TradeSimulationResponse{}, err
	}
	if inst.AssetClass == account.AssetClassCrypto {
		return TradeSimulationResponse{}, domain.ValidationError("COINBASE_COLLATERAL_FORBIDDEN",
			"Crypto / Coinbase instruments are strictly excluded from Flatex credit collateral simulations")
	}

	grossDec, err := money.ParseMaxScale(req.GrossAmountEUR, 4)
	if err != nil || !grossDec.IsPositive() {
		return TradeSimulationResponse{}, domain.ValidationError("INVALID_GROSS_AMOUNT", "grossAmountEur must be positive")
	}
	grossDec, _ = grossDec.Quantize(money.ScaleSettlement)

	// K24: Strictly validate FeeEUR — never silently coerce invalid text to 0.00!
	feeDec := money.Zero()
	if strings.TrimSpace(req.FeeEUR) != "" {
		feeDec, err = money.ParseMaxScale(req.FeeEUR, 4)
		if err != nil || feeDec.IsNegative() {
			return TradeSimulationResponse{}, domain.ValidationError("INVALID_FEE", "feeEur must be a non-negative decimal")
		}
		feeDec, _ = feeDec.Quantize(money.ScaleSettlement)
	}

	funding := strings.ToUpper(strings.TrimSpace(req.FundingSource))
	if funding == "" {
		funding = "CREDIT"
	}
	if funding != "CREDIT" && funding != "CASH" {
		return TradeSimulationResponse{}, domain.ValidationError("INVALID_FUNDING_SOURCE", "fundingSource must be CREDIT or CASH")
	}

	risk, err := s.GetCreditRiskForFacility(ctx, req.FacilityID, asOf)
	if err != nil {
		return TradeSimulationResponse{}, err
	}
	col, err := s.GetCollateralForFacility(ctx, req.FacilityID, asOf)
	if err != nil {
		return TradeSimulationResponse{}, err
	}
	flatexCashEUR, err := s.queryFlatexEURCashBalance(ctx, asOf)
	if err != nil {
		return TradeSimulationResponse{}, err
	}

	// Determine applied lending factor: explicit override or configured rule for this instrument (never silent 60%!).
	var factorPct money.Decimal
	var warnings []string
	if req.OverrideLendingPct != nil && strings.TrimSpace(*req.OverrideLendingPct) != "" {
		factorPct, err = parseRangeDecimal(*req.OverrideLendingPct, "overrideLendingPct", "0", "100")
		if err != nil {
			return TradeSimulationResponse{}, err
		}
	} else {
		venue := ""
		for _, ep := range col.EligiblePositions {
			if ep.InstrumentID == inst.ID && ep.Venue != "" {
				venue = ep.Venue
				break
			}
		}
		if venue == "" {
			if rq, err := s.marketdata.ResolveEURPrice(ctx, inst.ID, string(inst.AssetClass), asOf); err == nil {
				venue = rq.Venue
			}
		}
		rf, err := s.ResolveLendingFactorAt(ctx, inst.ID, venue, asOf)
		if err != nil {
			return TradeSimulationResponse{}, err
		}
		if rf.found {
			factorPct = rf.pct
		} else {
			factorPct = money.Zero()
			warnings = append(warnings, fmt.Sprintf("Für %s ist kein Beleihungsfaktor konfiguriert — Simulation rechnet konservativ mit 0,00 %%.", inst.Name))
		}
	}

	hundred := money.MustParse("100")
	factorFrac, _ := factorPct.Div(hundred)
	colDeltaMag, _ := grossDec.Mul(factorFrac)
	colDeltaMag, _ = colDeltaMag.Quantize(money.ScaleSettlement)

	baseMV := parseZeroable(risk.CalculatedModel.EligibleMarketValueEUR)
	baseCol := parseZeroable(risk.CalculatedModel.TotalCollateralValueEUR)
	contractLimit := parseZeroable(risk.CalculatedModel.ContractCreditLimitEUR)
	baseBooked := parseZeroable(risk.CalculatedModel.BookedCreditBalanceEUR)
	openRes := parseZeroable(risk.CalculatedModel.OpenOrdersReservedEUR)
	otherRestr := parseZeroable(risk.CalculatedModel.OtherRestrictionsEUR)

	before := buildStressSummary(baseMV, baseCol, contractLimit, baseBooked, openRes, otherRestr, risk.InterestAndCosts.ConfiguredAnnualRatePct)

	var mvDelta, colDelta, creditDelta money.Decimal
	excessProceeds := money.Zero()
	feasible := true

	if side == "BUY" {
		mvDelta = grossDec
		colDelta = colDeltaMag
		totalCost, _ := grossDec.Add(feeDec)
		if funding == "CREDIT" {
			creditDelta = totalCost
		} else {
			creditDelta = money.Zero()
			// K24 / R15: CASH buy requires sufficient Flatex EUR cash (Coinbase cash strictly excluded!).
			if flatexCashEUR.Compare(totalCost) < 0 {
				feasible = false
				fcStr, _ := flatexCashEUR.FormatAmount2()
				tcStr, _ := totalCost.FormatAmount2()
				warnings = append(warnings, fmt.Sprintf("Unzureichendes Flatex-EUR-Guthaben für CASH-Kauf (%s € verfügbar, %s € benötigt; Coinbase-Cash ausgeschlossen).", fcStr, tcStr))
			}
		}
	} else {
		// K24 / R15: SELL requires an existing eligible Flatex holding with sufficient market value!
		heldMV := money.Zero()
		foundPos := false
		missingHeldQuote := false
		for _, ep := range col.EligiblePositions {
			if ep.InstrumentID == inst.ID {
				foundPos = true
				if ep.MarketValueEUR == nil || ep.QuoteQuality == marketdata.QualityMissing {
					missingHeldQuote = true
				} else {
					curMV := parseZeroable(*ep.MarketValueEUR)
					heldMV, _ = heldMV.Add(curMV)
				}
			}
		}
		if !foundPos || missingHeldQuote {
			feasible = false
			warnings = append(warnings, fmt.Sprintf("Verkauf nicht darstellbar: Kein bewertbarer Flatex-Bestand für %s vorhanden.", inst.Name))
		} else if grossDec.Compare(heldMV) > 0 {
			feasible = false
			hmvStr, _ := heldMV.FormatAmount2()
			warnings = append(warnings, fmt.Sprintf("Simulierter Verkauf (%s €) übersteigt den aktuellen Flatex-Bestandswert (%s €).", req.GrossAmountEUR, hmvStr))
		}

		mvDelta = grossDec.Neg()
		colDelta = colDeltaMag.Neg()
		netProceeds, _ := grossDec.Sub(feeDec)
		if funding == "CREDIT" {
			if netProceeds.IsPositive() {
				if netProceeds.Compare(baseBooked) > 0 {
					// Repay full booked credit; remaining proceeds flow as Flatex cash surplus (not silently truncated).
					creditDelta = baseBooked.Neg()
					excessProceeds, _ = netProceeds.Sub(baseBooked)
					exStr, _ := excessProceeds.FormatAmount2()
					warnings = append(warnings, fmt.Sprintf("Verkaufserlös übersteigt den Kreditsaldo — Überschuss von %s € fließt als Flatex-Cash-Guthaben zu.", exStr))
				} else {
					creditDelta = netProceeds.Neg()
				}
			} else if netProceeds.IsNegative() {
				// Fee exceeds gross proceeds -> additional credit draw required!
				creditDelta = netProceeds.Abs()
			} else {
				creditDelta = money.Zero()
			}
		} else {
			creditDelta = money.Zero()
			if netProceeds.IsNegative() {
				shortFee := netProceeds.Abs()
				if flatexCashEUR.Compare(shortFee) < 0 {
					feasible = false
					fcStr, _ := flatexCashEUR.FormatAmount2()
					sfStr, _ := shortFee.FormatAmount2()
					warnings = append(warnings, fmt.Sprintf("Verkaufsgebühr übersteigt Verkaufserlös und Flatex-Cash-Deckung (%s € verfügbar, %s € benötigt).", fcStr, sfStr))
				}
			}
		}
	}

	afterMV, _ := baseMV.Add(mvDelta)
	if afterMV.IsNegative() {
		afterMV = money.Zero()
	}
	afterCol, _ := baseCol.Add(colDelta)
	if afterCol.IsNegative() {
		afterCol = money.Zero()
	}
	afterBooked, _ := baseBooked.Add(creditDelta)
	if afterBooked.IsNegative() {
		afterBooked = money.Zero()
	}

	after := buildStressSummary(afterMV, afterCol, contractLimit, afterBooked, openRes, otherRestr, risk.InterestAndCosts.ConfiguredAnnualRatePct)

	availBefore := parseZeroable(before.AvailableCreditEUR)
	availAfter := parseZeroable(after.AvailableCreditEUR)
	availDelta, _ := availAfter.Sub(availBefore)

	bufBefore := parseZeroable(before.SafetyBufferEUR)
	bufAfter := parseZeroable(after.SafetyBufferEUR)
	bufDelta, _ := bufAfter.Sub(bufBefore)

	var intDeltaPtr *string
	if before.ProjectedAnnualInterestEUR != nil && after.ProjectedAnnualInterestEUR != nil {
		ib := parseZeroable(*before.ProjectedAnnualInterestEUR)
		ia := parseZeroable(*after.ProjectedAnnualInterestEUR)
		id, _ := ia.Sub(ib)
		idStr, _ := id.FormatAmount2()
		intDeltaPtr = &idStr
	}

	if availAfter.IsNegative() {
		feasible = false
		warnings = append(warnings, fmt.Sprintf("Trade nicht innerhalb des berechneten Kreditrahmens darstellbar (Unterdeckung %s €).", after.ShortfallEUR))
	}

	gStr, _ := grossDec.FormatAmount2()
	fStr, _ := feeDec.FormatAmount2()
	fpStr, _ := factorPct.FormatAmount2()
	cdStr, _ := colDelta.FormatAmount2()
	cbDelta, _ := afterBooked.Sub(baseBooked)
	cbdStr, _ := cbDelta.FormatAmount2()
	adStr, _ := availDelta.FormatAmount2()
	bdStr, _ := bufDelta.FormatAmount2()
	exStr := ""
	if excessProceeds.IsPositive() {
		exStr, _ = excessProceeds.FormatAmount2()
	}
	if warnings == nil {
		warnings = []string{}
	}

	return TradeSimulationResponse{
		SimulationOnly:          true,
		NonBinding:              true,
		AsOf:                    asOf,
		MethodVersion:           MethodVersion,
		Side:                    side,
		InstrumentID:            inst.ID,
		InstrumentName:          inst.Name,
		FundingSource:           funding,
		GrossAmountEUR:          gStr,
		FeeEUR:                  fStr,
		AppliedLendingPct:       fpStr,
		CollateralDeltaEUR:      cdStr,
		CreditBalanceDeltaEUR:   cbdStr,
		AvailableCreditDeltaEUR: adStr,
		SafetyBufferDeltaEUR:    bdStr,
		AnnualInterestDeltaEUR:  intDeltaPtr,
		ExcessCashProceedsEUR:   exStr,
		Feasible:                feasible,
		Before:                  before,
		After:                   after,
		Warnings:                warnings,
	}, nil
}

// queryFlatexEURCashBalance computes the total Flatex EUR cash balance as of asOfDate (strictly excluding Coinbase cash!).
func (s *Service) queryFlatexEURCashBalance(ctx context.Context, asOfDate string) (money.Decimal, error) {
	total := money.Zero()
	err := s.store.WithReadTx(ctx, func(ctx context.Context, rtx *sql.Tx) error {
		rows, err := rtx.QueryContext(ctx, `
			SELECT l.amount
			FROM ledger_legs l
			JOIN ledger_events e ON e.id = l.event_id
			JOIN accounts a ON a.id = l.account_id
			WHERE a.provider = 'FLATEX'
			  AND a.account_type = 'CASH'
			  AND l.leg_role = 'CASH'
			  AND l.currency = 'EUR'
			  AND e.trade_date <= ?
		`, asOfDate)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var aStr string
			if err := rows.Scan(&aStr); err != nil {
				return err
			}
			d, err := money.Parse(aStr)
			if err != nil {
				return err
			}
			total, err = total.Add(d)
			if err != nil {
				return err
			}
		}
		return rows.Err()
	})
	if err != nil {
		return money.Zero(), err
	}
	return total, nil
}

func buildStressSummary(
	eligibleMV, totalCol, contractLimit, bookedCredit, openRes, otherRestr money.Decimal,
	annualRatePct *string,
) StressResultSummary {
	effLine := minDec(contractLimit, totalCol)
	limiting := "EQUAL"
	if cmp := totalCol.Compare(contractLimit); cmp < 0 {
		limiting = "COLLATERAL_BOUND"
	} else if cmp > 0 {
		limiting = "CONTRACT_LIMIT_BOUND"
	}
	totRestr, _ := openRes.Add(otherRestr)
	obligation, _ := bookedCredit.Add(totRestr)
	available, _ := effLine.Sub(obligation)
	safetyBuf, _ := totalCol.Sub(obligation)
	shortfall := money.Zero()
	if available.IsNegative() {
		shortfall = available.Abs()
	}
	util := computeUtilizationPct(bookedCredit, effLine)
	committedUtil := computeUtilizationPct(obligation, effLine)
	crit := computeCriticalDropPct(totalCol, obligation)
	status := classifyRiskStatus(available, obligation, util, committedUtil)

	var annPtr, monPtr *string
	if annualRatePct != nil {
		a, m := projectInterest(bookedCredit, *annualRatePct)
		annPtr = &a
		monPtr = &m
	}

	emStr, _ := eligibleMV.FormatAmount2()
	tcStr, _ := totalCol.FormatAmount2()
	clStr, _ := contractLimit.FormatAmount2()
	elStr, _ := effLine.FormatAmount2()
	bcStr, _ := bookedCredit.FormatAmount2()
	orStr, _ := openRes.FormatAmount2()
	otStr, _ := otherRestr.FormatAmount2()
	avStr, _ := available.FormatAmount2()
	sbStr, _ := safetyBuf.FormatAmount2()
	sfStr, _ := shortfall.FormatAmount2()

	return StressResultSummary{
		EligibleMarketValueEUR:      emStr,
		TotalCollateralValueEUR:     tcStr,
		ContractCreditLimitEUR:      clStr,
		EffectiveCreditLineEUR:      elStr,
		LimitingFactor:              limiting,
		BookedCreditBalanceEUR:      bcStr,
		OpenOrdersReservedEUR:       orStr,
		OtherRestrictionsEUR:        otStr,
		AvailableCreditEUR:          avStr,
		SafetyBufferEUR:             sbStr,
		ShortfallEUR:                sfStr,
		CreditUtilizationPct:        util,
		CommittedUtilizationPct:     committedUtil,
		RemainingCriticalDropPct:    crit,
		RiskStatus:                  status,
		EffectiveAnnualRatePct:      annualRatePct,
		ProjectedAnnualInterestEUR:  annPtr,
		ProjectedMonthlyInterestEUR: monPtr,
	}
}

func parseRangeDecimal(raw, field, minS, maxS string) (money.Decimal, error) {
	if strings.TrimSpace(raw) == "" {
		return money.Zero(), nil
	}
	d, err := money.ParseMaxScale(raw, 4)
	if err != nil {
		return money.Zero(), domain.ValidationError("INVALID_DECIMAL", fmt.Sprintf("%s must be valid decimal", field))
	}
	if d.Compare(money.MustParse(minS)) < 0 || d.Compare(money.MustParse(maxS)) > 0 {
		return money.Zero(), domain.ValidationError("OUT_OF_RANGE", fmt.Sprintf("%s must be between %s and %s", field, minS, maxS))
	}
	return d, nil
}
