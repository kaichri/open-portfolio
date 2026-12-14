package coinbase_test

import (
	"context"
	"path/filepath"
	"testing"

	"dev.openportfolio/app/internal/account"
	"dev.openportfolio/app/internal/coinbase"
	"dev.openportfolio/app/internal/costbasis"
	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/ledger"
	"dev.openportfolio/app/internal/marketdata"
	"dev.openportfolio/app/internal/money"
	"dev.openportfolio/app/internal/valuation"
)

func TestM3CoinbaseTransactionsIdempotencyAndReconciliation(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "m3_coinbase.sqlite"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer store.Close()

	acctSvc := account.NewService(store)
	cbSvc := costbasis.NewService(store)
	ledgerSvc := ledger.NewService(store)
	mdSvc := marketdata.NewService(store)
	valEng := valuation.NewEngine(store, acctSvc, ledgerSvc, cbSvc, mdSvc)

	// Base accounts: Flatex + Coinbase
	flatexCash, _ := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Cash", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCash, Currency: "EUR", CollateralEligible: true,
	})
	cbCrypto, _ := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Coinbase Crypto", Provider: account.ProviderCoinbase, AccountType: account.AccountTypeCrypto, Currency: "EUR", CollateralEligible: false,
	})
	cbCash, _ := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Coinbase EUR Cash", Provider: account.ProviderCoinbase, AccountType: account.AccountTypeCash, Currency: "EUR", CollateralEligible: false,
	})

	// Seed 10,000 EUR deposit on Flatex Cash and internal transfer 5,000 EUR -> Coinbase Cash (zero external distortion!)
	_, _, err = ledgerSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventDeposit, TradeDate: "2026-01-01", PrimaryAccountID: flatexCash.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{{AccountID: flatexCash.ID, LegRole: ledger.LegCash, Amount: "10000.00", Currency: "EUR"}},
	}, "dep-m3-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ledgerSvc.PostTransfer(ctx, ledger.TransferInput{
		TradeDate: "2026-01-05", FromAccountID: flatexCash.ID, ToAccountID: cbCash.ID, Amount: "5000.00", Currency: "EUR",
	}); err != nil {
		t.Fatal(err)
	}

	// Verify consolidated TWR = 0.00% and NetEUR = 10000.00 after internal transfer!
	perfTransfer, err := valEng.GetPerformance(ctx, "all", "2026-01-01", "2026-01-05")
	if err != nil {
		t.Fatal(err)
	}
	if perfTransfer.TWRPct == nil || *perfTransfer.TWRPct != "0.00" {
		t.Fatalf("internal transfer caused artificial TWR: got %v, want 0.00", perfTransfer.TWRPct)
	}

	// Synthetic Coinbase client with Buy, Recurring Buy (Sparplan), Partial Sell, Swap (ETH->SOL), Staking Reward, and Pending Transfer!
	// Cash math:
	// Start: 5000.00
	// Buy 1.00 ETH @ 2000 + 10 fee = -2010.00 -> Cash 2990.00
	// Recurring Buy 0.01 BTC @ 60000 + 5 fee = -605.00 -> Cash 2385.00
	// Sell 0.20 ETH @ 2500 (500 gross) - 5 fee = +495.00 -> Cash 2880.00 (FIFO cost = 0.2*2010 = 402.00; realized PnL = 495 - 402 = +93.00!)
	// Swap 0.30 ETH @ 2500 (750 gross) - 10 fee -> 5.00 SOL @ 148 (740 net) -> Cash unchanged 2880.00!
	//   ETH remaining = 1.0 - 0.2 - 0.3 = 0.50 ETH; SOL = 5.00 SOL (FIFO cost = 740.00!)
	// Staking reward: +0.02 ETH @ 2500 = 50.00 EUR -> ETH = 0.52 ETH, Cash unchanged 2880.00!
	// Pending transfer: +1.00 SOL (not yet booked into ledger, external balance = 6.00 SOL -> status PENDING_TRANSFER)
	client := &coinbase.SyntheticFixtureClient{
		AsOf: "2026-02-15T12:00:00Z",
		Transactions: []coinbase.ExternalTransaction{
			{
				ExternalID: "CB-T-001", Kind: coinbase.KindBuy, Status: coinbase.TxStatusCompleted,
				TradeDate: "2026-01-10", ObservedAt: "2026-01-10T10:00:00Z",
				AssetSymbol: "ETH", AssetName: "Ethereum (ETH)", CryptoNetwork: "ETHEREUM",
				Quantity: "1.00000000", UnitPriceEUR: "2000.00", GrossEUR: "2000.00", FeeEUR: "10.00", NetEUR: "2010.00",
			},
			{
				ExternalID: "CB-T-002", Kind: coinbase.KindRecurringBuy, Status: coinbase.TxStatusCompleted,
				TradeDate: "2026-01-15", ObservedAt: "2026-01-15T09:00:00Z",
				AssetSymbol: "BTC", AssetName: "Bitcoin (BTC)", CryptoNetwork: "BITCOIN",
				Quantity: "0.01000000", UnitPriceEUR: "60000.00", GrossEUR: "600.00", FeeEUR: "5.00", NetEUR: "605.00",
			},
			{
				ExternalID: "CB-T-003", Kind: coinbase.KindSell, Status: coinbase.TxStatusCompleted,
				TradeDate: "2026-01-20", ObservedAt: "2026-01-20T11:00:00Z",
				AssetSymbol: "ETH", AssetName: "Ethereum (ETH)", CryptoNetwork: "ETHEREUM",
				Quantity: "0.20000000", UnitPriceEUR: "2500.00", GrossEUR: "500.00", FeeEUR: "5.00", NetEUR: "495.00",
			},
			{
				ExternalID: "CB-T-004", Kind: coinbase.KindSwap, Status: coinbase.TxStatusCompleted,
				TradeDate: "2026-01-25", ObservedAt: "2026-01-25T14:00:00Z",
				AssetSymbol: "ETH", AssetName: "Ethereum (ETH)", CryptoNetwork: "ETHEREUM",
				Quantity: "0.30000000", UnitPriceEUR: "2500.00", GrossEUR: "750.00", FeeEUR: "10.00", NetEUR: "740.00",
				ToAssetSymbol: "SOL", ToAssetName: "Solana (SOL)", ToCryptoNetwork: "SOLANA",
				ToQuantity: "5.00000000", ToUnitPriceEUR: "148.00", ToGrossEUR: "740.00",
			},
			{
				ExternalID: "CB-T-005", Kind: coinbase.KindStakingReward, Status: coinbase.TxStatusCompleted,
				TradeDate: "2026-02-01", ObservedAt: "2026-02-01T08:00:00Z",
				AssetSymbol: "ETH", AssetName: "Ethereum (ETH)", CryptoNetwork: "ETHEREUM",
				Quantity: "0.02000000", UnitPriceEUR: "2500.00", GrossEUR: "50.00", FeeEUR: "0.00", NetEUR: "50.00",
			},
			{
				ExternalID: "CB-T-006", Kind: coinbase.KindTransferIn, Status: coinbase.TxStatusPending,
				TradeDate: "2026-02-15", ObservedAt: "2026-02-15T11:30:00Z",
				AssetSymbol: "SOL", AssetName: "Solana (SOL)", CryptoNetwork: "SOLANA",
				Quantity: "1.00000000", UnitPriceEUR: "148.00", GrossEUR: "148.00", FeeEUR: "0.00", NetEUR: "148.00",
			},
		},
		Balances: []coinbase.ExternalBalance{
			{AssetSymbol: "BTC", Quantity: "0.01000000", AsOf: "2026-02-15T12:00:00Z"},
			{AssetSymbol: "ETH", Quantity: "0.52000000", AsOf: "2026-02-15T12:00:00Z"},
			{AssetSymbol: "SOL", Quantity: "6.00000000", AsOf: "2026-02-15T12:00:00Z"},
			{AssetSymbol: "EUR", IsCash: true, Quantity: "2880.00", AsOf: "2026-02-15T12:00:00Z"},
		},
	}

	syncSvc := coinbase.NewService(store, acctSvc, ledgerSvc, mdSvc, client)

	// 1. Initial Backfill Sync
	res1, err := syncSvc.Sync(ctx, "BACKFILL")
	if err != nil {
		t.Fatalf("first backfill sync: %v", err)
	}
	if res1.Run.ItemsImported != 5 || res1.Run.ItemsPending != 1 || res1.Run.ItemsDuplicate != 0 {
		t.Fatalf("unexpected sync1 counts: %+v", res1.Run)
	}

	// Verify Balance Reconciliation per Asset: BTC/ETH/EUR MATCHED, SOL PENDING_TRANSFER!
	recBySym := map[string]coinbase.ReconciliationRow{}
	for _, r := range res1.Reconciliation {
		recBySym[r.AssetSymbol] = r
	}
	for _, sym := range []string{"BTC", "ETH", "EUR"} {
		if recBySym[sym].Status != "MATCHED" {
			t.Fatalf("expected %s MATCHED, got %+v", sym, recBySym[sym])
		}
	}
	if recBySym["SOL"].Status != "PENDING_TRANSFER" || recBySym["SOL"].LedgerQuantity != "5.00000000" || recBySym["SOL"].PendingQuantity != "1.00000000" {
		t.Fatalf("expected SOL PENDING_TRANSFER (5 ledger + 1 pending = 6 ext), got %+v", recBySym["SOL"])
	}

	// 2. Verify FIFO Cost Basis & Realized PnL across Buy, Sell, Swap & Staking Reward!
	// ETH: Bought 1.00 @ 2010 -> Sold 0.20 (+93 realized) -> Swapped 0.30 @ 750 - 10 fee = 740 net vs 0.3*2010=603 cost (+137 realized)
	// Total ETH realized PnL = 93.00 + 137.00 = 230.00 EUR!
	// Remaining ETH cost basis = 0.50*2010 (1005.00) + 0.02 staking reward (50.00) = 1055.00 EUR!
	// SOL remaining cost basis = 740.00 EUR!
	positions, summary, err := valEng.EvaluatePositions(ctx, "coinbase", "2026-02-15")
	if err != nil {
		t.Fatal(err)
	}
	posBySym := map[string]valuation.ValuedPosition{}
	for _, p := range positions {
		posBySym[p.ShortTicker] = p
	}
	if posBySym["ETH"].CostBasisEUR != "1055.00" || posBySym["ETH"].RealizedPnLEUR != "230.00" {
		t.Fatalf("ETH FIFO mismatch: cost=%s realized=%s (want 1055.00 / 230.00)", posBySym["ETH"].CostBasisEUR, posBySym["ETH"].RealizedPnLEUR)
	}
	if posBySym["SOL"].CostBasisEUR != "740.00" || posBySym["SOL"].Quantity != "5.00000000" {
		t.Fatalf("SOL Swap lot mismatch: qty=%s cost=%s (want 5.00000000 / 740.00)", posBySym["SOL"].Quantity, posBySym["SOL"].CostBasisEUR)
	}
	if summary.CashEUR != "2880.00" {
		t.Fatalf("Coinbase EUR cash mismatch: got %s, want 2880.00", summary.CashEUR)
	}
	// Verify Staking Reward appears in GetIncome!
	inc, err := valEng.GetIncome(ctx, "coinbase")
	if err != nil {
		t.Fatal(err)
	}
	if len(inc.Years) != 1 || inc.Years[0].NetTotal != "50.00" {
		t.Fatalf("expected 50.00 EUR staking reward income in 2026, got %+v", inc.Years)
	}

	// 3. Idempotent Repeat Backfill -> 0 newly imported, 5 duplicates, 1 still pending!
	res2, err := syncSvc.Sync(ctx, "BACKFILL")
	if err != nil {
		t.Fatalf("repeat backfill sync: %v", err)
	}
	if res2.Run.ItemsImported != 0 || res2.Run.ItemsDuplicate != 5 || res2.Run.ItemsPending != 1 {
		t.Fatalf("idempotency violated on repeat sync: %+v", res2.Run)
	}

	// 4. CSV Fallback containing BOTH an overlapping API Buy (different external ID, same semantic fingerprint -> 0 duplicates!)
	// AND one brand-new historical CSV-only Recurring Buy (+0.002 BTC @ 60000 = 120 + 2 fee = 122 EUR)!
	csvPayload := `You can use this transaction report to track your Coinbase activity.
Timestamp,Transaction Type,Asset,Quantity Transacted,Spot Price Currency,Spot Price at Transaction,Subtotal,Total (inclusive of fees and/or spread),Fees and/or Spread,Notes
2026-01-10T10:00:00Z,Buy,ETH,1.00000000,EUR,2000.00,2000.00,2010.00,10.00,Bought 1 ETH for 2010 EUR
2026-02-10T09:00:00Z,Recurring Buy,BTC,0.00200000,EUR,60000.00,120.00,122.00,2.00,Recurring BTC Sparplan CSV
`
	csvRes, err := syncSvc.ImportCSVFallback(ctx, "coinbase-2026.csv", []byte(csvPayload))
	if err != nil {
		t.Fatalf("CSV fallback import: %v", err)
	}
	if csvRes.Run.ItemsDuplicate != 1 || csvRes.Run.ItemsImported != 1 {
		t.Fatalf("CSV cross-source dedup expected 1 duplicate + 1 imported, got %+v", csvRes.Run)
	}

	// 5. Pending SOL Transfer settles -> becomes COMPLETED on next sync -> SOL switches to MATCHED!
	client.Transactions[5].Status = coinbase.TxStatusCompleted
	// Update external BTC & EUR balances to match the new CSV recurring buy (+0.002 BTC, -122 EUR cash),
	// AND intentionally introduce a +0.05 ETH discrepancy to test DISCREPANCY detection!
	client.Balances = []coinbase.ExternalBalance{
		{AssetSymbol: "BTC", Quantity: "0.01200000", AsOf: "2026-02-16T10:00:00Z"},
		{AssetSymbol: "ETH", Quantity: "0.57000000", AsOf: "2026-02-16T10:00:00Z"}, // +0.05 unexplained discrepancy!
		{AssetSymbol: "SOL", Quantity: "6.00000000", AsOf: "2026-02-16T10:00:00Z"},
		{AssetSymbol: "EUR", IsCash: true, Quantity: "2758.00", AsOf: "2026-02-16T10:00:00Z"},
	}
	res3, err := syncSvc.Sync(ctx, "INCREMENTAL")
	if err != nil {
		t.Fatalf("settlement incremental sync: %v", err)
	}
	if res3.Run.ItemsImported != 1 || res3.Run.ItemsPending != 0 {
		t.Fatalf("expected 1 settled pending transfer imported, got %+v", res3.Run)
	}
	rec3 := map[string]coinbase.ReconciliationRow{}
	for _, r := range res3.Reconciliation {
		rec3[r.AssetSymbol] = r
	}
	if rec3["SOL"].Status != "MATCHED" || rec3["BTC"].Status != "MATCHED" || rec3["EUR"].Status != "MATCHED" {
		t.Fatalf("expected SOL/BTC/EUR MATCHED after settlement, got %+v", rec3)
	}
	if rec3["ETH"].Status != "DISCREPANCY" || !money.MustParse(rec3["ETH"].DeltaQuantity).Equal(money.MustParse("0.05")) {
		t.Fatalf("expected ETH DISCREPANCY with delta 0.05, got %+v", rec3["ETH"])
	}
	_ = cbCrypto
}
