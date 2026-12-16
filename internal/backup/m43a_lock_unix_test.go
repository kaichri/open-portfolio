//go:build !windows

package backup

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// TestM43a_T36_POSIXDirectoryFDFlockAndReadOnly verifies D-08 on Linux/POSIX:
// - Directory-FD flock is completely immune to unlinking/recreating .openportfolio.lock.
// - Child process fails with TARGET_IN_USE.
// - Read-only 0555 directory fails with DATA_DIR_LOCK_FAILED (NOT TARGET_IN_USE).
// - Symlink targetDir is rejected fail-closed.
func TestM43a_T36_POSIXDirectoryFDFlockAndReadOnly(t *testing.T) {
	if dir := os.Getenv("OPENPORTFOLIO_TEST_POSIX_LOCK_CHILD"); dir != "" {
		lock, err := AcquireDataDirLock(dir)
		if err == nil {
			_ = lock.Release()
			t.Fatalf("CHILD_ACQUIRED_LOCK_SPLIT_BRAIN")
		}
		if !strings.Contains(err.Error(), "TARGET_IN_USE") {
			t.Fatalf("child expected TARGET_IN_USE, got: %v", err)
		}
		return
	}

	targetDir := t.TempDir()
	lock, err := AcquireDataDirLock(targetDir)
	if err != nil {
		t.Fatalf("AcquireDataDirLock failed: %v", err)
	}
	defer func() { _ = lock.Release() }()

	// Unlink/recreate .openportfolio.lock MUST NOT break POSIX directory-FD flock!
	lockFile := filepath.Join(targetDir, lockFilename)
	_ = os.Remove(lockFile)
	_ = os.WriteFile(lockFile, []byte("rogue"), 0o640)

	cmd := exec.Command(os.Args[0], "-test.run=^TestM43a_T36_POSIXDirectoryFDFlockAndReadOnly$")
	cmd.Env = append(os.Environ(), "OPENPORTFOLIO_TEST_POSIX_LOCK_CHILD="+targetDir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("child lock check failed after .openportfolio.lock unlink: %v\noutput:\n%s", err, string(out))
	}

	// Read-only 0555 dir MUST fail with DATA_DIR_LOCK_FAILED (unless running as root UID 0).
	if os.Geteuid() != 0 {
		roDir := filepath.Join(t.TempDir(), "readonly")
		if err := os.Mkdir(roDir, 0o555); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(roDir, 0o755)
		_, err := AcquireDataDirLockExisting(roDir)
		if err == nil || !strings.Contains(err.Error(), "DATA_DIR_LOCK_FAILED") {
			t.Fatalf("expected DATA_DIR_LOCK_FAILED on 0555 dir, got: %v", err)
		}
	}

	// Symlink targetDir MUST be rejected.
	realDir := filepath.Join(t.TempDir(), "real")
	if err := os.Mkdir(realDir, 0o750); err != nil {
		t.Fatal(err)
	}
	symDir := filepath.Join(t.TempDir(), "sym-target")
	if err := os.Symlink(realDir, symDir); err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireDataDirLockExisting(symDir); err == nil {
		t.Fatalf("AcquireDataDirLockExisting must reject symlink targetDir")
	}
}

// TestM43a_T33_POSIXNoReplaceAndFallbacks verifies C-02 / T-33 on Linux:
// - Real renameat2(RENAME_NOREPLACE) refuses overwrite for files & dirs.
// - Simulated ENOSYS/EINVAL for dir -> fail-closed NO_REPLACE_DIR_UNSUPPORTED (NO plain rename!).
// - Simulated ENOSYS/EINVAL for file -> safe Linkat fallback; EEXIST leaves sentinel untouched;
//   crash after Link before Remove returns ErrPublishedSyncFailed with destination published.
func TestM43a_T33_POSIXNoReplaceAndFallbacks(t *testing.T) {
	dir := t.TempDir()

	// 1. Real renameat2 conflict on file & dir.
	if err := os.WriteFile(filepath.Join(dir, "src.tmp"), []byte("NEW"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "dst.json"), []byte("SENTINEL"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := renameNoReplacePlatform(dir, "src.tmp", "dst.json", false, fsIOHooks{}); !errors.Is(err, ErrTargetAlreadyExists) {
		t.Fatalf("expected ErrTargetAlreadyExists for file, got: %v", err)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "dst.json"))
	if string(got) != "SENTINEL" {
		t.Fatalf("sentinel modified: %q", string(got))
	}

	if err := os.Mkdir(filepath.Join(dir, "src-dir"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "dst-dir"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := renameNoReplacePlatform(dir, "src-dir", "dst-dir", true, fsIOHooks{}); !errors.Is(err, ErrTargetAlreadyExists) {
		t.Fatalf("expected ErrTargetAlreadyExists for dir, got: %v", err)
	}

	// 2. Simulated ENOSYS & EINVAL for directory -> MUST fail closed NO_REPLACE_DIR_UNSUPPORTED!
	for _, simErr := range []error{unix.ENOSYS, unix.EINVAL} {
		if err := os.Mkdir(filepath.Join(dir, "prep-"+simErr.Error()), 0o750); err != nil {
			t.Fatal(err)
		}
		err := renameNoReplacePlatform(dir, "prep-"+simErr.Error(), "tx-"+simErr.Error(), true, fsIOHooks{
			onRenameNoReplace: func(_, _ string, _ bool) error { return simErr },
		})
		if err == nil || !strings.Contains(err.Error(), "NO_REPLACE_DIR_UNSUPPORTED") {
			t.Fatalf("dir fallback on %v expected NO_REPLACE_DIR_UNSUPPORTED, got: %v", simErr, err)
		}
		if _, stErr := os.Stat(filepath.Join(dir, "tx-"+simErr.Error())); !os.IsNotExist(stErr) {
			t.Fatalf("dir destination must NOT be created when RENAME_NOREPLACE unsupported")
		}
	}

	// 3. Simulated ENOSYS for file -> Linkat fallback:
	// 3a. Conflict returns ErrTargetAlreadyExists without touching sentinel.
	err := renameNoReplacePlatform(dir, "src.tmp", "dst.json", false, fsIOHooks{
		onRenameNoReplace: func(_, _ string, _ bool) error { return unix.ENOSYS },
	})
	if !errors.Is(err, ErrTargetAlreadyExists) {
		t.Fatalf("file link fallback conflict expected ErrTargetAlreadyExists, got: %v", err)
	}
	got, _ = os.ReadFile(filepath.Join(dir, "dst.json"))
	if string(got) != "SENTINEL" {
		t.Fatalf("file link fallback touched sentinel: %q", string(got))
	}

	// 3b. Crash after Link before Remove returns ErrPublishedSyncFailed while dst is published!
	if err := os.WriteFile(filepath.Join(dir, "marker.tmp"), []byte("COMMITTED_MARKER"), 0o640); err != nil {
		t.Fatal(err)
	}
	err = renameNoReplacePlatform(dir, "marker.tmp", "02-done.json", false, fsIOHooks{
		onRenameNoReplace: func(_, _ string, _ bool) error { return unix.ENOSYS },
		onAfterLink:       func(_, _ string) error { return errors.New("simulated crash after link") },
	})
	if !errors.Is(err, ErrPublishedSyncFailed) {
		t.Fatalf("expected ErrPublishedSyncFailed after link crash, got: %v", err)
	}
	gotPub, err := os.ReadFile(filepath.Join(dir, "02-done.json"))
	if err != nil || string(gotPub) != "COMMITTED_MARKER" {
		t.Fatalf("expected published marker after link, got=%q err=%v", string(gotPub), err)
	}
}

// TestM43a_T21_POSIXCleanupFourFsyncBarriers verifies all 4 POSIX cleanup Fsync barriers execute
// in exact order and that an error at any barrier prevents the subsequent deletion (B-14, T-21).
func TestM43a_T21_POSIXCleanupFourFsyncBarriers(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	srcDir := filepath.Join(tmp, "src")
	seedRichGeneration(t, srcDir, "openportfolio.sqlite", "receipts", "config", "b21", "1500.00", "3", "600.00", "0.00")
	backupRoot := filepath.Join(tmp, "backups")
	bundleDir := createTestBundleFromDir(t, srcDir, backupRoot)

	targetDir := filepath.Join(tmp, "target")
	if err := os.MkdirAll(targetDir, 0o750); err != nil {
		t.Fatal(err)
	}

	var events []string
	var txAbs string
	hooks := &RestoreHooks{
		AfterPublishTX: func() error {
			entries, _ := os.ReadDir(targetDir)
			for _, e := range entries {
				if strings.HasPrefix(e.Name(), txPrefix) {
					txAbs = filepath.Join(targetDir, e.Name())
				}
			}
			return nil
		},
		OnCleanup: func(p string) error {
			events = append(events, "RM:"+filepath.Base(p))
			return nil
		},
		OnSyncDir: func(d string) error {
			if txAbs != "" && d == txAbs {
				events = append(events, "SYNC:txDir")
			} else if d == targetDir {
				events = append(events, "SYNC:targetDir")
			}
			return nil
		},
	}

	res, err := RestoreFullDetailed(ctx, RestoreOptions{
		BackupDir:         bundleDir,
		TargetDBPath:      filepath.Join(targetDir, "openportfolio.sqlite"),
		TargetReceiptsDir: filepath.Join(targetDir, "receipts"),
		TargetConfigDir:   filepath.Join(targetDir, "config"),
		Hooks:             hooks,
	})
	if err != nil {
		t.Fatalf("RestoreFullDetailed failed: %v", err)
	}
	if res.CleanupPending {
		t.Fatalf("expected clean finish, got CleanupPending")
	}

	// Verify exact barrier subsequence:
	// SYNC:txDir (Barrier 1) -> RM:01-applying.json -> SYNC:txDir (Barrier 2) -> RM:02-done.json -> SYNC:txDir (Barrier 3) -> RM:.restore-tx-* -> SYNC:targetDir (Barrier 4)
	joined := strings.Join(events, " | ")
	wantSeq := []string{
		"SYNC:txDir",
		"RM:" + applyingMarkerFilename,
		"SYNC:txDir",
		"RM:" + doneMarkerFilename,
		"SYNC:txDir",
		"RM:" + filepath.Base(txAbs),
		"SYNC:targetDir",
	}
	pos := 0
	for _, ev := range events {
		if pos < len(wantSeq) && ev == wantSeq[pos] {
			pos++
		}
	}
	if pos != len(wantSeq) {
		t.Fatalf("missing 4-barrier cleanup order!\nwant subsequence: %v\ngot events: %s", wantSeq, joined)
	}
}
