package backup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"dev.openportfolio/app/internal/account"
	"dev.openportfolio/app/internal/costbasis"
	"dev.openportfolio/app/internal/credit"
	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/domain"
	"dev.openportfolio/app/internal/ledger"
	"dev.openportfolio/app/internal/marketdata"
	"dev.openportfolio/app/internal/money"
)

// financialDomainSnapshot captures the full financial and artifact state of a generation (T-37):
// exact sorted ledger events & legs, cash balances, FIFO positions & cost basis, credit facility risk/collateral,
// receipt & config SHA-256 inventories, and a canonical domain digest.
type financialDomainSnapshot struct {
	EventSignatures []string          `json:"eventSignatures"`
	InputRevision   int64             `json:"inputRevision"`
	CashBalances    map[string]string `json:"cashBalances"`
	Positions       []string          `json:"positions"`
	CreditMetrics   []string          `json:"creditMetrics"`
	Receipts        map[string]string `json:"receipts"`
	Configs         map[string]string `json:"configs"`
	DomainDigest    string            `json:"domainDigest"`
}

func captureFinancialDomainSnapshot(t *testing.T, targetDir, dbFile, receiptsDir, configDir string) financialDomainSnapshot {
	t.Helper()
	ctx := context.Background()
	dbPath := filepath.Join(targetDir, dbFile)
	store, err := db.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("captureFinancialDomainSnapshot open %s: %v", dbPath, err)
	}
	defer store.Close()

	// Verify SQLite integrity & foreign keys explicitly.
	var ic string
	if err := store.ReadDB().QueryRowContext(ctx, `PRAGMA integrity_check;`).Scan(&ic); err != nil || ic != "ok" {
		t.Fatalf("integrity_check failed: %q err=%v", ic, err)
	}
	fkRows, err := store.ReadDB().QueryContext(ctx, `PRAGMA foreign_key_check;`)
	if err != nil {
		t.Fatalf("foreign_key_check failed: %v", err)
	}
	if fkRows.Next() {
		fkRows.Close()
		t.Fatalf("foreign_key_check returned violations")
	}
	fkRows.Close()

	snap := financialDomainSnapshot{
		CashBalances: make(map[string]string),
		Receipts:     make(map[string]string),
		Configs:      make(map[string]string),
	}

	if err := store.ReadDB().QueryRowContext(ctx, `SELECT input_revision FROM domain_state WHERE id = 1`).Scan(&snap.InputRevision); err != nil {
		t.Fatalf("read input_revision: %v", err)
	}

	// Exact sorted ledger event + leg identities.
	rows, err := store.ReadDB().QueryContext(ctx, `
		SELECT e.id, e.event_type, e.status, e.primary_account_id, e.trade_date,
		       l.leg_role, l.account_id, COALESCE(l.instrument_id, ''), COALESCE(l.quantity, ''),
		       COALESCE(l.amount, ''), COALESCE(l.currency, '')
		FROM ledger_events e
		JOIN ledger_legs l ON l.event_id = e.id
		ORDER BY e.id ASC, l.id ASC
	`)
	if err != nil {
		t.Fatalf("query ledger_events/legs: %v", err)
	}
	for rows.Next() {
		var eid, et, st, paid, td, role, aid, iid, qty, amt, cur string
		if err := rows.Scan(&eid, &et, &st, &paid, &td, &role, &aid, &iid, &qty, &amt, &cur); err != nil {
			rows.Close()
			t.Fatalf("scan ledger_events/legs: %v", err)
		}
		snap.EventSignatures = append(snap.EventSignatures, fmt.Sprintf("%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s",
			eid, et, st, paid, td, role, aid, iid, qty, amt, cur))
		if st == "POSTED" && role == "CASH" && amt != "" {
			key := aid + ":" + cur
			prev := money.Zero()
			if s, ok := snap.CashBalances[key]; ok {
				prev, _ = money.Parse(s)
			}
			d, err := money.Parse(amt)
			if err != nil {
				rows.Close()
				t.Fatalf("parse cash amount %q: %v", amt, err)
			}
			sum, _ := prev.Add(d)
			s2, _ := sum.FormatAmount2()
			snap.CashBalances[key] = s2
		}
	}
	rows.Close()

	// Exact FIFO positions & cost basis via costbasis.Service.
	cbSvc := costbasis.NewService(store)
	posList, err := cbSvc.ListPositions(ctx, "")
	if err != nil {
		t.Fatalf("ListPositions: %v", err)
	}
	for _, p := range posList {
		snap.Positions = append(snap.Positions, fmt.Sprintf("%s|%s|qty=%s|cost=%s|avg=%s|realized=%s|lots=%d",
			p.AccountID, p.InstrumentID, p.Quantity, p.CostBasisEUR, p.AverageUnitCost, p.RealizedPnLEUR, p.OpenLotCount))
	}
	sort.Strings(snap.Positions)

	// Exact credit facility risk & collateral metrics via credit.Service (T-37).
	acctSvc := account.NewService(store)
	facRows, err := store.ReadDB().QueryContext(ctx, `SELECT id FROM credit_facilities ORDER BY id ASC`)
	if err != nil {
		t.Fatalf("query credit_facilities: %v", err)
	}
	var facIDs []string
	for facRows.Next() {
		var fid string
		if err := facRows.Scan(&fid); err != nil {
			facRows.Close()
			t.Fatal(err)
		}
		facIDs = append(facIDs, fid)
	}
	facRows.Close()
	credSvc := credit.NewService(store, acctSvc, marketdata.NewService(store))
	for _, fid := range facIDs {
		rep, err := credSvc.GetCreditRiskForFacility(ctx, fid, "")
		if err != nil {
			t.Fatalf("GetCreditRiskForFacility(%s): %v", fid, err)
		}
		cm := rep.CalculatedModel
		snap.CreditMetrics = append(snap.CreditMetrics, fmt.Sprintf("%s|drawn=%s|limit=%s|col=%s|avail=%s|util=%s|status=%s",
			fid, cm.BookedCreditBalanceEUR, cm.ContractCreditLimitEUR,
			cm.TotalCollateralValueEUR, cm.AvailableCreditEUR,
			cm.CreditUtilizationPct, cm.RiskStatus))
	}
	sort.Strings(snap.CreditMetrics)

	// Exact Receipts & Config SHA-256 inventories.
	snap.Receipts = snapshotRegularFilesSHA256(t, filepath.Join(targetDir, receiptsDir))
	snap.Configs = snapshotRegularFilesSHA256(t, filepath.Join(targetDir, configDir))

	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	snap.DomainDigest = domain.SHA256Hex(raw)
	return snap
}

func snapshotRegularFilesSHA256(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := make(map[string]string)
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		return out
	}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		out[filepath.ToSlash(rel)] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot dir %s: %v", dir, err)
	}
	return out
}

func assertFinancialDomainEqual(t *testing.T, label string, want, got financialDomainSnapshot) {
	t.Helper()
	if want.DomainDigest != got.DomainDigest {
		wantJSON, _ := json.MarshalIndent(want, "", "  ")
		gotJSON, _ := json.MarshalIndent(got, "", "  ")
		t.Fatalf("%s financial domain digest mismatch:\nWANT:\n%s\nGOT:\n%s", label, string(wantJSON), string(gotJSON))
	}
}

// dirByteInventory captures exact file list (including -shm!) and SHA-256 hashes of every regular file in dir.
type dirByteInventory struct {
	Entries []string
	Hashes  map[string]string
}

func captureDirByteInventory(t *testing.T, dir string) dirByteInventory {
	t.Helper()
	inv := dirByteInventory{Hashes: make(map[string]string)}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == dir {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		slash := filepath.ToSlash(rel)
		if d.IsDir() {
			inv.Entries = append(inv.Entries, "D:"+slash)
			return nil
		}
		inv.Entries = append(inv.Entries, "F:"+slash)
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		inv.Hashes[slash] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		t.Fatalf("captureDirByteInventory(%s): %v", dir, err)
	}
	sort.Strings(inv.Entries)
	return inv
}

func assertDirByteIdentical(t *testing.T, label string, before, after dirByteInventory) {
	t.Helper()
	if len(before.Entries) != len(after.Entries) {
		t.Fatalf("%s directory entry count changed: before=%v after=%v", label, before.Entries, after.Entries)
	}
	for i := range before.Entries {
		if before.Entries[i] != after.Entries[i] {
			t.Fatalf("%s directory entries mutated: before=%v after=%v", label, before.Entries, after.Entries)
		}
	}
	for k, v := range before.Hashes {
		if after.Hashes[k] != v {
			t.Fatalf("%s file %s hash mutated: before=%s after=%s", label, k, v, after.Hashes[k])
		}
	}
}

// seedRichGeneration creates a realistic synthetic portfolio generation (depot, cash, credit facility,
// positions, FIFO lot, import_document + original receipt file, config file) for T-37 verification.
func seedRichGeneration(t *testing.T, dataDir, dbFile, receiptsDir, configDir, tag string, depositAmount, buyQty, buyNet, creditDrawn string) (receiptRelPath, receiptHash string) {
	t.Helper()
	ctx := context.Background()
	if err := os.MkdirAll(filepath.Join(dataDir, receiptsDir), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dataDir, configDir), 0o750); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(dataDir, dbFile)
	store, err := db.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	acctSvc := account.NewService(store)
	depot, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Depot " + tag, Provider: account.ProviderFlatex, AccountType: account.AccountTypeDepot, Currency: "EUR", CollateralEligible: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	cash, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Cash " + tag, Provider: account.ProviderFlatex, AccountType: account.AccountTypeCash, Currency: "EUR",
	})
	if err != nil {
		t.Fatal(err)
	}
	credAcct, err := acctSvc.CreateAccount(ctx, account.CreateAccountInput{
		Name: "Flatex Kredit " + tag, Provider: account.ProviderFlatex, AccountType: account.AccountTypeCreditFacility, Currency: "EUR",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := acctSvc.CreateCreditFacility(ctx, account.CreateCreditFacilityInput{
		Name: "Kredit " + tag, CreditAccountID: credAcct.ID, ContractCurrency: "EUR", CreditLimit: "50000.00",
	}); err != nil {
		t.Fatal(err)
	}

	inst, err := acctSvc.CreateInstrument(ctx, account.CreateInstrumentInput{
		Name: "Synthetic MSCI World " + tag, AssetClass: account.AssetClassETF, ISIN: ptrStr("IE00B4L5Y983"), QuantityScale: 6,
	})
	if err != nil {
		t.Fatal(err)
	}
	instID := inst.ID

	ldgSvc := ledger.NewService(store)
	if _, _, err := ldgSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventDeposit, TradeDate: "2026-01-10", BookingDate: "2026-01-10",
		PrimaryAccountID: cash.ID, SourceType: "MANUAL", Notes: ptrStr("Deposit " + tag),
		Legs: []ledger.LegInput{{AccountID: cash.ID, LegRole: ledger.LegCash, Amount: depositAmount, Currency: "EUR"}},
	}, "dep-"+tag); err != nil {
		t.Fatal(err)
	}
	negBuyNet := "-" + buyNet
	if _, _, err := ldgSvc.PostEvent(ctx, ledger.PostEventInput{
		EventType: ledger.EventBuy, TradeDate: "2026-01-12", BookingDate: "2026-01-12",
		PrimaryAccountID: depot.ID, SourceType: "FLATEX_PDF", Notes: ptrStr("Buy " + tag),
		Legs: []ledger.LegInput{
			{AccountID: depot.ID, InstrumentID: ptrStr(instID), LegRole: ledger.LegPosition, Quantity: ptrStr(buyQty), Amount: buyNet, Currency: "EUR"},
			{AccountID: cash.ID, LegRole: ledger.LegCash, Amount: negBuyNet, Currency: "EUR"},
		},
	}, "buy-"+tag); err != nil {
		t.Fatal(err)
	}
	if creditDrawn != "" && creditDrawn != "0.00" {
		if _, _, err := ldgSvc.PostEvent(ctx, ledger.PostEventInput{
			EventType: ledger.EventCreditDraw, TradeDate: "2026-01-15", BookingDate: "2026-01-15",
			PrimaryAccountID: credAcct.ID, SourceType: "MANUAL", Notes: ptrStr("Credit draw " + tag),
			Legs: []ledger.LegInput{
				{AccountID: credAcct.ID, LegRole: ledger.LegCash, Amount: "-" + creditDrawn, Currency: "EUR"},
				{AccountID: cash.ID, LegRole: ledger.LegCash, Amount: creditDrawn, Currency: "EUR"},
			},
		}, "draw-"+tag); err != nil {
			t.Fatal(err)
		}
	}

	// Persist synthetic original receipt under by-hash/<aa>/<sha> and matching import_document.
	receiptBytes := []byte("%PDF-1.4\n% synthetic receipt " + tag + "\n")
	sum := sha256.Sum256(receiptBytes)
	receiptHash = hex.EncodeToString(sum[:])
	receiptRelPath = filepath.ToSlash(filepath.Join("by-hash", receiptHash[:2], receiptHash))
	absRec := filepath.Join(dataDir, receiptsDir, filepath.FromSlash(receiptRelPath))
	if err := os.MkdirAll(filepath.Dir(absRec), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(absRec, receiptBytes, 0o640); err != nil {
		t.Fatal(err)
	}

	if err := store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO import_batches (id, source_type, target_account_id, status, created_at, updated_at)
			VALUES (?, 'FLATEX_PDF', ?, 'COMMITTED', '2026-01-12T10:00:00Z', '2026-01-12T10:00:00Z')
		`, "batch-"+tag, depot.ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO import_documents (id, batch_id, filename, size_bytes, sha256_hash, parser_version, parse_status, created_at)
			VALUES (?, ?, ?, ?, ?, 'v1', 'PARSED', '2026-01-12T10:00:00Z')
		`, "doc-"+tag, "batch-"+tag, "flatex-"+tag+".pdf", len(receiptBytes), receiptHash)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Write non-secret synthetic config file inside <dataDir>/<configDir>.
	if err := os.WriteFile(filepath.Join(dataDir, configDir, "settings.json"),
		[]byte(fmt.Sprintf(`{"timezone":"Europe/Vienna","tag":%q}`+"\n", tag)), 0o640); err != nil {
		t.Fatal(err)
	}

	return receiptRelPath, receiptHash
}

// createTestBundleFromDir opens the DB in srcDir, creates a verified Manifest 2.1 backup bundle, and returns its directory.
func createTestBundleFromDir(t *testing.T, srcDir, backupRoot string) string {
	t.Helper()
	return createTestBundleFromDirOpts(t, srcDir, backupRoot, "openportfolio.sqlite", false)
}

func createTestBundleFromDirOpts(t *testing.T, srcDir, backupRoot, dbFile string, allowIncomplete bool) string {
	t.Helper()
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(srcDir, dbFile))
	if err != nil {
		t.Fatalf("createTestBundle open db: %v", err)
	}
	defer store.Close()

	var cfgFiles []string
	cfgDir := filepath.Join(srcDir, "config")
	if entries, err := os.ReadDir(cfgDir); err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				cfgFiles = append(cfgFiles, filepath.Join(cfgDir, e.Name()))
			}
		}
	}

	res, err := CreateBackup(ctx, store, Options{
		BackupRootDir:           backupRoot,
		ReceiptsDir:             filepath.Join(srcDir, "receipts"),
		ConfigFiles:             cfgFiles,
		AllowIncompleteReceipts: allowIncomplete,
	})
	if err != nil {
		t.Fatalf("CreateBackup(%s) failed: %v", srcDir, err)
	}
	return res.BackupDir
}
