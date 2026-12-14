package coinbase

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"time"

	"dev.openportfolio/app/internal/domain"
)

const (
	ProviderAPI = "COINBASE_API"
	ProviderCSV = "COINBASE_CSV"
)

// IDKind distinguishes authoritative external Coinbase transaction IDs from deterministic CSV-derived IDs (K04).
type IDKind string

const (
	IDKindAuthoritative IDKind = "AUTHORITATIVE_TX_ID"
	IDKindCSVDerived    IDKind = "CSV_DERIVED_ID"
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

// NormalizeTimestampUTC parses RFC3339/RFC3339Nano (any offset), Coinbase CSV UTC timestamps,
// or YYYY-MM-DD dates into a canonical UTC time.Time and RFC3339Nano UTC string (K42).
func NormalizeTimestampUTC(raw string) (time.Time, string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, "", domain.ValidationError("INVALID_TIMESTAMP", "timestamp is required")
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05 UTC",
		"2006-01-02 15:04:05",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			u := t.UTC()
			return u, u.Format(time.RFC3339Nano), nil
		}
	}
	return time.Time{}, "", domain.ValidationError("INVALID_TIMESTAMP", "timestamp must be RFC3339 or YYYY-MM-DD")
}

// ExternalTransaction is the canonical normalized record returned by the read-only Coinbase API or CSV fallback.
// All amounts and quantities are canonical decimal strings (never float64).
type ExternalTransaction struct {
	ExternalID      string   `json:"externalId"`
	IDKind          IDKind   `json:"idKind,omitempty"`
	Kind            TxKind   `json:"kind"`
	Status          TxStatus `json:"status"`
	TradeDate       string   `json:"tradeDate"`       // YYYY-MM-DD (UTC)
	ObservedAt      string   `json:"observedAt"`      // RFC3339 UTC
	AssetSymbol     string   `json:"assetSymbol"`     // e.g. BTC, ETH, SOL, USDC, EUR
	AssetName       string   `json:"assetName"`       // e.g. Bitcoin (BTC)
	CryptoNetwork   string   `json:"cryptoNetwork"`   // e.g. BITCOIN, ETHEREUM, SOLANA
	Quantity        string   `json:"quantity"`        // positive canonical decimal string (up to 12 decimals)
	UnitPriceEUR    string   `json:"unitPriceEur"`    // EUR per unit (up to 8 decimals)
	GrossEUR        string   `json:"grossEur"`        // gross EUR value (before fee)
	FeeEUR          string   `json:"feeEur"`          // fee in EUR (non-negative)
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

// TransactionPage represents one deterministic page from a paginated read-only Coinbase provider (K42).
type TransactionPage struct {
	Transactions  []ExternalTransaction
	NextPageToken string
	NextCursor    string
	HasMore       bool
}

// PagedReadOnlyClient is an optional extension of ReadOnlyClient enabling atomic per-page sync and recovery.
type PagedReadOnlyClient interface {
	ReadOnlyClient
	FetchTransactionsPage(ctx context.Context, cursorFrom string, pageToken string) (TransactionPage, error)
}

// ReadOnlyHTTPClient is intentionally locked in M4.1 (K14 / IN-05) until real signed
// Coinbase API v2/v3 endpoints, pagination, and read-only scope are verified with private credentials.
// It never performs network calls or mutations while disabled.
type ReadOnlyHTTPClient struct {
	BaseURL    string
	APIKeyName string
	HTTPClient *http.Client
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
	}
}

func (c *ReadOnlyHTTPClient) ProviderName() string { return "COINBASE_API_READONLY_LOCKED" }
func (c *ReadOnlyHTTPClient) IsConfigured() bool   { return false }
func (c *ReadOnlyHTTPClient) IsSynthetic() bool    { return false }

func (c *ReadOnlyHTTPClient) FetchTransactions(_ context.Context, _ string) ([]ExternalTransaction, string, error) {
	return nil, "", domain.PreconditionError("COINBASE_LIVE_MODE_DISABLED",
		"Coinbase live API mode is disabled pending IN-05 verification; use CSV fallback or explicit synthetic development mode")
}

func (c *ReadOnlyHTTPClient) FetchBalances(_ context.Context) ([]ExternalBalance, string, error) {
	return nil, "", domain.PreconditionError("COINBASE_LIVE_MODE_DISABLED",
		"Coinbase live API mode is disabled pending IN-05 verification; use CSV fallback or explicit synthetic development mode")
}

// SyntheticFixtureClient provides deterministic synthetic Coinbase transactions and balances
// for testing and local development (never accesses real Coinbase endpoints or private data).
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
				IDKind:        IDKindAuthoritative,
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
				IDKind:          IDKindAuthoritative,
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
				IDKind:        IDKindAuthoritative,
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
				IDKind:        IDKindAuthoritative,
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

// FetchTransactions normalizes timestamps to UTC, uses an inclusive >= cursor boundary (K42)
// so identical-timestamp ties and timezone offsets are never dropped, and sorts deterministically
// by (observedAtUTC, externalID).
func (c *SyntheticFixtureClient) FetchTransactions(_ context.Context, cursorFrom string) ([]ExternalTransaction, string, error) {
	var hasCursor bool
	var cursorTime time.Time
	var cursorNorm string
	if strings.TrimSpace(cursorFrom) != "" {
		t, norm, err := NormalizeTimestampUTC(cursorFrom)
		if err != nil {
			return nil, "", err
		}
		hasCursor = true
		cursorTime = t
		cursorNorm = norm
	}

	type sortableTx struct {
		tx      ExternalTransaction
		obsTime time.Time
		obsNorm string
		origIdx int
	}

	items := make([]sortableTx, 0, len(c.Transactions))
	for i, tx := range c.Transactions {
		obsTime, obsNorm, err := NormalizeTimestampUTC(tx.ObservedAt)
		if err != nil {
			// Pass through invalid timestamp so service pre-validation rejects it cleanly.
			items = append(items, sortableTx{tx: tx, origIdx: i})
			continue
		}
		if hasCursor && obsTime.Before(cursorTime) && tx.Status != TxStatusPending {
			continue
		}
		items = append(items, sortableTx{
			tx:      tx,
			obsTime: obsTime,
			obsNorm: obsNorm,
			origIdx: i,
		})
	}

	sort.SliceStable(items, func(i, j int) bool {
		if !items[i].obsTime.Equal(items[j].obsTime) {
			return items[i].obsTime.Before(items[j].obsTime)
		}
		if items[i].tx.ExternalID != items[j].tx.ExternalID {
			return items[i].tx.ExternalID < items[j].tx.ExternalID
		}
		return items[i].origIdx < items[j].origIdx
	})

	out := make([]ExternalTransaction, 0, len(items))
	var maxTime time.Time
	var maxNorm string
	if hasCursor {
		maxTime = cursorTime
		maxNorm = cursorNorm
	}
	for _, it := range items {
		out = append(out, it.tx)
		if !it.obsTime.IsZero() && (maxTime.IsZero() || it.obsTime.After(maxTime)) {
			maxTime = it.obsTime
			maxNorm = it.obsNorm
		}
	}
	return out, maxNorm, nil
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

// SyncConflict represents a persisted identity or cross-source matching conflict requiring explicit review (K04).
type SyncConflict struct {
	ID                  string  `json:"id"`
	SyncRunID           *string `json:"syncRunId,omitempty"`
	Provider            string  `json:"provider"`
	AccountID           string  `json:"accountId"`
	IDKind              string  `json:"idKind"`
	ExternalID          string  `json:"externalId"`
	ReasonCode          string  `json:"reasonCode"`
	ReasonMessage       string  `json:"reasonMessage"`
	PayloadHash         string  `json:"payloadHash"`
	SemanticFingerprint string  `json:"semanticFingerprint"`
	ExistingEventID     *string `json:"existingEventId,omitempty"`
	Status              string  `json:"status"`
	CreatedAt           string  `json:"createdAt"`
	ResolvedAt          *string `json:"resolvedAt,omitempty"`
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
	Run            SyncRun             `json:"run"`
	Reconciliation []ReconciliationRow `json:"reconciliation"`
	Pending        []PendingTransfer   `json:"pendingTransfers"`
	Conflicts      []SyncConflict      `json:"conflicts,omitempty"`
}

// StatusResponse aggregates Coinbase integration status for GET /api/v1/integrations/coinbase.
type StatusResponse struct {
	ProviderName           string              `json:"providerName"`
	ReadOnly               bool                `json:"readOnly"`
	APIConfigured          bool                `json:"apiConfigured"`
	SyntheticMode          bool                `json:"syntheticMode"`
	LiveModeDisabledReason string              `json:"liveModeDisabledReason,omitempty"`
	CSVFallbackReady       bool                `json:"csvFallbackReady"`
	LastCursor             *string             `json:"lastCursor,omitempty"`
	LatestRun              *SyncRun            `json:"latestRun,omitempty"`
	Runs                   []SyncRun           `json:"runs"`
	Reconciliation         []ReconciliationRow `json:"reconciliation"`
	PendingTransfers       []PendingTransfer   `json:"pendingTransfers"`
	Conflicts              []SyncConflict      `json:"conflicts,omitempty"`
}
