package valuation_test

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"dev.openportfolio/app/internal/account"
	"dev.openportfolio/app/internal/costbasis"
	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/ledger"
	"dev.openportfolio/app/internal/marketdata"
	"dev.openportfolio/app/internal/money"
	"dev.openportfolio/app/internal/valuation"
)

type m41bEnv struct {
	store     *db.Store
	accSvc    *account.Service
	ledSvc    *ledger.Service
	cbSvc     *costbasis.Service
	mdSvc     *marketdata.Service
	eng       *valuation.Engine
	flxDepot  account.Account
	flxCash   account.Account
	flxCredit account.Account
	cbCrypto  account.Account
	cbCash    account.Account
	etf       account.Instrument
}

func setupM41bEnv(t *testing.T) m41bEnv {
	t.Helper()
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "m41b.sqlite"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	accSvc := account.NewService(store)
	ledSvc := ledger.NewService(store)
	cbSvc := costbasis.NewService(store)
	mdSvc := marketdata.NewService(store)
	eng := valuation.NewEngine(store, accSvc, ledSvc, cbSvc, mdSvc)

	flxDepot, err := accSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Depot", Provider: account.ProviderFlatex, AccountType: account.AccountTypeDepot, Currency: "EUR", CollateralEligible: true,
	})
	if err != nil {
		t.Fatalf("create depot: %v", err)
	}
	flxCash, err := accSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Cash", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCash, Currency: "EUR", CollateralEligible: true,
	})
	if err != nil {
		t.Fatalf("create cash: %v", err)
	}
	flxCredit, err := accSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Credit", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCreditFacility, Currency: "EUR", CollateralEligible: false,
	})
	if err != nil {
		t.Fatalf("create credit: %v", err)
	}
	cbCrypto, err := accSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Coinbase Crypto", Provider: account.ProviderCoinbase, AccountType: account.AccountTypeCrypto, Currency: "EUR", CollateralEligible: false,
	})
	if err != nil {
		t.Fatalf("create cbCrypto: %v", err)
	}
	cbCash, err := accSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Coinbase Cash", Provider: account.ProviderCoinbase, AccountType: account.AccountTypeCash, Currency: "EUR", CollateralEligible: false,
	})
	if err != nil {
		t.Fatalf("create cbCash: %v", err)
	}
	isin := "DE000M41B001"
	etf, err := accSvc.CreateInstrument(ctx, account.CreateInstrumentInput{
		Name: "M4.1b Synthetic ETF", AssetClass: account.AssetClassETF, ISIN: &isin, QuantityScale: 2,
	})
	if err != nil {
		t.Fatalf("create etf: %v", err)
	}
	return m41bEnv{
		store: store, accSvc: accSvc, ledSvc: ledSvc, cbSvc: cbSvc, mdSvc: mdSvc, eng: eng,
		flxDepot: flxDepot, flxCash: flxCash, flxCredit: flxCredit, cbCrypto: cbCrypto, cbCash: cbCash, etf: etf,
	}
}

// K01 / R1 & R1b: Historical FIFO cost basis, realized & unrealized PnL must strictly reflect asOfDate (never future sells).
func TestK01R1HistoricalFIFOAsOfAndRetroactiveCorrection(t *testing.T) {
	ctx := context.Background()

	t.Run("R1_future_sell_must_not_corrupt_earlier_asOf_valuation", func(t *testing.T) {
		env := setupM41bEnv(t)
		// 2025-01-01: deposit 3,600 EUR
		if _, _, err := env.ledSvc.PostEvent(ctx, ledger.PostEventInput{
			EventType: ledger.EventDeposit, TradeDate: "2025-01-01", PrimaryAccountID: env.flxCash.ID, SourceType: "MANUAL",
			Legs: []ledger.LegInput{{AccountID: env.flxCash.ID, LegRole: ledger.LegCash, Amount: "3600.00", Currency: "EUR"}},
		}, ""); err != nil {
			t.Fatalf("deposit: %v", err)
		}
		// 2025-01-02: buy 12 @ 80 = 960 EUR
		q12, p80 := "12", "80.00"
		if _, _, err := env.ledSvc.PostEvent(ctx, ledger.PostEventInput{
			EventType: ledger.EventBuy, TradeDate: "2025-01-02", PrimaryAccountID: env.flxDepot.ID, SourceType: "MANUAL",
			Legs: []ledger.LegInput{
				{AccountID: env.flxDepot.ID, InstrumentID: &env.etf.ID, LegRole: ledger.LegPosition, Quantity: &q12, UnitPrice: &p80, Amount: "960.00", Currency: "EUR"},
				{AccountID: env.flxCash.ID, LegRole: ledger.LegCash, Amount: "-960.00", Currency: "EUR"},
			},
		}, ""); err != nil {
			t.Fatalf("buy 12@80: %v", err)
		}
		// Flat daily price 90.00 across Jan-Mar
		for _, dt := range []string{"2025-01-02", "2025-01-31", "2025-02-01", "2025-03-02"} {
			if err := env.mdSvc.UpsertPriceQuotes(ctx, []marketdata.PriceQuoteInput{{
				InstrumentID: env.etf.ID, Venue: marketdata.VenueXetra, Source: "SYN", QuoteDate: dt, Currency: "EUR", Price: "90.00",
			}}); err != nil {
				t.Fatalf("quote %s: %v", dt, err)
			}
		}

		// Warm 2025-01-31 before the March sell
		if _, _, err := env.eng.EvaluatePositions(ctx, "all", "2025-01-31"); err != nil {
			t.Fatalf("warm 2025-01-31: %v", err)
		}

		// 2025-03-02: sell 5 @ 110 = 550 EUR (FIFO cost consumed = 5*80 = 400 -> realized +150; remaining 7*80 = 560)
		qNeg5, p110 := "-5", "110.00"
		sellEv, _, err := env.ledSvc.PostEvent(ctx, ledger.PostEventInput{
			EventType: ledger.EventSell, TradeDate: "2025-03-02", PrimaryAccountID: env.flxDepot.ID, SourceType: "MANUAL",
			Legs: []ledger.LegInput{
				{AccountID: env.flxDepot.ID, InstrumentID: &env.etf.ID, LegRole: ledger.LegPosition, Quantity: &qNeg5, UnitPrice: &p110, Amount: "550.00", Currency: "EUR"},
				{AccountID: env.flxCash.ID, LegRole: ledger.LegCash, Amount: "550.00", Currency: "EUR"},
			},
		}, "")
		if err != nil {
			t.Fatalf("sell 5@110: %v", err)
		}

		// First evaluation of 2025-02-01 AFTER the March sell MUST still see 12 shares, cost 960.00, realized 0.00, unrealized 120.00!
		posFeb, sumFeb, err := env.eng.EvaluatePositions(ctx, "all", "2025-02-01")
		if err != nil {
			t.Fatalf("eval 2025-02-01: %v", err)
		}
		if len(posFeb) != 1 {
			t.Fatalf("expected 1 position on 2025-02-01, got %d", len(posFeb))
		}
		if posFeb[0].Quantity != "12.00" || posFeb[0].CostBasisEUR != "960.00" || posFeb[0].RealizedPnLEUR != "0.00" || posFeb[0].UnrealizedPnLEUR == nil || *posFeb[0].UnrealizedPnLEUR != "120.00" {
			t.Errorf("K01 FAIL (R1): on 2025-02-01 got qty=%s cost=%s realized=%s unreal=%v (want 12.00 / 960.00 / 0.00 / 120.00)",
				posFeb[0].Quantity, posFeb[0].CostBasisEUR, posFeb[0].RealizedPnLEUR, posFeb[0].UnrealizedPnLEUR)
		}
		if sumFeb.CashEUR != "2640.00" || sumFeb.NetEUR != "3720.00" || sumFeb.RealizedPnLEUR != "0.00" || sumFeb.UnrealizedPnLEUR != "120.00" {
			t.Errorf("K01 FAIL (R1): summary 2025-02-01 got cash=%s net=%s realized=%s unreal=%s",
				sumFeb.CashEUR, sumFeb.NetEUR, sumFeb.RealizedPnLEUR, sumFeb.UnrealizedPnLEUR)
		}

		// Verify account-scoped costbasis.ListPositionsAsOf agrees identically (K01 both API branches)
		acctPosFeb, err := env.cbSvc.ListPositionsAsOf(ctx, env.flxDepot.ID, "2025-02-01")
		if err != nil || len(acctPosFeb) != 1 || acctPosFeb[0].CostBasisEUR != "960.00" || acctPosFeb[0].RealizedPnLEUR != "0.00" {
			t.Errorf("K01 FAIL (accountId branch): ListPositionsAsOf(2025-02-01) got %+v err=%v", acctPosFeb, err)
		}

		// Evaluation on 2025-03-02 MUST see 7 shares, cost 560.00, realized 150.00, unrealized 70.00
		posMar, sumMar, err := env.eng.EvaluatePositions(ctx, "all", "2025-03-02")
		if err != nil {
			t.Fatalf("eval 2025-03-02: %v", err)
		}
		if posMar[0].Quantity != "7.00" || posMar[0].CostBasisEUR != "560.00" || posMar[0].RealizedPnLEUR != "150.00" || posMar[0].UnrealizedPnLEUR == nil || *posMar[0].UnrealizedPnLEUR != "70.00" {
			t.Errorf("K01 FAIL (R1): on 2025-03-02 got qty=%s cost=%s realized=%s unreal=%v (want 7.00 / 560.00 / 150.00 / 70.00)",
				posMar[0].Quantity, posMar[0].CostBasisEUR, posMar[0].RealizedPnLEUR, posMar[0].UnrealizedPnLEUR)
		}
		if sumMar.RealizedPnLEUR != "150.00" || sumMar.UnrealizedPnLEUR != "70.00" {
			t.Errorf("K01 FAIL (R1): summary 2025-03-02 realized=%s unreal=%s", sumMar.RealizedPnLEUR, sumMar.UnrealizedPnLEUR)
		}

		// Reversing the March sell must restore 2025-03-02 to 12 / 960 / 0 / 120 and keep 2025-02-01 identical
		if _, _, err := env.ledSvc.ReverseAndReplace(ctx, sellEv.ID, ledger.RevisionInput{Reason: "cancel sell"}, ""); err != nil {
			t.Fatalf("reverse sell: %v", err)
		}
		posMarAfter, _, err := env.eng.EvaluatePositions(ctx, "all", "2025-03-02")
		if err != nil {
			t.Fatalf("eval 2025-03-02 after reversal: %v", err)
		}
		if posMarAfter[0].Quantity != "12.00" || posMarAfter[0].CostBasisEUR != "960.00" || posMarAfter[0].RealizedPnLEUR != "0.00" || *posMarAfter[0].UnrealizedPnLEUR != "120.00" {
			t.Errorf("K01 FAIL (R1 post-reversal): on 2025-03-02 got qty=%s cost=%s realized=%s unreal=%v",
				posMarAfter[0].Quantity, posMarAfter[0].CostBasisEUR, posMarAfter[0].RealizedPnLEUR, posMarAfter[0].UnrealizedPnLEUR)
		}
	})

	t.Run("R1b_retroactive_buy_replacement_updates_historical_and_post_sell_fifo", func(t *testing.T) {
		env := setupM41bEnv(t)
		_, _, _ = env.ledSvc.PostEvent(ctx, ledger.PostEventInput{
			EventType: ledger.EventDeposit, TradeDate: "2025-01-01", PrimaryAccountID: env.flxCash.ID, SourceType: "MANUAL",
			Legs: []ledger.LegInput{{AccountID: env.flxCash.ID, LegRole: ledger.LegCash, Amount: "1000.00", Currency: "EUR"}},
		}, "")
		q3, p100 := "3", "100.00"
		buy1, _, err := env.ledSvc.PostEvent(ctx, ledger.PostEventInput{
			EventType: ledger.EventBuy, TradeDate: "2025-01-01", PrimaryAccountID: env.flxDepot.ID, SourceType: "MANUAL",
			Legs: []ledger.LegInput{
				{AccountID: env.flxDepot.ID, InstrumentID: &env.etf.ID, LegRole: ledger.LegPosition, Quantity: &q3, UnitPrice: &p100, Amount: "300.00", Currency: "EUR"},
				{AccountID: env.flxCash.ID, LegRole: ledger.LegCash, Amount: "-300.00", Currency: "EUR"},
			},
		}, "")
		if err != nil {
			t.Fatalf("buy1: %v", err)
		}
		q5, p120 := "5", "120.00"
		if _, _, err := env.ledSvc.PostEvent(ctx, ledger.PostEventInput{
			EventType: ledger.EventBuy, TradeDate: "2025-01-02", PrimaryAccountID: env.flxDepot.ID, SourceType: "MANUAL",
			Legs: []ledger.LegInput{
				{AccountID: env.flxDepot.ID, InstrumentID: &env.etf.ID, LegRole: ledger.LegPosition, Quantity: &q5, UnitPrice: &p120, Amount: "600.00", Currency: "EUR"},
				{AccountID: env.flxCash.ID, LegRole: ledger.LegCash, Amount: "-600.00", Currency: "EUR"},
			},
		}, ""); err != nil {
			t.Fatalf("buy2: %v", err)
		}
		qNeg4, p150 := "-4", "150.00"
		if _, _, err := env.ledSvc.PostEvent(ctx, ledger.PostEventInput{
			EventType: ledger.EventSell, TradeDate: "2025-01-05", PrimaryAccountID: env.flxDepot.ID, SourceType: "MANUAL",
			Legs: []ledger.LegInput{
				{AccountID: env.flxDepot.ID, InstrumentID: &env.etf.ID, LegRole: ledger.LegPosition, Quantity: &qNeg4, UnitPrice: &p150, Amount: "600.00", Currency: "EUR"},
				{AccountID: env.flxCash.ID, LegRole: ledger.LegCash, Amount: "600.00", Currency: "EUR"},
			},
		}, ""); err != nil {
			t.Fatalf("sell4: %v", err)
		}
		for _, dt := range []string{"2025-01-03", "2025-01-06"} {
			_ = env.mdSvc.UpsertPriceQuotes(ctx, []marketdata.PriceQuoteInput{{
				InstrumentID: env.etf.ID, Venue: marketdata.VenueXetra, Source: "SYN", QuoteDate: dt, Currency: "EUR", Price: "140.00",
			}})
		}

		// Before replacement, on 2025-01-03: 8 shares, cost=900, realized=0, unreal=1120-900=220
		posBefore, _, err := env.eng.EvaluatePositions(ctx, "all", "2025-01-03")
		if err != nil {
			t.Fatal(err)
		}
		if posBefore[0].CostBasisEUR != "900.00" || posBefore[0].RealizedPnLEUR != "0.00" || posBefore[0].UnrealizedPnLEUR == nil || *posBefore[0].UnrealizedPnLEUR != "220.00" {
			t.Errorf("K01 FAIL (R1b before replace): 2025-01-03 got cost=%s real=%s unreal=%v (want 900.00 / 0.00 / 220.00)",
				posBefore[0].CostBasisEUR, posBefore[0].RealizedPnLEUR, posBefore[0].UnrealizedPnLEUR)
		}

		// Replace first buy 3@100 with 3@90 on 2025-01-01
		p90 := "90.00"
		if _, _, err := env.ledSvc.ReverseAndReplace(ctx, buy1.ID, ledger.RevisionInput{
			Reason: "fix buy1 price 100->90",
			Replacement: &ledger.PostEventInput{
				EventType: ledger.EventBuy, TradeDate: "2025-01-01", PrimaryAccountID: env.flxDepot.ID, SourceType: "MANUAL",
				Legs: []ledger.LegInput{
					{AccountID: env.flxDepot.ID, InstrumentID: &env.etf.ID, LegRole: ledger.LegPosition, Quantity: &q3, UnitPrice: &p90, Amount: "270.00", Currency: "EUR"},
					{AccountID: env.flxCash.ID, LegRole: ledger.LegCash, Amount: "-270.00", Currency: "EUR"},
				},
			},
		}, ""); err != nil {
			t.Fatalf("replace buy1: %v", err)
		}

		// After replacement, on 2025-01-03: 8 shares, cost=870.00, realized=0.00, unreal=1120-870=250.00
		posAfter3, _, err := env.eng.EvaluatePositions(ctx, "all", "2025-01-03")
		if err != nil {
			t.Fatal(err)
		}
		if posAfter3[0].CostBasisEUR != "870.00" || posAfter3[0].RealizedPnLEUR != "0.00" || posAfter3[0].UnrealizedPnLEUR == nil || *posAfter3[0].UnrealizedPnLEUR != "250.00" {
			t.Errorf("K01 FAIL (R1b after replace 01-03): got cost=%s real=%s unreal=%v (want 870.00 / 0.00 / 250.00)",
				posAfter3[0].CostBasisEUR, posAfter3[0].RealizedPnLEUR, posAfter3[0].UnrealizedPnLEUR)
		}

		// After replacement, on 2025-01-06: 4 shares, cost=480.00, realized=600-(270+120)=210.00
		posAfter6, _, err := env.eng.EvaluatePositions(ctx, "all", "2025-01-06")
		if err != nil {
			t.Fatal(err)
		}
		if posAfter6[0].CostBasisEUR != "480.00" || posAfter6[0].RealizedPnLEUR != "210.00" {
			t.Errorf("K01 FAIL (R1b after replace 01-06): got cost=%s real=%s (want 480.00 / 210.00)",
				posAfter6[0].CostBasisEUR, posAfter6[0].RealizedPnLEUR)
		}
	})
}

// K06 / R6: 150 daily quotes of 100 with deposit+buy+deposit MUST yield 0.00% TWR/IZF/DD across 119/120/121/150 days;
// hidden intramonth peak/trough MUST still yield exact +8.00% TWR and -25.00% MaxDD.
func TestK06R6FullDailyTWRAndSamplingInvariance(t *testing.T) {
	ctx := context.Background()

	t.Run("R6_flat_market_119_120_121_150_days_zero_return", func(t *testing.T) {
		env := setupM41bEnv(t)
		_, _, _ = env.ledSvc.PostEvent(ctx, ledger.PostEventInput{
			EventType: ledger.EventDeposit, TradeDate: "2025-01-01", PrimaryAccountID: env.flxCash.ID, SourceType: "MANUAL",
			Legs: []ledger.LegInput{{AccountID: env.flxCash.ID, LegRole: ledger.LegCash, Amount: "1000.00", Currency: "EUR"}},
		}, "")
		q5, p100 := "5", "100.00"
		_, _, _ = env.ledSvc.PostEvent(ctx, ledger.PostEventInput{
			EventType: ledger.EventBuy, TradeDate: "2025-01-02", PrimaryAccountID: env.flxDepot.ID, SourceType: "MANUAL",
			Legs: []ledger.LegInput{
				{AccountID: env.flxDepot.ID, InstrumentID: &env.etf.ID, LegRole: ledger.LegPosition, Quantity: &q5, UnitPrice: &p100, Amount: "500.00", Currency: "EUR"},
				{AccountID: env.flxCash.ID, LegRole: ledger.LegCash, Amount: "-500.00", Currency: "EUR"},
			},
		}, "")
		_, _, _ = env.ledSvc.PostEvent(ctx, ledger.PostEventInput{
			EventType: ledger.EventDeposit, TradeDate: "2025-01-03", PrimaryAccountID: env.flxCash.ID, SourceType: "MANUAL",
			Legs: []ledger.LegInput{{AccountID: env.flxCash.ID, LegRole: ledger.LegCash, Amount: "500.00", Currency: "EUR"}},
		}, "")
		// Internal transfer on day 50 -> must stay 0.00% consolidated!
		if _, err := env.ledSvc.PostTransfer(ctx, ledger.TransferInput{
			TradeDate: "2025-02-20", FromAccountID: env.flxCash.ID, ToAccountID: env.cbCash.ID, Amount: "200.00", Currency: "EUR",
		}); err != nil {
			t.Fatalf("internal transfer: %v", err)
		}

		start, _ := time.Parse("2006-01-02", "2025-01-01")
		quotes := make([]marketdata.PriceQuoteInput, 0, 150)
		for i := 0; i < 150; i++ {
			quotes = append(quotes, marketdata.PriceQuoteInput{
				InstrumentID: env.etf.ID, Venue: marketdata.VenueXetra, Source: "SYN",
				QuoteDate: start.AddDate(0, 0, i).Format("2006-01-02"), Currency: "EUR", Price: "100.00",
			})
		}
		if err := env.mdSvc.UpsertPriceQuotes(ctx, quotes); err != nil {
			t.Fatalf("quotes: %v", err)
		}

		for _, span := range []int{119, 120, 121, 150} {
			toDate := start.AddDate(0, 0, span-1).Format("2006-01-02")
			perf, err := env.eng.GetPerformance(ctx, "all", "2025-01-01", toDate)
			if err != nil {
				t.Fatalf("GetPerformance(%d days): %v", span, err)
			}
			if perf.Status != "COMPUTED" || perf.TWRPct == nil || *perf.TWRPct != "0.00" || perf.MaxDrawdownPct == nil || *perf.MaxDrawdownPct != "0.00" {
				t.Errorf("K06 FAIL (R6 %d days): status=%s twr=%v dd=%v (want COMPUTED, 0.00, 0.00)", span, perf.Status, perf.TWRPct, perf.MaxDrawdownPct)
			}
			if perf.IZFStatus != "COMPUTED" || perf.IZFPct == nil || *perf.IZFPct != "0.00" {
				t.Errorf("K06 FAIL (R6 %d days IZF): izfStatus=%s izf=%v (want COMPUTED, 0.00)", span, perf.IZFStatus, perf.IZFPct)
			}
		}
	})

	t.Run("R6_peak_and_trough_between_sampled_points_preserved", func(t *testing.T) {
		env := setupM41bEnv(t)
		_, _, _ = env.ledSvc.PostEvent(ctx, ledger.PostEventInput{
			EventType: ledger.EventDeposit, TradeDate: "2025-01-01", PrimaryAccountID: env.flxCash.ID, SourceType: "MANUAL",
			Legs: []ledger.LegInput{{AccountID: env.flxCash.ID, LegRole: ledger.LegCash, Amount: "1000.00", Currency: "EUR"}},
		}, "")
		q10, p100 := "10", "100.00"
		_, _, _ = env.ledSvc.PostEvent(ctx, ledger.PostEventInput{
			EventType: ledger.EventBuy, TradeDate: "2025-01-01", PrimaryAccountID: env.flxDepot.ID, SourceType: "MANUAL",
			Legs: []ledger.LegInput{
				{AccountID: env.flxDepot.ID, InstrumentID: &env.etf.ID, LegRole: ledger.LegPosition, Quantity: &q10, UnitPrice: &p100, Amount: "1000.00", Currency: "EUR"},
				{AccountID: env.flxCash.ID, LegRole: ledger.LegCash, Amount: "-1000.00", Currency: "EUR"},
			},
		}, "")
		// 150 days: 100 -> sharp 1-day peak 120 on day 37 -> sharp 1-day trough 90 on day 73 -> end 108
		start, _ := time.Parse("2006-01-02", "2025-01-01")
		quotes := make([]marketdata.PriceQuoteInput, 0, 150)
		for i := 0; i < 150; i++ {
			price := "100.00"
			switch {
			case i == 37:
				price = "120.00"
			case i == 73:
				price = "90.00"
			case i >= 149:
				price = "108.00"
			}
			quotes = append(quotes, marketdata.PriceQuoteInput{
				InstrumentID: env.etf.ID, Venue: marketdata.VenueXetra, Source: "SYN",
				QuoteDate: start.AddDate(0, 0, i).Format("2006-01-02"), Currency: "EUR", Price: price,
			})
		}
		_ = env.mdSvc.UpsertPriceQuotes(ctx, quotes)

		perf, err := env.eng.GetPerformance(ctx, "all", "2025-01-01", start.AddDate(0, 0, 149).Format("2006-01-02"))
		if err != nil {
			t.Fatal(err)
		}
		if perf.TWRPct == nil || *perf.TWRPct != "8.00" || perf.MaxDrawdownPct == nil || *perf.MaxDrawdownPct != "-25.00" {
			t.Errorf("K06 FAIL (peak/trough): got twr=%v dd=%v (want 8.00 / -25.00)", perf.TWRPct, perf.MaxDrawdownPct)
		}
	})
}

// K07 / R7: PARTIAL / MISSING / STALE valuations MUST NOT produce full-period TWR/IZF or carry peaks across GAPs.
func TestK07R7GapsPartialStaleAndDrawdownReset(t *testing.T) {
	ctx := context.Background()

	t.Run("R7_partial_valuation_must_not_emit_fake_minus_50pct_twr", func(t *testing.T) {
		env := setupM41bEnv(t)
		_, _, _ = env.ledSvc.PostEvent(ctx, ledger.PostEventInput{
			EventType: ledger.EventDeposit, TradeDate: "2025-01-01", PrimaryAccountID: env.flxCash.ID, SourceType: "MANUAL",
			Legs: []ledger.LegInput{{AccountID: env.flxCash.ID, LegRole: ledger.LegCash, Amount: "1000.00", Currency: "EUR"}},
		}, "")
		q5, p100 := "5", "100.00"
		_, _, _ = env.ledSvc.PostEvent(ctx, ledger.PostEventInput{
			EventType: ledger.EventBuy, TradeDate: "2025-01-02", PrimaryAccountID: env.flxDepot.ID, SourceType: "MANUAL",
			Legs: []ledger.LegInput{
				{AccountID: env.flxDepot.ID, InstrumentID: &env.etf.ID, LegRole: ledger.LegPosition, Quantity: &q5, UnitPrice: &p100, Amount: "500.00", Currency: "EUR"},
				{AccountID: env.flxCash.ID, LegRole: ledger.LegCash, Amount: "-500.00", Currency: "EUR"},
			},
		}, "")
		// NO quotes at all -> day 1 cash 1000, day 2 PARTIAL (500 cash + unquoted 5 ETF)
		perf, err := env.eng.GetPerformance(ctx, "all", "2025-01-01", "2025-01-02")
		if err != nil {
			t.Fatal(err)
		}
		if perf.Status == "COMPUTED" || perf.TWRPct != nil || perf.IZFPct != nil {
			t.Errorf("K07 FAIL (R7): PARTIAL portfolio emitted status=%s twr=%v izf=%v (must be PARTIAL_GAPS with nil TWR/IZF)",
				perf.Status, perf.TWRPct, perf.IZFPct)
		}
	})

	t.Run("R7_gap_resets_peak_and_suppresses_period_twr_and_dd", func(t *testing.T) {
		res, err := valuation.ComputeTWRAndDrawdown([]valuation.ValuationDayInput{
			{Date: "2025-01-01", NetValueEUR: dPtr("100.00")},
			{Date: "2025-01-02", NetValueEUR: nil},
			{Date: "2025-01-03", NetValueEUR: dPtr("90.00")},
		}, money.MustParse("100.00"))
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != "PARTIAL_GAPS" || res.TWRPct != nil || res.MaxDrawdownPct != nil {
			t.Errorf("K07 FAIL (R7 gap): expected PARTIAL_GAPS with nil TWR/MaxDD across gap, got status=%s twr=%v dd=%v",
				res.Status, res.TWRPct, res.MaxDrawdownPct)
		}
		// Day 3 starts a fresh post-gap segment so its drawdown must be 0.00, NOT -10.00 from pre-gap peak!
		if res.Series[2].DrawdownPct == nil || *res.Series[2].DrawdownPct != "0.00" {
			t.Errorf("K07 FAIL (R7 peak carry): post-gap day 3 drawdown=%v, want 0.00 (fresh segment)", res.Series[2].DrawdownPct)
		}
	})

	t.Run("K07_stale_quote_excluded_from_complete_performance_period", func(t *testing.T) {
		env := setupM41bEnv(t)
		_, _, _ = env.ledSvc.PostEvent(ctx, ledger.PostEventInput{
			EventType: ledger.EventDeposit, TradeDate: "2025-01-01", PrimaryAccountID: env.flxCash.ID, SourceType: "MANUAL",
			Legs: []ledger.LegInput{{AccountID: env.flxCash.ID, LegRole: ledger.LegCash, Amount: "1000.00", Currency: "EUR"}},
		}, "")
		q10, p100 := "10", "100.00"
		_, _, _ = env.ledSvc.PostEvent(ctx, ledger.PostEventInput{
			EventType: ledger.EventBuy, TradeDate: "2025-01-01", PrimaryAccountID: env.flxDepot.ID, SourceType: "MANUAL",
			Legs: []ledger.LegInput{
				{AccountID: env.flxDepot.ID, InstrumentID: &env.etf.ID, LegRole: ledger.LegPosition, Quantity: &q10, UnitPrice: &p100, Amount: "1000.00", Currency: "EUR"},
				{AccountID: env.flxCash.ID, LegRole: ledger.LegCash, Amount: "-1000.00", Currency: "EUR"},
			},
		}, "")
		// Only one quote on 2025-01-01 -> by 2025-01-10 (age 9d > 4d) quote is STALE -> must NOT compute full-period TWR!
		_ = env.mdSvc.UpsertPriceQuotes(ctx, []marketdata.PriceQuoteInput{{
			InstrumentID: env.etf.ID, Venue: marketdata.VenueXetra, Source: "SYN", QuoteDate: "2025-01-01", Currency: "EUR", Price: "100.00",
		}})
		perf, err := env.eng.GetPerformance(ctx, "all", "2025-01-01", "2025-01-10")
		if err != nil {
			t.Fatal(err)
		}
		if perf.Status != "PARTIAL_GAPS" || perf.TWRPct != nil || perf.IZFPct != nil {
			t.Errorf("K07 FAIL (stale): expected PARTIAL_GAPS with nil TWR/IZF, got status=%s twr=%v izf=%v", perf.Status, perf.TWRPct, perf.IZFPct)
		}
	})
}

// K10 / R8: XIRR must prove uniqueness, reject multiple/tangent/non-existent roots distinctly, support extreme rates & scaling, and match Astra's exact reference.
func TestK10R8ExactDecimalXIRRSolverAndUniqueness(t *testing.T) {
	// 1. Simple unique root: -100 / +110 over 365 days -> +10.00%
	r1, err := valuation.ComputeXIRR([]valuation.XIRRCashflow{
		{Date: "2025-01-01", AmountEUR: money.MustParse("-100.00")},
		{Date: "2026-01-01", AmountEUR: money.MustParse("110.00")},
	})
	if err != nil || r1.Status != "COMPUTED" || r1.IZFPct == nil || *r1.IZFPct != "10.00" {
		t.Errorf("K10 FAIL (10%%): got %+v err=%v", r1, err)
	}

	// 2. Multiple roots: -100 / +230 / -132 (roots 10% and 20%) -> MUST NOT return COMPUTED!
	rMulti, err := valuation.ComputeXIRR([]valuation.XIRRCashflow{
		{Date: "2025-01-01", AmountEUR: money.MustParse("-100.00")},
		{Date: "2026-01-01", AmountEUR: money.MustParse("230.00")},
		{Date: "2027-01-01", AmountEUR: money.MustParse("-132.00")},
	})
	if err != nil || rMulti.Status != "MULTIPLE_SOLUTIONS" || rMulti.IZFPct != nil {
		t.Errorf("K10 FAIL (R8 multiple roots 10%%/20%%): got status=%s izf=%v (want MULTIPLE_SOLUTIONS, nil)", rMulti.Status, rMulti.IZFPct)
	}

	// 3. Double tangent root: -100 / +220 / -121 (tangent at 10%) -> MUST NOT return COMPUTED!
	rTan, err := valuation.ComputeXIRR([]valuation.XIRRCashflow{
		{Date: "2025-01-01", AmountEUR: money.MustParse("-100.00")},
		{Date: "2026-01-01", AmountEUR: money.MustParse("220.00")},
		{Date: "2027-01-01", AmountEUR: money.MustParse("-121.00")},
	})
	if err != nil || rTan.Status == "COMPUTED" || rTan.IZFPct != nil {
		t.Errorf("K10 FAIL (R8 double tangent root): got status=%s izf=%v (must not be COMPUTED)", rTan.Status, rTan.IZFPct)
	}

	// 4. No real root: -100 / +50 / -100 -> NO_SOLUTION (distinct from NON_CONVERGENT!)
	rNone, err := valuation.ComputeXIRR([]valuation.XIRRCashflow{
		{Date: "2025-01-01", AmountEUR: money.MustParse("-100.00")},
		{Date: "2026-01-01", AmountEUR: money.MustParse("50.00")},
		{Date: "2027-01-01", AmountEUR: money.MustParse("-100.00")},
	})
	if err != nil || rNone.Status != "NO_SOLUTION" || rNone.IZFPct != nil {
		t.Errorf("K10 FAIL (R8 no real root): got status=%s izf=%v (want NO_SOLUTION, nil)", rNone.Status, rNone.IZFPct)
	}

	// 5. Extreme loss -99.90%: -100 / +0.1 over 365 days -> COMPUTED -99.90
	rExtremeLow, err := valuation.ComputeXIRR([]valuation.XIRRCashflow{
		{Date: "2025-01-01", AmountEUR: money.MustParse("-100.00")},
		{Date: "2026-01-01", AmountEUR: money.MustParse("0.10")},
	})
	if err != nil || rExtremeLow.Status != "COMPUTED" || rExtremeLow.IZFPct == nil || *rExtremeLow.IZFPct != "-99.90" {
		t.Errorf("K10 FAIL (R8 -99.90%%): got %+v err=%v", rExtremeLow, err)
	}

	// 6. Extreme gain +19900.00%: -100 / +20000 over 365 days -> COMPUTED 19900.00
	rExtremeHigh, err := valuation.ComputeXIRR([]valuation.XIRRCashflow{
		{Date: "2025-01-01", AmountEUR: money.MustParse("-100.00")},
		{Date: "2026-01-01", AmountEUR: money.MustParse("20000.00")},
	})
	if err != nil || rExtremeHigh.Status != "COMPUTED" || rExtremeHigh.IZFPct == nil || *rExtremeHigh.IZFPct != "19900.00" {
		t.Errorf("K10 FAIL (R8 +19900.00%%): got %+v err=%v", rExtremeHigh, err)
	}

	// 7. Astra exact reference vector: -10000 (day 0), -100000 (day 182), +100800 (day 365) -> -14.8055919521...% => "-14.81"
	for _, scale := range []string{"0.0001", "1", "10000"} {
		s := money.MustParse(scale)
		a1, _ := money.MustParse("-10000.00").Mul(s)
		a2, _ := money.MustParse("-100000.00").Mul(s)
		a3, _ := money.MustParse("100800.00").Mul(s)
		rRef, err := valuation.ComputeXIRR([]valuation.XIRRCashflow{
			{Date: "2025-01-01", AmountEUR: a1},
			{Date: "2025-07-02", AmountEUR: a2},
			{Date: "2026-01-01", AmountEUR: a3},
		})
		if err != nil || rRef.Status != "COMPUTED" || rRef.IZFPct == nil || *rRef.IZFPct != "-14.81" {
			t.Errorf("K10 FAIL (R8 Astra ref scale=%s): got %+v (want -14.81)", scale, rRef)
		}
	}
}

// K11 / R9: Concurrent commit while valuation is reading MUST NOT allow stale 100.00 snapshot to become valid!
func TestK11R9ConcurrentWriteSnapshotCacheInvalidation(t *testing.T) {
	ctx := context.Background()
	env := setupM41bEnv(t)

	// Day 1: Deposit 100 EUR
	if _, _, err := env.ledSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventDeposit, TradeDate: "2025-01-01", PrimaryAccountID: env.flxCash.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{{AccountID: env.flxCash.ID, LegRole: ledger.LegCash, Amount: "100.00", Currency: "EUR"}},
	}, ""); err != nil {
		t.Fatalf("deposit 100: %v", err)
	}

	// Reserve the single WriteDB connection BEFORE starting EvaluatePositions on day 2
	conn, err := env.store.WriteDB().Conn(ctx)
	if err != nil {
		t.Fatalf("reserve WriteDB conn: %v", err)
	}
	baseWait := env.store.WriteDB().Stats().WaitCount

	evalDone := make(chan error, 1)
	go func() {
		_, _, err := env.eng.EvaluatePositions(ctx, "all", "2025-01-02")
		evalDone <- err
	}()

	// Wait until EvaluatePositions has finished reading 100 and is blocked waiting to publish its snapshot
	deadline := time.Now().Add(3 * time.Second)
	for env.store.WriteDB().Stats().WaitCount == baseWait && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	// On the reserved writer connection, commit +60 EUR on day 2
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		_ = conn.Close()
		t.Fatalf("begin tx: %v", err)
	}
	if _, err := env.ledSvc.PostEventTx(ctx, tx, ledger.PostEventInput{
		EventType: ledger.EventDeposit, TradeDate: "2025-01-02", PrimaryAccountID: env.flxCash.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{{AccountID: env.flxCash.ID, LegRole: ledger.LegCash, Amount: "60.00", Currency: "EUR"}},
	}); err != nil {
		_ = tx.Rollback()
		_ = conn.Close()
		t.Fatalf("PostEventTx +60: %v", err)
	}
	if err := tx.Commit(); err != nil {
		_ = conn.Close()
		t.Fatalf("commit +60: %v", err)
	}
	_ = conn.Close()

	if err := <-evalDone; err != nil {
		t.Fatalf("racing EvaluatePositions err: %v", err)
	}

	// The next EvaluatePositions on day 2 MUST return 160.00 (NEVER cached stale 100.00!)
	_, sumNext, err := env.eng.EvaluatePositions(ctx, "all", "2025-01-02")
	if err != nil {
		t.Fatalf("next EvaluatePositions: %v", err)
	}
	if sumNext.NetEUR != "160.00" || sumNext.CashEUR != "160.00" {
		t.Fatalf("K11 FAIL (R9): next EvaluatePositions returned stale net=%s cash=%s (want 160.00)!", sumNext.NetEUR, sumNext.CashEUR)
	}

	// Verify NO valid snapshot with stale net_eur='100.00' exists
	var staleValid int
	_ = env.store.ReadDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM valuation_snapshots WHERE valid = 1 AND as_of_date = '2025-01-02' AND net_eur = '100.00'`).Scan(&staleValid)
	if staleValid != 0 {
		t.Fatalf("K11 FAIL (R9): found %d valid stale snapshot(s) with net_eur=100.00", staleValid)
	}

	// K11: Same total net worth (160.00) with changed composition (buy 1 ETF @ 60 -> assets=60, cash=100, net=160)
	// MUST advance ValuationRevision and refresh cached snapshot!
	revBefore := sumNext.ValuationRevision
	q1, p60 := "1", "60.00"
	_ = env.mdSvc.UpsertPriceQuotes(ctx, []marketdata.PriceQuoteInput{{
		InstrumentID: env.etf.ID, Venue: marketdata.VenueXetra, Source: "SYN", QuoteDate: "2025-01-02", Currency: "EUR", Price: "60.00",
	}})
	if _, _, err := env.ledSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventBuy, TradeDate: "2025-01-02", PrimaryAccountID: env.flxDepot.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: env.flxDepot.ID, InstrumentID: &env.etf.ID, LegRole: ledger.LegPosition, Quantity: &q1, UnitPrice: &p60, Amount: "60.00", Currency: "EUR"},
			{AccountID: env.flxCash.ID, LegRole: ledger.LegCash, Amount: "-60.00", Currency: "EUR"},
		},
	}, ""); err != nil {
		t.Fatalf("buy 1@60: %v", err)
	}
	_, sumComp, err := env.eng.EvaluatePositions(ctx, "all", "2025-01-02")
	if err != nil {
		t.Fatal(err)
	}
	if sumComp.NetEUR != "160.00" || sumComp.AssetsEUR != "60.00" || sumComp.CashEUR != "100.00" || sumComp.ValuationRevision == revBefore {
		t.Fatalf("K11 FAIL (same net worth changed composition): assets=%s cash=%s net=%s revBefore=%s revAfter=%s",
			sumComp.AssetsEUR, sumComp.CashEUR, sumComp.NetEUR, revBefore, sumComp.ValuationRevision)
	}
}

// K18 & K19 / R13: Foreign-currency cash without FX must NOT report COMPLETE; GBP/USD must NOT hijack EUR/USD;
// 31 low-priority quotes must not push out XETRA; overwriting same revision with different price must fail.
func TestK18K19R13ForeignCurrencyCashFXPairIsolationAnd31Sources(t *testing.T) {
	ctx := context.Background()
	env := setupM41bEnv(t)

	// Create a USD cash account and deposit +110 USD
	usdCash, err := env.accSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex USD Cash", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCash, Currency: "USD", CollateralEligible: false,
	})
	if err != nil {
		t.Fatalf("create usd cash: %v", err)
	}
	if _, _, err := env.ledSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventDeposit, TradeDate: "2025-02-01", PrimaryAccountID: usdCash.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{{AccountID: usdCash.ID, LegRole: ledger.LegCash, Amount: "110.00", Currency: "USD"}},
	}, ""); err != nil {
		t.Fatalf("deposit 110 USD: %v", err)
	}

	// 1. Without FX: MUST NOT be COMPLETE!
	_, sumNoFX, err := env.eng.EvaluatePositions(ctx, "all", "2025-02-01")
	if err != nil {
		t.Fatal(err)
	}
	if sumNoFX.Status == "COMPLETE" || sumNoFX.MissingCount == 0 {
		t.Errorf("K18 FAIL (R13): +110 USD without FX reported status=%s missing=%d (must be PARTIAL/MISSING with missing>=1)",
			sumNoFX.Status, sumNoFX.MissingCount)
	}

	// 2. Add EUR/USD 1.10 -> must convert +110 USD to exactly 100.00 EUR COMPLETE!
	if err := env.mdSvc.UpsertFXQuotes(ctx, []marketdata.FXQuoteInput{{
		BaseCurrency: "EUR", QuoteCurrency: "USD", Source: "ECB_FX", QuoteDate: "2025-02-01", Rate: "1.1000000000", Convention: "QUOTE_PER_EUR", Revision: 1,
	}}); err != nil {
		t.Fatalf("upsert EUR/USD: %v", err)
	}
	_, sumFX, err := env.eng.EvaluatePositions(ctx, "all", "2025-02-01")
	if err != nil {
		t.Fatal(err)
	}
	if sumFX.Status != "COMPLETE" || sumFX.CashEUR != "100.00" || sumFX.NetEUR != "100.00" {
		t.Errorf("K18 FAIL (R13): +110 USD @ 1.10 got status=%s cash=%s net=%s (want COMPLETE, 100.00, 100.00)",
			sumFX.Status, sumFX.CashEUR, sumFX.NetEUR)
	}

	// 3. Insert unrelated GBP/USD = 2.00 on 2025-02-02 directly into fx_quotes (or via API) -> MUST NOT hijack EUR/USD!
	if err := env.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO fx_quotes (id, base_currency, quote_currency, source, quote_date, observed_at, fetched_at, rate, convention, revision)
			VALUES ('gbp-usd-r13', 'GBP', 'USD', 'OTHER', '2025-02-02', '2025-02-02T16:00:00Z', '2025-02-02T16:00:00Z', '2.0000000000', 'QUOTE_PER_EUR', 1)
		`)
		return err
	}); err != nil {
		t.Fatalf("insert GBP/USD: %v", err)
	}
	_, sumDay2, err := env.eng.EvaluatePositions(ctx, "all", "2025-02-02")
	if err != nil {
		t.Fatal(err)
	}
	if sumDay2.CashEUR != "100.00" {
		t.Errorf("K19 FAIL (R13): GBP/USD rate 2.0 hijacked EUR/USD -> cash=%s (want 100.00)", sumDay2.CashEUR)
	}

	// 4. 31 low-priority sources on same day must NOT push out XETRA (old LIMIT 30 bug)
	var manyQuotes []marketdata.PriceQuoteInput
	for i := 1; i <= 31; i++ {
		manyQuotes = append(manyQuotes, marketdata.PriceQuoteInput{
			InstrumentID: env.etf.ID, Venue: "OTHER_EXCH", Source: fmt.Sprintf("FEED_%02d", i),
			QuoteDate: "2025-02-02", Currency: "EUR", Price: "99.00", Revision: 2,
		})
	}
	manyQuotes = append(manyQuotes, marketdata.PriceQuoteInput{
		InstrumentID: env.etf.ID, Venue: marketdata.VenueXetra, Source: "XETRA_OFFICIAL",
		QuoteDate: "2025-02-02", Currency: "EUR", Price: "123.45", Revision: 1,
	})
	if err := env.mdSvc.UpsertPriceQuotes(ctx, manyQuotes); err != nil {
		t.Fatalf("upsert 32 quotes: %v", err)
	}
	rq, err := env.mdSvc.ResolveEURPrice(ctx, env.etf.ID, "ETF", "2025-02-02")
	if err != nil {
		t.Fatal(err)
	}
	if rq.Venue != marketdata.VenueXetra || rq.PriceEUR == nil || !rq.PriceEUR.Equal(money.MustParse("123.45")) {
		t.Errorf("K19 FAIL (31 sources): expected XETRA 123.45 to win, got venue=%s price=%v", rq.Venue, rq.PriceEUR)
	}

	// 5. Same revision overwrite with a DIFFERENT price MUST be rejected!
	if err := env.mdSvc.UpsertPriceQuotes(ctx, []marketdata.PriceQuoteInput{{
		InstrumentID: env.etf.ID, Venue: marketdata.VenueXetra, Source: "XETRA_OFFICIAL",
		QuoteDate: "2025-02-02", Currency: "EUR", Price: "555.55", Revision: 1,
	}}); err == nil {
		t.Errorf("K19 FAIL: overwriting same quote revision=1 with different price 555.55 was silently allowed")
	}

	// 6. Future FX rate (2025-02-10) MUST NOT be used on 2025-02-02, AND FX-only day move (1.10 -> 1.00 on 2025-02-03)
	// must move USD cash portfolio from 100.00 EUR -> 110.00 EUR (+10.00% TWR)!
	if err := env.mdSvc.UpsertFXQuotes(ctx, []marketdata.FXQuoteInput{
		{BaseCurrency: "EUR", QuoteCurrency: "USD", Source: "ECB_FX", QuoteDate: "2025-02-03", Rate: "1.0000000000", Convention: "QUOTE_PER_EUR", Revision: 1},
		{BaseCurrency: "EUR", QuoteCurrency: "USD", Source: "ECB_FX", QuoteDate: "2025-02-10", Rate: "0.5000000000", Convention: "QUOTE_PER_EUR", Revision: 1},
	}); err != nil {
		t.Fatalf("upsert future FX: %v", err)
	}
	_, sumStillDay2, err := env.eng.EvaluatePositions(ctx, "all", "2025-02-02")
	if err != nil {
		t.Fatal(err)
	}
	if sumStillDay2.CashEUR != "100.00" {
		t.Errorf("K18/K19 FAIL: future FX rate leaked into 2025-02-02 -> cash=%s (want 100.00)", sumStillDay2.CashEUR)
	}
	perfFX, err := env.eng.GetPerformance(ctx, "all", "2025-02-01", "2025-02-03")
	if err != nil {
		t.Fatal(err)
	}
	if perfFX.Status != "COMPUTED" || perfFX.TWRPct == nil || *perfFX.TWRPct != "10.00" {
		t.Errorf("K18 FAIL (FX-only day): expected TWR=10.00 on 1.10->1.00 FX move, got status=%s twr=%v", perfFX.Status, perfFX.TWRPct)
	}
}

// K45 / R14: Per-position DividendsNetEUR must equal net dividend (100 - 25 - 2 = 73.00), matching summary & income!
func TestK45R14PerPositionNetDividendMatchesSummaryAndIncome(t *testing.T) {
	ctx := context.Background()
	env := setupM41bEnv(t)

	// Buy 10 shares first so position exists
	q10, p100 := "10", "100.00"
	_, _, _ = env.ledSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventBuy, TradeDate: "2025-01-01", PrimaryAccountID: env.flxDepot.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: env.flxDepot.ID, InstrumentID: &env.etf.ID, LegRole: ledger.LegPosition, Quantity: &q10, UnitPrice: &p100, Amount: "1000.00", Currency: "EUR"},
			{AccountID: env.flxCash.ID, LegRole: ledger.LegCash, Amount: "-1000.00", Currency: "EUR"},
		},
	}, "")
	_ = env.mdSvc.UpsertPriceQuotes(ctx, []marketdata.PriceQuoteInput{{
		InstrumentID: env.etf.ID, Venue: marketdata.VenueXetra, Source: "SYN", QuoteDate: "2025-01-10", Currency: "EUR", Price: "100.00",
	}})

	// Book dividend: 100 gross on depot, 25 tax on cash, 2 fee on cash, 73 cash on cash
	divEv, _, err := env.ledSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventDividend, TradeDate: "2025-01-10", PrimaryAccountID: env.flxDepot.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{AccountID: env.flxDepot.ID, InstrumentID: &env.etf.ID, LegRole: ledger.LegGrossIncome, Amount: "100.00", Currency: "EUR"},
			{AccountID: env.flxCash.ID, LegRole: ledger.LegTax, Amount: "25.00", Currency: "EUR"},
			{AccountID: env.flxCash.ID, LegRole: ledger.LegFee, Amount: "2.00", Currency: "EUR"},
			{AccountID: env.flxCash.ID, LegRole: ledger.LegCash, Amount: "73.00", Currency: "EUR"},
		},
	}, "")
	if err != nil {
		t.Fatalf("post dividend: %v", err)
	}

	pos, sum, err := env.eng.EvaluatePositions(ctx, "all", "2025-01-10")
	if err != nil {
		t.Fatal(err)
	}
	inc, err := env.eng.GetIncome(ctx, "all")
	if err != nil {
		t.Fatal(err)
	}
	if len(pos) != 1 || pos[0].DividendsNetEUR != "73.00" {
		t.Errorf("K45 FAIL (R14): position DividendsNetEUR=%s (want 73.00, NOT gross 100.00!)", pos[0].DividendsNetEUR)
	}
	if sum.DividendsNetEUR != "73.00" || len(inc.Years) != 1 || inc.Years[0].NetTotal != "73.00" {
		t.Errorf("K45 FAIL (R14): summary=%s income=%+v (want 73.00)", sum.DividendsNetEUR, inc.Years)
	}

	// Reversing the dividend must reset position, summary, and income back to 0.00
	if _, _, err := env.ledSvc.ReverseAndReplace(ctx, divEv.ID, ledger.RevisionInput{Reason: "cancel div"}, ""); err != nil {
		t.Fatalf("reverse dividend: %v", err)
	}
	posAfter, sumAfter, err := env.eng.EvaluatePositions(ctx, "all", "2025-01-10")
	if err != nil {
		t.Fatal(err)
	}
	if posAfter[0].DividendsNetEUR != "0.00" || sumAfter.DividendsNetEUR != "0.00" {
		t.Errorf("K45 FAIL (R14 reversal): pos=%s sum=%s (want 0.00)", posAfter[0].DividendsNetEUR, sumAfter.DividendsNetEUR)
	}
}

// Explicit precision verification: 4-decimal money scale MUST NOT restrict 12-decimal crypto quantities,
// 8-decimal unit/market prices, or 10-decimal FX rates.
func TestM41bPrecisionPreservedForCryptoQtyPricesAndFX(t *testing.T) {
	ctx := context.Background()
	env := setupM41bEnv(t)

	net, sym := "ETHEREUM", "MICRO"
	micro, err := env.accSvc.CreateInstrument(ctx, account.CreateInstrumentInput{
		Name: "Micro Token", AssetClass: account.AssetClassCrypto, CryptoNetwork: &net, CryptoAssetID: &sym, QuantityScale: 12,
	})
	if err != nil {
		t.Fatalf("create micro crypto: %v", err)
	}

	// 12-decimal quantity: 100000.123456789012, 8-decimal unit price: 0.00012345, exact amount = 12.3450
	qty12 := "100000.123456789012"
	price8 := "0.00012345"
	fx10 := "1.0876543219"
	origAmt := "13.4271" // 12.3450 * 1.0876543219 = 13.427092... -> 13.4271
	origCcy := "USD"
	fxConv := "QUOTE_PER_EUR"

	ev, _, err := env.ledSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventBuy, TradeDate: "2025-02-01", PrimaryAccountID: env.cbCrypto.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{
			{
				AccountID: env.cbCrypto.ID, InstrumentID: &micro.ID, LegRole: ledger.LegPosition,
				Quantity: &qty12, UnitPrice: &price8, Amount: "12.3450", Currency: "EUR",
				OriginalAmount: &origAmt, OriginalCurrency: &origCcy, FXRate: &fx10, FXConvention: &fxConv,
			},
			{AccountID: env.cbCash.ID, LegRole: ledger.LegCash, Amount: "-12.3450", Currency: "EUR"},
		},
	}, "")
	if err != nil {
		t.Fatalf("precision check FAIL: ledger rejected valid 12-dec qty / 8-dec price / 10-dec FX: %v", err)
	}
	if *ev.Legs[0].Quantity != qty12 || *ev.Legs[0].UnitPrice != price8 || *ev.Legs[0].FXRate != fx10 {
		t.Fatalf("precision check FAIL: ledger truncated qty=%v price=%v fx=%v", ev.Legs[0].Quantity, ev.Legs[0].UnitPrice, ev.Legs[0].FXRate)
	}

	// Store 8-decimal market price in USD + 10-decimal FX rate -> resolve EUR price with full 8-decimal precision!
	if err := env.mdSvc.UpsertFXQuotes(ctx, []marketdata.FXQuoteInput{{
		BaseCurrency: "EUR", QuoteCurrency: "USD", Source: "ECB_FX", QuoteDate: "2025-02-01", Rate: fx10, Convention: "QUOTE_PER_EUR", Revision: 1,
	}}); err != nil {
		t.Fatalf("upsert 10-dec FX: %v", err)
	}
	if err := env.mdSvc.UpsertPriceQuotes(ctx, []marketdata.PriceQuoteInput{{
		InstrumentID: micro.ID, Venue: marketdata.VenueCoinbaseSpot, Source: "SYN", QuoteDate: "2025-02-01", Currency: "USD", Price: "0.00021753", Revision: 1,
	}}); err != nil {
		t.Fatalf("upsert 8-dec price: %v", err)
	}

	rq, err := env.mdSvc.ResolveEURPrice(ctx, micro.ID, "CRYPTO", "2025-02-01")
	if err != nil {
		t.Fatal(err)
	}
	// Expected: 0.00021753 / 1.0876543219 = 0.0001999992... -> 0.00020000 (8 decimals, NOT truncated to 0.00!)
	if rq.PriceEUR == nil || !rq.PriceEUR.Equal(money.MustParse("0.00020000")) {
		t.Fatalf("precision check FAIL: 8-dec EUR price got %v, want 0.00020000", rq.PriceEUR)
	}
	if rq.FXRate == nil || rq.FXRate.CanonicalString() != fx10 {
		t.Fatalf("precision check FAIL: 10-dec FX rate got %v, want %s", rq.FXRate, fx10)
	}

	pos, _, err := env.eng.EvaluatePositions(ctx, "coinbase", "2025-02-01")
	if err != nil {
		t.Fatal(err)
	}
	if len(pos) != 1 || pos[0].Quantity != qty12 || pos[0].MarketValueEUR == nil || *pos[0].MarketValueEUR != "20.00" {
		t.Fatalf("precision check FAIL: valued position qty=%s mv=%v (want %s / 20.00)", pos[0].Quantity, pos[0].MarketValueEUR, qty12)
	}
	// PriceEUR display string MUST NOT silently collapse 0.00020000 to "0.00"!
	if pos[0].PriceEUR == nil || *pos[0].PriceEUR == "0.00" {
		t.Errorf("precision check FAIL: ValuedPosition.PriceEUR collapsed small 8-dec crypto price to %v", pos[0].PriceEUR)
	}
}
