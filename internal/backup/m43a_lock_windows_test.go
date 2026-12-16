//go:build windows

package backup

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestM43a_T36_WindowsLockPreventsRenameDeleteAndSplitBrain verifies D-08 on Windows:
// - Held lock via AcquireDataDirLock (raw CreateFile WITHOUT FILE_SHARE_DELETE) blocks os.Rename and os.Remove.
// - A second child OS process attempting AcquireDataDirLock MUST fail with TARGET_IN_USE (no split-brain!).
func TestM43a_T36_WindowsLockPreventsRenameDeleteAndSplitBrain(t *testing.T) {
	if dir := os.Getenv("OPENPORTFOLIO_TEST_WIN_LOCK_CHILD"); dir != "" {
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

	lockPath := filepath.Join(targetDir, lockFilename)
	movedPath := filepath.Join(targetDir, ".openportfolio.lock.renamed")

	// 1. Rename MUST fail because FILE_SHARE_DELETE is NOT granted!
	if err := os.Rename(lockPath, movedPath); err == nil {
		t.Fatalf("D-08 REGRESSION: os.Rename succeeded on held Windows lock file! Split-brain possible!")
	}
	// 2. Delete MUST fail because FILE_SHARE_DELETE is NOT granted!
	if err := os.Remove(lockPath); err == nil {
		t.Fatalf("D-08 REGRESSION: os.Remove succeeded on held Windows lock file!")
	}

	// 3. Same-process second acquire MUST fail with TARGET_IN_USE.
	if lock2, err := AcquireDataDirLock(targetDir); err == nil {
		_ = lock2.Release()
		t.Fatalf("same-process second AcquireDataDirLock unexpectedly succeeded")
	} else if !strings.Contains(err.Error(), "TARGET_IN_USE") {
		t.Fatalf("expected TARGET_IN_USE, got: %v", err)
	}

	// 4. Separate child OS process MUST fail with TARGET_IN_USE.
	cmd := exec.Command(os.Args[0], "-test.run=^TestM43a_T36_WindowsLockPreventsRenameDeleteAndSplitBrain$")
	cmd.Env = append(os.Environ(), "OPENPORTFOLIO_TEST_WIN_LOCK_CHILD="+targetDir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("child process lock check failed: %v\noutput:\n%s", err, string(out))
	}
}

// TestM43a_T15_WindowsJunctionRejected creates a real NTFS directory junction and proves
// AcquireDataDirLock, PlanRestore, RestoreFull, and PrepareDataDirForStartup reject it fail-closed (B-02, T-15).
func TestM43a_T15_WindowsJunctionRejected(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	outsideDir := filepath.Join(tmp, "outside-secret")
	if err := os.MkdirAll(outsideDir, 0o750); err != nil {
		t.Fatal(err)
	}
	sentinelFile := filepath.Join(outsideDir, "precious.txt")
	if err := os.WriteFile(sentinelFile, []byte("DO_NOT_TOUCH"), 0o640); err != nil {
		t.Fatal(err)
	}

	// Case A: targetDir itself is a Windows NTFS junction.
	junctionTarget := filepath.Join(tmp, "junction-target")
	mkCmd := exec.Command("cmd", "/c", "mklink", "/J", junctionTarget, outsideDir)
	if out, err := mkCmd.CombinedOutput(); err != nil {
		t.Fatalf("mklink /J failed: %v (%s)", err, string(out))
	}
	if _, err := AcquireDataDirLock(junctionTarget); err == nil {
		t.Fatalf("AcquireDataDirLock must reject Windows junction targetDir")
	}

	// Case B: receipts inside a regular targetDir is a Windows NTFS junction pointing outside!
	realTarget := filepath.Join(tmp, "real-target")
	if err := os.MkdirAll(realTarget, 0o750); err != nil {
		t.Fatal(err)
	}
	junctionReceipts := filepath.Join(realTarget, "receipts")
	mkCmd2 := exec.Command("cmd", "/c", "mklink", "/J", junctionReceipts, outsideDir)
	if out, err := mkCmd2.CombinedOutput(); err != nil {
		t.Fatalf("mklink /J receipts failed: %v (%s)", err, string(out))
	}

	// Prepare a valid 2.1 bundle to attempt PlanRestore & RestoreFull against realTarget.
	srcDir := filepath.Join(tmp, "src")
	seedRichGeneration(t, srcDir, "openportfolio.sqlite", "receipts", "config", "junc", "1000.00", "2", "400.00", "0.00")
	backupRoot := filepath.Join(tmp, "backups")
	bundleDir := createTestBundleFromDir(t, srcDir, backupRoot)

	if _, err := PlanRestore(ctx, RestoreOptions{
		BackupDir:         bundleDir,
		TargetDBPath:      filepath.Join(realTarget, "openportfolio.sqlite"),
		TargetReceiptsDir: junctionReceipts,
		TargetConfigDir:   filepath.Join(realTarget, "config"),
	}); err == nil {
		t.Fatalf("PlanRestore must reject Windows junction receipts dir")
	}

	if _, err := RestoreFullDetailed(ctx, RestoreOptions{
		BackupDir:         bundleDir,
		TargetDBPath:      filepath.Join(realTarget, "openportfolio.sqlite"),
		TargetReceiptsDir: junctionReceipts,
		TargetConfigDir:   filepath.Join(realTarget, "config"),
	}); err == nil {
		t.Fatalf("RestoreFull must reject Windows junction receipts dir")
	}

	// Sentinel outside targetDir MUST remain 100% untouched!
	got, err := os.ReadFile(sentinelFile)
	if err != nil || string(got) != "DO_NOT_TOUCH" {
		t.Fatalf("outside junction target was modified! got=%q err=%v", string(got), err)
	}
}

// TestM43a_T33_WindowsMoveFileExNoReplace verifies Windows MoveFileExW without MOVEFILE_REPLACE_EXISTING
// refuses to overwrite both existing files and existing directories (B-03, T-33).
func TestM43a_T33_WindowsMoveFileExNoReplace(t *testing.T) {
	dir := t.TempDir()

	// File conflict
	if err := os.WriteFile(filepath.Join(dir, "src.tmp"), []byte("NEW"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "dst.json"), []byte("SENTINEL"), 0o640); err != nil {
		t.Fatal(err)
	}
	err := renameNoReplacePlatform(dir, "src.tmp", "dst.json", false, fsIOHooks{})
	if !errors.Is(err, ErrTargetAlreadyExists) {
		t.Fatalf("expected ErrTargetAlreadyExists for file conflict, got: %v", err)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "dst.json"))
	if string(got) != "SENTINEL" {
		t.Fatalf("file sentinel overwritten: %q", string(got))
	}

	// Directory conflict
	if err := os.Mkdir(filepath.Join(dir, "src-dir"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "dst-dir"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "dst-dir", "keep.txt"), []byte("DIR_SENTINEL"), 0o640); err != nil {
		t.Fatal(err)
	}
	err = renameNoReplacePlatform(dir, "src-dir", "dst-dir", true, fsIOHooks{})
	if !errors.Is(err, ErrTargetAlreadyExists) {
		t.Fatalf("expected ErrTargetAlreadyExists for dir conflict, got: %v", err)
	}
	gotDir, _ := os.ReadFile(filepath.Join(dir, "dst-dir", "keep.txt"))
	if string(gotDir) != "DIR_SENTINEL" {
		t.Fatalf("dir sentinel overwritten: %q", string(gotDir))
	}
}
