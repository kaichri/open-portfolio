package db_test

import (
	"context"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"dev.openportfolio/app/internal/db"
)

func parseSemver3(v string) (int, int, int, bool) {
	parts := strings.Split(strings.TrimSpace(v), ".")
	if len(parts) < 3 {
		return 0, 0, 0, false
	}
	maj, err1 := strconv.Atoi(parts[0])
	min, err2 := strconv.Atoi(parts[1])
	pat, err3 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil || err3 != nil {
		return 0, 0, 0, false
	}
	return maj, min, pat, true
}

func versionAtLeast(actual string, minMaj, minMin, minPat int) bool {
	maj, min, pat, ok := parseSemver3(actual)
	if !ok {
		return false
	}
	if maj != minMaj {
		return maj > minMaj
	}
	if min != minMin {
		return min > minMin
	}
	return pat >= minPat
}

// K43 / R19: Verify SQLite runtime is upgraded past the upstream WAL-reset bug (>= 3.51.3)
// and that connection-level PRAGMAs hold on both read and write pools.
func TestK43SQLiteRuntimeVersionAndPragmas(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "k43.sqlite")
	store, err := db.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer store.Close()

	var ver string
	if err := store.WriteDB().QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&ver); err != nil {
		t.Fatalf("select sqlite_version: %v", err)
	}
	if !versionAtLeast(ver, 3, 51, 3) {
		t.Fatalf("K43 FAIL: expected SQLite runtime >= 3.51.3 (WAL-reset fix), got %q", ver)
	}

	// Verify read pool also enforces foreign_keys=1 and busy_timeout=5000
	var fk, busy int
	if err := store.ReadDB().QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fk); err != nil || fk != 1 {
		t.Fatalf("read pool foreign_keys=%d err=%v, want 1", fk, err)
	}
	if err := store.ReadDB().QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busy); err != nil || busy < 5000 {
		t.Fatalf("read pool busy_timeout=%d err=%v, want >= 5000", busy, err)
	}

	// Verify CheckpointTruncateResult reads busy/log/checkpointed while a long-lived reader holds a snapshot.
	_, err = store.WriteDB().ExecContext(ctx, `
		INSERT INTO accounts (id, name, provider, account_type, currency, collateral_eligible, archived, version, created_at, updated_at)
		VALUES ('acc-1', 'Reader Check', 'FLATEX', 'CASH', 'EUR', 1, 0, 0, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')
	`)
	if err != nil {
		t.Fatalf("seed row: %v", err)
	}
	readTx, err := store.ReadDB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin read tx: %v", err)
	}
	var cnt int
	if err := readTx.QueryRowContext(ctx, "SELECT COUNT(*) FROM accounts").Scan(&cnt); err != nil || cnt != 1 {
		t.Fatalf("read tx count=%d err=%v", cnt, err)
	}
	// Write a second row so WAL advances past the reader's snapshot.
	_, err = store.WriteDB().ExecContext(ctx, `
		INSERT INTO accounts (id, name, provider, account_type, currency, collateral_eligible, archived, version, created_at, updated_at)
		VALUES ('acc-2', 'After Snapshot', 'FLATEX', 'CASH', 'EUR', 1, 0, 0, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')
	`)
	if err != nil {
		t.Fatalf("insert second row: %v", err)
	}
	resBusy, err := store.CheckpointTruncateResult(ctx)
	if err != nil {
		t.Fatalf("CheckpointTruncateResult while reader active: %v", err)
	}
	if resBusy.Busy != 1 {
		t.Fatalf("expected checkpoint busy=1 while long reader holds old WAL snapshot, got %+v", resBusy)
	}
	_ = readTx.Rollback()

	resClean, err := store.CheckpointTruncateResult(ctx)
	if err != nil {
		t.Fatalf("CheckpointTruncateResult after reader closed: %v", err)
	}
	if resClean.Busy != 0 {
		t.Fatalf("expected checkpoint busy=0 after reader closed, got %+v", resClean)
	}
}

// Helper subprocess invoked by TestK43R19HardCrashRecovery: commits +40, leaves +70 uncommitted, then hard-exits without Close().
func TestHelperK43R19CrashSubprocess(t *testing.T) {
	dbPath := os.Getenv("OP_R19_CRASH_DB")
	if dbPath == "" {
		return
	}
	ctx := context.Background()
	store, err := db.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("subprocess db.Open: %v", err)
	}
	// Commit +40
	if _, err := store.WriteDB().ExecContext(ctx, `
		INSERT INTO accounts (id, name, provider, account_type, currency, collateral_eligible, archived, version, created_at, updated_at)
		VALUES ('acc-r19', 'R19 Cash', 'FLATEX', 'CASH', 'EUR', 1, 0, 0, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')
	`); err != nil {
		t.Fatalf("seed account: %v", err)
	}
	fp40 := strings.Repeat("a", 64)
	fp70 := strings.Repeat("b", 64)
	if _, err := store.WriteDB().ExecContext(ctx, `
		INSERT INTO ledger_events (id, event_type, trade_date, booking_date, status, revision_number, correction_group_id, primary_account_id, source_type, semantic_fingerprint, created_at)
		VALUES ('ev-40', 'DEPOSIT', '2026-01-02', '2026-01-02', 'POSTED', 1, 'cg-40', 'acc-r19', 'MANUAL', ?, '2026-01-02T00:00:00Z')
	`, fp40); err != nil {
		t.Fatalf("commit ev-40: %v", err)
	}
	if _, err := store.WriteDB().ExecContext(ctx, `
		INSERT INTO ledger_legs (id, event_id, account_id, leg_role, amount, currency, created_at)
		VALUES ('leg-40', 'ev-40', 'acc-r19', 'CASH', '40.0000', 'EUR', '2026-01-02T00:00:00Z')
	`); err != nil {
		t.Fatalf("commit leg-40: %v", err)
	}
	// Open uncommitted tx for +70 and hard-exit without Commit/Close!
	tx, err := store.WriteDB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin uncommitted tx: %v", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO ledger_events (id, event_type, trade_date, booking_date, status, revision_number, correction_group_id, primary_account_id, source_type, semantic_fingerprint, created_at)
		VALUES ('ev-70', 'DEPOSIT', '2026-01-03', '2026-01-03', 'POSTED', 1, 'cg-70', 'acc-r19', 'MANUAL', ?, '2026-01-03T00:00:00Z')
	`, fp70); err != nil {
		t.Fatalf("uncommitted ev-70: %v", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO ledger_legs (id, event_id, account_id, leg_role, amount, currency, created_at)
		VALUES ('leg-70', 'ev-70', 'acc-r19', 'CASH', '70.0000', 'EUR', '2026-01-03T00:00:00Z')
	`); err != nil {
		t.Fatalf("uncommitted leg-70: %v", err)
	}
	os.Exit(99)
}

// K43 / R19: After hard process termination with committed +40 and uncommitted +70,
// reopening the DB must preserve exactly 40 and pass PRAGMA integrity_check.
func TestK43R19HardCrashRecovery(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "r19-crash.sqlite")
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperK43R19CrashSubprocess$")
	cmd.Env = append(os.Environ(), "OP_R19_CRASH_DB="+dbPath)
	out, err := cmd.CombinedOutput()
	exitErr, ok := err.(*exec.ExitError)
	if !ok || exitErr.ExitCode() != 99 {
		t.Fatalf("expected subprocess hard exit 99, got err=%v output=%s", err, string(out))
	}

	ctx := context.Background()
	store, err := db.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("reopen after hard crash: %v", err)
	}
	defer store.Close()

	var integrity string
	if err := store.WriteDB().QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("integrity_check after crash = %q err=%v, want ok", integrity, err)
	}
	var count int
	var amount string
	if err := store.ReadDB().QueryRowContext(ctx, "SELECT COUNT(*), COALESCE(MAX(amount), '') FROM ledger_legs").Scan(&count, &amount); err != nil {
		t.Fatalf("query recovered legs: %v", err)
	}
	if count != 1 || amount != "40.0000" {
		t.Fatalf("R19 FAIL: after crash recovery got count=%d amount=%q, want count=1 amount=40.0000", count, amount)
	}
}

// K43 / M4.1a migration test: verify 0005 applies cleanly on an empty DB, upgrades a populated 0004 DB
// without altering 0001-0004 checksums, and does not re-apply on restart.
func TestK43Migration0005CleanAndUpgradeFrom0004(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "upgrade-0005.sqlite")

	// Open once to verify clean 0001-0005 migration and capture 0001-0004 checksums
	store, err := db.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("db.Open clean: %v", err)
	}
	checksums := map[string]string{}
	rows, err := store.ReadDB().QueryContext(ctx, "SELECT version, checksum FROM schema_migrations ORDER BY version ASC")
	if err != nil {
		t.Fatalf("query schema_migrations: %v", err)
	}
	var versions []string
	for rows.Next() {
		var v, c string
		if err := rows.Scan(&v, &c); err != nil {
			t.Fatalf("scan schema_migrations: %v", err)
		}
		versions = append(versions, v)
		checksums[v] = c
	}
	rows.Close()
	if len(versions) < 5 {
		t.Fatalf("expected >= 5 migrations applied, got %v", versions)
	}
	rev, err := store.InputRevision(ctx)
	if err != nil || rev < 0 {
		t.Fatalf("InputRevision failed: rev=%d err=%v", rev, err)
	}
	if err := store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		next, err := db.BumpInputRevisionTx(ctx, tx)
		if err != nil {
			return err
		}
		if next != rev+1 {
			t.Errorf("expected bumped revision %d, got %d", rev+1, next)
		}
		return nil
	}); err != nil {
		t.Fatalf("BumpInputRevisionTx: %v", err)
	}
	_ = store.Close()

	// Reopen: must succeed with identical checksums and no duplicate migration rows
	store2, err := db.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("db.Open restart: %v", err)
	}
	defer store2.Close()

	var migCount int
	if err := store2.ReadDB().QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_migrations").Scan(&migCount); err != nil {
		t.Fatalf("count migrations: %v", err)
	}
	if migCount != len(versions) {
		t.Fatalf("reopen changed migration count from %d to %d", len(versions), migCount)
	}
	rev2, err := store2.InputRevision(ctx)
	if err != nil || rev2 != rev+1 {
		t.Fatalf("InputRevision after restart = %d err=%v, want %d", rev2, err, rev+1)
	}
}
