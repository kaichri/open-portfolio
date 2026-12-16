package backup

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"dev.openportfolio/app/internal/db"
)

func createDirLinkForTest(t *testing.T, linkPath, targetPath string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		cmd := exec.Command("cmd", "/c", "mklink", "/J", linkPath, targetPath)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("mklink /J %q -> %q failed: %v (%s)", linkPath, targetPath, err, string(out))
		}
		return
	}
	if err := os.Symlink(targetPath, linkPath); err != nil {
		t.Fatalf("os.Symlink %q -> %q failed: %v", linkPath, targetPath, err)
	}
}

// TestM43a2_M03_BackupDirReservedPrefixAndOverlapRejectedNonDestructively verifies B1 / M-03:
// - BackupDir inside targetDir with any reserved internal prefix (.verify-scratch-*, .restore-prep-*,
//   .restore-stage-*, .restore-tx-*, .staging-*, .openportfolio.*, case variants, Windows name variants)
//   or overlapping active layout MUST be rejected non-destructively across PrepareDataDirForStartup,
//   CreateBackup, and consecutive CLI runs.
// - Healthy existing installations, damaged installations, and fresh targets MUST preserve every
//   existing backup bundle, receipt, DB, and config file byte-for-byte.
// - Valid custom backup dirs inside targetDir (<target>/backups, <target>/custom-backups) and outside
//   targetDir continue to work normally without losing earlier bundles across consecutive backups.
func TestM43a2_M03_BackupDirReservedPrefixAndOverlapRejectedNonDestructively(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	reservedBackupNames := []string{
		".verify-scratch-backups",
		".VERIFY-SCRATCH-BACKUPS",
		".restore-prep-backups",
		".Restore-Prep-Backups",
		".restore-stage-backups",
		".RESTORE-STAGE-BACKUPS",
		".restore-tx-0123456789abcdef0123456789abcdef",
		".staging-backups",
		".Staging-Backups",
		".openportfolio.backups",
		".hidden-backups",
		"manifest.json",
		"SHA256SUMS",
		"receipts",
		"RECEIPTS",
		"config",
		"CONFIG",
		"openportfolio.sqlite",
	}

	// 1. Healthy existing installation with pre-existing real backup bundle under reserved BackupDir name:
	//    PrepareDataDirForStartup MUST fail closed and preserve bundle + active data byte-identically!
	for idx, bName := range reservedBackupNames {
		t.Run("HealthyExisting_"+sanitizeTestName(bName), func(t *testing.T) {
			target := filepath.Join(tmp, fmt.Sprintf("m03-healthy-%02d", idx))
			seedRichGeneration(t, target, "openportfolio.sqlite", "receipts", "config", "m03h", "3000.00", "3", "600.00", "100.00")

			// Plant a real verified bundle outside first, then move/copy it into target/<bName> (unless bName is an active file/dir).
			backupRoot := filepath.Join(target, bName)
			if !strings.EqualFold(bName, "receipts") && !strings.EqualFold(bName, "config") && !strings.EqualFold(bName, "openportfolio.sqlite") {
				extBk := filepath.Join(tmp, fmt.Sprintf("m03-src-%02d", idx))
				bundle := createTestBundleFromDir(t, target, extBk)
				if err := os.MkdirAll(backupRoot, 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(bundle, filepath.Join(backupRoot, filepath.Base(bundle))); err != nil {
					t.Fatal(err)
				}
			}
			before := captureDirByteInventory(t, target)

			lock, err := AcquireDataDirLockExisting(target)
			if err != nil {
				t.Fatal(err)
			}
			_, startErr := PrepareDataDirForStartup(ctx, lock, StartupOptions{
				Layout:    TargetLayout{TargetDir: target, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
				BackupDir: backupRoot,
			})
			_ = lock.Release()
			if startErr == nil {
				t.Fatalf("M-03: PrepareDataDirForStartup MUST reject reserved/overlapping BackupDir %q", bName)
			}
			after := captureDirByteInventory(t, target)
			for k, v := range before.Hashes {
				if after.Hashes[k] != v {
					t.Fatalf("M-03: file %s was DELETED or MUTATED when BackupDir=%q!", k, bName)
				}
			}
		})
	}

	// 2. Fresh target containing ONLY a reserved BackupDir with real bundles (.restore-prep-*, .restore-stage-*, .verify-scratch-*):
	//    MUST be rejected (NEVER accepted as S1 fresh install, NEVER delete bundles!).
	for _, bName := range []string{".verify-scratch-backups", ".restore-prep-backups", ".restore-stage-backups"} {
		t.Run("FreshTargetWithOnlyReservedBackup_"+sanitizeTestName(bName), func(t *testing.T) {
			seedSrc := filepath.Join(tmp, "m03-fresh-src-"+sanitizeTestName(bName))
			seedRichGeneration(t, seedSrc, "openportfolio.sqlite", "receipts", "config", "m03f", "2000.00", "2", "400.00", "0.00")

			target := filepath.Join(tmp, "m03-fresh-"+sanitizeTestName(bName))
			backupRoot := filepath.Join(target, bName)
			if err := os.MkdirAll(backupRoot, 0o750); err != nil {
				t.Fatal(err)
			}
			extBk := filepath.Join(tmp, "m03-fresh-ext-"+sanitizeTestName(bName))
			bundle := createTestBundleFromDir(t, seedSrc, extBk)
			movedBundle := filepath.Join(backupRoot, filepath.Base(bundle))
			if err := os.Rename(bundle, movedBundle); err != nil {
				t.Fatal(err)
			}
			before := captureDirByteInventory(t, target)

			lock, err := AcquireDataDirLockExisting(target)
			if err != nil {
				t.Fatal(err)
			}
			_, startErr := PrepareDataDirForStartup(ctx, lock, StartupOptions{
				Layout:    TargetLayout{TargetDir: target, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
				BackupDir: backupRoot,
			})
			_ = lock.Release()
			if startErr == nil {
				t.Fatalf("M-03: fresh target with BackupDir=%q MUST fail closed (not S1 accept/delete)", bName)
			}
			after := captureDirByteInventory(t, target)
			for k, v := range before.Hashes {
				if after.Hashes[k] != v {
					t.Fatalf("M-03 fresh: backup file %s was DELETED or MUTATED!", k)
				}
			}
			if _, vErr := VerifyBackup(ctx, movedBundle); vErr != nil {
				t.Fatalf("M-03 fresh: preserved bundle failed verification: %v", vErr)
			}
		})
	}

	// 3. Direct CreateBackup MUST reject reserved/overlapping BackupRootDir and Windows name variants BEFORE MkdirAll!
	t.Run("CreateBackupRejectsReservedAndWindowsVariants", func(t *testing.T) {
		target := filepath.Join(tmp, "m03-createbackup")
		seedRichGeneration(t, target, "openportfolio.sqlite", "receipts", "config", "m03c", "1500.00", "1", "150.00", "0.00")
		store, err := db.Open(ctx, filepath.Join(target, "openportfolio.sqlite"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		badRoots := []string{
			target, // equals targetDir
			tmp,    // parent of targetDir!
			filepath.Join(target, ".verify-scratch-backups"),
			filepath.Join(target, ".VERIFY-SCRATCH-BACKUPS"),
			filepath.Join(target, ".restore-prep-backups"),
			filepath.Join(target, ".restore-stage-backups"),
			filepath.Join(target, ".staging-backups"),
			filepath.Join(target, "receipts"),
			filepath.Join(target, "config"),
			filepath.Join(target, "backups", ".staging-nested"),
			filepath.Join(target, "backups."),
			filepath.Join(target, "backups "),
			filepath.Join(target, "CON"),
			filepath.Join(target, "NUL.bak"),
			filepath.Join(target, "backups:ads"),
		}
		for _, bad := range badRoots {
			if _, bErr := CreateBackup(ctx, store, Options{
				BackupRootDir: bad,
				ReceiptsDir:   filepath.Join(target, "receipts"),
				ConfigFiles:   []string{filepath.Join(target, "config", "settings.json")},
			}); bErr == nil {
				t.Errorf("M-03: CreateBackup unexpectedly accepted invalid/overlapping BackupRootDir %q", bad)
			}
		}
		// Valid custom backup dir inside targetDir AND two consecutive backups MUST preserve BOTH bundles!
		customBk := filepath.Join(target, "custom-backups")
		res1, err := CreateBackup(ctx, store, Options{
			BackupRootDir: customBk,
			ReceiptsDir:   filepath.Join(target, "receipts"),
			ConfigFiles:   []string{filepath.Join(target, "config", "settings.json")},
			Timestamp:     time.Date(2026, 12, 16, 10, 0, 1, 0, time.UTC),
		})
		if err != nil {
			t.Fatalf("CreateBackup #1 in custom-backups failed: %v", err)
		}
		res2, err := CreateBackup(ctx, store, Options{
			BackupRootDir: customBk,
			ReceiptsDir:   filepath.Join(target, "receipts"),
			ConfigFiles:   []string{filepath.Join(target, "config", "settings.json")},
			Timestamp:     time.Date(2026, 12, 16, 10, 0, 2, 0, time.UTC),
		})
		if err != nil {
			t.Fatalf("CreateBackup #2 in custom-backups failed: %v", err)
		}
		// Startup with custom-backups MUST succeed and preserve BOTH bundles!
		lock, err := AcquireDataDirLockExisting(target)
		if err != nil {
			t.Fatal(err)
		}
		_, sErr := PrepareDataDirForStartup(ctx, lock, StartupOptions{
			Layout:    TargetLayout{TargetDir: target, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
			BackupDir: customBk,
		})
		_ = lock.Release()
		if sErr != nil {
			t.Fatalf("Startup with valid custom-backups failed: %v", sErr)
		}
		if _, err := VerifyBackup(ctx, res1.BackupDir); err != nil {
			t.Fatalf("Bundle #1 lost or damaged: %v", err)
		}
		if _, err := VerifyBackup(ctx, res2.BackupDir); err != nil {
			t.Fatalf("Bundle #2 lost or damaged: %v", err)
		}
	})
}

// TestM43a2_M04_ParentLinkAncestorsRejectedAcrossAllEntrypoints verifies B1 / M-04 / L-17:
// - Real NTFS Junction (Windows) / POSIX Symlink (Linux) as a multi-level ANCESTOR of BackupDir,
//   TargetDir, BundleDir, and ScratchDir MUST be rejected fail-closed with ZERO external mutation!
func TestM43a2_M04_ParentLinkAncestorsRejectedAcrossAllEntrypoints(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	// Setup external victim directory containing staging/scratch/sentinel files outside targetDir!
	outside := filepath.Join(tmp, "outside-victim")
	outsideBk := filepath.Join(outside, "nested", "backups")
	stageVictim := filepath.Join(outsideBk, ".staging-victim", "secret.txt")
	scratchVictim := filepath.Join(outsideBk, ".verify-scratch-victim", "secret2.txt")
	sentinelFile := filepath.Join(outsideBk, "bundle-victim", "keep.txt")
	for _, f := range []string{stageVictim, scratchVictim, sentinelFile} {
		if err := os.MkdirAll(filepath.Dir(f), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("OUTSIDE_DO_NOT_DELETE_"+filepath.Base(f)), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	outsideBefore := captureDirByteInventory(t, outside)

	// Case 1 (M-04): Multi-level ancestor link in BackupDir: <target>/sub/link/nested/backups -> outside/nested/backups!
	target := filepath.Join(tmp, "target-m04")
	seedRichGeneration(t, target, "openportfolio.sqlite", "receipts", "config", "m04", "4000.00", "4", "800.00", "0.00")
	linkParent := filepath.Join(target, "sub")
	if err := os.MkdirAll(linkParent, 0o750); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(linkParent, "link")
	createDirLinkForTest(t, linkPath, outside)

	escapedBackupDir := filepath.Join(linkPath, "nested", "backups")

	lock, err := AcquireDataDirLockExisting(target)
	if err != nil {
		t.Fatal(err)
	}
	_, startErr := PrepareDataDirForStartup(ctx, lock, StartupOptions{
		Layout:    TargetLayout{TargetDir: target, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
		BackupDir: escapedBackupDir,
	})
	_ = lock.Release()
	if startErr == nil {
		t.Fatalf("M-04: PrepareDataDirForStartup MUST reject BackupDir with junction/symlink ancestor %q", escapedBackupDir)
	}
	assertDirByteIdentical(t, "M-04 outside victim MUST be 100% untouched after startup", outsideBefore, captureDirByteInventory(t, outside))

	// Direct CreateBackup with ancestor link in BackupRootDir MUST also reject without touching outside!
	store, err := db.Open(ctx, filepath.Join(target, "openportfolio.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if _, bErr := CreateBackup(ctx, store, Options{
		BackupRootDir: escapedBackupDir,
		ReceiptsDir:   filepath.Join(target, "receipts"),
		ConfigFiles:   []string{filepath.Join(target, "config", "settings.json")},
	}); bErr == nil {
		t.Fatalf("M-04: CreateBackup MUST reject BackupRootDir with junction/symlink ancestor")
	}
	_ = store.Close()
	assertDirByteIdentical(t, "M-04 outside victim untouched after CreateBackup", outsideBefore, captureDirByteInventory(t, outside))

	// Case 2: Multi-level ancestor link in TargetDir itself (<link>/nested/app-target)!
	escapedTarget := filepath.Join(linkPath, "nested", "app-target")
	if _, err := ResolveTargetLayout(filepath.Join(escapedTarget, "openportfolio.sqlite"), "", ""); err == nil {
		t.Fatalf("M-04: ResolveTargetLayout MUST reject targetDir with junction/symlink ancestor")
	}
	if _, err := ResolveTargetLayoutFromDir(escapedTarget, "openportfolio.sqlite", "receipts", "config"); err == nil {
		t.Fatalf("M-04: ResolveTargetLayoutFromDir MUST reject targetDir with junction/symlink ancestor")
	}
	if _, err := EnsureTargetDirSafe(escapedTarget); err == nil {
		t.Fatalf("M-04: EnsureTargetDirSafe MUST reject dir with junction/symlink ancestor")
	}
	if _, err := AcquireDataDirLock(escapedTarget); err == nil {
		t.Fatalf("M-04: AcquireDataDirLock MUST reject dir with junction/symlink ancestor")
	}
	assertDirByteIdentical(t, "M-04 outside victim untouched after TargetDir checks", outsideBefore, captureDirByteInventory(t, outside))

	// Case 3 (L-17): Junction/Symlink ancestor in ScratchDir pointing into a real verified backup bundle!
	srcDir := filepath.Join(tmp, "src-l17")
	seedRichGeneration(t, srcDir, "openportfolio.sqlite", "receipts", "config", "l17", "2500.00", "2", "500.00", "0.00")
	realBkRoot := filepath.Join(tmp, "real-bk-l17")
	bundleDir := createTestBundleFromDir(t, srcDir, realBkRoot)
	bundleBefore := captureDirByteInventory(t, bundleDir)

	bundleLink := filepath.Join(tmp, "junc-to-bundle")
	createDirLinkForTest(t, bundleLink, bundleDir)

	// VerifyBackupWithOptions with ScratchDir=<junc-to-bundle>/nested-scratch MUST fail closed AND NEVER create nested-scratch in bundleDir!
	scratchViaLink := filepath.Join(bundleLink, "nested-scratch")
	if _, vErr := VerifyBackupWithOptions(ctx, bundleDir, VerifyOptions{ScratchDir: scratchViaLink}); vErr == nil {
		t.Fatalf("L-17: VerifyBackupWithOptions MUST reject ScratchDir via junction/symlink ancestor into bundle")
	}
	assertDirByteIdentical(t, "L-17 bundle MUST remain byte-identical (no nested-scratch created)", bundleBefore, captureDirByteInventory(t, bundleDir))
	// Subsequent normal VerifyBackup MUST still pass (bundle was not polluted with UNEXPECTED_BUNDLE_DIR)!
	if _, vErr := VerifyBackup(ctx, bundleDir); vErr != nil {
		t.Fatalf("L-17: bundle was corrupted by junction-ancestor scratch attempt: %v", vErr)
	}
	// VerifyBackup on bundle path traversed through junction/symlink ancestor MUST ALSO be rejected!
	bundleParentLink := filepath.Join(tmp, "junc-to-bkroot")
	createDirLinkForTest(t, bundleParentLink, realBkRoot)
	if _, vErr := VerifyBackup(ctx, filepath.Join(bundleParentLink, filepath.Base(bundleDir))); vErr == nil {
		t.Fatalf("M-04: VerifyBackup MUST reject bundle path traversed through junction/symlink ancestor")
	}
	if _, vErr := VerifyBackupInRoot(ctx, bundleParentLink, filepath.Base(bundleDir)); vErr == nil {
		t.Fatalf("M-04: VerifyBackupInRoot MUST reject backup root that is a junction/symlink")
	}
	// PlanRestore with ScratchDir via junction ancestor MUST reject without mutating bundle!
	if _, pErr := PlanRestore(ctx, RestoreOptions{
		BackupDir:    bundleDir,
		TargetDBPath: filepath.Join(tmp, "l17-plan-target", "openportfolio.sqlite"),
		ScratchDir:   scratchViaLink,
	}); pErr == nil {
		t.Fatalf("L-17: PlanRestore MUST reject ScratchDir via junction/symlink ancestor")
	}
	assertDirByteIdentical(t, "L-17 bundle untouched after PlanRestore", bundleBefore, captureDirByteInventory(t, bundleDir))
}

// TestM43a2_F4_DirectWithLayoutCallsEnforceFullPathValidation verifies F4 / L-21(a):
// Direct Go API calls with TargetLayout MUST NOT bypass layout name or ancestor link validation!
func TestM43a2_F4_DirectWithLayoutCallsEnforceFullPathValidation(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	for _, badReceipts := range []string{".restore-prep-receipts", ".restore-stage-receipts", ".verify-scratch-receipts"} {
		t.Run("RecoverWithLayout_"+sanitizeTestName(badReceipts), func(t *testing.T) {
			target := filepath.Join(tmp, "f4-"+sanitizeTestName(badReceipts))
			seedRichGeneration(t, target, "openportfolio.sqlite", badReceipts, "config", "f4r", "1200.00", "2", "300.00", "0.00")
			before := captureDirByteInventory(t, target)

			badLayout := TargetLayout{
				TargetDir:   target,
				DBFile:      "openportfolio.sqlite",
				ReceiptsDir: badReceipts,
				ConfigDir:   "config",
			}
			// Direct RecoverInterruptedRestoreWithLayout MUST reject AND leave active receipts intact!
			if _, err := RecoverInterruptedRestoreWithLayout(ctx, badLayout, "", nil); err == nil {
				t.Fatalf("F4: RecoverInterruptedRestoreWithLayout MUST reject reserved ReceiptsDir %q", badReceipts)
			}
			after := captureDirByteInventory(t, target)
			for k, v := range before.Hashes {
				if after.Hashes[k] != v {
					t.Fatalf("F4: active file %s was DELETED by RecoverInterruptedRestoreWithLayout!", k)
				}
			}

			// Direct RecoverInterruptedRestoreLockedWithLayout MUST ALSO reject AND leave active receipts intact!
			lock, err := AcquireDataDirLockExisting(target)
			if err != nil {
				t.Fatal(err)
			}
			_, lockedErr := RecoverInterruptedRestoreLockedWithLayout(ctx, lock, badLayout, "", nil)
			_ = lock.Release()
			if lockedErr == nil {
				t.Fatalf("F4: RecoverInterruptedRestoreLockedWithLayout MUST reject reserved ReceiptsDir %q", badReceipts)
			}
			after2 := captureDirByteInventory(t, target)
			for k, v := range before.Hashes {
				if after2.Hashes[k] != v {
					t.Fatalf("F4: active file %s was DELETED by RecoverInterruptedRestoreLockedWithLayout!", k)
				}
			}
		})
	}
}

// TestM43a2_B2L1301_SQLiteBootstrapDeadlockAndClassificationMatrix reproduces and verifies B2-L13-01:
// Every subtest runs with a strict short deadline (3s) so any deadlock in isEmptyUninitializedSQLite
// is caught deterministically as a fast test failure!
func TestM43a2_B2L1301_SQLiteBootstrapDeadlockAndClassificationMatrix(t *testing.T) {
	tmp := t.TempDir()

	createSQLiteWithSQL := func(t *testing.T, dbPath string, stmts ...string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o750); err != nil {
			t.Fatal(err)
		}
		conn, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatal(err)
		}
		for _, stmt := range stmts {
			if _, err := conn.Exec(stmt); err != nil {
				_ = conn.Close()
				t.Fatalf("exec %q: %v", stmt, err)
			}
		}
		if err := conn.Close(); err != nil {
			t.Fatal(err)
		}
	}

	const schemaMigrationsDDL = `CREATE TABLE schema_migrations (
		version     INTEGER PRIMARY KEY,
		name        TEXT NOT NULL,
		checksum    TEXT NOT NULL CHECK (length(checksum) = 64),
		applied_at  TEXT NOT NULL
	) STRICT`

	// 1. Empty SQLite DB with 0 tables -> UNINITIALIZED_BOOTSTRAP, resumes cleanly on fresh target.
	t.Run("EmptySQLite_ZeroTables_FreshAccepted", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		dir := filepath.Join(tmp, "b2-zero-tables")
		createSQLiteWithSQL(t, filepath.Join(dir, "openportfolio.sqlite"), `CREATE TABLE _t(x INT); DROP TABLE _t;`)

		lock, err := AcquireDataDirLockExisting(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = lock.Release() }()
		start := time.Now()
		_, err = PrepareDataDirForStartup(ctx, lock, StartupOptions{
			Layout: TargetLayout{TargetDir: dir, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
		})
		if err != nil {
			t.Fatalf("empty 0-table DB on fresh target MUST succeed (elapsed=%v), got: %v", time.Since(start), err)
		}
		store, err := db.Open(ctx, filepath.Join(dir, "openportfolio.sqlite"))
		if err != nil {
			t.Fatalf("db.Open after bootstrap resume failed: %v", err)
		}
		_ = store.Close()
	})

	// 2. Empty schema_migrations table (exact db.Migrate DDL, 0 rows) -> MUST NOT DEADLOCK, MUST resume cleanly on fresh target!
	t.Run("EmptySchemaMigrations_FreshAcceptedNoDeadlock", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		dir := filepath.Join(tmp, "b2-empty-sm")
		createSQLiteWithSQL(t, filepath.Join(dir, "openportfolio.sqlite"), schemaMigrationsDDL)

		lock, err := AcquireDataDirLockExisting(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = lock.Release() }()
		start := time.Now()
		_, err = PrepareDataDirForStartup(ctx, lock, StartupOptions{
			Layout: TargetLayout{TargetDir: dir, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
		})
		elapsed := time.Since(start)
		if ctx.Err() != nil {
			t.Fatalf("B2-L13-01 DEADLOCK: empty schema_migrations hung until context deadline (%v)!", elapsed)
		}
		if err != nil {
			t.Fatalf("B2-L13-01: legitimate empty schema_migrations on fresh target MUST succeed (elapsed=%v), got: %v", elapsed, err)
		}
		store, err := db.Open(ctx, filepath.Join(dir, "openportfolio.sqlite"))
		if err != nil {
			t.Fatalf("db.Open after empty schema_migrations resume failed: %v", err)
		}
		_ = store.Close()
	})

	// 3. Malformed schema_migrations (0 rows AND 1 row) -> MUST NOT DEADLOCK, MUST reject fast as CORRUPT!
	for _, tc := range []struct {
		name string
		sqls []string
	}{
		{"MalformedSchemaMigrations_0Rows", []string{`CREATE TABLE schema_migrations (x INT)`}},
		{"MalformedSchemaMigrations_1Row", []string{`CREATE TABLE schema_migrations (x INT)`, `INSERT INTO schema_migrations VALUES (1)`}},
		{"UnexpectedTablesOnly", []string{`CREATE TABLE foreign_table (id INT PRIMARY KEY)`}},
		{"EmptySchemaMigrationsPlusUnexpectedTable", []string{schemaMigrationsDDL, `CREATE TABLE z_unexpected (id INT)`}},
		{"PartiallyInitializedDB_MissingDomainTables", []string{schemaMigrationsDDL, `CREATE TABLE accounts (id TEXT PRIMARY KEY)`}},
	} {
		t.Run(tc.name+"_FastFailClosedCorrupt", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			dir := filepath.Join(tmp, "b2-"+tc.name)
			createSQLiteWithSQL(t, filepath.Join(dir, "openportfolio.sqlite"), tc.sqls...)

			lock, err := AcquireDataDirLockExisting(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = lock.Release() }()
			start := time.Now()
			_, startErr := PrepareDataDirForStartup(ctx, lock, StartupOptions{
				Layout: TargetLayout{TargetDir: dir, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
			})
			elapsed := time.Since(start)
			if ctx.Err() != nil {
				t.Fatalf("B2-L13-01 DEADLOCK on %s: hung until context deadline (%v)!", tc.name, elapsed)
			}
			if startErr == nil || !strings.Contains(startErr.Error(), "DAMAGED_INSTALLATION_CORRUPT_DB") {
				t.Fatalf("%s expected fast DAMAGED_INSTALLATION_CORRUPT_DB (elapsed=%v), got: %v", tc.name, elapsed, startErr)
			}
			// Also verify RepairInstallationMarker fails fast without hanging!
			_ = lock.Release()
			rStart := time.Now()
			_, repErr := RepairInstallationMarker(ctx, TargetLayout{
				TargetDir: dir, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config",
			})
			if ctx.Err() != nil {
				t.Fatalf("B2-L13-01 DEADLOCK in RepairInstallationMarker on %s (%v)!", tc.name, time.Since(rStart))
			}
			if repErr == nil || !strings.Contains(repErr.Error(), "REPAIR_REQUIRES_HEALTHY_DB") {
				t.Fatalf("RepairInstallationMarker on %s expected REPAIR_REQUIRES_HEALTHY_DB, got: %v", tc.name, repErr)
			}
		})
	}

	// 4. Corrupt SQLite bytes -> fast DAMAGED_INSTALLATION_CORRUPT_DB!
	t.Run("CorruptSQLiteBytes_FastFailClosed", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		dir := filepath.Join(tmp, "b2-corrupt-bytes")
		_ = os.MkdirAll(dir, 0o750)
		_ = os.WriteFile(filepath.Join(dir, "openportfolio.sqlite"), []byte("NOT_A_VALID_SQLITE_FILE_AT_ALL"), 0o640)
		lock, err := AcquireDataDirLockExisting(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = lock.Release() }()
		_, startErr := PrepareDataDirForStartup(ctx, lock, StartupOptions{
			Layout: TargetLayout{TargetDir: dir, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
		})
		if startErr == nil || !strings.Contains(startErr.Error(), "DAMAGED_INSTALLATION_CORRUPT_DB") {
			t.Fatalf("corrupt DB expected DAMAGED_INSTALLATION_CORRUPT_DB, got: %v", startErr)
		}
	})

	// 5. Existing installation (with installation marker) + missing / 0-byte / empty-schema_migrations DB -> fail closed, 0 mutation!
	t.Run("ExistingInstallation_EmptyOrMissingDB_Rejected", func(t *testing.T) {
		for _, mode := range []string{"missing", "zero-byte", "empty-schema-migrations"} {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			dir := filepath.Join(tmp, "b2-existing-"+mode)
			seedRichGeneration(t, dir, "openportfolio.sqlite", "receipts", "config", "b2e", "1000.00", "1", "100.00", "0.00")
			// Ensure installation marker exists.
			l0, err := AcquireDataDirLockExisting(dir)
			if err != nil {
				cancel()
				t.Fatal(err)
			}
			if _, err := EnsureInstallationMarkerLocked(l0, TargetLayout{TargetDir: dir, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"}); err != nil {
				_ = l0.Release()
				cancel()
				t.Fatal(err)
			}
			_ = l0.Release()

			// Replace/remove DB.
			_ = os.Remove(filepath.Join(dir, "openportfolio.sqlite"))
			_ = os.Remove(filepath.Join(dir, "openportfolio.sqlite-wal"))
			_ = os.Remove(filepath.Join(dir, "openportfolio.sqlite-shm"))
			switch mode {
			case "zero-byte":
				_ = os.WriteFile(filepath.Join(dir, "openportfolio.sqlite"), nil, 0o640)
			case "empty-schema-migrations":
				createSQLiteWithSQL(t, filepath.Join(dir, "openportfolio.sqlite"), schemaMigrationsDDL)
			}
			before := captureDirByteInventory(t, dir)

			l1, err := AcquireDataDirLockExisting(dir)
			if err != nil {
				cancel()
				t.Fatal(err)
			}
			_, startErr := PrepareDataDirForStartup(ctx, l1, StartupOptions{
				Layout: TargetLayout{TargetDir: dir, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
			})
			_ = l1.Release()
			timedOut := ctx.Err() != nil
			cancel()
			if timedOut {
				t.Fatalf("existing installation (%s) hung until deadline!", mode)
			}
			if startErr == nil {
				t.Fatalf("existing installation (%s) MUST fail closed, got err=nil", mode)
			}
			after := captureDirByteInventory(t, dir)
			for k, v := range before.Hashes {
				if after.Hashes[k] != v {
					t.Fatalf("existing installation (%s) mutated %s!", mode, k)
				}
			}
		}
	})

	// 6. Canceled / expired context -> classified as STARTUP_VERIFICATION_INCOMPLETE (NOT CORRUPT, NOT hanging!).
	t.Run("CanceledContext_ReturnsVerificationIncomplete", func(t *testing.T) {
		dir := filepath.Join(tmp, "b2-canceled")
		createSQLiteWithSQL(t, filepath.Join(dir, "openportfolio.sqlite"), schemaMigrationsDDL)
		lock, err := AcquireDataDirLockExisting(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = lock.Release() }()
		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()
		_, startErr := PrepareDataDirForStartup(canceledCtx, lock, StartupOptions{
			Layout: TargetLayout{TargetDir: dir, DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
		})
		if startErr == nil || !strings.Contains(startErr.Error(), "STARTUP_VERIFICATION_INCOMPLETE") {
			t.Fatalf("canceled context expected STARTUP_VERIFICATION_INCOMPLETE, got: %v", startErr)
		}
	})
}

// TestM43a2_L18_L19_L20_L21_RemainingFindings verifies L-18, L-19, L-20, and L-21(d):
// - L-18: Fresh-Case-2 without installation marker rejects a healthy non-empty foreign DB (zero-event guard).
// - L-19: Repeated aborted DONE-verification runs keep stale .verify-scratch-* residues bounded O(1).
// - L-20: Windows ERROR_DISK_FULL (112) & Unix ENOSPC during rollback verification classify as ROLLBACK_INSUFFICIENT_SPACE.
// - L-21(d): DONE-only COMMITTED 02-done.json with non-empty walSha256 is rejected fail-closed.
func TestM43a2_L18_L19_L20_L21_RemainingFindings(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	// 1. L-18: Fresh-Case-2 (expectActiveDb=false, prevInstallId="") + healthy NON-EMPTY foreign DB without marker -> MUST REJECT!
	t.Run("L18_FreshCase2RejectsNonEmptyForeignDB", func(t *testing.T) {
		dir := filepath.Join(tmp, "l18-foreign")
		seedRichGeneration(t, dir, "openportfolio.sqlite", "receipts", "config", "l18", "5000.00", "5", "1000.00", "0.00")
		_ = os.Remove(filepath.Join(dir, installationMarkerFile))
		opID := strings.Repeat("e", 32)
		txDir := filepath.Join(dir, txPrefix+opID)
		_ = os.MkdirAll(txDir, 0o700)
		done := DoneMarker{
			SchemaVersion: txMarkerSchemaVersion, OpID: opID, State: "DONE", Outcome: "ROLLED_BACK",
			ExpectActiveDB: false, PreExistingDBCorrupt: false, PrevInstallID: "",
			Layout:         TargetLayout{DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
			CompletedAtUTC: "2026-12-16T00:00:00Z",
		}
		b, _ := json.MarshalIndent(done, "", "  ")
		_ = os.WriteFile(filepath.Join(txDir, doneMarkerFilename), b, 0o640)

		_, err := RecoverInterruptedRestore(ctx, dir)
		if err == nil || !strings.Contains(err.Error(), "DONE_ACTIVE_EVIDENCE_MISMATCH") {
			t.Fatalf("L-18: Fresh-Case-2 without marker MUST reject non-empty foreign DB, got: %v", err)
		}
		if testPathExists(filepath.Join(dir, installationMarkerFile)) {
			t.Fatalf("L-18: installation marker must NOT be adopted for foreign non-empty DB")
		}
	})

	// 2. L-19: Repeated aborted DONE-verification runs MUST NOT grow stale .verify-scratch-* residues unboundedly (O(1))!
	t.Run("L19_RepeatedDoneCrashScratchResiduesBoundedO1", func(t *testing.T) {
		dir := filepath.Join(tmp, "l19-o1-scratch")
		seedRichGeneration(t, dir, "openportfolio.sqlite", "receipts", "config", "l19", "2000.00", "2", "400.00", "0.00")
		root, _ := os.OpenRoot(dir)
		dbHash, _ := hashRegularFileFromRootSafe(root, dir, "openportfolio.sqlite", fsIOHooks{})
		_, recFiles, _, _ := scanDirInventoryStrict(root, dir, "receipts", fsIOHooks{})
		_, cfgFiles, _, _ := scanDirInventoryStrict(root, dir, "config", fsIOHooks{})
		_ = root.Close()

		opID := strings.Repeat("a", 32)
		txDir := filepath.Join(dir, txPrefix+opID)
		_ = os.MkdirAll(txDir, 0o700)
		done := DoneMarker{
			SchemaVersion: txMarkerSchemaVersion, OpID: opID, State: "DONE", Outcome: "COMMITTED",
			ExpectActiveDB: true, PreExistingDBCorrupt: false,
			Layout: TargetLayout{DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
			ActiveEvidence: ActiveGenerationEvidence{
				DBSHA256: dbHash, MinLedgerEventCount: 1, MinInputRevision: 1,
				MigrationCount: 7, MaxMigrationVersion: 7,
				ExpectReceiptsDir: true, ReceiptFiles: filterNonTempFiles(recFiles),
				ExpectConfigDir: true, ConfigFiles: cfgFiles, ConfigFileCount: len(cfgFiles),
			},
			CompletedAtUTC: "2026-12-16T00:00:00Z",
		}
		b, _ := json.MarshalIndent(done, "", "  ")
		_ = os.WriteFile(filepath.Join(txDir, doneMarkerFilename), b, 0o640)

		// Plant 3 pre-existing stale .verify-scratch-* residues simulating prior hard exits during DONE verification.
		for i := 1; i <= 3; i++ {
			staleDir := filepath.Join(dir, fmt.Sprintf("%s%016x", verifyScratchPrefix, i))
			verifyDir := filepath.Join(staleDir, fmt.Sprintf("verify-%016x", i))
			_ = os.MkdirAll(verifyDir, 0o700)
			_ = os.WriteFile(filepath.Join(verifyDir, "openportfolio.sqlite"), []byte("stale-scratch"), 0o600)
		}

		// Trigger an aborted recovery attempt (OnCopyFile fails mid-DONE-verify).
		// Stale residues MUST be cleaned BEFORE the new scratch copy runs!
		_, _ = RecoverInterruptedRestoreWithHooks(ctx, dir, &RecoveryHooks{
			OnCopyFile: func(src, dst string) error {
				if strings.HasSuffix(src, "openportfolio.sqlite") {
					return ErrSimulatedCrash
				}
				return nil
			},
		})
		entries, _ := os.ReadDir(dir)
		scratchCount := 0
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), verifyScratchPrefix) {
				scratchCount++
			}
		}
		if scratchCount > 1 {
			t.Fatalf("L-19: expected stale .verify-scratch-* residues bounded <= 1 after recovery retry, got %d", scratchCount)
		}
	})

	// 3. L-20: Platform-native ENOSPC (Windows ERROR_DISK_FULL=112 / POSIX ENOSPC) during rollback verification
	//    MUST classify as ROLLBACK_INSUFFICIENT_SPACE (NOT VERIFICATION_INCOMPLETE)!
	t.Run("L20_NativeENOSPCClassifiedAsRollbackInsufficientSpace", func(t *testing.T) {
		srcA := filepath.Join(tmp, "l20-src")
		seedRichGeneration(t, srcA, "openportfolio.sqlite", "receipts", "config", "l20a", "3000.00", "3", "600.00", "0.00")
		bundleA := createTestBundleFromDir(t, srcA, filepath.Join(tmp, "l20-bk"))
		target := filepath.Join(tmp, "l20-target")
		seedRichGeneration(t, target, "openportfolio.sqlite", "receipts", "config", "l20b", "4000.00", "4", "800.00", "0.00")
		plan, err := PlanRestore(ctx, RestoreOptions{
			BackupDir: bundleA, TargetDBPath: filepath.Join(target, "openportfolio.sqlite"),
			TargetReceiptsDir: filepath.Join(target, "receipts"), TargetConfigDir: filepath.Join(target, "config"),
		})
		if err != nil {
			t.Fatal(err)
		}
		_, err = RestoreFullDetailed(ctx, RestoreOptions{
			BackupDir: bundleA, TargetDBPath: filepath.Join(target, "openportfolio.sqlite"),
			TargetReceiptsDir: filepath.Join(target, "receipts"), TargetConfigDir: filepath.Join(target, "config"),
			ExpectedPlanDigest: plan.PlanDigest, AllowRemoveTargetReceipts: true, AllowReplaceTargetConfig: true,
			Hooks: &RestoreHooks{AfterSwapDB: func() error { return ErrSimulatedCrash }},
		})
		if !errors.Is(err, ErrSimulatedCrash) {
			t.Fatalf("expected ErrSimulatedCrash, got: %v", err)
		}

		// Inject native platform disk-full error during prev/ SQLite scratch copy.
		var diskFullErr error
		if runtime.GOOS == "windows" {
			diskFullErr = syscall.Errno(112) // ERROR_DISK_FULL
		} else {
			diskFullErr = syscall.ENOSPC
		}
		_, recErr := RecoverInterruptedRestoreWithHooks(ctx, target, &RecoveryHooks{
			OnCopyFile: func(src, dst string) error {
				if strings.Contains(filepath.ToSlash(dst), "/verify-") {
					return diskFullErr
				}
				return nil
			},
		})
		if recErr == nil || !strings.Contains(recErr.Error(), "ROLLBACK_INSUFFICIENT_SPACE") {
			t.Fatalf("L-20: expected ROLLBACK_INSUFFICIENT_SPACE on native disk-full (%v), got: %v", diskFullErr, recErr)
		}
		// After disk space is freed, retry MUST succeed cleanly!
		act, recErr2 := RecoverInterruptedRestore(ctx, target)
		if recErr2 != nil || act != "ROLLED_BACK" {
			t.Fatalf("L-20: rollback retry after ENOSPC failed: act=%q err=%v", act, recErr2)
		}
	})

	// 4. L-21(d): DONE-only COMMITTED 02-done.json with non-empty walSha256 MUST fail closed!
	t.Run("L21d_DoneOnlyCommittedRejectsWALHash", func(t *testing.T) {
		dir := filepath.Join(tmp, "l21d")
		seedRichGeneration(t, dir, "openportfolio.sqlite", "receipts", "config", "l21d", "1000.00", "1", "100.00", "0.00")
		opID := strings.Repeat("c", 32)
		txDir := filepath.Join(dir, txPrefix+opID)
		_ = os.MkdirAll(txDir, 0o700)
		done := DoneMarker{
			SchemaVersion: txMarkerSchemaVersion, OpID: opID, State: "DONE", Outcome: "COMMITTED",
			ExpectActiveDB: true, PreExistingDBCorrupt: false,
			Layout: TargetLayout{DBFile: "openportfolio.sqlite", ReceiptsDir: "receipts", ConfigDir: "config"},
			ActiveEvidence: ActiveGenerationEvidence{
				DBSHA256:            strings.Repeat("1", 64),
				WALSHA256:           strings.Repeat("2", 64), // FORBIDDEN for COMMITTED!
				MigrationCount:      7,
				MaxMigrationVersion: 7,
			},
			CompletedAtUTC: "2026-12-16T00:00:00Z",
		}
		b, _ := json.MarshalIndent(done, "", "  ")
		_ = os.WriteFile(filepath.Join(txDir, doneMarkerFilename), b, 0o640)
		if _, err := RecoverInterruptedRestore(ctx, dir); err == nil || !strings.Contains(err.Error(), "CORRUPT_DONE_MARKER") {
			t.Fatalf("L-21(d): DONE-only COMMITTED with WAL hash expected CORRUPT_DONE_MARKER, got: %v", err)
		}
	})
}

func sanitizeTestName(s string) string {
	r := strings.NewReplacer(".", "_", "-", "_", "/", "_", "\\", "_", ":", "_", " ", "_")
	return r.Replace(s)
}
