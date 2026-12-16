package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"dev.openportfolio/app/internal/api"
	"dev.openportfolio/app/internal/backup"
	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/imports"
)

func createDirLinkAPITest(t *testing.T, linkPath, targetPath string) {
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

// TestM43a2_CLIAndHTTP_PathSafetyConsecutiveBackupsAndExitCodes verifies M-03, M-04, L-17, L-21(e)
// across the real compiled cmd/openportfolio CLI binary (serve, backup, verify-backup, recover-restore)
// and HTTP /api/v1/admin/backups + /api/v1/admin/backups/verify handlers.
func TestM43a2_CLIAndHTTP_PathSafetyConsecutiveBackupsAndExitCodes(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	// Build real CLI binary once.
	binName := "openportfolio-m43a2-test"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(tmp, binName)
	buildCmd := exec.Command("go", "build", "-o", binPath, "../../cmd/openportfolio")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build CLI binary failed: %v\n%s", err, string(out))
	}

	runCLI := func(extraEnv []string, args ...string) (stdout, stderr string, exitCode int) {
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(cctx, binPath, args...)
		cmd.Env = append(os.Environ(), extraEnv...)
		var outBuf, errBuf bytes.Buffer
		cmd.Stdout = &outBuf
		cmd.Stderr = &errBuf
		err := cmd.Run()
		if cctx.Err() != nil {
			t.Fatalf("CLI %v timed out after 10s! stdout=%s stderr=%s", args, outBuf.String(), errBuf.String())
		}
		code := 0
		if err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
			} else {
				t.Fatalf("CLI %v exec error: %v", args, err)
			}
		}
		return outBuf.String(), errBuf.String(), code
	}

	// 1. L-21(e): Extra positional arguments on serve and backup MUST exit 2!
	for _, sub := range []string{"serve", "backup"} {
		_, _, code := runCLI(nil, sub, "unexpected-extra-arg")
		if code != 2 {
			t.Fatalf("CLI %s with extra positional arg expected exit 2, got %d", sub, code)
		}
	}

	// 2. Two consecutive CLI backups into valid BackupDir MUST succeed and preserve BOTH bundles!
	dataDir := filepath.Join(tmp, "cli-data")
	dbPath := filepath.Join(dataDir, "openportfolio.sqlite")
	receiptsDir := filepath.Join(dataDir, "receipts")
	configDir := filepath.Join(dataDir, "config")
	validBkDir := filepath.Join(dataDir, "backups")
	if err := os.MkdirAll(receiptsDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(configDir, 0o750); err != nil {
		t.Fatal(err)
	}
	cfgFile := filepath.Join(configDir, "settings.conf")
	if err := os.WriteFile(cfgFile, []byte("timezone=Europe/Vienna\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	st, err := db.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	baseEnv := []string{
		"OPENPORTFOLIO_ENV=development",
		"OPENPORTFOLIO_DATA_DIR=" + dataDir,
		"OPENPORTFOLIO_DB_PATH=" + dbPath,
		"OPENPORTFOLIO_RECEIPTS_DIR=" + receiptsDir,
		"OPENPORTFOLIO_CONFIG_DIR=" + configDir,
		"OPENPORTFOLIO_CONFIG_FILES=" + cfgFile,
		"OPENPORTFOLIO_BACKUP_DIR=" + validBkDir,
	}

	out1, err1, code1 := runCLI(baseEnv, "backup")
	if code1 != 0 {
		t.Fatalf("CLI backup #1 failed (code=%d): stderr=%s", code1, err1)
	}
	var res1 backup.Result
	if err := json.Unmarshal([]byte(out1), &res1); err != nil {
		t.Fatalf("parse CLI backup #1 JSON: %v (stdout=%q)", err, out1)
	}

	time.Sleep(15 * time.Millisecond)
	out2, err2, code2 := runCLI(baseEnv, "backup")
	if code2 != 0 {
		t.Fatalf("CLI backup #2 failed (code=%d): stderr=%s", code2, err2)
	}
	var res2 backup.Result
	if err := json.Unmarshal([]byte(out2), &res2); err != nil {
		t.Fatalf("parse CLI backup #2 JSON: %v (stdout=%q)", err, out2)
	}
	if res1.BundleID == res2.BundleID {
		t.Fatalf("consecutive CLI backups produced identical bundleId %q", res1.BundleID)
	}
	// Verify BOTH bundles exist and pass verify-backup!
	for i, bDir := range []string{res1.BackupDir, res2.BackupDir} {
		_, vErr, vCode := runCLI(nil, "verify-backup", bDir)
		if vCode != 0 {
			t.Fatalf("bundle #%d (%s) lost or failed verify-backup (code=%d): %s", i+1, bDir, vCode, vErr)
		}
	}

	// 3. M-03 via CLI: reserved BackupDir inside targetDir MUST be rejected by BOTH backup AND serve
	//    without deleting any pre-existing bundle inside it!
	for _, reservedName := range []string{".verify-scratch-backups", ".restore-prep-backups", ".restore-stage-backups"} {
		reservedBk := filepath.Join(dataDir, reservedName)
		if err := os.MkdirAll(reservedBk, 0o750); err != nil {
			t.Fatal(err)
		}
		sentinel := filepath.Join(reservedBk, "precious-bundle", "marker.txt")
		if err := os.MkdirAll(filepath.Dir(sentinel), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(sentinel, []byte("PRESERVE_ME"), 0o640); err != nil {
			t.Fatal(err)
		}

		resEnv := append([]string{}, baseEnv[:len(baseEnv)-1]...)
		resEnv = append(resEnv, "OPENPORTFOLIO_BACKUP_DIR="+reservedBk)

		for _, subCmd := range []string{"backup", "serve"} {
			_, stderrOut, exitCode := runCLI(resEnv, subCmd)
			if exitCode != 1 {
				t.Fatalf("M-03 CLI %s with %q expected exit 1, got %d (stderr=%s)", subCmd, reservedName, exitCode, stderrOut)
			}
			got, rErr := os.ReadFile(sentinel)
			if rErr != nil || string(got) != "PRESERVE_ME" {
				t.Fatalf("M-03 CLI %s DELETED or mutated sentinel under %q! err=%v got=%q", subCmd, reservedName, rErr, string(got))
			}
		}
		_ = os.RemoveAll(reservedBk)
	}

	// 4. HTTP /api/v1/admin/backups & /api/v1/admin/backups/verify path safety (M-03 reserved + M-04 ancestor link)!
	t.Run("HTTPBackupAndVerifyRejectReservedAndLinkAncestors", func(t *testing.T) {
		httpDir := filepath.Join(tmp, "http-data")
		httpDB := filepath.Join(httpDir, "openportfolio.sqlite")
		httpRec := filepath.Join(httpDir, "receipts")
		_ = os.MkdirAll(httpRec, 0o750)
		store, err := db.Open(ctx, httpDB)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		// 4a. Reserved BackupDir inside data dir -> POST /api/v1/admin/backups MUST fail 422 without creating dir!
		badHTTPBk := filepath.Join(httpDir, ".verify-scratch-backups")
		srvReserved, err := api.NewServer(store, api.Config{
			Environment: "development",
			BackupDir:   badHTTPBk,
			ReceiptsDir: httpRec,
		}, imports.NewAutoPdfExtractor())
		if err != nil {
			t.Fatal(err)
		}
		rr := httptest.NewRecorder()
		srvReserved.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/v1/admin/backups", nil))
		if rr.Code != http.StatusUnprocessableEntity {
			t.Fatalf("HTTP create backup with reserved BackupDir expected 422, got %d body=%s", rr.Code, rr.Body.String())
		}
		if _, stErr := os.Stat(badHTTPBk); !os.IsNotExist(stErr) {
			t.Fatalf("HTTP create backup created reserved BackupDir on disk despite error!")
		}

		// 4b. Ancestor junction/symlink in BackupDir -> BOTH POST /backups AND POST /backups/verify MUST fail 422!
		outside := filepath.Join(tmp, "http-outside")
		outsideBk := filepath.Join(outside, "backups")
		_ = os.MkdirAll(outsideBk, 0o750)
		realBkRes, err := backup.CreateBackup(ctx, store, backup.Options{
			BackupRootDir: outsideBk,
			ReceiptsDir:   httpRec,
		})
		if err != nil {
			t.Fatal(err)
		}
		linkParent := filepath.Join(httpDir, "junc-ancestor")
		createDirLinkAPITest(t, linkParent, outside)
		escapedBk := filepath.Join(linkParent, "backups")

		srvEscaped, err := api.NewServer(store, api.Config{
			Environment: "development",
			BackupDir:   escapedBk,
			ReceiptsDir: httpRec,
		}, imports.NewAutoPdfExtractor())
		if err != nil {
			t.Fatal(err)
		}
		rrCreate := httptest.NewRecorder()
		srvEscaped.Handler().ServeHTTP(rrCreate, httptest.NewRequest(http.MethodPost, "/api/v1/admin/backups", nil))
		if rrCreate.Code != http.StatusUnprocessableEntity {
			t.Fatalf("HTTP create backup via ancestor link expected 422, got %d body=%s", rrCreate.Code, rrCreate.Body.String())
		}
		bodyJSON, _ := json.Marshal(map[string]string{"bundleId": realBkRes.BundleID})
		rrVerify := httptest.NewRecorder()
		srvEscaped.Handler().ServeHTTP(rrVerify, httptest.NewRequest(http.MethodPost, "/api/v1/admin/backups/verify", bytes.NewReader(bodyJSON)))
		if rrVerify.Code != http.StatusUnprocessableEntity || !strings.Contains(rrVerify.Body.String(), "BACKUP_INVALID") {
			t.Fatalf("HTTP verify backup via ancestor link expected 422 BACKUP_INVALID, got %d body=%s", rrVerify.Code, rrVerify.Body.String())
		}
	})
}
