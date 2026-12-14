package coinbase

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"dev.openportfolio/app/internal/domain"
)

const (
	ProviderAPI = "COINBASE_API"
	ProviderCSV = "COINBASE_CSV"
)

type TxKind string

const (
	KindBuy           TxKind = "BUY"
	KindRecurringBuy  TxKind = "RECURRING_BUY"
	KindSell          TxKind = "SELL"
	KindSwap          TxKind = "CRYPTO_SWAP"
	KindStakingReward TxKind = "STAKING_REWARD"
	KindDeposit       TxKind = "DEPOSIT"
	KindWithdrawal    TxKind = "WITHDRAWAL"
	KindTransferIn    TxKind = "TRANSFER_IN"
	KindTransferOut   TxKind = "TRANSFER_OUT"
)

type TxStatus string

const (
	TxStatusCompleted TxStatus = "COMPLETED"
	TxStatusPending   TxStatus = "PENDING"
	TxStatusCancelled TxStatus = "CANCELLED"
)

// ExternalTransaction is the canonical normalized record returned by the read-only Coinbase API or CSV fallback.
// All amounts and quantities are canonical decimal strings (never float64).
type ExternalTransaction struct {
	ExternalID      string   `json:"externalId"`
	Kind            TxKind   `json:"kind"`
	Status          TxStatus `json:"status"`
	TradeDate       string   `json:"tradeDate"`       // YYYY-MM-DD
	ObservedAt      string   `json:"observedAt"`      // RFC3339 UTC
	AssetSymbol     string   `json:"assetSymbol"`     // e.g. BTC, ETH, SOL, EUR
	AssetName       string   `json:"assetName"`       // e.g. Bitcoin (BTC)
	CryptoNetwork   string   `json:"cryptoNetwork"`   // e.g. BITCOIN, ETHEREUM, SOLANA
	Quantity        string   `json:"quantity"`        // positive canonical decimal string
	UnitPriceEUR    string   `json:"unitPriceEur"`    // EUR per unit
	GrossEUR        string   `json:"grossEur"`        // gross EUR value (before fee)
	FeeEUR          string   `json:"feeEur"`          // fee in EUR (positive or 0.00)
	NetEUR          string   `json:"netEur"`          // net EUR settlement / fair value
	ToAssetSymbol   string   `json:"toAssetSymbol,omitempty"`
	ToAssetName     string   `json:"toAssetName,omitempty"`
	ToCryptoNetwork string   `json:"toCryptoNetwork,omitempty"`
	ToQuantity      string   `json:"toQuantity,omitempty"`
	ToUnitPriceEUR  string   `json:"toUnitPriceEur,omitempty"`
	ToGrossEUR      string   `json:"toGrossEur,omitempty"`
	TransferGroupID string   `json:"transferGroupId,omitempty"`
	Notes           string   `json:"notes,omitempty"`
}

// ExternalBalance represents the externally reported Coinbase balance for one asset or EUR cash.
type ExternalBalance struct {
	AssetSymbol   string `json:"assetSymbol"`
	AssetName     string `json:"assetName"`
	CryptoNetwork string `json:"cryptoNetwork,omitempty"`
	IsCash        bool   `json:"isCash"`
	Quantity      string `json:"quantity"` // canonical decimal string
	AsOf          string `json:"asOf"`     // RFC3339 UTC
}

// ReadOnlyClient defines the strictly read-only Coinbase provider boundary.
// No trading, withdrawal, or account-mutation methods exist on this interface.
type ReadOnlyClient interface {
	ProviderName() string
	IsConfigured() bool
	IsSynthetic() bool
	FetchTransactions(ctx context.Context, cursorFrom string) (txs []ExternalTransaction, nextCursor string, err error)
	FetchBalances(ctx context.Context) (balances []ExternalBalance, asOf string, err error)
}

// ReadOnlyHTTPClient is the production read-only HTTP client skeleton for Coinbase API v2/v3.
// It strictly executes HTTP GET calls with bounded timeouts and refuses to call external endpoints
// unless explicitly configured via local operator environment variables.
type ReadOnlyHTTPClient struct {
	BaseURL    string
	APIKeyName string
	HTTPClient *http.Client
	configured bool
}

func NewReadOnlyHTTPClient(baseURL, apiKeyName string) *ReadOnlyHTTPClient {
	u := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if u == "" {
		u = "https://api.coinbase.com"
	}
	k := strings.TrimSpace(apiKeyName)
	return &ReadOnlyHTTPClient{
		BaseURL:    u,
		APIKeyName: k,
		HTTPClient: &http.Client{Timeout: 15 * time.Second},
		configured: k != "",
	}
}

func (c *ReadOnlyHTTPClient) ProviderName() string { return "COINBASE_API_READONLY" }
func (c *ReadOnlyHTTPClient) IsConfigured() bool   { return c.configured }
func (c *ReadOnlyHTTPClient) IsSynthetic() bool    { return false }

func (c *ReadOnlyHTTPClient) FetchTransactions(ctx context.Context, cursorFrom string) ([]ExternalTransaction, string, error) {
	if !c.configured {
		return nil, "", domain.ValidationError("COINBASE_NOT_CONFIGURED",
			"Coinbase Read-Only API credentials are not configured; use synthetic mode or CSV fallback")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/v2/accounts", nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("coinbase read-only GET failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, "", domain.ValidationError("COINBASE_API_ERROR", fmt.Sprintf("Coinbase read-only API returned HTTP %d", resp.StatusCode))
	}
	var payload struct {
		Data []ExternalTransaction `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, "", err
	}
	return payload.Data, time.Now().UTC().Format(time.RFC3339), nil
}

func (c *ReadOnlyHTTPClient) FetchBalances(ctx context.Context) ([]ExternalBalance, string, error) {
	if !c.configured {
		return nil, "", domain.ValidationError("COINBASE_NOT_CONFIGURED",
			"Coinbase Read-Only API credentials are not configured")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/v2/accounts", nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("coinbase read-only balances GET failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, "", domain.ValidationError("COINBASE_API_ERROR", fmt.Sprintf("Coinbase read-only API returned HTTP %d", resp.StatusCode))
	}
	return nil, time.Now().UTC().Format(time.RFC3339), nil
}

// SyntheticFixtureClient provides deterministic synthetic Coinbase transactions and balances
// for M3 testing and local development (never accesses real Coinbase endpoints or private data).
type SyntheticFixtureClient struct {
	Transactions []ExternalTransaction
	Balances     []ExternalBalance
	AsOf         string
}

func NewDefaultSyntheticClient() *SyntheticFixtureClient {
	return &SyntheticFixtureClient{
		AsOf: "2026-12-11T16:30:00Z",
		Transactions: []ExternalTransaction{
			{
				ExternalID:    "CB-SYN-2026-REC-001",
				Kind:          KindRecurringBuy,
				Status:        TxStatusCompleted,
				TradeDate:     "2026-11-25",
				ObservedAt:    "2026-11-25T09:00:00Z",
				AssetSymbol:   "BTC",
				AssetName:     "Bitcoin (BTC)",
				CryptoNetwork: "BITCOIN",
				Quantity:      "0.00500000",
				UnitPriceEUR:  "75000.00",
				GrossEUR:      "375.00",
				FeeEUR:        "4.99",
				NetEUR:        "379.99",
				Notes:         "Synthetischer Coinbase BTC Sparplan (Monatsrate)",
			},
			{
				ExternalID:      "CB-SYN-2026-SWAP-001",
				Kind:            KindSwap,
				Status:          TxStatusCompleted,
				TradeDate:       "2026-12-03",
				ObservedAt:      "2026-12-03T14:15:00Z",
				AssetSymbol:     "ETH",
				AssetName:       "Ethereum (ETH)",
				CryptoNetwork:   "ETHEREUM",
				Quantity:        "0.25000000",
				UnitPriceEUR:    "2600.00",
				GrossEUR:        "650.00",
				FeeEUR:          "6.50",
				NetEUR:          "643.50",
				ToAssetSymbol:   "SOL",
				ToAssetName:     "Solana (SOL)",
				ToCryptoNetwork: "SOLANA",
				ToQuantity:      "4.29000000",
				ToUnitPriceEUR:  "150.00",
				ToGrossEUR:      "643.50",
				Notes:           "Synthetischer Krypto-Swap 0,25 ETH -> 4,29 SOL (ohne externen Cashflow)",
			},
			{
				ExternalID:    "CB-SYN-2026-STAKE-001",
				Kind:          KindStakingReward,
				Status:        TxStatusCompleted,
				TradeDate:     "2026-12-08",
				ObservedAt:    "2026-12-08T08:00:00Z",
				AssetSymbol:   "ETH",
				AssetName:     "Ethereum (ETH)",
				CryptoNetwork: "ETHEREUM",
				Quantity:      "0.01250000",
				UnitPriceEUR:  "2600.00",
				GrossEUR:      "32.50",
				FeeEUR:        "0.00",
				NetEUR:        "32.50",
				Notes:         "Synthetischer ETH Staking-Reward (Zufluss zum EUR-Tageskurs)",
			},
			{
				ExternalID:    "CB-SYN-2026-PEND-001",
				Kind:          KindTransferIn,
				Status:        TxStatusPending,
				TradeDate:     "2026-12-11",
				ObservedAt:    "2026-12-11T16:10:00Z",
				AssetSymbol:   "SOL",
				AssetName:     "Solana (SOL)",
				CryptoNetwork: "SOLANA",
				Quantity:      "1.50000000",
				UnitPriceEUR:  "150.00",
				GrossEUR:      "225.00",
				FeeEUR:        "0.00",
				NetEUR:        "225.00",
				Notes:         "Offener On-Chain SOL Transfer (Wartet auf Finalisierung)",
			},
		},
		// Balances reflect existing seeded Coinbase holdings (0.24501875 BTC, 2.5 ETH, 5000 EUR Cash)
		// PLUS the completed synthetic sync transactions above (+0.005 BTC, -0.25+0.0125 ETH, +4.29 SOL, -379.99 EUR Cash)
		// PLUS the pending 1.50 SOL transfer (clearly reconciled as PENDING_TRANSFER).
		Balances: []ExternalBalance{
			{AssetSymbol: "BTC", AssetName: "Bitcoin (BTC)", CryptoNetwork: "BITCOIN", Quantity: "0.25001875", AsOf: "2026-12-11T16:30:00Z"},
			{AssetSymbol: "ETH", AssetName: "Ethereum (ETH)", CryptoNetwork: "ETHEREUM", Quantity: "2.26250000", AsOf: "2026-12-11T16:30:00Z"},
			{AssetSymbol: "SOL", AssetName: "Solana (SOL)", CryptoNetwork: "SOLANA", Quantity: "5.79000000", AsOf: "2026-12-11T16:30:00Z"},
			{AssetSymbol: "EUR", AssetName: "Coinbase EUR Cash", IsCash: true, Quantity: "4620.01", AsOf: "2026-12-11T16:30:00Z"},
		},
	}
}

func (c *SyntheticFixtureClient) ProviderName() string { return "COINBASE_SYNTHETIC_FIXTURE" }
func (c *SyntheticFixtureClient) IsConfigured() bool   { return true }
func (c *SyntheticFixtureClient) IsSynthetic() bool    { return true }

func (c *SyntheticFixtureClient) FetchTransactions(_ context.Context, cursorFrom string) ([]ExternalTransaction, string, error) {
	out := make([]ExternalTransaction, 0, len(c.Transactions))
	nextCursor := cursorFrom
	for _, tx := range c.Transactions {
		if cursorFrom != "" && tx.ObservedAt <= cursorFrom && tx.Status != TxStatusPending {
			continue
		}
		out = append(out, tx)
		if tx.ObservedAt > nextCursor {
			nextCursor = tx.ObservedAt
		}
	}
	if nextCursor == "" {
		nextCursor = c.AsOf
	}
	return out, nextCursor, nil
}

func (c *SyntheticFixtureClient) FetchBalances(_ context.Context) ([]ExternalBalance, string, error) {
	return c.Balances, c.AsOf, nil
}

// SyncRun represents one persisted sync execution record.
type SyncRun struct {
	ID             string  `json:"id"`
	Provider       string  `json:"provider"`
	Mode           string  `json:"mode"`
	Status         string  `json:"status"`
	CursorFrom     *string `json:"cursorFrom,omitempty"`
	CursorTo       *string `json:"cursorTo,omitempty"`
	CoverageStart  *string `json:"coverageStart,omitempty"`
	CoverageEnd    *string `json:"coverageEnd,omitempty"`
	ItemsSeen      int     `json:"itemsSeen"`
	ItemsImported  int     `json:"itemsImported"`
	ItemsDuplicate int     `json:"itemsDuplicate"`
	ItemsPending   int     `json:"itemsPending"`
	ItemsConflict  int     `json:"itemsConflict"`
	ErrorCode      *string `json:"errorCode,omitempty"`
	ErrorMessage   *string `json:"errorMessage,omitempty"`
	StartedAt      string  `json:"startedAt"`
	FinishedAt     *string `json:"finishedAt,omitempty"`
}

// ReconciliationRow represents a per-asset balance comparison between OpenPortfolio's ledger and Coinbase.
type ReconciliationRow struct {
	ID               string  `json:"id"`
	SyncRunID        *string `json:"syncRunId,omitempty"`
	AccountID        string  `json:"accountId"`
	InstrumentID     *string `json:"instrumentId,omitempty"`
	AssetSymbol      string  `json:"assetSymbol"`
	AsOf             string  `json:"asOf"`
	LedgerQuantity   string  `json:"ledgerQuantity"`
	ExternalQuantity string  `json:"externalQuantity"`
	PendingQuantity  string  `json:"pendingQuantity"`
	DeltaQuantity    string  `json:"deltaQuantity"`
	Status           string  `json:"status"` // MATCHED | PENDING_TRANSFER | DISCREPANCY
	Note             string  `json:"note,omitempty"`
	CreatedAt        string  `json:"createdAt"`
}

// PendingTransfer represents an unsettled external Coinbase transfer awaiting finality.
type PendingTransfer struct {
	ID                string  `json:"id"`
	Provider          string  `json:"provider"`
	ExternalReference string  `json:"externalReference"`
	AccountID         string  `json:"accountId"`
	InstrumentID      *string `json:"instrumentId,omitempty"`
	AssetSymbol       string  `json:"assetSymbol"`
	Direction         string  `json:"direction"`
	Quantity          string  `json:"quantity"`
	EstimatedEUR      *string `json:"estimatedEur,omitempty"`
	ObservedAt        string  `json:"observedAt"`
	Status            string  `json:"status"`
	SettledEventID    *string `json:"settledEventId,omitempty"`
	Note              string  `json:"note,omitempty"`
	UpdatedAt         string  `json:"updatedAt"`
}

// SyncResult is returned after triggering a Coinbase API sync or CSV fallback import.
type SyncResult struct {
	Run            SyncRun              `json:"run"`
	Reconciliation []ReconciliationRow  `json:"reconciliation"`
	Pending        []PendingTransfer    `json:"pendingTransfers"`
}

// StatusResponse aggregates Coinbase integration status for GET /api/v1/integrations/coinbase.
type StatusResponse struct {
	ProviderName     string              `json:"providerName"`
	ReadOnly         bool                `json:"readOnly"`
	APIConfigured    bool                `json:"apiConfigured"`
	SyntheticMode    bool                `json:"syntheticMode"`
	CSVFallbackReady bool                `json:"csvFallbackReady"`
	LastCursor       *string             `json:"lastCursor,omitempty"`
	LatestRun        *SyncRun            `json:"latestRun,omitempty"`
	Runs             []SyncRun           `json:"runs"`
	Reconciliation   []ReconciliationRow `json:"reconciliation"`
	PendingTransfers []PendingTransfer   `json:"pendingTransfers"`
}
