package valuation_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"dev.openportfolio/app/internal/account"
	"dev.openportfolio/app/internal/costbasis"
	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/ledger"
	"dev.openportfolio/app/internal/marketdata"
	"dev.openportfolio/app/internal/valuation"
)

// TestBenchmark20kBookings10Years validates OpenPortfolio's target performance and WAL I/O budgets
// against a realistic 10-year, 20,000-booking multi-account synthetic portfolio (Flatex + Coinbase + FX).
func TestBenchmark20kBookings10Years(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping 20k/10y benchmark in -short mode")
	}

	ctx := context.Background()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "bench20k.sqlite")

	store, err := db.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer store.Close()

	accSvc := account.NewService(store)
	cbSvc := costbasis.NewService(store)
	ledgerSvc := ledger.NewService(store)
	mdSvc := marketdata.NewService(store)
	valSvc := valuation.NewEngine(store, accSvc, ledgerSvc, cbSvc, mdSvc)

	// 1. Setup accounts (Flatex Depot + Cash + Credit, Coinbase Crypto + Cash)
	flatexDepot, err := accSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Depot Bench", Provider: account.ProviderFlatex, AccountType: account.AccountTypeDepot,
		Currency: "EUR", CollateralEligible: true,
	})
	if err != nil {
		t.Fatalf("create flatex depot: %v", err)
	}
	flatexCash, err := accSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Cash Bench", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCash,
		Currency: "EUR", CollateralEligible: true,
	})
	if err != nil {
		t.Fatalf("create flatex cash: %v", err)
	}
	flatexCredit, err := accSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Credit Bench", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCreditFacility,
		Currency: "EUR", CollateralEligible: false,
	})
	if err != nil {
		t.Fatalf("create flatex credit: %v", err)
	}
	cbCrypto, err := accSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Coinbase Crypto Bench", Provider: account.ProviderCoinbase, AccountType: account.AccountTypeCrypto,
		Currency: "EUR", CollateralEligible: false,
	})
	if err != nil {
		t.Fatalf("create coinbase crypto: %v", err)
	}
	cbCash, err := accSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Coinbase Cash Bench", Provider: account.ProviderCoinbase, AccountType: account.AccountTypeCash,
		Currency: "EUR", CollateralEligible: false,
	})
	if err != nil {
		t.Fatalf("create coinbase cash: %v", err)
	}
	if _, err := accSvc.CreateCreditFacility(ctx, account.CreateCreditFacilityInput{
		Name:                 "Flatex Kreditrahmen Bench",
		CreditAccountID:      flatexCredit.ID,
		ContractCurrency:     "EUR",
		CreditLimit:          "50000.00",
		RuleVersion:          "BENCH_V1",
		CollateralAccountIDs: []string{flatexDepot.ID, flatexCash.ID},
	}); err != nil {
		t.Fatalf("create credit facility: %v", err)
	}

	// 2. Setup 10 synthetic instruments across ETF (XETRA/XSTU), Stock (EUR/USD), Crypto (Coinbase)
	type benchInst struct {
		id         string
		accountID  string
		cashID     string
		venue      string
		currency   string
		basePrice  float64
		drift      float64
		isCrypto   bool
		qtyPerBuy  string
		sellEveryN int
	}
	instDefs := []struct {
		name       string
		assetClass account.AssetClass
		currency   string
		isin       string
		cryptoNet  string
		cryptoID   string
		venue      string
		scale      int
		basePrice  float64
		drift      float64
		isCrypto   bool
	}{
		{"Bench Global ETF 1", account.AssetClassETF, "EUR", "XX00BENCH001", "", "", "XETRA", 4, 80.0, 0.00018, false},
		{"Bench Euro Div ETF 2", account.AssetClassETF, "EUR", "XX00BENCH002", "", "", "XSTU", 4, 45.0, 0.00011, false},
		{"Bench Small Cap ETF 3", account.AssetClassETF, "EUR", "XX00BENCH003", "", "", "XETRA", 4, 62.0, 0.00014, false},
		{"Bench US Tech Stock 4", account.AssetClassEquity, "USD", "XX00BENCH004", "", "", "NASDAQ", 4, 150.0, 0.00024, false},
		{"Bench US Health Stock 5", account.AssetClassEquity, "USD", "XX00BENCH005", "", "", "NYSE", 4, 110.0, 0.00015, false},
		{"Bench AT Industrial 6", account.AssetClassEquity, "EUR", "XX00BENCH006", "", "", "XETRA", 4, 38.0, 0.00010, false},
		{"Bench DE Auto 7", account.AssetClassEquity, "EUR", "XX00BENCH007", "", "", "XSTU", 4, 70.0, 0.00009, false},
		{"Bench Bond ETF 8", account.AssetClassETF, "EUR", "XX00BENCH008", "", "", "XETRA", 4, 98.0, 0.00004, false},
		{"Bench Bitcoin", account.AssetClassCrypto, "EUR", "", "BITCOIN", "BTC-BENCH", "COINBASE_SPOT", 8, 12000.0, 0.00045, true},
		{"Bench Ethereum", account.AssetClassCrypto, "EUR", "", "ETHEREUM", "ETH-BENCH", "COINBASE_SPOT", 8, 850.0, 0.00038, true},
	}

	instruments := make([]benchInst, 0, len(instDefs))
	for _, d := range instDefs {
		in := account.CreateInstrumentInput{
			Name: d.name, AssetClass: d.assetClass, QuantityScale: d.scale,
		}
		if d.isin != "" {
			v := d.isin
			in.ISIN = &v
		}
		if d.cryptoID != "" {
			n, c := d.cryptoNet, d.cryptoID
			in.CryptoNetwork = &n
			in.CryptoAssetID = &c
		}
		created, err := accSvc.CreateInstrument(ctx, in)
		if err != nil {
			t.Fatalf("create instrument %s: %v", d.name, err)
		}
		accID, cashID := flatexDepot.ID, flatexCash.ID
		qty := "2.0000"
		if d.isCrypto {
			accID, cashID = cbCrypto.ID, cbCash.ID
			qty = "0.01500000"
		}
		instruments = append(instruments, benchInst{
			id: created.ID, accountID: accID, cashID: cashID,
			venue: d.venue, currency: d.currency, basePrice: d.basePrice,
			drift: d.drift, isCrypto: d.isCrypto, qtyPerBuy: qty, sellEveryN: 7,
		})
	}

	// 3. Seed 10 years of daily quotes (2016-12-11 .. 2026-12-11) + EUR/USD FX + 20,000 ledger bookings
	startDate := time.Date(2016, 12, 11, 0, 0, 0, 0, time.UTC)
	endDate := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	totalDays := int(endDate.Sub(startDate).Hours()/24) + 1 // 3653 days

	const targetBookings = 20000
	tIngestStart := time.Now()

	err = store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		now := "2026-12-11T09:00:00Z"

		// Listings
		lStmt, err := tx.PrepareContext(ctx, `
			INSERT INTO instrument_listings (id, instrument_id, venue, currency, provider_symbol, priority, quote_kind, is_crypto_24_7, valid_from, created_at)
			VALUES (?, ?, ?, ?, ?, ?, 'RAW_CLOSE', ?, '2016-01-01', ?)
		`)
		if err != nil {
			return err
		}
		defer lStmt.Close()
		for i, inst := range instruments {
			is247 := 0
			if inst.isCrypto {
				is247 = 1
			}
			if _, err := lStmt.ExecContext(ctx, fmt.Sprintf("lst-%02d", i), inst.id, inst.venue, inst.currency, fmt.Sprintf("SYM%02d", i), 10, is247, now); err != nil {
				return err
			}
		}

		// 10 years of daily FX + Price Quotes (36,530 price quotes + 3,653 FX quotes)
		fxStmt, err := tx.PrepareContext(ctx, `
			INSERT INTO fx_quotes (id, base_currency, quote_currency, source, quote_date, observed_at, fetched_at, rate, convention, revision)
			VALUES (?, 'EUR', 'USD', 'ECB_FX', ?, ?, ?, ?, 'QUOTE_PER_EUR', 1)
		`)
		if err != nil {
			return err
		}
		defer fxStmt.Close()

		qStmt, err := tx.PrepareContext(ctx, `
			INSERT INTO price_quotes (id, instrument_id, venue, source, quote_date, observed_at, fetched_at, currency, price, quote_kind, revision)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'RAW_CLOSE', 1)
		`)
		if err != nil {
			return err
		}
		defer qStmt.Close()

		for d := 0; d < totalDays; d++ {
			dt := startDate.AddDate(0, 0, d)
			iso := dt.Format("2006-01-02")
			obs := iso + "T17:30:00Z"
			fxRate := 1.08 + 0.04*float64(d%180)/180.0
			if _, err := fxStmt.ExecContext(ctx, fmt.Sprintf("fx-%04d", d), iso, obs, now, fmt.Sprintf("%.6f", fxRate)); err != nil {
				return err
			}
			for i, inst := range instruments {
				price := inst.basePrice * (1.0 + inst.drift*float64(d) + 0.05*float64((d+i*17)%90)/90.0)
				src := "BENCH_FEED"
				if inst.isCrypto {
					src = "COINBASE_SPOT"
				}
				if _, err := qStmt.ExecContext(ctx, fmt.Sprintf("pq-%02d-%04d", i, d), inst.id, inst.venue, src, iso, obs, now, inst.currency, fmt.Sprintf("%.4f", price)); err != nil {
					return err
				}
			}
		}

		// 20,000 ledger events distributed evenly over 10 years
		evStmt, err := tx.PrepareContext(ctx, `
			INSERT INTO ledger_events (
				id, event_type, trade_date, booking_date, value_date, status, revision_number,
				correction_group_id, primary_account_id, source_type, external_reference,
				semantic_fingerprint, created_at
			) VALUES (?, ?, ?, ?, ?, 'POSTED', 1, ?, ?, 'BENCH_SEED', ?, ?, ?)
		`)
		if err != nil {
			return err
		}
		defer evStmt.Close()

		legStmt, err := tx.PrepareContext(ctx, `
			INSERT INTO ledger_legs (
				id, event_id, account_id, instrument_id, leg_role,
				quantity, unit_price, amount, currency, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'EUR', ?)
		`)
		if err != nil {
			return err
		}
		defer legStmt.Close()

		makeFP := func(k string) string {
			h := sha256.Sum256([]byte(k))
			return hex.EncodeToString(h[:])
		}

		eventCount := 0
		for _, dep := range []struct {
			id, acc, amt string
		}{
			{"ev-dep-flatex", flatexCash.ID, "5000000.00"},
			{"ev-dep-coinbase", cbCash.ID, "2000000.00"},
		} {
			evDate := startDate.Format("2006-01-02")
			if _, err := evStmt.ExecContext(ctx, dep.id, "DEPOSIT", evDate, evDate, evDate, dep.id, dep.acc, dep.id, makeFP(dep.id), now); err != nil {
				return err
			}
			if _, err := legStmt.ExecContext(ctx, dep.id+"-leg0", dep.id, dep.acc, nil, "CASH", nil, nil, dep.amt, now); err != nil {
				return err
			}
			eventCount++
		}

		// Credit draw of 15,000 EUR on Flatex credit account
		{
			evID := "ev-credit-draw"
			evDate := "2024-06-01"
			if _, err := evStmt.ExecContext(ctx, evID, "CREDIT_DRAW", evDate, evDate, evDate, evID, flatexCredit.ID, evID, makeFP(evID), now); err != nil {
				return err
			}
			if _, err := legStmt.ExecContext(ctx, evID+"-leg0", evID, flatexCredit.ID, nil, "CASH", nil, nil, "-15000.00", now); err != nil {
				return err
			}
			if _, err := legStmt.ExecContext(ctx, evID+"-leg1", evID, flatexCash.ID, nil, "CASH", nil, nil, "15000.00", now); err != nil {
				return err
			}
			eventCount++
		}

		// Remaining 19,997 events across 10 years
		for idx := 0; eventCount < targetBookings; idx++ {
			dayOffset := (idx * (totalDays - 1)) / targetBookings
			evDate := startDate.AddDate(0, 0, dayOffset).Format("2006-01-02")
			inst := instruments[idx%len(instruments)]
			evID := fmt.Sprintf("ev-%06d", idx)
			seq := idx / len(instruments)

			switch {
			case seq > 0 && seq%8 == 0 && !inst.isCrypto:
				if _, err := evStmt.ExecContext(ctx, evID, "DIVIDEND", evDate, evDate, evDate, evID, inst.accountID, evID, makeFP(evID), now); err != nil {
					return err
				}
				if _, err := legStmt.ExecContext(ctx, evID+"-g", evID, inst.accountID, inst.id, "GROSS_INCOME", nil, nil, "14.50", now); err != nil {
					return err
				}
				if _, err := legStmt.ExecContext(ctx, evID+"-t", evID, inst.cashID, inst.id, "TAX", nil, nil, "-3.99", now); err != nil {
					return err
				}
				if _, err := legStmt.ExecContext(ctx, evID+"-c", evID, inst.cashID, inst.id, "CASH", nil, nil, "10.51", now); err != nil {
					return err
				}
			case seq > 1 && seq%inst.sellEveryN == 0:
				qty := "-1.0000"
				gross := "85.00"
				cash := "83.50"
				if inst.isCrypto {
					qty = "-0.00500000"
					gross = "120.00"
					cash = "118.50"
				}
				if _, err := evStmt.ExecContext(ctx, evID, "SELL", evDate, evDate, evDate, evID, inst.accountID, evID, makeFP(evID), now); err != nil {
					return err
				}
				if _, err := legStmt.ExecContext(ctx, evID+"-p", evID, inst.accountID, inst.id, "POSITION", qty, "85.00", gross, now); err != nil {
					return err
				}
				if _, err := legStmt.ExecContext(ctx, evID+"-f", evID, inst.cashID, inst.id, "FEE", nil, nil, "-1.50", now); err != nil {
					return err
				}
				if _, err := legStmt.ExecContext(ctx, evID+"-c", evID, inst.cashID, inst.id, "CASH", nil, nil, cash, now); err != nil {
					return err
				}
			default:
				gross := "160.00"
				cash := "-161.50"
				if inst.isCrypto {
					gross = "240.00"
					cash = "-241.50"
				}
				if _, err := evStmt.ExecContext(ctx, evID, "BUY", evDate, evDate, evDate, evID, inst.accountID, evID, makeFP(evID), now); err != nil {
					return err
				}
				if _, err := legStmt.ExecContext(ctx, evID+"-p", evID, inst.accountID, inst.id, "POSITION", inst.qtyPerBuy, "80.00", gross, now); err != nil {
					return err
				}
				if _, err := legStmt.ExecContext(ctx, evID+"-f", evID, inst.cashID, inst.id, "FEE", nil, nil, "-1.50", now); err != nil {
					return err
				}
				if _, err := legStmt.ExecContext(ctx, evID+"-c", evID, inst.cashID, inst.id, "CASH", nil, nil, cash, now); err != nil {
					return err
				}
			}
			eventCount++
		}
		return nil
	})
	if err != nil {
		t.Fatalf("bulk seed 20k bookings: %v", err)
	}
	ingestDur := time.Since(tIngestStart)

	// 4. Rebuild FIFO lots for all 10 instruments (~2,000 events each) and measure!
	tFifoStart := time.Now()
	err = store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		for _, inst := range instruments {
			if err := costbasis.RebuildAccountInstrumentTx(ctx, tx, inst.accountID, inst.id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("rebuild FIFO for 20k bookings: %v", err)
	}
	fifoDur := time.Since(tFifoStart)

	// 5. WAL Checkpoint I/O evaluation
	walBefore := store.WALSizeBytes()
	didCheckpointLarge, err := store.CheckpointIfWALExceeds(ctx, db.DefaultWALThresholdBytes)
	if err != nil {
		t.Fatalf("checkpoint large WAL: %v", err)
	}
	walAfterLarge := store.WALSizeBytes()

	// Verify small write does NOT trigger unnecessary TRUNCATE checkpoint!
	err = mdSvc.UpsertFXQuotes(ctx, []marketdata.FXQuoteInput{{
		BaseCurrency: "EUR", QuoteCurrency: "USD", Source: "ECB_FX",
		QuoteDate: "2026-12-11", ObservedAt: "2026-12-11T17:30:00Z", Rate: "1.085000", Convention: "QUOTE_PER_EUR", Revision: 2,
	}})
	if err != nil {
		t.Fatalf("small write fx quote: %v", err)
	}
	walAfterSmallWrite := store.WALSizeBytes()
	didCheckpointSmall, err := store.CheckpointIfWALExceeds(ctx, db.DefaultWALThresholdBytes)
	if err != nil {
		t.Fatalf("checkpoint small WAL: %v", err)
	}
	if didCheckpointSmall {
		t.Fatalf("expected small write (WAL=%d B < 4 MiB) NOT to trigger TRUNCATE checkpoint", walAfterSmallWrite)
	}

	dbStat, err := os.Stat(dbPath)
	if err != nil {
		t.Fatalf("stat db: %v", err)
	}

	var evTotal, legTotal, quoteTotal int
	_ = store.ReadDB().QueryRowContext(ctx, "SELECT COUNT(*) FROM ledger_events").Scan(&evTotal)
	_ = store.ReadDB().QueryRowContext(ctx, "SELECT COUNT(*) FROM ledger_legs").Scan(&legTotal)
	_ = store.ReadDB().QueryRowContext(ctx, "SELECT COUNT(*) FROM price_quotes").Scan(&quoteTotal)
	if evTotal != targetBookings {
		t.Fatalf("expected %d events, got %d", targetBookings, evTotal)
	}

	// 6. Measure Cold & Repeated Latencies (p50 / p95)
	measure := func(name string, runs int, fn func() error) (cold, p50, p95 time.Duration) {
		t0 := time.Now()
		if err := fn(); err != nil {
			t.Fatalf("%s cold failed: %v", name, err)
		}
		cold = time.Since(t0)

		durs := make([]time.Duration, runs)
		for i := 0; i < runs; i++ {
			ts := time.Now()
			if err := fn(); err != nil {
				t.Fatalf("%s run %d failed: %v", name, i, err)
			}
			durs[i] = time.Since(ts)
		}
		sort.Slice(durs, func(i, j int) bool { return durs[i] < durs[j] })
		p50Idx := int(math.Ceil(0.50*float64(len(durs)))) - 1
		if p50Idx < 0 {
			p50Idx = 0
		}
		p95Idx := int(math.Ceil(0.95*float64(len(durs)))) - 1
		if p95Idx < 0 {
			p95Idx = 0
		}
		p50 = durs[p50Idx]
		p95 = durs[p95Idx]
		return cold, p50, p95
	}

	asOf := "2026-12-11"
	evalCold, evalP50, evalP95 := measure("EvaluatePositions(all)", 25, func() error {
		pos, sum, err := valSvc.EvaluatePositions(ctx, "all", asOf)
		if err != nil {
			return err
		}
		if sum.Status != "COMPLETE" || len(pos) != 10 {
			return fmt.Errorf("expected COMPLETE summary with 10 positions, got %s (%d)", sum.Status, len(pos))
		}
		return nil
	})
	allocCold, allocP50, allocP95 := measure("GetAllocation(all)", 20, func() error {
		_, err := valSvc.GetAllocation(ctx, "all", asOf)
		return err
	})
	perf1YCold, perf1YP50, perf1YP95 := measure("GetPerformance(all, 1Y)", 10, func() error {
		res, err := valSvc.GetPerformance(ctx, "all", "2025-12-11", asOf)
		if err != nil {
			return err
		}
		if len(res.Series) < 5 {
			return fmt.Errorf("expected 1Y series, got %d", len(res.Series))
		}
		return nil
	})
	perfMaxCold, perfMaxP50, perfMaxP95 := measure("GetPerformance(all, 10Y)", 5, func() error {
		res, err := valSvc.GetPerformance(ctx, "all", "2016-12-11", asOf)
		if err != nil {
			return err
		}
		if len(res.Series) < 10 {
			return fmt.Errorf("expected 10Y series, got %d", len(res.Series))
		}
		return nil
	})
	incCold, incP50, incP95 := measure("GetIncome(all)", 20, func() error {
		_, err := valSvc.GetIncome(ctx, "all")
		return err
	})
	credCold, credP50, credP95 := measure("GetCreditDetail(all)", 20, func() error {
		_, err := valSvc.GetCreditDetail(ctx, "all", asOf)
		return err
	})

	t.Logf("=== 20,000 BOOKINGS / 10-YEAR HISTORY BENCHMARK ===")
	t.Logf("Dataset:          %d ledger_events, %d ledger_legs, %d price_quotes, %d fx_quotes", evTotal, legTotal, quoteTotal, totalDays)
	t.Logf("DB Size:          %.2f MiB (bulk ingest: %v, full 10-instrument FIFO rebuild: %v)", float64(dbStat.Size())/(1024*1024), ingestDur.Round(time.Millisecond), fifoDur.Round(time.Millisecond))
	t.Logf("WAL I/O Check:    after 20k bulk=%d KiB -> CheckpointIfWALExceeds(4MiB) triggered=%v -> WAL=%d KiB; after small write WAL=%d KiB -> triggered=%v (zero unnecessary fsync)",
		walBefore/1024, didCheckpointLarge, walAfterLarge/1024, walAfterSmallWrite/1024, didCheckpointSmall)
	t.Logf("EvaluatePos+Sum:  cold=%v  p50=%v  p95=%v (budget p95 < 100ms)", evalCold.Round(time.Microsecond), evalP50.Round(time.Microsecond), evalP95.Round(time.Microsecond))
	t.Logf("GetAllocation:    cold=%v  p50=%v  p95=%v (budget p95 < 100ms)", allocCold.Round(time.Microsecond), allocP50.Round(time.Microsecond), allocP95.Round(time.Microsecond))
	t.Logf("GetPerf(1Y):      cold=%v  p50=%v  p95=%v", perf1YCold.Round(time.Microsecond), perf1YP50.Round(time.Microsecond), perf1YP95.Round(time.Microsecond))
	t.Logf("GetPerf(10Y):     cold=%v  p50=%v  p95=%v", perfMaxCold.Round(time.Microsecond), perfMaxP50.Round(time.Microsecond), perfMaxP95.Round(time.Microsecond))
	t.Logf("GetIncome:        cold=%v  p50=%v  p95=%v (budget p95 < 100ms)", incCold.Round(time.Microsecond), incP50.Round(time.Microsecond), incP95.Round(time.Microsecond))
	t.Logf("GetCreditDetail:  cold=%v  p50=%v  p95=%v (budget p95 < 100ms)", credCold.Round(time.Microsecond), credP50.Round(time.Microsecond), credP95.Round(time.Microsecond))

	if raceDetectorEnabled {
		t.Logf("NOTE: wall-clock latency assertions skipped under -race instrumentation (functional checks executed)")
		return
	}
	if evalP95 > 100*time.Millisecond {
		t.Errorf("EvaluatePositions p95 %v exceeded 100ms budget", evalP95)
	}
	if allocP95 > 100*time.Millisecond {
		t.Errorf("GetAllocation p95 %v exceeded 100ms budget", allocP95)
	}
	if incP95 > 100*time.Millisecond {
		t.Errorf("GetIncome p95 %v exceeded 100ms budget", incP95)
	}
	if credP95 > 100*time.Millisecond {
		t.Errorf("GetCreditDetail p95 %v exceeded 100ms budget", credP95)
	}
	if perf1YP95 > 100*time.Millisecond {
		t.Errorf("GetPerformance(1Y) warm p95 %v exceeded 100ms budget", perf1YP95)
	}
	if perfMaxP95 > 100*time.Millisecond {
		t.Errorf("GetPerformance(10Y) warm p95 %v exceeded 100ms budget", perfMaxP95)
	}
	if perfMaxCold > 1000*time.Millisecond {
		t.Errorf("GetPerformance(10Y) cold %v exceeded 1000ms budget", perfMaxCold)
	}
}
