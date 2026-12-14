package credit

import (
	"context"
	"fmt"
	"strings"
	"time"

	"dev.openportfolio/app/internal/account"
	"dev.openportfolio/app/internal/domain"
	"dev.openportfolio/app/internal/marketdata"
	"dev.openportfolio/app/internal/money"
)

// SimulateStress runs a strictly read-only, non-binding combined price, lending-factor, credit-delta,
// and interest-rate stress simulation in exact apd/v3 arithmetic. It NEVER modifies SQLite state.
func (s *Service) SimulateStress(ctx context.Context, req StressRequest) (StressResponse, error) {
	asOf := strings.TrimSpace(req.AsOf)
	if asOf == "" {
		asOf = time.Now().UTC().Format("2006-01-02")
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
		creditDelta, err = money.Parse(req.CreditDeltaEUR)
		if err != nil {
			return StressResponse{}, domain.ValidationError("INVALID_CREDIT_DELTA", "creditDeltaEur must be valid decimal")
		}
	}
	rateDelta := money.Zero()
	if strings.TrimSpace(req.InterestRateDeltaPct) != "" {
		rateDelta, err = money.Parse(req.InterestRateDeltaPct)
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

	risk, err := s.GetCreditRisk(ctx, asOf)
	if err != nil {
		return StressResponse{}, err
	}
	col, err := s.GetCollateral(ctx, asOf)
	if err != nil {
		return StressResponse{}, err
	}

	contractLimit, _ := money.Parse(risk.CalculatedModel.ContractCreditLimitEUR)
	baseBooked, _ := money.Parse(risk.CalculatedModel.BookedCreditBalanceEUR)
	openRes, _ := money.Parse(risk.CalculatedModel.OpenOrdersReservedEUR)
	otherRestr, _ := money.Parse(risk.CalculatedModel.OtherRestrictionsEUR)

	// Build baseline summary.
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
		// Effective drop priority: per-instrument override > asset-class override > global drop.
		dropPct := globalDrop
		if d, ok := classDrops[strings.ToUpper(p.AssetClass)]; ok {
			dropPct = d
		}
		if d, ok := instDrops[p.InstrumentID]; ok {
			dropPct = d
		}

		// Effective lending factor: per-instrument override > (base factor - global reduction, floored at 0).
		// If base factor is missing and no explicit override was provided, collateral stays conservatively 0.00!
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
		var stressedColDec money.Decimal
		stressedColDec = money.Zero()

		if p.MarketValueEUR != nil && p.QuoteQuality != marketdata.QualityMissing {
			baseMV, _ := money.Parse(*p.MarketValueEUR)
			// multiplier = (100 - dropPct) / 100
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

// SimulateTrade runs a strictly read-only simulation of a Flatex BUY or SELL order (including fees and funding source)
// and computes its exact impact on Flatex collateral, available credit headroom, critical drop, and annual interest.
func (s *Service) SimulateTrade(ctx context.Context, req TradeSimulationRequest) (TradeSimulationResponse, error) {
	asOf := strings.TrimSpace(req.AsOf)
	if asOf == "" {
		asOf = time.Now().UTC().Format("2006-01-02")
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

	grossDec, err := money.Parse(req.GrossAmountEUR)
	if err != nil || !grossDec.IsPositive() {
		return TradeSimulationResponse{}, domain.ValidationError("INVALID_GROSS_AMOUNT", "grossAmountEur must be positive")
	}
	grossDec, _ = grossDec.Quantize(money.ScaleSettlement)

	feeDec := parseZeroable(req.FeeEUR)
	if feeDec.IsNegative() {
		return TradeSimulationResponse{}, domain.ValidationError("INVALID_FEE", "feeEur cannot be negative")
	}
	feeDec, _ = feeDec.Quantize(money.ScaleSettlement)

	funding := strings.ToUpper(strings.TrimSpace(req.FundingSource))
	if funding == "" {
		funding = "CREDIT"
	}
	if funding != "CREDIT" && funding != "CASH" {
		return TradeSimulationResponse{}, domain.ValidationError("INVALID_FUNDING_SOURCE", "fundingSource must be CREDIT or CASH")
	}

	risk, err := s.GetCreditRisk(ctx, asOf)
	if err != nil {
		return TradeSimulationResponse{}, err
	}
	col, err := s.GetCollateral(ctx, asOf)
	if err != nil {
		return TradeSimulationResponse{}, err
	}

	// Determine applied lending factor: explicit override or configured rule for this instrument.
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
	if side == "BUY" {
		mvDelta = grossDec
		colDelta = colDeltaMag
		if funding == "CREDIT" {
			creditDelta, _ = grossDec.Add(feeDec)
		} else {
			creditDelta = money.Zero()
		}
	} else {
		// SELL: validate against current Flatex holding market value if present (warning only if exceeds current holding).
		for _, ep := range col.EligiblePositions {
			if ep.InstrumentID == inst.ID && ep.MarketValueEUR != nil {
				curMV := parseZeroable(*ep.MarketValueEUR)
				if grossDec.Compare(curMV) > 0 {
					warnings = append(warnings, fmt.Sprintf("Simulierter Verkauf (%s €) übersteigt den aktuellen Bestandswert (%s €).", req.GrossAmountEUR, *ep.MarketValueEUR))
				}
			}
		}
		mvDelta = grossDec.Neg()
		colDelta = colDeltaMag.Neg()
		if funding == "CREDIT" {
			// Net proceeds (gross - fee) repay booked credit balance.
			netProceeds, _ := grossDec.Sub(feeDec)
			if netProceeds.IsPositive() {
				creditDelta = netProceeds.Neg()
			} else {
				creditDelta = money.Zero()
			}
		} else {
			creditDelta = money.Zero()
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

	feasible := !availAfter.IsNegative()
	if !feasible {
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
		Feasible:                feasible,
		Before:                  before,
		After:                   after,
		Warnings:                warnings,
	}, nil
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
	crit := computeCriticalDropPct(totalCol, obligation)
	status := classifyRiskStatus(available, util)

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
	d, err := money.Parse(raw)
	if err != nil {
		return money.Zero(), domain.ValidationError("INVALID_DECIMAL", fmt.Sprintf("%s must be valid decimal", field))
	}
	if d.Compare(money.MustParse(minS)) < 0 || d.Compare(money.MustParse(maxS)) > 0 {
		return money.Zero(), domain.ValidationError("OUT_OF_RANGE", fmt.Sprintf("%s must be between %s and %s", field, minS, maxS))
	}
	return d, nil
}
