package backup

import (
	"context"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"dev.openportfolio/app/internal/db"
)

func redInventoryNoLock(t *testing.T, dir string) dirByteInventory {
	t.Helper()
	full := captureDirByteInventory(t, dir)
	out := dirByteInventory{Hashes: make(map[string]string)}
	for _, e := range full.Entries {
		if e == "F:"+lockFilename {
			continue
		}
		out.Entries = append(out.Entries, e)
	}
	for k, v := range full.Hashes {
		if filepath.ToSlash(k) == lockFilename {
			continue
		}
		out.Hashes[k] = v
	}
	return out
}

func TestM43a3Red_M05_AliasFormsRejected(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	target := filepath.Join(tmp, "src")
	seedRichGeneration(t, target, "openportfolio.sqlite", "receipts", "config", "redm05", "2000.00", "2", "400.00", "0.00")
	dbPath := filepath.Join(target, "openportfolio.sqlite")
	layout, err := ResolveTargetLayout(dbPath, filepath.Join(target, "receipts"), filepath.Join(target, "config"))
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(tmp, "valid-bk")
	bundle := createTestBundleFromDir(t, target, root)
	bundleBefore := captureDirByteInventory(t, bundle)

	aliases := []string{}
	if runtime.GOOS == "windows" {
		aliases = append(aliases,
			`\\?\`+target,
			`\\.\`+target,
			"//?/"+filepath.ToSlash(target),
			`\\localhost\`+filepath.VolumeName(target)+`$`+strings.TrimPrefix(target, filepath.VolumeName(target)),
		)
	} else {
		aliases = append(aliases, "//?/"+strings.TrimPrefix(target, "/"))
	}
	for _, alias := range aliases {
		if _, _, err := ValidateBackupDirForLayout(layout, alias+string(os.PathSeparator)+"bk"); err == nil {
			t.Fatalf("M-05 RED: alias backup root accepted: %q", alias)
		}
		if _, err := ResolveTargetLayout(alias+string(os.PathSeparator)+"openportfolio.sqlite", filepath.Join(target, "receipts"), filepath.Join(target, "config")); err == nil {
			t.Fatalf("M-05 RED: alias target layout accepted: %q", alias)
		}
		aliasScratch := alias + string(os.PathSeparator) + "nested-scratch"
		// Alias of bundle/nested-scratch (not target/nested-scratch).
		_ = aliasScratch
	}
	bundleAlias := func(abs string) string {
		if runtime.GOOS == "windows" {
			return `\\?\` + abs
		}
		return "//?/" + strings.TrimPrefix(abs, "/")
	}
	if _, err := VerifyBackupWithOptions(ctx, bundle, VerifyOptions{ScratchDir: bundleAlias(filepath.Join(bundle, "nested-scratch"))}); err == nil {
		t.Fatalf("M-05 RED: alias scratch inside bundle accepted")
	}
	assertDirByteIdentical(t, "M-05 RED bundle untouched", bundleBefore, captureDirByteInventory(t, bundle))
}

func TestM43a3Red_M06_ReservedRootsPreserveBundles(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	source := filepath.Join(tmp, "bundle-src")
	seedRichGeneration(t, source, "openportfolio.sqlite", "receipts", "config", "redm06", "2000.00", "2", "400.00", "0.00")
	root := filepath.Join(tmp, "bkroot")
	baseBundle := createTestBundleFromDir(t, source, root)

	for _, rel := range []string{".verify-scratch-backups", ".restore-prep-backups", ".restore-stage-backups", ".verify-scratch-0123456789abcdef", ".restore-prep-0123456789abcdef0123456789abcdef", ".restore-stage-999"} {
		t.Run(rel, func(t *testing.T) {
			target := filepath.Join(tmp, "target-"+sanitizeTestName(rel))
			if err := os.MkdirAll(target, 0o750); err != nil {
				t.Fatal(err)
			}
			planted := filepath.Join(target, rel, "bundle")
			if err := copyDirPlainForTest(baseBundle, planted); err != nil {
				t.Fatal(err)
			}
			before := redInventoryNoLock(t, target)
			layout := TargetLayout{TargetDir: target, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"}
			if _, err := RecoverInterruptedRestoreWithLayout(ctx, layout, "", nil); err == nil {
				t.Fatalf("M-06 RED: recovery accepted/deleted reserved %s", rel)
			}
			assertDirByteIdentical(t, "M-06 RED target preserved after recovery", before, redInventoryNoLock(t, target))
			if strings.HasPrefix(rel, ".restore-stage-") {
				if _, err := InspectLegacyRestoreArtifacts(ctx, target, true); err == nil {
					t.Fatalf("M-06 RED: legacy cleanup accepted/deleted reserved %s", rel)
				}
				assertDirByteIdentical(t, "M-06 RED target preserved after legacy", before, redInventoryNoLock(t, target))
			}
		})
	}
}

func TestM43a3Red_L22_ConfigContainment(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	source := filepath.Join(tmp, "src")
	seedRichGeneration(t, source, "openportfolio.sqlite", "receipts", "config", "redl22", "1000.00", "1", "200.00", "0.00")
	store, err := db.Open(ctx, filepath.Join(source, "openportfolio.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := CreateBackup(ctx, store, Options{
		BackupRootDir: filepath.Join(source, "config", "sub"),
		ReceiptsDir:   filepath.Join(source, "receipts"),
		ConfigFiles:   []string{filepath.Join(source, "config", "settings.json")},
	}); err == nil {
		t.Fatalf("L-22 RED: backup inside config/sub accepted")
	}
}

func TestM43a3Red_B2New01_WalCrashHelper(t *testing.T) {
	if os.Getenv("M43A3_RED_WAL_HELPER") != "1" {
		return
	}
	dir := os.Getenv("M43A3_RED_WAL_DIR")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		os.Exit(4)
	}
	dbPath := filepath.Join(dir, "openportfolio.sqlite")
	conn, err := sql.Open("sqlite", dbPath)
	if err != nil {
		os.Exit(5)
	}
	conn.SetMaxOpenConns(1)
	if err := conn.Ping(); err != nil {
		os.Exit(6)
	}
	var mode string
	if err := conn.QueryRow(`PRAGMA journal_mode=WAL`).Scan(&mode); err != nil {
		os.Exit(7)
	}
	if _, err := conn.Exec(`PRAGMA wal_autocheckpoint=0`); err != nil {
		os.Exit(8)
	}
	if _, err := conn.Exec(`CREATE TABLE schema_migrations (
		version INTEGER PRIMARY KEY, name TEXT NOT NULL, checksum TEXT NOT NULL CHECK (length(checksum) = 64), applied_at TEXT NOT NULL
	) STRICT`); err != nil {
		os.Exit(9)
	}
	os.Exit(137)
}

func TestM43a3Red_B2New01_FreshWalCrashResume(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "wal-crash")
	cmd := exec.Command(os.Args[0], "-test.run=^TestM43a3Red_B2New01_WalCrashHelper$")
	cmd.Env = append(os.Environ(), "M43A3_RED_WAL_HELPER=1", "M43A3_RED_WAL_DIR="+dir)
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("helper exited 0 unexpectedly: %s", string(out))
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		info, err := os.Stat(filepath.Join(dir, "openportfolio.sqlite") + suffix)
		if err != nil || info.Size() == 0 {
			t.Fatalf("missing crash sidecar %s: %v", suffix, err)
		}
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	lock, err := AcquireDataDirLockExisting(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, startErr := PrepareDataDirForStartup(cctx, lock, StartupOptions{
		Layout: TargetLayout{TargetDir: dir, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
	})
	_ = lock.Release()
	if cctx.Err() != nil {
		t.Fatalf("B2-NEW-01 RED: startup hung")
	}
	if startErr != nil {
		t.Fatalf("B2-NEW-01 RED: fresh WAL crash bootstrap rejected: %v", startErr)
	}
	st, err := db.Open(cctx, filepath.Join(dir, "openportfolio.sqlite"))
	if err != nil {
		t.Fatalf("B2-NEW-01 RED: db.Open failed: %v", err)
	}
	defer st.Close()
	var count int
	if err := st.ReadDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count == 0 {
		t.Fatalf("B2-NEW-01 RED: migrations not applied")
	}
}
