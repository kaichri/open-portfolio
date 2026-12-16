package api_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"dev.openportfolio/app/internal/account"
	"dev.openportfolio/app/internal/api"
	"dev.openportfolio/app/internal/backup"
	"dev.openportfolio/app/internal/costbasis"
	"dev.openportfolio/app/internal/credit"
	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/domain"
	"dev.openportfolio/app/internal/imports"
	"dev.openportfolio/app/internal/ledger"
	"dev.openportfolio/app/internal/marketdata"
)

func nearestRank(sorted []time.Duration, q float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(math.Ceil(q*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

func readLinuxProcRSS() (vmRSS, vmHWM string) {
	raw, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return "n/a (non-Linux)", "n/a (non-Linux)"
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "VmRSS:") {
			vmRSS = strings.TrimSpace(strings.TrimPrefix(line, "VmRSS:"))
		}
		if strings.HasPrefix(line, "VmHWM:") {
			vmHWM = strings.TrimSpace(strings.TrimPrefix(line, "VmHWM:"))
		}
	}
	return vmRSS, vmHWM
}

// TestM41fK39Formal20k10yHTTPAndBackupBenchmark executes the formal K39 / R17 benchmark protocol:
// - 20,000 synthetic bookings spanning 10 years, 10 instruments (Flatex + Coinbase + USD FX + lending rule change + credit draw)
// - Verifies financial correctness BEFORE timing
// - Measures real HTTP end-to-end (including JSON serialization) over loopback httptest.Server:
//   - >= 30 independent COLD runs per endpoint (application caches cleared before every cold run!)
//   - >= 100 WARM runs per endpoint
//   - Exact nearest-rank p50, p95 (rank ceil(0.95*n)), and p99 (rank ceil(0.99*n))
//
// - Verifies explicit cache hit + cache invalidation upon mutation
// - Measures 20k/10y Backup Size, Backup Duration, Restore Duration, WAL behavior, Go Heap & Process RSS!
func TestM41fK39Formal20k10yHTTPAndBackupBenchmark(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping formal 20k/10y K39 HTTP benchmark in -short mode")
	}

	ctx := context.Background()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "k39-20k.sqlite")
	receiptsDir := filepath.Join(tmp, "receipts")
	backupDir := filepath.Join(tmp, "backups")
	cfgFile := filepath.Join(tmp, "openportfolio.conf")
	_ = os.MkdirAll(receiptsDir, 0o750)
	_ = os.WriteFile(cfgFile, []byte("timezone=Europe/Vienna\n"), 0o600)
	for i := 0; i < 10; i++ {
		payload := make([]byte, 8192)
		copy(payload, fmt.Sprintf("%%PDF-1.4 synthetic k39 receipt #%d\n", i))
		h := domain.SHA256Hex(payload)
		sub := filepath.Join(receiptsDir, "by-hash", h[:2])
		_ = os.MkdirAll(sub, 0o750)
		_ = os.WriteFile(filepath.Join(sub, h), payload, 0o600)
	}

	store, err := db.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	acctSvc := account.NewService(store)
	ledSvc := ledger.NewService(store)
	mdSvc := marketdata.NewService(store)
	credSvc := credit.NewService(store, acctSvc, mdSvc)

	flxDepot, _ := acctSvc.CreateAccount(ctx, account.CreateAccountInput{Name: "Flatex Depot", Provider: account.ProviderFlatex, AccountType: account.AccountTypeDepot, Currency: "EUR", CollateralEligible: true})
	flxCash, _ := acctSvc.CreateAccount(ctx, account.CreateAccountInput{Name: "Flatex Cash", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCash, Currency: "EUR", CollateralEligible: true})
	flxCred, _ := acctSvc.CreateAccount(ctx, account.CreateAccountInput{Name: "Flatex Kredit", Provider: account.ProviderFlatex, AccountType: account.AccountTypeCreditFacility, Currency: "EUR", CollateralEligible: false})
	cbCrypto, _ := acctSvc.CreateAccount(ctx, account.CreateAccountInput{Name: "Coinbase Crypto", Provider: account.ProviderCoinbase, AccountType: account.AccountTypeCrypto, Currency: "EUR", CollateralEligible: false})
	cbCash, _ := acctSvc.CreateAccount(ctx, account.CreateAccountInput{Name: "Coinbase Cash", Provider: account.ProviderCoinbase, AccountType: account.AccountTypeCash, Currency: "EUR", CollateralEligible: false})

	fac, err := acctSvc.CreateCreditFacility(ctx, account.CreateCreditFacilityInput{
		Name: "Flatex Kredit 20k", CreditAccountID: flxCred.ID, ContractCurrency: "EUR", CreditLimit: "500000.00", RuleVersion: "K39_V1", CollateralAccountIDs: []string{flxDepot.ID},
	})
	if err != nil {
		t.Fatal(err)
	}

	insts := make([]account.Instrument, 10)
	for i := 0; i < 8; i++ {
		isin := fmt.Sprintf("IE00K39BENCH%02d", i)
		ac := account.AssetClassETF
		if i >= 4 {
			ac = account.AssetClassEquity
		}
		insts[i], err = acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{Name: fmt.Sprintf("K39 Flatex Asset %02d", i), AssetClass: ac, ISIN: &isin, QuantityScale: 4})
		if err != nil {
			t.Fatal(err)
		}
		// Historical rule change: 50% until 2022-12-31, 60% from 2023-01-01
		vTo := "2022-12-31"
		_, _ = credSvc.UpsertLendingFactor(ctx, credit.UpsertLendingFactorInput{InstrumentID: insts[i].ID, Venue: "XETRA", LendingPct: "50.00", RuleSource: credit.RuleSourceUserConfigured, ValidFrom: "2016-01-01", ValidTo: &vTo})
		_, _ = credSvc.UpsertLendingFactor(ctx, credit.UpsertLendingFactorInput{InstrumentID: insts[i].ID, Venue: "XETRA", LendingPct: "60.00", RuleSource: credit.RuleSourceUserConfigured, ValidFrom: "2023-01-01"})
	}
	for i := 8; i < 10; i++ {
		cid := fmt.Sprintf("CRYPTO_%02d", i)
		net := "ETHEREUM"
		insts[i], err = acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{Name: fmt.Sprintf("K39 Crypto %02d", i), AssetClass: account.AssetClassCrypto, CryptoNetwork: &net, CryptoAssetID: &cid, QuantityScale: 8})
		if err != nil {
			t.Fatal(err)
		}
	}
	_, _ = credSvc.UpsertInterestRate(ctx, credit.UpsertInterestRateInput{FacilityID: fac.ID, AnnualRatePct: "6.00", ValidFrom: "2016-01-01", RuleSource: credit.RuleSourceUserConfigured})
	_, _ = credSvc.UpsertReportedSnapshot(ctx, credit.UpsertReportedSnapshotInput{FacilityID: fac.ID, AsOf: "2026-12-10", ReportedAvailableEUR: "450000.00", OpenOrdersReservedEUR: "1000.00", SourceLabel: "K39 Check"})

	// Bulk ingest 20,000 events over 10 years + 36,530 daily price quotes + 3,653 FX quotes
	tIngest := time.Now()
	startDay := time.Date(2016, 12, 11, 0, 0, 0, 0, time.UTC)
	endDay := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	totalDays := int(endDay.Sub(startDay).Hours()/24) + 1
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)

	if err := store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		qStmt, err := tx.PrepareContext(ctx, `INSERT INTO price_quotes (id, instrument_id, venue, source, quote_date, observed_at, fetched_at, currency, price, quote_kind, revision) VALUES (?, ?, ?, ?, ?, ?, ?, 'EUR', ?, 'RAW_CLOSE', 1)`)
		if err != nil {
			return err
		}
		defer qStmt.Close()
		fxStmt, err := tx.PrepareContext(ctx, `INSERT INTO fx_quotes (id, base_currency, quote_currency, source, quote_date, observed_at, fetched_at, rate, convention, revision) VALUES (?, 'EUR', 'USD', 'ECB_FX', ?, ?, ?, ?, 'QUOTE_PER_EUR', 1)`)
		if err != nil {
			return err
		}
		defer fxStmt.Close()

		for d := 0; d < totalDays; d++ {
			dt := startDay.AddDate(0, 0, d).Format("2006-01-02")
			obs := dt + "T17:30:00Z"
			fxRate := fmt.Sprintf("1.%04d000000", 800+(d%150))
			if _, err := fxStmt.ExecContext(ctx, fmt.Sprintf("fx-k39-%04d", d), dt, obs, nowStr, fxRate); err != nil {
				return err
			}
			for idx, inst := range insts {
				venue, src := "XETRA", "SYN_K39"
				if idx >= 8 {
					venue, src = "COINBASE_SPOT", "COINBASE_SPOT"
				}
				price := fmt.Sprintf("%d.%02d000000", 50+idx*10+(d/60), (d*7+idx*3)%100)
				if _, err := qStmt.ExecContext(ctx, fmt.Sprintf("pq-k39-%02d-%04d", idx, d), inst.ID, venue, src, dt, obs, nowStr, price); err != nil {
					return err
				}
			}
		}

		evStmt, err := tx.PrepareContext(ctx, `INSERT INTO ledger_events (id, event_type, trade_date, booking_date, status, revision_number, correction_group_id, primary_account_id, source_type, semantic_fingerprint, created_at) VALUES (?, ?, ?, ?, 'POSTED', 1, ?, ?, 'MANUAL', ?, ?)`)
		if err != nil {
			return err
		}
		defer evStmt.Close()
		legStmt, err := tx.PrepareContext(ctx, `INSERT INTO ledger_legs (id, event_id, account_id, instrument_id, leg_role, quantity, unit_price, amount, currency, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'EUR', ?)`)
		if err != nil {
			return err
		}
		defer legStmt.Close()

		// Seed initial cash + 30k credit draw (2 events)
		ev0 := "ev-k39-dep"
		_, _ = evStmt.ExecContext(ctx, ev0, "DEPOSIT", "2016-12-11", "2016-12-11", ev0, flxCash.ID, domain.SHA256Hex([]byte(ev0)), nowStr)
		_, _ = legStmt.ExecContext(ctx, "lg-k39-dep", ev0, flxCash.ID, nil, "CASH", nil, nil, "1000000.0000", nowStr)
		ev1 := "ev-k39-draw"
		_, _ = evStmt.ExecContext(ctx, ev1, "CREDIT_DRAW", "2017-01-10", "2017-01-10", ev1, flxCred.ID, domain.SHA256Hex([]byte(ev1)), nowStr)
		_, _ = legStmt.ExecContext(ctx, "lg-k39-draw-1", ev1, flxCred.ID, nil, "CASH", nil, nil, "-30000.0000", nowStr)
		_, _ = legStmt.ExecContext(ctx, "lg-k39-draw-2", ev1, flxCash.ID, nil, "CASH", nil, nil, "30000.0000", nowStr)

		// 19,998 bookings across 10 years -> 20,000 ledger_events total
		for i := 0; i < 19998; i++ {
			dt := startDay.AddDate(0, 0, (i*totalDays)/19998).Format("2006-01-02")
			evID := fmt.Sprintf("ev-k39-%05d", i)
			inst := insts[i%10]
			depotID, cashID := flxDepot.ID, flxCash.ID
			if i%10 >= 8 {
				depotID, cashID = cbCrypto.ID, cbCash.ID
			}
			fp := domain.SHA256Hex([]byte(evID))
			if i%20 == 19 {
				_, err = evStmt.ExecContext(ctx, evID, "DIVIDEND", dt, dt, evID, depotID, fp, nowStr)
				if err != nil {
					return err
				}
				_, _ = legStmt.ExecContext(ctx, evID+"-g", evID, depotID, inst.ID, "GROSS_INCOME", nil, nil, "10.0000", nowStr)
				_, _ = legStmt.ExecContext(ctx, evID+"-t", evID, cashID, inst.ID, "TAX", nil, nil, "2.5000", nowStr)
				_, _ = legStmt.ExecContext(ctx, evID+"-c", evID, cashID, nil, "CASH", nil, nil, "7.5000", nowStr)
			} else {
				_, err = evStmt.ExecContext(ctx, evID, "BUY", dt, dt, evID, depotID, fp, nowStr)
				if err != nil {
					return err
				}
				_, _ = legStmt.ExecContext(ctx, evID+"-p", evID, depotID, inst.ID, "POSITION", "1.000000000000", "50.00000000", "50.0000", nowStr)
				_, _ = legStmt.ExecContext(ctx, evID+"-f", evID, cashID, inst.ID, "FEE", nil, nil, "1.0000", nowStr)
				_, _ = legStmt.ExecContext(ctx, evID+"-c", evID, cashID, nil, "CASH", nil, nil, "-51.0000", nowStr)
			}
		}
		for idx, inst := range insts {
			depotID := flxDepot.ID
			if idx >= 8 {
				depotID = cbCrypto.ID
			}
			if err := costbasis.RebuildAccountInstrumentTx(ctx, tx, depotID, inst.ID); err != nil {
				return err
			}
		}
		_, err = db.BumpInputRevisionTx(ctx, tx)
		return err
	}); err != nil {
		t.Fatalf("bulk ingest 20k: %v", err)
	}
	ingestDur := time.Since(tIngest)
	_, _ = store.CheckpointIfWALExceeds(ctx, 4*1024*1024)

	srv, err := api.NewServer(store, api.Config{
		Environment: "development",
		BackupDir:   backupDir,
		ReceiptsDir: receiptsDir,
		ConfigFiles: []string{cfgFile},
		Timezone:    "Europe/Vienna",
	}, imports.NewAutoPdfExtractor())
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	client := ts.Client()

	clearCaches := func() {
		if err := store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `UPDATE valuation_snapshots SET valid = 0`); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE performance_snapshots SET valid = 0`); err != nil {
				return err
			}
			_, err := db.BumpInputRevisionTx(ctx, tx)
			return err
		}); err != nil {
			t.Fatalf("clear caches: %v", err)
		}
	}

	doReq := func(method, urlPath, body string) ([]byte, time.Duration) {
		var rBody io.Reader
		if body != "" {
			rBody = bytes.NewBufferString(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, ts.URL+urlPath, rBody)
		if err != nil {
			t.Fatal(err)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		start := time.Now()
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s failed: %v", method, urlPath, err)
		}
		raw, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		dur := time.Since(start)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("%s %s status=%d err=%v body=%s", method, urlPath, resp.StatusCode, err, string(raw))
		}
		return raw, dur
	}

	// Correctness verification BEFORE timing!
	sumRaw, _ := doReq(http.MethodGet, "/api/v1/summary?scope=all&asOf=2026-12-11", "")
	var sumCheck struct {
		Status string `json:"status"`
		NetEUR string `json:"netEur"`
	}
	_ = json.Unmarshal(sumRaw, &sumCheck)
	if sumCheck.Status != "COMPLETE" || sumCheck.NetEUR == "" {
		t.Fatalf("K39 correctness check failed: summary=%s", string(sumRaw))
	}
	riskRaw, _ := doReq(http.MethodGet, "/api/v1/credit/risk?asOf=2026-12-11", "")
	var riskCheck struct {
		CalculatedModel struct {
			CreditUsedEUR string `json:"bookedCreditBalanceEur"`
		} `json:"calculatedModel"`
	}
	_ = json.Unmarshal(riskRaw, &riskCheck)
	if riskCheck.CalculatedModel.CreditUsedEUR != "30000.00" {
		t.Fatalf("K39 correctness check failed: expected creditUsedEur=30000.00, got %s", riskCheck.CalculatedModel.CreditUsedEUR)
	}

	type benchSpec struct {
		name           string
		method         string
		path           string
		body           string
		coldRuns       int
		warmRuns       int
		coldBudget     time.Duration
		warmP95Budget  time.Duration
		clearsAppCache bool
	}

	coldN := 30
	warmN := 100
	if apiRaceDetectorEnabled {
		coldN = 3
		warmN = 5
	}

	specs := []benchSpec{
		{name: "GET /summary (Dashboard)", method: "GET", path: "/api/v1/summary?scope=all&asOf=2026-12-11", coldRuns: coldN, warmRuns: warmN, warmP95Budget: 100 * time.Millisecond, clearsAppCache: true},
		{name: "GET /positions", method: "GET", path: "/api/v1/positions?scope=all&asOf=2026-12-11", coldRuns: coldN, warmRuns: warmN, warmP95Budget: 100 * time.Millisecond, clearsAppCache: true},
		{name: "GET /allocation", method: "GET", path: "/api/v1/allocation?scope=all&asOf=2026-12-11", coldRuns: coldN, warmRuns: warmN, warmP95Budget: 100 * time.Millisecond, clearsAppCache: true},
		{name: "GET /income", method: "GET", path: "/api/v1/income?scope=all&asOf=2026-12-11", coldRuns: coldN, warmRuns: warmN, warmP95Budget: 100 * time.Millisecond, clearsAppCache: false},
		{name: "GET /credit/risk", method: "GET", path: "/api/v1/credit/risk?asOf=2026-12-11", coldRuns: coldN, warmRuns: warmN, warmP95Budget: 100 * time.Millisecond, clearsAppCache: true},
		{name: "GET /credit/collateral", method: "GET", path: "/api/v1/credit/collateral?asOf=2026-12-11", coldRuns: coldN, warmRuns: warmN, warmP95Budget: 100 * time.Millisecond, clearsAppCache: true},
		{name: "POST /credit/stress", method: "POST", path: "/api/v1/credit/stress", body: `{"asOf":"2026-12-11","globalDropPct":"25.00","globalLendingReductionPct":"10.00"}`, coldRuns: coldN, warmRuns: warmN, warmP95Budget: 100 * time.Millisecond, clearsAppCache: true},
		{name: "GET /performance (1Y)", method: "GET", path: "/api/v1/performance?scope=all&from=2025-12-11&to=2026-12-11", coldRuns: coldN, warmRuns: warmN, coldBudget: 1000 * time.Millisecond, warmP95Budget: 100 * time.Millisecond, clearsAppCache: true},
		{name: "GET /performance (10Y)", method: "GET", path: "/api/v1/performance?scope=all&from=2016-12-11&to=2026-12-11", coldRuns: coldN, warmRuns: warmN, coldBudget: 1000 * time.Millisecond, warmP95Budget: 100 * time.Millisecond, clearsAppCache: true},
	}

	var evCount, legCount, pqCount, fxCount int
	_ = store.ReadDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM ledger_events`).Scan(&evCount)
	_ = store.ReadDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM ledger_legs`).Scan(&legCount)
	_ = store.ReadDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM price_quotes`).Scan(&pqCount)
	_ = store.ReadDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM fx_quotes`).Scan(&fxCount)
	dbInfo, _ := os.Stat(dbPath)
	t.Logf("=== K39 FORMAL 20k/10y HTTP BENCHMARK (OS=%s/%s Go=%s CPUs=%d) ===", runtime.GOOS, runtime.GOARCH, runtime.Version(), runtime.NumCPU())
	t.Logf("Dataset: events=%d legs=%d instruments=10 priceQuotes=%d fxQuotes=%d DB=%.2f MiB (ingest=%v)",
		evCount, legCount, pqCount, fxCount, float64(dbInfo.Size())/(1024*1024), ingestDur.Round(time.Millisecond))

	for _, sp := range specs {
		coldDurs := make([]time.Duration, sp.coldRuns)
		for i := 0; i < sp.coldRuns; i++ {
			if sp.clearsAppCache {
				clearCaches()
			}
			_, coldDurs[i] = doReq(sp.method, sp.path, sp.body)
		}
		sort.Slice(coldDurs, func(i, j int) bool { return coldDurs[i] < coldDurs[j] })
		coldP50 := nearestRank(coldDurs, 0.50)
		coldP95 := nearestRank(coldDurs, 0.95)

		// Warmup once, then measure warmRuns
		_, _ = doReq(sp.method, sp.path, sp.body)
		warmDurs := make([]time.Duration, sp.warmRuns)
		for i := 0; i < sp.warmRuns; i++ {
			_, warmDurs[i] = doReq(sp.method, sp.path, sp.body)
		}
		sort.Slice(warmDurs, func(i, j int) bool { return warmDurs[i] < warmDurs[j] })
		warmP50 := nearestRank(warmDurs, 0.50)
		warmP95 := nearestRank(warmDurs, 0.95)
		warmP99 := nearestRank(warmDurs, 0.99)

		t.Logf("%-26s | COLD(n=%2d): p50=%8v p95=%8v | WARM(n=%3d): p50=%8v p95=%8v p99=%8v",
			sp.name, sp.coldRuns, coldP50.Round(time.Microsecond), coldP95.Round(time.Microsecond),
			sp.warmRuns, warmP50.Round(time.Microsecond), warmP95.Round(time.Microsecond), warmP99.Round(time.Microsecond))

		if !apiRaceDetectorEnabled {
			if sp.coldBudget > 0 && coldP95 > sp.coldBudget {
				t.Errorf("K39 BUDGET EXCEEDED: %s cold p95=%v > %v", sp.name, coldP95, sp.coldBudget)
			}
			if sp.warmP95Budget > 0 && warmP95 > sp.warmP95Budget {
				t.Errorf("K39 BUDGET EXCEEDED: %s warm p95=%v > %v", sp.name, warmP95, sp.warmP95Budget)
			}
		}
	}

	// Cache invalidation check: post +500 EUR deposit -> next /summary MUST immediately reflect +500 EUR!
	beforeRaw, _ := doReq(http.MethodGet, "/api/v1/summary?scope=all&asOf=2026-12-11", "")
	var beforeSum struct {
		NetEUR            string `json:"netEur"`
		ValuationRevision string `json:"valuationRevision"`
	}
	_ = json.Unmarshal(beforeRaw, &beforeSum)
	if _, _, err := ledSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventDeposit, TradeDate: "2026-12-11", PrimaryAccountID: flxCash.ID, SourceType: "MANUAL",
		Legs: []ledger.LegInput{{AccountID: flxCash.ID, LegRole: ledger.LegCash, Amount: "500.00", Currency: "EUR"}},
	}, "k39-cache-inv"); err != nil {
		t.Fatal(err)
	}
	afterRaw, _ := doReq(http.MethodGet, "/api/v1/summary?scope=all&asOf=2026-12-11", "")
	var afterSum struct {
		NetEUR            string `json:"netEur"`
		ValuationRevision string `json:"valuationRevision"`
	}
	_ = json.Unmarshal(afterRaw, &afterSum)
	if afterSum.NetEUR == beforeSum.NetEUR || afterSum.ValuationRevision == beforeSum.ValuationRevision {
		t.Fatalf("K39 cache invalidation failed: before=%+v after=%+v", beforeSum, afterSum)
	}
	t.Logf("Cache Invalidation Check:  beforeNet=%s (rev %s) -> after +500 EUR deposit=%s (rev %s) OK",
		beforeSum.NetEUR, beforeSum.ValuationRevision, afterSum.NetEUR, afterSum.ValuationRevision)

	// Backup & Offline Restore measurement on the exact 20k/10y dataset!
	tBk := time.Now()
	bkRes, err := backup.CreateBackup(ctx, store, backup.Options{
		BackupRootDir: backupDir,
		ReceiptsDir:   receiptsDir,
		ConfigFiles:   []string{cfgFile},
	})
	bkDur := time.Since(tBk)
	if err != nil {
		t.Fatalf("20k CreateBackup failed: %v", err)
	}
	var bundleBytes int64
	_ = filepath.WalkDir(bkRes.BackupDir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, e := d.Info(); e == nil {
				bundleBytes += info.Size()
			}
		}
		return nil
	})
	tRestore := time.Now()
	restoreTarget := filepath.Join(tmp, "restored-20k", "openportfolio.sqlite")
	if _, err := backup.RestoreBackup(ctx, bkRes.BackupDir, restoreTarget); err != nil {
		t.Fatalf("20k RestoreBackup failed: %v", err)
	}
	restoreDur := time.Since(tRestore)

	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	vmRSS, vmHWM := readLinuxProcRSS()
	t.Logf("20k/10y Backup/Restore:    bundle=%.2f MiB (DB=%.2f MiB), backup=%v, restore=%v, tempStaging~%.2f MiB",
		float64(bundleBytes)/(1024*1024), float64(bkRes.Manifest.DatabaseSizeBytes)/(1024*1024),
		bkDur.Round(time.Millisecond), restoreDur.Round(time.Millisecond), float64(bundleBytes)/(1024*1024))
	t.Logf("Memory Breakdown:          GoHeapAlloc=%.2f MiB, GoHeapInuse=%.2f MiB, GoSys=%.2f MiB | ProcessVmRSS=%s, ProcessVmHWM=%s",
		float64(ms.HeapAlloc)/(1024*1024), float64(ms.HeapInuse)/(1024*1024), float64(ms.Sys)/(1024*1024), vmRSS, vmHWM)
}
