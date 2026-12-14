package credit

import "dev.openportfolio/app/internal/marketdata"

const MethodVersion = "OPENPORTFOLIO_CREDIT_V1"

type RuleSource string

const (
	RuleSourceContractConfirmed RuleSource = "CONTRACT_CONFIRMED"
	RuleSourceUserConfigured    RuleSource = "USER_CONFIGURED"
	RuleSourceUnconfirmedModel  RuleSource = "UNCONFIRMED_MODEL"
)

type LendingFactorRule struct {
	ID            string     `json:"id"`
	InstrumentID  string     `json:"instrumentId"`
	ISIN          *string    `json:"isin,omitempty"`
	Instrument    string     `json:"instrumentName,omitempty"`
	Venue         string     `json:"venue"` // empty string = instrument-wide default
	LendingFactor string     `json:"lendingFactor"` // canonical decimal 0.0000..1.0000
	LendingPct    string     `json:"lendingPct"`    // canonical decimal 0.00..100.00
	RuleSource    RuleSource `json:"ruleSource"`
	ValidFrom     string     `json:"validFrom"`
	ValidTo       *string    `json:"validTo,omitempty"`
	Notes         string     `json:"notes,omitempty"`
	CreatedAt     string     `json:"createdAt"`
}

type UpsertLendingFactorInput struct {
	InstrumentID  string     `json:"instrumentId"`
	Venue         string     `json:"venue,omitempty"`
	LendingPct    string     `json:"lendingPct"` // 0..100 (e.g. "60.00")
	RuleSource    RuleSource `json:"ruleSource"`
	ValidFrom     string     `json:"validFrom"` // YYYY-MM-DD
	ValidTo       *string    `json:"validTo,omitempty"`
	Notes         string     `json:"notes,omitempty"`
}

type InterestRateRule struct {
	ID            string     `json:"id"`
	FacilityID    string     `json:"facilityId"`
	AnnualRatePct string     `json:"annualRatePct"`
	RuleSource    RuleSource `json:"rateSource"`
	ValidFrom     string     `json:"validFrom"`
	ValidTo       *string    `json:"validTo,omitempty"`
	Notes         string     `json:"notes,omitempty"`
	CreatedAt     string     `json:"createdAt"`
}

type UpsertInterestRateInput struct {
	FacilityID    string     `json:"facilityId,omitempty"`
	AnnualRatePct string     `json:"annualRatePct"`
	RuleSource    RuleSource `json:"rateSource"`
	ValidFrom     string     `json:"validFrom"`
	ValidTo       *string    `json:"validTo,omitempty"`
	Notes         string     `json:"notes,omitempty"`
}

type BrokerReportedSnapshot struct {
	ID                    string  `json:"id,omitempty"`
	FacilityID            string  `json:"facilityId,omitempty"`
	Available             bool    `json:"available"`
	AsOf                  string  `json:"asOf,omitempty"`
	SnapshotAgeDays       int     `json:"snapshotAgeDays,omitempty"`
	SnapshotStale         bool    `json:"snapshotStale,omitempty"`
	ReportedAvailableEUR  *string `json:"reportedAvailableEur"`
	OpenOrdersReservedEUR string  `json:"openOrdersReservedEur"`
	OtherRestrictionsEUR  string  `json:"otherRestrictionsEur"`
	DeltaToCalculatedEUR  *string `json:"deltaToCalculatedEur"`
	SourceLabel           string  `json:"sourceLabel,omitempty"`
	Notes                 string  `json:"notes,omitempty"`
	CreatedAt             string  `json:"createdAt,omitempty"`
}

type UpsertReportedSnapshotInput struct {
	FacilityID            string `json:"facilityId,omitempty"`
	AsOf                  string `json:"asOf"`
	ReportedAvailableEUR  string `json:"reportedAvailableEur"`
	OpenOrdersReservedEUR string `json:"openOrdersReservedEur,omitempty"`
	OtherRestrictionsEUR  string `json:"otherRestrictionsEur,omitempty"`
	SourceLabel           string `json:"sourceLabel"`
	Notes                 string `json:"notes,omitempty"`
}

type CollateralPosition struct {
	InstrumentID         string                  `json:"instrumentId"`
	Name                 string                  `json:"name"`
	ShortTicker          string                  `json:"shortTicker"`
	ISIN                 *string                 `json:"isin,omitempty"`
	CryptoID             *string                 `json:"cryptoId,omitempty"`
	AccountID            string                  `json:"accountId"`
	AccountName          string                  `json:"accountName"`
	Provider             string                  `json:"provider"`
	AssetClass           string                  `json:"assetClass"`
	Venue                string                  `json:"venue,omitempty"`
	Quantity             string                  `json:"quantity"`
	QuantityScale        int                     `json:"quantityScale"`
	PriceEUR             *string                 `json:"priceEur"`
	QuoteDate            string                  `json:"quoteDate,omitempty"`
	QuoteQuality         marketdata.QuoteQuality `json:"quoteQuality"`
	MarketValueEUR       *string                 `json:"marketValueEur"`
	LendingFactorStatus  string                  `json:"lendingFactorStatus"` // CONTRACT_CONFIRMED | USER_CONFIGURED | UNCONFIRMED | MISSING | EXCLUDED
	LendingFactorPct     *string                 `json:"lendingFactorPct"`
	LendingFactorSource  string                  `json:"lendingFactorSource,omitempty"`
	LendingFactorValidAt string                  `json:"lendingFactorValidFrom,omitempty"`
	CollateralValueEUR   string                  `json:"collateralValueEur"`
	CollateralSharePct   string                  `json:"collateralSharePct"`
	Eligible             bool                    `json:"eligible"`
	ExclusionReason      string                  `json:"exclusionReason,omitempty"`
}

// CollateralResponse backs GET /api/v1/credit/collateral (and future MCP tool portfolio_get_collateral).
type CollateralResponse struct {
	AsOf                     string               `json:"asOf"`
	MethodVersion            string               `json:"methodVersion"`
	FacilityID               string               `json:"facilityId,omitempty"`
	FacilityName             string               `json:"facilityName,omitempty"`
	DataStatus               string               `json:"dataStatus"` // COMPLETE | PARTIAL | MISSING_RULES
	MissingQuoteCount        int                  `json:"missingQuoteCount"`
	StaleQuoteCount          int                  `json:"staleQuoteCount"`
	MissingLendingFactorCnt  int                  `json:"missingLendingFactorCount"`
	UnconfirmedRuleCount     int                  `json:"unconfirmedRuleCount"`
	EligibleMarketValueEUR   string               `json:"eligibleMarketValueEur"`
	TotalCollateralValueEUR  string               `json:"totalCollateralValueEur"`
	WeightedAvgLendingPct    string               `json:"weightedAvgLendingPct"`
	ExcludedCoinbaseValueEUR string               `json:"excludedCoinbaseValueEur"`
	ExcludedCoinbaseCashEUR  string               `json:"excludedCoinbaseCashEur"`
	EligiblePositions        []CollateralPosition `json:"eligiblePositions"`
	ExcludedPositions        []CollateralPosition `json:"excludedPositions"`
	Warnings                 []string             `json:"warnings"`
}

type CalculatedCreditModel struct {
	ContractCreditLimitEUR   string  `json:"contractCreditLimitEur"`
	EligibleMarketValueEUR   string  `json:"eligibleMarketValueEur"`
	TotalCollateralValueEUR  string  `json:"totalCollateralValueEur"`
	EffectiveCreditLineEUR   string  `json:"effectiveCreditLineEur"`
	LimitingFactor           string  `json:"limitingFactor"` // COLLATERAL_BOUND | CONTRACT_LIMIT_BOUND | EQUAL
	BookedCreditBalanceEUR   string  `json:"bookedCreditBalanceEur"`
	OpenOrdersReservedEUR    string  `json:"openOrdersReservedEur"`
	OtherRestrictionsEUR     string  `json:"otherRestrictionsEur"`
	RestrictionsDataAvail    bool    `json:"restrictionsDataAvailable"`
	AvailableCreditEUR       string  `json:"availableCreditEur"`
	SafetyBufferEUR          string  `json:"safetyBufferEur"`
	ContractHeadroomEUR      string  `json:"contractHeadroomEur"`
	ShortfallEUR             string  `json:"shortfallEur"`
	CreditUtilizationPct     string  `json:"creditUtilizationPct"`
	CommittedUtilizationPct  string  `json:"committedUtilizationPct"`
	CriticalDropPct          *string `json:"criticalDropPct"`
	RiskStatus               string  `json:"riskStatus"` // SAFE | WARNING | CRITICAL | SHORTFALL
	WeightedAvgLendingPct    string  `json:"weightedAvgLendingPct"`
	GrossPortfolioAssetsEUR  string  `json:"grossPortfolioAssetsEur"`
	PortfolioNetWorthEUR     string  `json:"portfolioNetWorthEur"`
	ExcludedCoinbaseTotalEUR string  `json:"excludedCoinbaseTotalEur"`
}

type InterestAndCostSummary struct {
	BookedInterestEUR         string     `json:"bookedInterestEur"`
	BookedCreditFeesEUR       string     `json:"bookedCreditFeesEur"`
	ConfiguredAnnualRatePct   *string    `json:"configuredAnnualRatePct"`
	RateSource                RuleSource `json:"rateSource,omitempty"`
	RateValidFrom             string     `json:"rateValidFrom,omitempty"`
	ProjectedAnnualInterestEUR  *string  `json:"projectedAnnualInterestEur"`
	ProjectedMonthlyInterestEUR *string  `json:"projectedMonthlyInterestEur"`
}

// CreditRiskResponse backs GET /api/v1/credit/risk (and future MCP tool portfolio_get_credit_risk).
type CreditRiskResponse struct {
	AsOf                   string                 `json:"asOf"`
	MethodVersion          string                 `json:"methodVersion"`
	FacilityID             string                 `json:"facilityId,omitempty"`
	FacilityName           string                 `json:"facilityName,omitempty"`
	RuleVersion            string                 `json:"ruleVersion"`
	DataStatus             string                 `json:"dataStatus"` // COMPLETE | PARTIAL | UNCONFIRMED_RULES
	CalculatedModel        CalculatedCreditModel  `json:"calculatedModel"`
	BrokerReported         BrokerReportedSnapshot `json:"brokerReported"`
	InterestAndCosts       InterestAndCostSummary `json:"interestAndCosts"`
	MissingQuoteCount      int                    `json:"missingQuoteCount"`
	StaleQuoteCount        int                    `json:"staleQuoteCount"`
	MissingFactorCount     int                    `json:"missingFactorCount"`
	UnconfirmedRuleNotices []string               `json:"unconfirmedRuleNotices"`
	Warnings               []string               `json:"warnings"`
}

type CreditHistoryPoint struct {
	Date                    string `json:"date"`
	BookedCreditEUR         string `json:"bookedCreditEur"`
	EligibleMarketValueEUR  string `json:"eligibleMarketValueEur"`
	TotalCollateralValueEUR string `json:"totalCollateralValueEur"`
	EffectiveCreditLineEUR  string `json:"effectiveCreditLineEur"`
	AvailableCreditEUR      string `json:"availableCreditEur"`
	CreditUtilizationPct    string `json:"creditUtilizationPct"`
	PortfolioNetWorthEUR    string `json:"portfolioNetWorthEur"`
	DataStatus              string `json:"dataStatus"` // COMPLETE | PARTIAL
}

type CreditInterestEvent struct {
	ID        string `json:"id"`
	Date      string `json:"date"`
	EventType string `json:"eventType"`
	AmountEUR string `json:"amountEur"`
	Notes     string `json:"notes,omitempty"`
}

// CreditHistoryResponse backs GET /api/v1/credit/history (and future MCP tool portfolio_get_credit_history).
type CreditHistoryResponse struct {
	From                 string                `json:"from"`
	To                   string                `json:"to"`
	MethodVersion        string                `json:"methodVersion"`
	FacilityID           string                `json:"facilityId,omitempty"`
	TotalBookedInterest  string                `json:"totalBookedInterestEur"`
	TotalBookedFees      string                `json:"totalBookedFeesEur"`
	Series               []CreditHistoryPoint  `json:"series"`
	InterestAndFeeEvents []CreditInterestEvent `json:"interestAndFeeEvents"`
}

// StressRequest defines a strictly read-only, non-binding risk stress simulation input.
// Backs POST /api/v1/credit/stress (and future MCP tool portfolio_stress_test).
type StressRequest struct {
	FacilityID                  string            `json:"facilityId,omitempty"`
	AsOf                        string            `json:"asOf,omitempty"`
	ScenarioName                string            `json:"scenarioName,omitempty"`
	GlobalDropPct               string            `json:"globalDropPct,omitempty"`               // 0..70
	AssetClassDrops             map[string]string `json:"assetClassDrops,omitempty"`             // EQUITY, ETF, ETC (Gold), BOND
	InstrumentDrops             map[string]string `json:"instrumentDrops,omitempty"`             // instrumentId -> drop pct 0..95
	GlobalLendingReductionPct   string            `json:"globalLendingReductionPct,omitempty"`   // absolute pp reduction 0..100
	InstrumentLendingFactorsPct map[string]string `json:"instrumentLendingFactorsPct,omitempty"` // instrumentId -> absolute factor pct 0..100
	CreditDeltaEUR              string            `json:"creditDeltaEur,omitempty"`              // positive = draw, negative = repay
	InterestRateDeltaPct        string            `json:"interestRateDeltaPct,omitempty"`        // pp delta e.g. "+1.50" or "-0.50"
}

type StressedPosition struct {
	InstrumentID           string  `json:"instrumentId"`
	Name                   string  `json:"name"`
	ShortTicker            string  `json:"shortTicker"`
	ISIN                   *string `json:"isin,omitempty"`
	AssetClass             string  `json:"assetClass"`
	AppliedPriceDropPct    string  `json:"appliedPriceDropPct"`
	BaseMarketValueEUR     *string `json:"baseMarketValueEur"`
	StressedMarketValueEUR *string `json:"stressedMarketValueEur"`
	BaseLendingPct         *string `json:"baseLendingPct"`
	StressedLendingPct     *string `json:"stressedLendingPct"`
	BaseCollateralEUR      string  `json:"baseCollateralEur"`
	StressedCollateralEUR  string  `json:"stressedCollateralEur"`
	CollateralDeltaEUR     string  `json:"collateralDeltaEur"`
	QuoteQuality           string  `json:"quoteQuality"`
	LendingFactorStatus    string  `json:"lendingFactorStatus"`
}

type StressResultSummary struct {
	EligibleMarketValueEUR      string  `json:"eligibleMarketValueEur"`
	TotalCollateralValueEUR     string  `json:"totalCollateralValueEur"`
	ContractCreditLimitEUR      string  `json:"contractCreditLimitEur"`
	EffectiveCreditLineEUR      string  `json:"effectiveCreditLineEur"`
	LimitingFactor              string  `json:"limitingFactor"`
	BookedCreditBalanceEUR      string  `json:"bookedCreditBalanceEur"`
	OpenOrdersReservedEUR       string  `json:"openOrdersReservedEur"`
	OtherRestrictionsEUR        string  `json:"otherRestrictionsEur"`
	AvailableCreditEUR          string  `json:"availableCreditEur"`
	SafetyBufferEUR             string  `json:"safetyBufferEur"`
	ShortfallEUR                string  `json:"shortfallEur"`
	CreditUtilizationPct        string  `json:"creditUtilizationPct"`
	CommittedUtilizationPct     string  `json:"committedUtilizationPct"`
	RemainingCriticalDropPct    *string `json:"remainingCriticalDropPct"`
	RiskStatus                  string  `json:"riskStatus"` // SAFE | WARNING | CRITICAL | SHORTFALL
	EffectiveAnnualRatePct      *string `json:"effectiveAnnualRatePct"`
	ProjectedAnnualInterestEUR  *string `json:"projectedAnnualInterestEur"`
	ProjectedMonthlyInterestEUR *string `json:"projectedMonthlyInterestEur"`
}

type StressResponse struct {
	SimulationOnly bool                `json:"simulationOnly"`
	NonBinding     bool                `json:"nonBinding"`
	AsOf           string              `json:"asOf"`
	MethodVersion  string              `json:"methodVersion"`
	ScenarioName   string              `json:"scenarioName,omitempty"`
	AppliedInput   StressRequest       `json:"appliedInput"`
	Baseline       StressResultSummary `json:"baseline"`
	Stressed       StressResultSummary `json:"stressed"`
	Positions      []StressedPosition  `json:"positions"`
	Warnings       []string            `json:"warnings"`
}

// TradeSimulationRequest models a strictly read-only buy/sell impact on Flatex collateral & credit headroom.
// Backs POST /api/v1/credit/simulate-trade (and future MCP tool portfolio_simulate_trade).
type TradeSimulationRequest struct {
	FacilityID              string  `json:"facilityId,omitempty"`
	AsOf                    string  `json:"asOf,omitempty"`
	Side                    string  `json:"side"`                    // BUY | SELL
	InstrumentID            string  `json:"instrumentId"`            // Flatex-eligible instrument
	GrossAmountEUR          string  `json:"grossAmountEur"`          // positive EUR gross order value
	FeeEUR                  string  `json:"feeEur,omitempty"`        // order fees in EUR (default 0.00)
	FundingSource           string  `json:"fundingSource,omitempty"` // CREDIT (default) | CASH
	OverrideLendingPct      *string `json:"overrideLendingPct,omitempty"`
}

type TradeSimulationResponse struct {
	SimulationOnly         bool                `json:"simulationOnly"`
	NonBinding             bool                `json:"nonBinding"`
	AsOf                   string              `json:"asOf"`
	MethodVersion          string              `json:"methodVersion"`
	Side                   string              `json:"side"`
	InstrumentID           string              `json:"instrumentId"`
	InstrumentName         string              `json:"instrumentName"`
	FundingSource          string              `json:"fundingSource"`
	GrossAmountEUR         string              `json:"grossAmountEur"`
	FeeEUR                 string              `json:"feeEur"`
	AppliedLendingPct      string              `json:"appliedLendingPct"`
	CollateralDeltaEUR     string              `json:"collateralDeltaEur"`
	CreditBalanceDeltaEUR  string              `json:"creditBalanceDeltaEur"`
	AvailableCreditDeltaEUR string             `json:"availableCreditDeltaEur"`
	SafetyBufferDeltaEUR   string              `json:"safetyBufferDeltaEur"`
	AnnualInterestDeltaEUR  *string             `json:"annualInterestDeltaEur"`
	ExcessCashProceedsEUR   string              `json:"excessCashProceedsEur,omitempty"`
	Feasible                bool                `json:"feasible"`
	Before                 StressResultSummary `json:"before"`
	After                  StressResultSummary `json:"after"`
	Warnings               []string            `json:"warnings"`
}

type SavedStressScenario struct {
	ID          string        `json:"id"`
	Name        string        `json:"name"`
	Description string        `json:"description,omitempty"`
	Config      StressRequest `json:"config"`
	IsPreset    bool          `json:"isPreset"`
	CreatedAt   string        `json:"createdAt"`
	UpdatedAt   string        `json:"updatedAt"`
}

type UpsertStressScenarioInput struct {
	Name        string        `json:"name"`
	Description string        `json:"description,omitempty"`
	Config      StressRequest `json:"config"`
	IsPreset    bool          `json:"isPreset,omitempty"`
}
