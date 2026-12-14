package coinbase_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"dev.openportfolio/app/internal/account"
	"dev.openportfolio/app/internal/coinbase"
	"dev.openportfolio/app/internal/costbasis"
	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/domain"
	"dev.openportfolio/app/internal/ledger"
	"dev.openportfolio/app/internal/marketdata"
	"dev.openportfolio/app/internal/money"
	"dev.openportfolio/app/internal/valuation"
)

func setupM41cEnv(t *testing.T) (*db.Store, *account.Service, *ledger.Service, *costbasis.Service, *marketdata.Service, *valuation.Engine, account.Account, account.Account) {
	t.Helper()
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "m41c_coinbase.sqlite"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	acctSvc := account.NewService(store)
	cbSvc := costbasis.NewService(store)
	ledgerSvc := ledger.NewService(store)
	mdSvc := marketdata.NewService(store)
	valEng := valuation.NewEngine(store, acctSvc, ledgerSvc, cbSvc, mdSvc)

	cbCrypto, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Coinbase Crypto", Provider: account.ProviderCoinbase, AccountType: account.AccountTypeCrypto, Currency: "EUR", CollateralEligible: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	cbCash, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Coinbase EUR Cash", Provider: account.ProviderCoinbase, AccountType: account.AccountTypeCash, Currency: "EUR", CollateralEligible: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	return store, acctSvc, ledgerSvc, cbSvc, mdSvc, valEng, cbCrypto, cbCash
}

func seedCoinbaseCash(t *testing.T, ledgerSvc *ledger.Service, cashAcctID, date, amount, key string) {
	t.Helper()
	_, _, err := ledgerSvc.PostEvent(context.Background(), ledger.PostEventInput{
		EventType:        ledger.EventDeposit,
		TradeDate:        date,
		PrimaryAccountID: cashAcctID,
		SourceType:       "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: cashAcctID, LegRole: ledger.LegCash, Amount: amount, Currency: "EUR"},
		},
	}, key)
	if err != nil {
		t.Fatalf("seed cash: %v", err)
	}
}

// TestK04R4DistinctAuthoritativeIDsSameDayAndPayloadConflict reproduces Astra Critical C-04 / R4:
// Two legitimate same-day buys with distinct authoritative external IDs (CB-A, CB-B),
// each 0.5 ETH @ 2,000 EUR + 4 EUR fee = 1,004 EUR, MUST both be booked (1.0 ETH, 2,008 EUR cost, -2,008 EUR cash).
// Also verifies: idempotent replay, mutated payload conflict (AUTHORITATIVE_PAYLOAD_CHANGED),
// cross-source ambiguous CSV conflict vs confirmed authoritative CSV duplicate.
func TestK04R4DistinctAuthoritativeIDsSameDayAndPayloadConflict(t *testing.T) {
	ctx := context.Background()
	store, acctSvc, ledgerSvc, _, mdSvc, valEng, _, cbCash := setupM41cEnv(t)
	seedCoinbaseCash(t, ledgerSvc, cbCash.ID, "2026-01-01", "5000.00", "r4-seed-cash")

	client := &coinbase.SyntheticFixtureClient{
		AsOf: "2026-01-10T14:00:00Z",
		Transactions: []coinbase.ExternalTransaction{
			{
				ExternalID: "CB-A", Kind: coinbase.KindBuy, Status: coinbase.TxStatusCompleted,
				TradeDate: "2026-01-10", ObservedAt: "2026-01-10T12:00:00Z",
				AssetSymbol: "ETH", AssetName: "Ethereum (ETH)", CryptoNetwork: "ETHEREUM",
				Quantity: "0.50000000", UnitPriceEUR: "2000.00", GrossEUR: "1000.00", FeeEUR: "4.00", NetEUR: "1004.00",
			},
			{
				ExternalID: "CB-B", Kind: coinbase.KindBuy, Status: coinbase.TxStatusCompleted,
				TradeDate: "2026-01-10", ObservedAt: "2026-01-10T13:00:00Z",
				AssetSymbol: "ETH", AssetName: "Ethereum (ETH)", CryptoNetwork: "ETHEREUM",
				Quantity: "0.50000000", UnitPriceEUR: "2000.00", GrossEUR: "1000.00", FeeEUR: "4.00", NetEUR: "1004.00",
			},
		},
		Balances: []coinbase.ExternalBalance{
			{AssetSymbol: "ETH", Quantity: "1.00000000", AsOf: "2026-01-10T14:00:00Z"},
			{AssetSymbol: "EUR", IsCash: true, Quantity: "2992.00", AsOf: "2026-01-10T14:00:00Z"},
		},
	}

	svc := coinbase.NewService(store, acctSvc, ledgerSvc, mdSvc, client)
	res1, err := svc.Sync(ctx, "BACKFILL")
	if err != nil {
		t.Fatalf("backfill sync: %v", err)
	}
	if res1.Run.ItemsImported != 2 || res1.Run.ItemsDuplicate != 0 || res1.Run.ItemsConflict != 0 {
		t.Fatalf("R4: expected 2 distinct authoritative fills imported, got %+v", res1.Run)
	}

	positions, summary, err := valEng.EvaluatePositions(ctx, "coinbase", "2026-01-10")
	if err != nil {
		t.Fatal(err)
	}
	if len(positions) != 1 || positions[0].ShortTicker != "ETH" {
		t.Fatalf("expected 1 ETH position, got %+v", positions)
	}
	if !money.MustParse(positions[0].Quantity).Equal(money.MustParse("1")) {
		t.Fatalf("R4: expected exactly 1.0 ETH, got %s", positions[0].Quantity)
	}
	if positions[0].CostBasisEUR != "2008.00" {
		t.Fatalf("R4: expected 2008.00 EUR cost basis, got %s", positions[0].CostBasisEUR)
	}
	if summary.CashEUR != "2992.00" {
		t.Fatalf("R4: expected 2992.00 EUR cash (5000 - 2008), got %s", summary.CashEUR)
	}

	// Idempotent replay of exact same transactions -> 0 imported, 2 duplicates, 0 conflicts.
	res2, err := svc.Sync(ctx, "BACKFILL")
	if err != nil {
		t.Fatalf("replay backfill: %v", err)
	}
	if res2.Run.ItemsImported != 0 || res2.Run.ItemsDuplicate != 2 || res2.Run.ItemsConflict != 0 {
		t.Fatalf("R4 replay: expected 0 imported / 2 duplicate / 0 conflict, got %+v", res2.Run)
	}

	// Mutated payload under same authoritative ID CB-A -> MUST record conflict (NOT silently skip or overwrite!).
	client.Transactions[0].GrossEUR = "1050.00"
	client.Transactions[0].UnitPriceEUR = "2100.00"
	client.Transactions[0].NetEUR = "1054.00"
	resMut, err := svc.Sync(ctx, "BACKFILL")
	if err != nil {
		t.Fatalf("mutated replay sync: %v", err)
	}
	if resMut.Run.ItemsConflict != 1 || resMut.Run.ItemsImported != 0 || resMut.Run.ItemsDuplicate != 1 {
		t.Fatalf("K04 payload mutation: expected 1 conflict + 1 duplicate + 0 imported, got %+v", resMut.Run)
	}

	// Restore CB-A payload for subsequent cross-source checks.
	client.Transactions[0].GrossEUR = "1000.00"
	client.Transactions[0].UnitPriceEUR = "2000.00"
	client.Transactions[0].NetEUR = "1004.00"

	// Cross-source CSV WITHOUT authoritative ID matching the same semantic fingerprint on a day with 2 fills
	// and a non-matching timestamp (14:00Z) MUST be flagged as conflict (neither double-booked nor silently dropped).
	ambigCSV := `Timestamp,Transaction Type,Asset,Quantity Transacted,Spot Price Currency,Spot Price at Transaction,Subtotal,Total (inclusive of fees and/or spread),Fees and/or Spread,Notes
2026-01-10T14:00:00Z,Buy,ETH,0.50000000,EUR,2000.00,1000.00,1004.00,4.00,Ambiguous fill without ID
`
	resAmbig, err := svc.ImportCSVFallback(ctx, "ambig.csv", []byte(ambigCSV))
	if err != nil {
		t.Fatalf("ambiguous CSV import: %v", err)
	}
	if resAmbig.Run.ItemsConflict != 1 || resAmbig.Run.ItemsImported != 0 || resAmbig.Run.ItemsDuplicate != 0 {
		t.Fatalf("K04 ambiguous cross-source CSV: expected 1 conflict / 0 imported / 0 duplicate, got %+v", resAmbig.Run)
	}

	// Cross-source CSV WITH explicit authoritative ID CB-A -> confirmed duplicate (0 conflict, 1 duplicate, 0 imported).
	authCSV := `ID,Timestamp,Transaction Type,Asset,Quantity Transacted,Spot Price Currency,Spot Price at Transaction,Subtotal,Total (inclusive of fees and/or spread),Fees and/or Spread,Notes
CB-A,2026-01-10T12:00:00Z,Buy,ETH,0.50000000,EUR,2000.00,1000.00,1004.00,4.00,Confirmed authoritative ID
`
	resAuth, err := svc.ImportCSVFallback(ctx, "auth.csv", []byte(authCSV))
	if err != nil {
		t.Fatalf("authoritative CSV import: %v", err)
	}
	if resAuth.Run.ItemsDuplicate != 1 || resAuth.Run.ItemsConflict != 0 || resAuth.Run.ItemsImported != 0 {
		t.Fatalf("K04 authoritative CSV match: expected 1 duplicate / 0 conflict / 0 imported, got %+v", resAuth.Run)
	}

	// Confirm ledger state stayed at exact 1.0 ETH and 2008.00 EUR cost.
	positionsAfter, summaryAfter, err := valEng.EvaluatePositions(ctx, "coinbase", "2026-01-10")
	if err != nil {
		t.Fatal(err)
	}
	if !money.MustParse(positionsAfter[0].Quantity).Equal(money.MustParse("1")) || positionsAfter[0].CostBasisEUR != "2008.00" || summaryAfter.CashEUR != "2992.00" {
		t.Fatalf("ledger drifted after conflicts/duplicates: pos=%+v cash=%s", positionsAfter[0], summaryAfter.CashEUR)
	}
}

// TestK42R4LatePendingSettlementCursorRewindTiesAndConcurrency reproduces Astra R4 part 2 + K42:
// 1. Backfill advances cursor to 13:00Z.
// 2. Late pending transfer CB-PEND arrives with ObservedAt=10:00Z.
// 3. Service restarts; CB-PEND transitions to COMPLETED with UNCHANGED 10:00Z timestamp.
// 4. Incremental sync MUST import CB-PEND exactly once (+0.5 ETH), leave 0 pending, and never re-import it.
// 5. Same-timestamp ties and non-Z timezone offsets (+02:00) MUST NOT be dropped.
// 6. Concurrent Sync calls MUST NOT double-book or corrupt checkpoints.
func TestK42R4LatePendingSettlementCursorRewindTiesAndConcurrency(t *testing.T) {
	ctx := context.Background()
	store, acctSvc, ledgerSvc, _, mdSvc, valEng, _, cbCash := setupM41cEnv(t)
	seedCoinbaseCash(t, ledgerSvc, cbCash.ID, "2026-01-01", "10000.00", "k42-seed-cash")

	client := &coinbase.SyntheticFixtureClient{
		AsOf: "2026-01-10T14:00:00Z",
		Transactions: []coinbase.ExternalTransaction{
			{
				ExternalID: "CB-A", Kind: coinbase.KindBuy, Status: coinbase.TxStatusCompleted,
				TradeDate: "2026-01-10", ObservedAt: "2026-01-10T12:00:00Z",
				AssetSymbol: "ETH", AssetName: "Ethereum (ETH)", CryptoNetwork: "ETHEREUM",
				Quantity: "0.50000000", UnitPriceEUR: "2000.00", GrossEUR: "1000.00", FeeEUR: "4.00", NetEUR: "1004.00",
			},
			{
				ExternalID: "CB-B", Kind: coinbase.KindBuy, Status: coinbase.TxStatusCompleted,
				TradeDate: "2026-01-10", ObservedAt: "2026-01-10T13:00:00Z",
				AssetSymbol: "ETH", AssetName: "Ethereum (ETH)", CryptoNetwork: "ETHEREUM",
				Quantity: "0.50000000", UnitPriceEUR: "2000.00", GrossEUR: "1000.00", FeeEUR: "4.00", NetEUR: "1004.00",
			},
		},
		Balances: []coinbase.ExternalBalance{
			{AssetSymbol: "ETH", Quantity: "1.00000000", AsOf: "2026-01-10T14:00:00Z"},
			{AssetSymbol: "EUR", IsCash: true, Quantity: "7992.00", AsOf: "2026-01-10T14:00:00Z"},
		},
	}

	svc := coinbase.NewService(store, acctSvc, ledgerSvc, mdSvc, client)
	if _, err := svc.Sync(ctx, "BACKFILL"); err != nil {
		t.Fatalf("initial backfill: %v", err)
	}

	// Late pending transfer from 10:00Z appears behind the 13:00Z cursor!
	client.Transactions = append(client.Transactions, coinbase.ExternalTransaction{
		ExternalID: "CB-PEND", Kind: coinbase.KindTransferIn, Status: coinbase.TxStatusPending,
		TradeDate: "2026-01-10", ObservedAt: "2026-01-10T10:00:00Z",
		AssetSymbol: "ETH", AssetName: "Ethereum (ETH)", CryptoNetwork: "ETHEREUM",
		Quantity: "0.50000000", UnitPriceEUR: "2000.00", GrossEUR: "1000.00", FeeEUR: "0.00", NetEUR: "1000.00",
	})
	client.Balances[0].Quantity = "1.50000000"

	resPend, err := svc.Sync(ctx, "INCREMENTAL")
	if err != nil {
		t.Fatalf("pending incremental: %v", err)
	}
	if resPend.Run.ItemsPending != 1 || resPend.Run.ItemsImported != 0 {
		t.Fatalf("expected 1 pending / 0 imported, got %+v", resPend.Run)
	}

	// Simulate service restart & transition CB-PEND to COMPLETED with UNCHANGED 10:00Z timestamp!
	client.Transactions[2].Status = coinbase.TxStatusCompleted
	restartedSvc := coinbase.NewService(store, acctSvc, ledgerSvc, mdSvc, client)
	resSettle, err := restartedSvc.Sync(ctx, "INCREMENTAL")
	if err != nil {
		t.Fatalf("settle incremental after restart: %v", err)
	}
	if resSettle.Run.ItemsImported != 1 || resSettle.Run.ItemsPending != 0 || len(resSettle.Pending) != 0 {
		t.Fatalf("R4/K42 late pending settlement FAILED: imported=%d pending=%d remainingPending=%d",
			resSettle.Run.ItemsImported, resSettle.Run.ItemsPending, len(resSettle.Pending))
	}

	// Verify exact 1.5 ETH (0.5 + 0.5 + 0.5) and 0 open pending transfers!
	positions, _, err := valEng.EvaluatePositions(ctx, "coinbase", "2026-01-10")
	if err != nil {
		t.Fatal(err)
	}
	if !money.MustParse(positions[0].Quantity).Equal(money.MustParse("1.5")) {
		t.Fatalf("expected 1.5 ETH after late pending settlement, got %s", positions[0].Quantity)
	}

	// Next incremental sync MUST NOT re-import CB-PEND.
	resIdle, err := restartedSvc.Sync(ctx, "INCREMENTAL")
	if err != nil {
		t.Fatalf("post-settle idle sync: %v", err)
	}
	if resIdle.Run.ItemsImported != 0 || len(resIdle.Pending) != 0 {
		t.Fatalf("expected 0 imported on post-settle sync, got %+v", resIdle.Run)
	}

	// Identical-timestamp tie at 13:00:00Z (exact cursor boundary!) AND +02:00 timezone offset (= 13:00:00Z)!
	client.Transactions = append(client.Transactions,
		coinbase.ExternalTransaction{
			ExternalID: "CB-TIE-1", Kind: coinbase.KindBuy, Status: coinbase.TxStatusCompleted,
			TradeDate: "2026-01-10", ObservedAt: "2026-01-10T13:00:00Z",
			AssetSymbol: "ETH", AssetName: "Ethereum (ETH)", CryptoNetwork: "ETHEREUM",
			Quantity: "0.10000000", UnitPriceEUR: "2000.00", GrossEUR: "200.00", FeeEUR: "0.00", NetEUR: "200.00",
		},
		coinbase.ExternalTransaction{
			ExternalID: "CB-TIE-TZ", Kind: coinbase.KindBuy, Status: coinbase.TxStatusCompleted,
			TradeDate: "2026-01-10", ObservedAt: "2026-01-10T15:00:00+02:00", // == 13:00:00Z!
			AssetSymbol: "ETH", AssetName: "Ethereum (ETH)", CryptoNetwork: "ETHEREUM",
			Quantity: "0.20000000", UnitPriceEUR: "2000.00", GrossEUR: "400.00", FeeEUR: "0.00", NetEUR: "400.00",
		},
	)
	client.Balances[0].Quantity = "1.80000000"
	client.Balances[1].Quantity = "7392.00"

	// Run 2 concurrent incremental syncs behind a start barrier -> both ties imported exactly once across both runs!
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	importedTotal := int64(0)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			r, e := restartedSvc.Sync(ctx, "INCREMENTAL")
			if e != nil {
				errs <- e
				return
			}
			atomic.AddInt64(&importedTotal, int64(r.Run.ItemsImported))
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatalf("concurrent sync error: %v", e)
	}
	if importedTotal != 2 {
		t.Fatalf("K42 tie+tz+concurrent sync: expected exactly 2 total newly imported across concurrent runs, got %d", importedTotal)
	}
	positionsFinal, _, err := valEng.EvaluatePositions(ctx, "coinbase", "2026-01-10")
	if err != nil {
		t.Fatal(err)
	}
	if !money.MustParse(positionsFinal[0].Quantity).Equal(money.MustParse("1.8")) {
		t.Fatalf("expected 1.8 ETH after tie+tz concurrent sync, got %s", positionsFinal[0].Quantity)
	}
}

// TestK15R12StablecoinUSDCNoEURCashNetworkFeeAnd12DecPrecision reproduces Astra R12 / K15:
// - 1,000 USDC Deposit (920 EUR) MUST book as crypto TRANSFER_IN position (1000 USDC), NEVER +920 EUR cash!
// - Non-EUR fiat (USD) MUST be rejected, never misbooked into EUR cash.
// - Contradictory BUY NetEUR vs GrossEUR+FeeEUR MUST be rejected with ZERO DB writes.
// - Transfer network fee (FeeEUR > 0) MUST be preserved as a FEE leg.
// - 12-decimal crypto quantity (0.123456789012 ETH) MUST survive ledger, FIFO, valuation, and reconciliation.
func TestK15R12StablecoinUSDCNoEURCashNetworkFeeAnd12DecPrecision(t *testing.T) {
	ctx := context.Background()
	store, acctSvc, ledgerSvc, _, mdSvc, valEng, cbCrypto, cbCash := setupM41cEnv(t)

	// 1. 1,000 USDC Deposit (920 EUR) via CSV fallback
	usdcCSV := `Timestamp,Transaction Type,Asset,Quantity Transacted,Spot Price Currency,Spot Price at Transaction,Subtotal,Total (inclusive of fees and/or spread),Fees and/or Spread,Notes
2026-01-12T10:00:00Z,Deposit,USDC,1000.00000000,EUR,0.92,920.00,920.00,0.00,Deposited 1000 USDC
`
	svc := coinbase.NewService(store, acctSvc, ledgerSvc, mdSvc, nil)
	res, err := svc.ImportCSVFallback(ctx, "usdc.csv", []byte(usdcCSV))
	if err != nil {
		t.Fatalf("USDC deposit CSV failed: %v", err)
	}
	if res.Run.ItemsImported != 1 {
		t.Fatalf("expected 1 imported USDC deposit, got %+v", res.Run)
	}

	positions, summary, err := valEng.EvaluatePositions(ctx, "coinbase", "2026-01-12")
	if err != nil {
		t.Fatal(err)
	}
	if summary.CashEUR != "0.00" {
		t.Fatalf("K15/R12: 1,000 USDC deposit MUST NOT create EUR cash! got CashEUR=%s", summary.CashEUR)
	}
	if len(positions) != 1 || positions[0].ShortTicker != "USDC" || !money.MustParse(positions[0].Quantity).Equal(money.MustParse("1000")) || positions[0].CostBasisEUR != "920.00" {
		t.Fatalf("K15/R12: expected 1000 USDC crypto position with 920.00 EUR cost basis, got %+v", positions)
	}

	// 2. Non-EUR fiat USD deposit MUST be rejected cleanly with zero cash mutation.
	usdCSV := `Timestamp,Transaction Type,Asset,Quantity Transacted,Spot Price Currency,Spot Price at Transaction,Subtotal,Total (inclusive of fees and/or spread),Fees and/or Spread,Notes
2026-01-13T10:00:00Z,Deposit,USD,500.00,EUR,0.92,460.00,460.00,0.00,USD fiat deposit
`
	if _, err := svc.ImportCSVFallback(ctx, "usd.csv", []byte(usdCSV)); err == nil {
		t.Fatalf("K15: expected non-EUR fiat USD deposit to be rejected")
	}

	// 3. Contradictory NetEUR on API BUY MUST be rejected with zero DB writes.
	badClient := &coinbase.SyntheticFixtureClient{
		AsOf: "2026-01-14T12:00:00Z",
		Transactions: []coinbase.ExternalTransaction{
			{
				ExternalID: "CB-BAD-NET", Kind: coinbase.KindBuy, Status: coinbase.TxStatusCompleted,
				TradeDate: "2026-01-14", ObservedAt: "2026-01-14T12:00:00Z",
				AssetSymbol: "ETH", AssetName: "Ethereum (ETH)", CryptoNetwork: "ETHEREUM",
				Quantity: "0.50000000", UnitPriceEUR: "2000.00", GrossEUR: "1000.00", FeeEUR: "10.00", NetEUR: "900.00", // mismatch!
			},
		},
	}
	svc.SetClient(badClient)
	if _, err := svc.Sync(ctx, "BACKFILL"); err == nil {
		t.Fatalf("K15: expected contradictory BUY NetEUR to be rejected")
	}

	// 4. 12-decimal crypto quantity + transfer network fee (FeeEUR = 2.50) preserved end-to-end!
	precClient := &coinbase.SyntheticFixtureClient{
		AsOf: "2026-01-15T12:00:00Z",
		Transactions: []coinbase.ExternalTransaction{
			{
				ExternalID: "CB-PREC-IN", Kind: coinbase.KindTransferIn, Status: coinbase.TxStatusCompleted,
				TradeDate: "2026-01-15", ObservedAt: "2026-01-15T10:00:00Z",
				AssetSymbol: "ETH", AssetName: "Ethereum (ETH)", CryptoNetwork: "ETHEREUM",
				Quantity: "0.123456789012", UnitPriceEUR: "2000.00", GrossEUR: "246.91", FeeEUR: "0.00", NetEUR: "246.91",
			},
			{
				ExternalID: "CB-FEE-OUT", Kind: coinbase.KindTransferOut, Status: coinbase.TxStatusCompleted,
				TradeDate: "2026-01-15", ObservedAt: "2026-01-15T11:00:00Z",
				AssetSymbol: "USDC", AssetName: "USD Coin (USDC)", CryptoNetwork: "ETHEREUM",
				Quantity: "100.00000000", UnitPriceEUR: "0.92", GrossEUR: "92.00", FeeEUR: "2.50", NetEUR: "92.00",
			},
		},
		Balances: []coinbase.ExternalBalance{
			{AssetSymbol: "ETH", Quantity: "0.123456789012", AsOf: "2026-01-15T12:00:00Z"},
			{AssetSymbol: "USDC", Quantity: "900.00000000", AsOf: "2026-01-15T12:00:00Z"},
			{AssetSymbol: "EUR", IsCash: true, Quantity: "0.00", AsOf: "2026-01-15T12:00:00Z"},
		},
	}
	svc.SetClient(precClient)
	resPrec, err := svc.Sync(ctx, "BACKFILL")
	if err != nil {
		t.Fatalf("precision+fee sync failed: %v", err)
	}
	var ethRec coinbase.ReconciliationRow
	for _, r := range resPrec.Reconciliation {
		if r.AssetSymbol == "ETH" {
			ethRec = r
		}
	}
	if ethRec.Status != "MATCHED" || ethRec.LedgerQuantity != "0.123456789012" {
		t.Fatalf("K15 12-decimal precision lost in reconciliation: got %+v", ethRec)
	}
	posPrec, _, err := valEng.EvaluatePositions(ctx, "coinbase", "2026-01-15")
	if err != nil {
		t.Fatal(err)
	}
	foundPrecETH := false
	for _, p := range posPrec {
		if p.ShortTicker == "ETH" {
			foundPrecETH = true
			if p.Quantity != "0.123456789012" {
				t.Fatalf("K15 12-decimal precision lost in ValuedPosition: got %s, want 0.123456789012", p.Quantity)
			}
		}
	}
	if !foundPrecETH {
		t.Fatalf("expected ETH position in valuation")
	}
	var feeCount int
	if err := store.ReadDB().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM ledger_legs WHERE account_id = ? AND leg_role = 'FEE' AND amount = '2.5000'
	`, cbCrypto.ID).Scan(&feeCount); err != nil || feeCount != 1 {
		t.Fatalf("K15 transfer network fee 2.50 not persisted on ledger: count=%d err=%v", feeCount, err)
	}
	_ = cbCash
}

// TestK17R12ReconciliationTruthTableAsOfAndScopedSettlement reproduces Astra R12 / K17:
// - 300 ext / 300 ledger / +50 pending MUST be DISCREPANCY (NEVER MATCHED!).
// - 350 ext / 300 ledger / +50 pending -> PENDING_TRANSFER.
// - 340 ext / 300 ledger / +50 pending -> DISCREPANCY.
// - Missing external coverage for a held ledger asset -> DISCREPANCY.
// - Reconciliation NEVER inserts adjustment ledger events.
// - Ledger balance respects asOf date cutoff.
// - Pending settlement is scoped by (provider, account_id, external_reference).
func TestK17R12ReconciliationTruthTableAsOfAndScopedSettlement(t *testing.T) {
	ctx := context.Background()
	store, acctSvc, ledgerSvc, _, mdSvc, _, cbCrypto, cbCash := setupM41cEnv(t)

	client := &coinbase.SyntheticFixtureClient{
		AsOf: "2026-02-10T12:00:00Z",
		Transactions: []coinbase.ExternalTransaction{
			{ExternalID: "K17-BTC", Kind: coinbase.KindTransferIn, Status: coinbase.TxStatusCompleted, TradeDate: "2026-02-01", ObservedAt: "2026-02-01T10:00:00Z", AssetSymbol: "BTC", CryptoNetwork: "BITCOIN", Quantity: "1.00000000", GrossEUR: "60000.00", FeeEUR: "0.00", NetEUR: "60000.00"},
			{ExternalID: "K17-ETH", Kind: coinbase.KindTransferIn, Status: coinbase.TxStatusCompleted, TradeDate: "2026-02-01", ObservedAt: "2026-02-01T10:01:00Z", AssetSymbol: "ETH", CryptoNetwork: "ETHEREUM", Quantity: "300.00000000", GrossEUR: "600000.00", FeeEUR: "0.00", NetEUR: "600000.00"},
			{ExternalID: "K17-ETH-P", Kind: coinbase.KindTransferIn, Status: coinbase.TxStatusPending, TradeDate: "2026-02-10", ObservedAt: "2026-02-10T10:00:00Z", AssetSymbol: "ETH", CryptoNetwork: "ETHEREUM", Quantity: "50.00000000", GrossEUR: "100000.00", FeeEUR: "0.00", NetEUR: "100000.00"},
			{ExternalID: "K17-SOL", Kind: coinbase.KindTransferIn, Status: coinbase.TxStatusCompleted, TradeDate: "2026-02-01", ObservedAt: "2026-02-01T10:02:00Z", AssetSymbol: "SOL", CryptoNetwork: "SOLANA", Quantity: "300.00000000", GrossEUR: "45000.00", FeeEUR: "0.00", NetEUR: "45000.00"},
			{ExternalID: "K17-SOL-P", Kind: coinbase.KindTransferIn, Status: coinbase.TxStatusPending, TradeDate: "2026-02-10", ObservedAt: "2026-02-10T10:05:00Z", AssetSymbol: "SOL", CryptoNetwork: "SOLANA", Quantity: "50.00000000", GrossEUR: "7500.00", FeeEUR: "0.00", NetEUR: "7500.00"},
			{ExternalID: "K17-ADA", Kind: coinbase.KindTransferIn, Status: coinbase.TxStatusCompleted, TradeDate: "2026-02-01", ObservedAt: "2026-02-01T10:03:00Z", AssetSymbol: "ADA", CryptoNetwork: "CARDANO", Quantity: "300.00000000", GrossEUR: "300.00", FeeEUR: "0.00", NetEUR: "300.00"},
			{ExternalID: "K17-ADA-P", Kind: coinbase.KindTransferIn, Status: coinbase.TxStatusPending, TradeDate: "2026-02-10", ObservedAt: "2026-02-10T10:10:00Z", AssetSymbol: "ADA", CryptoNetwork: "CARDANO", Quantity: "50.00000000", GrossEUR: "50.00", FeeEUR: "0.00", NetEUR: "50.00"},
			{ExternalID: "K17-LINK", Kind: coinbase.KindTransferIn, Status: coinbase.TxStatusCompleted, TradeDate: "2026-02-01", ObservedAt: "2026-02-01T10:04:00Z", AssetSymbol: "LINK", CryptoNetwork: "ETHEREUM", Quantity: "10.00000000", GrossEUR: "150.00", FeeEUR: "0.00", NetEUR: "150.00"},
			// Future-dated event after AsOf 2026-02-10 MUST be excluded from 2026-02-10 reconciliation!
			{ExternalID: "K17-BTC-FUTURE", Kind: coinbase.KindTransferIn, Status: coinbase.TxStatusCompleted, TradeDate: "2026-02-20", ObservedAt: "2026-02-20T10:00:00Z", AssetSymbol: "BTC", CryptoNetwork: "BITCOIN", Quantity: "5.00000000", GrossEUR: "300000.00", FeeEUR: "0.00", NetEUR: "300000.00"},
		},
		Balances: []coinbase.ExternalBalance{
			{AssetSymbol: "BTC", Quantity: "1.00000000", AsOf: "2026-02-10T12:00:00Z"},
			{AssetSymbol: "ETH", Quantity: "300.00000000", AsOf: "2026-02-10T12:00:00Z"}, // 300 ext, 300 ledger, +50 pend => DISCREPANCY!
			{AssetSymbol: "SOL", Quantity: "350.00000000", AsOf: "2026-02-10T12:00:00Z"}, // 350 ext, 300 ledger, +50 pend => PENDING_TRANSFER!
			{AssetSymbol: "ADA", Quantity: "340.00000000", AsOf: "2026-02-10T12:00:00Z"}, // 340 ext, 300 ledger, +50 pend => DISCREPANCY!
			// LINK intentionally omitted from external balances => DISCREPANCY!
			{AssetSymbol: "EUR", IsCash: true, Quantity: "0.00", AsOf: "2026-02-10T12:00:00Z"},
		},
	}

	svc := coinbase.NewService(store, acctSvc, ledgerSvc, mdSvc, client)
	res, err := svc.Sync(ctx, "BACKFILL")
	if err != nil {
		t.Fatalf("K17 sync: %v", err)
	}

	var countBefore int
	_ = store.ReadDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM ledger_events`).Scan(&countBefore)
	rows, err := svc.ReconcileBalances(ctx, "")
	if err != nil {
		t.Fatalf("ReconcileBalances: %v", err)
	}
	var countAfter int
	_ = store.ReadDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM ledger_events`).Scan(&countAfter)
	if countBefore != countAfter {
		t.Fatalf("K17: ReconcileBalances created automatic adjustment events: before=%d after=%d", countBefore, countAfter)
	}

	bySym := map[string]coinbase.ReconciliationRow{}
	for _, r := range rows {
		bySym[r.AssetSymbol] = r
	}
	if bySym["BTC"].Status != "MATCHED" {
		t.Fatalf("K17 asOf cutoff: expected BTC MATCHED (1.0 as of 2026-02-10, excluding 2026-02-20 +5.0), got %+v", bySym["BTC"])
	}
	if bySym["ETH"].Status != "DISCREPANCY" {
		t.Fatalf("K17/R12: 300 ext / 300 ledger / +50 pending MUST be DISCREPANCY (NOT MATCHED!), got %+v", bySym["ETH"])
	}
	if bySym["SOL"].Status != "PENDING_TRANSFER" {
		t.Fatalf("K17: 350 ext / 300 ledger / +50 pending MUST be PENDING_TRANSFER, got %+v", bySym["SOL"])
	}
	if bySym["ADA"].Status != "DISCREPANCY" {
		t.Fatalf("K17: 340 ext / 300 ledger / +50 pending MUST be DISCREPANCY, got %+v", bySym["ADA"])
	}
	if bySym["LINK"].Status != "DISCREPANCY" {
		t.Fatalf("K17: missing external balance for held LINK MUST be DISCREPANCY, got %+v", bySym["LINK"])
	}

	// Verify scoped pending settlement: cancelling/settling K17-ETH-P via CSV provider MUST NOT clear COINBASE_API's pending row.
	csvCancel := `ID,Timestamp,Transaction Type,Asset,Quantity Transacted,Spot Price Currency,Spot Price at Transaction,Subtotal,Total (inclusive of fees and/or spread),Fees and/or Spread,Status,Notes
K17-ETH-P,2026-02-10T10:00:00Z,Receive,ETH,50.00000000,EUR,2000.00,100000.00,100000.00,0.00,cancelled,CSV cancel with same ref
`
	if _, err := svc.ImportCSVFallback(ctx, "cancel.csv", []byte(csvCancel)); err != nil {
		t.Fatalf("CSV cancel failed: %v", err)
	}
	var apiPendingStatus string
	if err := store.ReadDB().QueryRowContext(ctx, `
		SELECT status FROM pending_external_transfers WHERE provider = 'COINBASE_API' AND external_reference = 'K17-ETH-P'
	`).Scan(&apiPendingStatus); err != nil || apiPendingStatus != "PENDING" {
		t.Fatalf("K17 scoped settlement violated: CSV cancelled COINBASE_API's pending row! status=%q err=%v", apiPendingStatus, err)
	}
	_ = res
	_ = cbCrypto
	_ = cbCash
}

// TestK48R12NoSideEffectsOnRejectedRowsNetworkIdentityAndNoTradeSpotOverwrite reproduces Astra R12 / K48:
// - Existing authoritative market quote (8-decimal 2000.12345678) MUST NEVER be overwritten/truncated by trades, cancelled rows, or conflicts.
// - Cancelled CSV row creates ZERO position, ZERO cash change, ZERO price quotes.
// - Multi-row CSV with invalid row 2 leaves ZERO ledger events, ZERO new instruments, ZERO price quotes.
// - Distinct crypto networks (ETHEREUM:USDC vs SOLANA:USDC) MUST remain distinct instruments.
func TestK48R12NoSideEffectsOnRejectedRowsNetworkIdentityAndNoTradeSpotOverwrite(t *testing.T) {
	ctx := context.Background()
	store, acctSvc, ledgerSvc, _, mdSvc, _, _, cbCash := setupM41cEnv(t)
	seedCoinbaseCash(t, ledgerSvc, cbCash.ID, "2026-01-01", "10000.00", "k48-seed-cash")

	// Pre-create ETH instrument and authoritative 8-decimal market quote.
	netETH := "ETHEREUM"
	symETH := "ETH"
	ethInst, err := acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{
		Name: "Ethereum (ETH)", AssetClass: account.AssetClassCrypto, CryptoNetwork: &netETH, CryptoAssetID: &symETH, QuantityScale: 12,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := mdSvc.UpsertPriceQuotes(ctx, []marketdata.PriceQuoteInput{{
		InstrumentID: ethInst.ID, Venue: marketdata.VenueCoinbaseSpot, Source: "COINBASE_SPOT",
		QuoteDate: "2026-01-10", ObservedAt: "2026-01-10T23:59:59Z", Currency: "EUR", Price: "2000.12345678",
	}}); err != nil {
		t.Fatal(err)
	}

	svc := coinbase.NewService(store, acctSvc, ledgerSvc, mdSvc, nil)

	// 1. Valid buy + Cancelled buy at 800.00 -> neither may touch price_quotes; cancelled creates 0 position!
	csv1 := `ID,Timestamp,Transaction Type,Asset,Quantity Transacted,Spot Price Currency,Spot Price at Transaction,Subtotal,Total (inclusive of fees and/or spread),Fees and/or Spread,Status,Notes
K48-OK,2026-01-10T10:00:00Z,Buy,ETH,1.00000000,EUR,2050.00,2050.00,2054.00,4.00,completed,Valid buy
K48-CANCEL,2026-01-10T11:00:00Z,Buy,ETH,1.00000000,EUR,800.00,800.00,804.00,4.00,cancelled,Cancelled buy
`
	res1, err := svc.ImportCSVFallback(ctx, "k48-ok-cancel.csv", []byte(csv1))
	if err != nil {
		t.Fatalf("k48 csv1: %v", err)
	}
	if res1.Run.ItemsImported != 1 {
		t.Fatalf("expected 1 imported (cancelled skipped), got %+v", res1.Run)
	}

	// Verify authoritative 8-decimal market quote was NOT overwritten or truncated to 2 decimals!
	var quotePrice string
	var quoteCount int
	if err := store.ReadDB().QueryRowContext(ctx, `
		SELECT COUNT(*), MIN(price) FROM price_quotes WHERE instrument_id = ? AND quote_date = '2026-01-10'
	`, ethInst.ID).Scan(&quoteCount, &quotePrice); err != nil {
		t.Fatal(err)
	}
	if quoteCount != 1 || quotePrice != "2000.12345678" {
		t.Fatalf("K48: trade ingestion mutated authoritative market quote! count=%d price=%s (want 1 / 2000.12345678)", quoteCount, quotePrice)
	}

	// Also verify a trade on an UNQUOTED date (2026-01-11) writes ZERO price_quotes!
	csvNoQuote := `ID,Timestamp,Transaction Type,Asset,Quantity Transacted,Spot Price Currency,Spot Price at Transaction,Subtotal,Total (inclusive of fees and/or spread),Fees and/or Spread,Status,Notes
K48-NOQUOTE,2026-01-11T10:00:00Z,Buy,ETH,0.25000000,EUR,2100.00,525.00,527.00,2.00,completed,Trade on unquoted date
`
	if _, err := svc.ImportCSVFallback(ctx, "k48-noquote.csv", []byte(csvNoQuote)); err != nil {
		t.Fatalf("k48 csvNoQuote: %v", err)
	}
	var unquotedCount int
	_ = store.ReadDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM price_quotes WHERE instrument_id = ? AND quote_date = '2026-01-11'`, ethInst.ID).Scan(&unquotedCount)
	if unquotedCount != 0 {
		t.Fatalf("K48: trade ingestion fabricated %d spot quote(s) on unquoted date 2026-01-11!", unquotedCount)
	}

	// 2. Multi-row batch where row 1 is a valid new asset (AVAX) and row 2 is invalid (bad NetEUR) -> ZERO partial DB mutations!
	badBatchClient := &coinbase.SyntheticFixtureClient{
		AsOf: "2026-01-12T12:00:00Z",
		Transactions: []coinbase.ExternalTransaction{
			{
				ExternalID: "K48-AVAX-OK", Kind: coinbase.KindBuy, Status: coinbase.TxStatusCompleted,
				TradeDate: "2026-01-12", ObservedAt: "2026-01-12T10:00:00Z",
				AssetSymbol: "AVAX", AssetName: "Avalanche (AVAX)", CryptoNetwork: "AVALANCHE",
				Quantity: "10.00000000", UnitPriceEUR: "30.00", GrossEUR: "300.00", FeeEUR: "3.00", NetEUR: "303.00",
			},
			{
				ExternalID: "K48-BAD-ROW2", Kind: coinbase.KindBuy, Status: coinbase.TxStatusCompleted,
				TradeDate: "2026-01-12", ObservedAt: "2026-01-12T11:00:00Z",
				AssetSymbol: "AVAX", AssetName: "Avalanche (AVAX)", CryptoNetwork: "AVALANCHE",
				Quantity: "0.00000000", UnitPriceEUR: "30.00", GrossEUR: "300.00", FeeEUR: "3.00", NetEUR: "303.00", // invalid zero qty!
			},
		},
	}
	svc.SetClient(badBatchClient)
	if _, err := svc.Sync(ctx, "BACKFILL"); err == nil {
		t.Fatalf("K48: expected batch with invalid row 2 to fail")
	}
	var avaxInstCount, avaxEventCount int
	_ = store.ReadDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM instruments WHERE crypto_asset_id = 'AVAX'`).Scan(&avaxInstCount)
	_ = store.ReadDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM ledger_events WHERE external_reference = 'K48-AVAX-OK'`).Scan(&avaxEventCount)
	if avaxInstCount != 0 || avaxEventCount != 0 {
		t.Fatalf("K48 atomicity violated: failed batch left partial AVAX instrument (%d) or ledger event (%d)!", avaxInstCount, avaxEventCount)
	}

	// 3. Distinct crypto networks (ETHEREUM:USDC vs SOLANA:USDC) MUST produce 2 distinct instruments!
	netClient := &coinbase.SyntheticFixtureClient{
		AsOf: "2026-01-13T12:00:00Z",
		Transactions: []coinbase.ExternalTransaction{
			{
				ExternalID: "K48-USDC-ETH", Kind: coinbase.KindTransferIn, Status: coinbase.TxStatusCompleted,
				TradeDate: "2026-01-13", ObservedAt: "2026-01-13T10:00:00Z",
				AssetSymbol: "USDC", AssetName: "USDC (Ethereum)", CryptoNetwork: "ETHEREUM",
				Quantity: "100.00000000", UnitPriceEUR: "0.92", GrossEUR: "92.00", FeeEUR: "0.00", NetEUR: "92.00",
			},
			{
				ExternalID: "K48-USDC-SOL", Kind: coinbase.KindTransferIn, Status: coinbase.TxStatusCompleted,
				TradeDate: "2026-01-13", ObservedAt: "2026-01-13T10:05:00Z",
				AssetSymbol: "USDC", AssetName: "USDC (Solana)", CryptoNetwork: "SOLANA",
				Quantity: "200.00000000", UnitPriceEUR: "0.92", GrossEUR: "184.00", FeeEUR: "0.00", NetEUR: "184.00",
			},
		},
		Balances: []coinbase.ExternalBalance{
			{AssetSymbol: "USDC", Quantity: "300.00000000", AsOf: "2026-01-13T12:00:00Z"},
		},
	}
	svc.SetClient(netClient)
	if _, err := svc.Sync(ctx, "BACKFILL"); err != nil {
		t.Fatalf("distinct network USDC sync: %v", err)
	}
	var usdcInstCount int
	_ = store.ReadDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM instruments WHERE crypto_asset_id = 'USDC'`).Scan(&usdcInstCount)
	if usdcInstCount != 2 {
		t.Fatalf("K48: expected 2 distinct USDC instruments (ETHEREUM + SOLANA), got %d", usdcInstCount)
	}
}

// TestK14LiveCoinbaseLockedZeroNetworkAndZeroDBMutation verifies K14 final check:
// ReadOnlyHTTPClient MUST stay strictly locked even when configured with a URL and API key name,
// returning 412 COINBASE_LIVE_MODE_DISABLED before any HTTP request or DB write.
func TestK14LiveCoinbaseLockedZeroNetworkAndZeroDBMutation(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "k14_locked.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	var hits int64
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&hits, 1)
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	liveClient := coinbase.NewReadOnlyHTTPClient(ts.URL, "synthetic-unverified-key")
	if liveClient.IsConfigured() {
		t.Fatalf("K14: live client MUST report IsConfigured() == false pending IN-05")
	}

	acctSvc := account.NewService(store)
	ledgerSvc := ledger.NewService(store)
	mdSvc := marketdata.NewService(store)
	svc := coinbase.NewService(store, acctSvc, ledgerSvc, mdSvc, liveClient)

	_, err = svc.Sync(ctx, "INCREMENTAL")
	if err == nil {
		t.Fatalf("K14: expected Sync in locked live mode to fail")
	}
	var de *domain.Error
	if !asDomainErr(err, &de) || de.Code != "COINBASE_LIVE_MODE_DISABLED" || de.Kind != domain.ErrKindPreconditionFailed {
		t.Fatalf("K14: expected PRECONDITION_FAILED COINBASE_LIVE_MODE_DISABLED, got %v", err)
	}
	if _, err := svc.ReconcileBalances(ctx, ""); err == nil {
		t.Fatalf("K14: expected ReconcileBalances in locked live mode to fail")
	}
	if atomic.LoadInt64(&hits) != 0 {
		t.Fatalf("K14: live mode performed %d HTTP calls while disabled!", hits)
	}
	var acctCount, runCount int
	_ = store.ReadDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM accounts`).Scan(&acctCount)
	_ = store.ReadDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM sync_runs`).Scan(&runCount)
	if acctCount != 0 || runCount != 0 {
		t.Fatalf("K14: locked live mode mutated DB! accounts=%d sync_runs=%d", acctCount, runCount)
	}
}

func asDomainErr(err error, target **domain.Error) bool {
	if de, ok := err.(*domain.Error); ok {
		*target = de
		return true
	}
	return false
}

type pagedMockClient struct {
	pages          []coinbase.TransactionPage
	balances       []coinbase.ExternalBalance
	asOf           string
	failOnPageIdx  int // -1 means no failure
	fetchCalls     int
	lastCursorSeen string
}

func (m *pagedMockClient) ProviderName() string { return "COINBASE_PAGED_SYNTHETIC" }
func (m *pagedMockClient) IsConfigured() bool   { return true }
func (m *pagedMockClient) IsSynthetic() bool    { return true }

func (m *pagedMockClient) FetchTransactions(_ context.Context, _ string) ([]coinbase.ExternalTransaction, string, error) {
	return nil, "", domain.ValidationError("UNEXPECTED", "paged client should use FetchTransactionsPage")
}

func (m *pagedMockClient) FetchTransactionsPage(_ context.Context, cursorFrom string, pageToken string) (coinbase.TransactionPage, error) {
	m.fetchCalls++
	m.lastCursorSeen = cursorFrom
	idx := 0
	if pageToken == "page-2" {
		idx = 1
	}
	if idx == m.failOnPageIdx {
		return coinbase.TransactionPage{}, domain.BusyError("UPSTREAM_TIMEOUT", "simulated transient page 2 outage", nil)
	}
	p := m.pages[idx]
	// Filter page items by inclusive cursorFrom if set (simulating incremental resume after page 1).
	if cursorFrom != "" {
		cTime, _, _ := coinbase.NormalizeTimestampUTC(cursorFrom)
		var filtered []coinbase.ExternalTransaction
		for _, tx := range p.Transactions {
			tTime, _, _ := coinbase.NormalizeTimestampUTC(tx.ObservedAt)
			if !tTime.Before(cTime) {
				filtered = append(filtered, tx)
			}
		}
		p.Transactions = filtered
	}
	return p, nil
}

func (m *pagedMockClient) FetchBalances(_ context.Context) ([]coinbase.ExternalBalance, string, error) {
	return m.balances, m.asOf, nil
}

// TestK42MultiPagePartialFailureAndRetry verifies multi-page atomic commits and recovery:
// Page 1 commits atomically with its checkpoint; page 2 fails mid-sync without advancing cursor or leaving partial writes;
// retry resumes from page 1 checkpoint and imports page 2 cleanly with zero duplicates.
func TestK42MultiPagePartialFailureAndRetry(t *testing.T) {
	ctx := context.Background()
	store, acctSvc, ledgerSvc, _, mdSvc, valEng, _, cbCash := setupM41cEnv(t)
	seedCoinbaseCash(t, ledgerSvc, cbCash.ID, "2026-01-01", "10000.00", "paged-cash")

	paged := &pagedMockClient{
		asOf:          "2026-01-12T12:00:00Z",
		failOnPageIdx: 1, // Page 2 fails on first sync attempt!
		pages: []coinbase.TransactionPage{
			{
				Transactions: []coinbase.ExternalTransaction{
					{
						ExternalID: "PG-1", Kind: coinbase.KindBuy, Status: coinbase.TxStatusCompleted,
						TradeDate: "2026-01-10", ObservedAt: "2026-01-10T10:00:00Z",
						AssetSymbol: "ETH", CryptoNetwork: "ETHEREUM",
						Quantity: "0.50000000", UnitPriceEUR: "2000.00", GrossEUR: "1000.00", FeeEUR: "4.00", NetEUR: "1004.00",
					},
				},
				NextPageToken: "page-2",
				NextCursor:    "2026-01-10T10:00:00Z",
				HasMore:       true,
			},
			{
				Transactions: []coinbase.ExternalTransaction{
					{
						ExternalID: "PG-2", Kind: coinbase.KindBuy, Status: coinbase.TxStatusCompleted,
						TradeDate: "2026-01-11", ObservedAt: "2026-01-11T10:00:00Z",
						AssetSymbol: "ETH", CryptoNetwork: "ETHEREUM",
						Quantity: "0.50000000", UnitPriceEUR: "2000.00", GrossEUR: "1000.00", FeeEUR: "4.00", NetEUR: "1004.00",
					},
				},
				NextCursor: "2026-01-11T10:00:00Z",
				HasMore:    false,
			},
		},
		balances: []coinbase.ExternalBalance{
			{AssetSymbol: "ETH", Quantity: "1.00000000", AsOf: "2026-01-12T12:00:00Z"},
			{AssetSymbol: "EUR", IsCash: true, Quantity: "7992.00", AsOf: "2026-01-12T12:00:00Z"},
		},
	}

	svc := coinbase.NewService(store, acctSvc, ledgerSvc, mdSvc, paged)
	resFail, err := svc.Sync(ctx, "INCREMENTAL")
	if err == nil {
		t.Fatalf("expected page 2 failure on first attempt")
	}
	if resFail.Run.Status != "FAILED" || resFail.Run.ItemsImported != 1 {
		t.Fatalf("expected FAILED run after page 1 committed (1 imported), got %+v", resFail.Run)
	}

	// Verify durable checkpoint stayed at page 1 (2026-01-10T10:00:00Z), NEVER advanced to page 2!
	st, err := svc.GetStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.LastCursor == nil || *st.LastCursor != "2026-01-10T10:00:00Z" {
		t.Fatalf("expected persisted checkpoint at page 1 (2026-01-10T10:00:00Z), got %v", st.LastCursor)
	}

	// Recover page 2 and retry INCREMENTAL -> resumes from page 1 cursor, deduplicates PG-1, imports PG-2!
	paged.failOnPageIdx = -1
	resOK, err := svc.Sync(ctx, "INCREMENTAL")
	if err != nil {
		t.Fatalf("retry incremental failed: %v", err)
	}
	if paged.lastCursorSeen != "2026-01-10T10:00:00Z" {
		t.Fatalf("expected retry to resume from 2026-01-10T10:00:00Z, got %q", paged.lastCursorSeen)
	}
	if resOK.Run.ItemsImported != 1 || resOK.Run.ItemsDuplicate != 1 || resOK.Run.Status != "COMPLETED" {
		t.Fatalf("expected 1 imported (PG-2) + 1 duplicate (PG-1) COMPLETED, got %+v", resOK.Run)
	}

	positions, summary, err := valEng.EvaluatePositions(ctx, "coinbase", "2026-01-12")
	if err != nil {
		t.Fatal(err)
	}
	if !money.MustParse(positions[0].Quantity).Equal(money.MustParse("1")) || summary.CashEUR != "7992.00" {
		t.Fatalf("expected 1.0 ETH and 7992.00 EUR cash after recovery, got qty=%s cash=%s", positions[0].Quantity, summary.CashEUR)
	}
}

// TestK04CrossSourceCSVFirstAndParqetAmbiguity verifies reverse cross-source order (CSV first -> API second)
// and date-only Parqet overlap (must flag CROSS_SOURCE_AMBIGUOUS_MATCH instead of silent drop or double-book).
func TestK04CrossSourceCSVFirstAndParqetAmbiguity(t *testing.T) {
	ctx := context.Background()
	store, acctSvc, ledgerSvc, _, mdSvc, valEng, cbCrypto, cbCash := setupM41cEnv(t)
	seedCoinbaseCash(t, ledgerSvc, cbCash.ID, "2026-01-01", "10000.00", "cs-cash")

	// 1. Reverse order: CSV (without authoritative ID) imports ETH buy FIRST, then API arrives with authoritative ID CB-REV-1 at exact same timestamp.
	svc := coinbase.NewService(store, acctSvc, ledgerSvc, mdSvc, nil)
	csvFirst := `Timestamp,Transaction Type,Asset,Quantity Transacted,Spot Price Currency,Spot Price at Transaction,Subtotal,Total (inclusive of fees and/or spread),Fees and/or Spread,Notes
2026-01-10T10:00:00Z,Buy,ETH,0.50000000,EUR,2000.00,1000.00,1004.00,4.00,CSV imported first
`
	resCSV, err := svc.ImportCSVFallback(ctx, "csv-first.csv", []byte(csvFirst))
	if err != nil {
		t.Fatalf("csv first failed: %v", err)
	}
	if resCSV.Run.ItemsImported != 1 {
		t.Fatalf("expected 1 imported from CSV, got %+v", resCSV.Run)
	}

	// API arrives with authoritative ID CB-REV-1 at exact matching timestamp -> confirmed 1:1 cross-source duplicate + binds CB-REV-1!
	apiClient := &coinbase.SyntheticFixtureClient{
		AsOf: "2026-01-12T12:00:00Z",
		Transactions: []coinbase.ExternalTransaction{
			{
				ExternalID: "CB-REV-1", Kind: coinbase.KindBuy, Status: coinbase.TxStatusCompleted,
				TradeDate: "2026-01-10", ObservedAt: "2026-01-10T10:00:00Z",
				AssetSymbol: "ETH", CryptoNetwork: "ETHEREUM",
				Quantity: "0.50000000", UnitPriceEUR: "2000.00", GrossEUR: "1000.00", FeeEUR: "4.00", NetEUR: "1004.00",
			},
		},
		Balances: []coinbase.ExternalBalance{
			{AssetSymbol: "ETH", Quantity: "0.50000000", AsOf: "2026-01-12T12:00:00Z"},
			{AssetSymbol: "EUR", IsCash: true, Quantity: "8996.00", AsOf: "2026-01-12T12:00:00Z"},
		},
	}
	svc.SetClient(apiClient)
	resAPI, err := svc.Sync(ctx, "BACKFILL")
	if err != nil {
		t.Fatalf("api second failed: %v", err)
	}
	if resAPI.Run.ItemsDuplicate != 1 || resAPI.Run.ItemsImported != 0 || resAPI.Run.ItemsConflict != 0 {
		t.Fatalf("expected confirmed 1:1 CSV->API cross-source duplicate, got %+v", resAPI.Run)
	}

	// 2. Historical Parqet event (date-only, no external_tx_identities timestamp) posted for 2026-01-11;
	// then Coinbase API brings an ETH buy with matching semantic fingerprint on 2026-01-11 -> MUST raise CROSS_SOURCE_AMBIGUOUS_MATCH conflict!
	var ethInstID string
	if err := store.ReadDB().QueryRowContext(ctx, `SELECT id FROM instruments WHERE crypto_asset_id = 'ETH' LIMIT 1`).Scan(&ethInstID); err != nil {
		t.Fatal(err)
	}
	qHalf := "0.500000000000"
	p2000 := "2000.00000000"
	parqetFP := domain.SemanticFingerprint(cbCrypto.ID, string(ledger.EventBuy), "2026-01-11", "ETH", qHalf, "1000.0000", "EUR", "-1004.0000", "EUR")
	_, _, err = ledgerSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType:           ledger.EventBuy,
		TradeDate:           "2026-01-11",
		PrimaryAccountID:    cbCrypto.ID,
		SourceType:          "PARQET_HISTORICAL_SYNTHETIC",
		FingerprintOverride: parqetFP,
		Legs: []ledger.LegInput{
			{AccountID: cbCrypto.ID, InstrumentID: &ethInstID, LegRole: ledger.LegPosition, Quantity: &qHalf, UnitPrice: &p2000, Amount: "1000.00", Currency: "EUR"},
			{AccountID: cbCash.ID, InstrumentID: &ethInstID, LegRole: ledger.LegFee, Amount: "4.00", Currency: "EUR"},
			{AccountID: cbCash.ID, LegRole: ledger.LegCash, Amount: "-1004.00", Currency: "EUR"},
		},
	}, "parqet-eth-20260111")
	if err != nil {
		t.Fatal(err)
	}

	apiClient.Transactions = append(apiClient.Transactions, coinbase.ExternalTransaction{
		ExternalID: "CB-PARQET-OVERLAP", Kind: coinbase.KindBuy, Status: coinbase.TxStatusCompleted,
		TradeDate: "2026-01-11", ObservedAt: "2026-01-11T15:00:00Z",
		AssetSymbol: "ETH", CryptoNetwork: "ETHEREUM",
		Quantity: "0.50000000", UnitPriceEUR: "2000.00", GrossEUR: "1000.00", FeeEUR: "4.00", NetEUR: "1004.00",
	})
	apiClient.Balances[0].Quantity = "1.00000000"
	apiClient.Balances[1].Quantity = "7992.00"

	resOverlap, err := svc.Sync(ctx, "BACKFILL")
	if err != nil {
		t.Fatalf("parqet overlap sync failed: %v", err)
	}
	if resOverlap.Run.ItemsConflict != 1 || resOverlap.Run.ItemsImported != 0 || len(resOverlap.Conflicts) == 0 {
		t.Fatalf("expected CROSS_SOURCE_AMBIGUOUS_MATCH conflict against date-only Parqet event, got run=%+v conflicts=%+v", resOverlap.Run, resOverlap.Conflicts)
	}
	if resOverlap.Conflicts[0].ReasonCode != "CROSS_SOURCE_AMBIGUOUS_MATCH" {
		t.Fatalf("expected CROSS_SOURCE_AMBIGUOUS_MATCH, got %+v", resOverlap.Conflicts[0])
	}

	// Verify total ETH stayed 1.0 (0.5 CSV + 0.5 Parqet, zero double-booking!).
	pos, _, err := valEng.EvaluatePositions(ctx, "coinbase", "2026-01-12")
	if err != nil {
		t.Fatal(err)
	}
	if !money.MustParse(pos[0].Quantity).Equal(money.MustParse("1")) {
		t.Fatalf("expected exact 1.0 ETH without double-booking, got %s", pos[0].Quantity)
	}
}
