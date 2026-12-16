package api_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"dev.openportfolio/app/internal/api"
	"dev.openportfolio/app/internal/backup"
	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/imports"
)

func m43a3CopyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		out := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(out, 0o750)
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		if err := os.MkdirAll(filepath.Dir(out), 0o750); err != nil {
			return err
		}
		of, err := os.OpenFile(out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640)
		if err != nil {
			return err
		}
		_, cpErr := io.Copy(of, in)
		clErr := of.Close()
		if cpErr != nil {
			return cpErr
		}
		return clErr
	})
	if err != nil {
		t.Fatalf("copy tree %s -> %s: %v", src, dst, err)
	}
}

func m43a3SnapshotTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == ".openportfolio.lock" {
			return nil
		}
		if d.IsDir() {
			out["D:"+rel] = ""
			return nil
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(raw)
		out["F:"+rel] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", root, err)
	}
	return out
}

func m43a3AssertSnapshot(t *testing.T, label, root string, before map[string]string) {
	t.Helper()
	after := m43a3SnapshotTree(t, root)
	if len(after) != len(before) {
		keys := make([]string, 0, len(after))
		for k := range after {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		t.Fatalf("%s: entry count changed (%d -> %d), after=%v", label, len(before), len(after), keys)
	}
	for k, v := range before {
		if after[k] != v {
			t.Fatalf("%s: entry %q changed (%q -> %q)", label, k, v, after[k])
		}
	}
}

func m43a3AliasPath(absPath string) string {
	clean := filepath.Clean(absPath)
	if runtime.GOOS == "windows" {
		return `\\?\` + clean
	}
	return "//?/" + strings.TrimPrefix(filepath.ToSlash(clean), "/")
}

func TestM43a3_CLIAndHTTP_PathAlignmentBackupPreservationAndL22(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	binName := "openportfolio-m43a3-test"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(tmp, binName)
	buildCmd := exec.Command("go", "build", "-o", binPath, "../../cmd/openportfolio")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build CLI binary failed: %v\n%s", err, string(out))
	}
	runCLI := func(extraEnv []string, args ...string) (string, string, int) {
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(cctx, binPath, args...)
		cmd.Env = append(os.Environ(), extraEnv...)
		var outBuf, errBuf bytes.Buffer
		cmd.Stdout = &outBuf
		cmd.Stderr = &errBuf
		err := cmd.Run()
		if cctx.Err() != nil {
			t.Fatalf("CLI %v timed out: stdout=%s stderr=%s", args, outBuf.String(), errBuf.String())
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

	// Fixture target + valid external backup root with a real bundle.
	seedDir := filepath.Join(tmp, "m06-cli-seed")
	if err := os.MkdirAll(filepath.Join(seedDir, "receipts"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(seedDir, "config"), 0o750); err != nil {
		t.Fatal(err)
	}
	seedDB := filepath.Join(seedDir, "openportfolio.sqlite")
	seedStore, err := db.Open(ctx, seedDB)
	if err != nil {
		t.Fatal(err)
	}
	baseBkRoot := filepath.Join(tmp, "m06-cli-base-bk")
	baseRes, err := backup.CreateBackup(ctx, seedStore, backup.Options{
		BackupRootDir: baseBkRoot,
		ReceiptsDir:   filepath.Join(seedDir, "receipts"),
	})
	_ = seedStore.Close()
	if err != nil {
		t.Fatal(err)
	}
	customBk := filepath.Join(tmp, "m06-cli-custom-bk")
	if err := os.MkdirAll(customBk, 0o750); err != nil {
		t.Fatal(err)
	}

	// M-06 CLI: recover-restore (env + flag) and --legacy must fail closed and preserve
	// ambiguous/bundle sentinels under reserved prefixes inside targetDir.
	for _, tc := range []struct {
		name string
		rel  string
		args func(target string) []string
		env  []string
	}{
		{"RecoverEnvCustomBackupDir", ".verify-scratch-backups", func(target string) []string {
			return []string{"recover-restore", target}
		}, []string{"OPENPORTFOLIO_BACKUP_DIR=" + customBk}},
		{"RecoverFlagCustomBackupDir", ".restore-stage-backups", func(target string) []string {
			return []string{"recover-restore", "--backup-dir", customBk, target}
		}, nil},
		{"RecoverPrepReserved", ".restore-prep-backups", func(target string) []string {
			return []string{"recover-restore", "--backup-dir", customBk, target}
		}, nil},
		{"LegacyReserved", ".restore-stage-backups", func(target string) []string {
			return []string{"recover-restore", "--legacy", "--backup-dir", customBk, target}
		}, nil},
		{"RecoverAliasBackupDir", ".restore-stage-backups", func(target string) []string {
			return []string{"recover-restore", "--backup-dir", m43a3AliasPath(customBk), target}
		}, nil},
	} {
		t.Run("CLI_"+tc.name, func(t *testing.T) {
			target := filepath.Join(tmp, "m06-cli-case-"+tc.name)
			if err := os.MkdirAll(target, 0o750); err != nil {
				t.Fatal(err)
			}
			planted := filepath.Join(target, tc.rel, "precious-bundle")
			m43a3CopyTree(t, baseRes.BackupDir, planted)
			before := m43a3SnapshotTree(t, target)
			_, stderr, code := runCLI(tc.env, tc.args(target)...)
			if code != 1 {
				t.Fatalf("M-06 CLI %s expected exit 1, got %d stderr=%s", tc.name, code, stderr)
			}
			m43a3AssertSnapshot(t, "M-06 CLI "+tc.name+" target preserved", target, before)
			if _, vErr, vCode := runCLI(nil, "verify-backup", planted); vCode != 0 {
				t.Fatalf("M-06 CLI %s planted bundle no longer verifies (code=%d): %s", tc.name, vCode, vErr)
			}
		})
	}

	// M-05 CLI: verify-backup rejects alias scratch inside bundle and does not create nested-scratch.
	t.Run("CLI_VerifyAliasScratchInsideBundle", func(t *testing.T) {
		bundleBefore := m43a3SnapshotTree(t, baseRes.BackupDir)
		aliasScratch := m43a3AliasPath(filepath.Join(baseRes.BackupDir, "nested-scratch"))
		_, stderr, code := runCLI(nil, "verify-backup", "--scratch-dir", aliasScratch, baseRes.BackupDir)
		if code != 1 {
			t.Fatalf("M-05 CLI verify-backup alias scratch expected exit 1, got %d stderr=%s", code, stderr)
		}
		m43a3AssertSnapshot(t, "M-05 CLI verify-backup bundle preserved", baseRes.BackupDir, bundleBefore)
		if _, err := os.Stat(filepath.Join(baseRes.BackupDir, "nested-scratch")); !os.IsNotExist(err) {
			t.Fatalf("M-05 CLI alias scratch created nested-scratch inside bundle")
		}
	})

	// M-05 CLI: serve/backup with alias BackupDir must fail and preserve planted bundles.
	t.Run("CLI_AliasBackupDirRejected", func(t *testing.T) {
		cliData := filepath.Join(tmp, "m05-cli-data")
		if err := os.MkdirAll(filepath.Join(cliData, "receipts"), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(cliData, "config"), 0o750); err != nil {
			t.Fatal(err)
		}
		dbPath := filepath.Join(cliData, "openportfolio.sqlite")
		st, err := db.Open(ctx, dbPath)
		if err != nil {
			t.Fatal(err)
		}
		_ = st.Close()
		reservedDir := filepath.Join(cliData, ".verify-scratch-backups")
		m43a3CopyTree(t, baseRes.BackupDir, filepath.Join(reservedDir, "bundle"))
		before := m43a3SnapshotTree(t, cliData)
		env := []string{
			"OPENPORTFOLIO_ENV=development",
			"OPENPORTFOLIO_DATA_DIR=" + cliData,
			"OPENPORTFOLIO_DB_PATH=" + dbPath,
			"OPENPORTFOLIO_RECEIPTS_DIR=" + filepath.Join(cliData, "receipts"),
			"OPENPORTFOLIO_CONFIG_DIR=" + filepath.Join(cliData, "config"),
			"OPENPORTFOLIO_BACKUP_DIR=" + m43a3AliasPath(reservedDir),
		}
		for _, sub := range []string{"backup", "serve"} {
			_, stderr, code := runCLI(env, sub)
			if code != 1 {
				t.Fatalf("M-05 CLI %s with alias reserved BackupDir expected exit 1, got %d stderr=%s", sub, code, stderr)
			}
			m43a3AssertSnapshot(t, "M-05 CLI "+sub+" alias BackupDir preserved", cliData, before)
		}
	})

	// HTTP /api/v1/admin/backups M-05 alias BackupDir, M-05 alias ConfigFiles, L-22 config-dir containment.
	t.Run("HTTPAliasAndL22BackupPaths", func(t *testing.T) {
		httpDir := filepath.Join(tmp, "m43a3-http-data")
		httpRec := filepath.Join(httpDir, "receipts")
		httpCfgDir := filepath.Join(httpDir, "config")
		if err := os.MkdirAll(httpRec, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(httpCfgDir, 0o750); err != nil {
			t.Fatal(err)
		}
		cfgFile := filepath.Join(httpCfgDir, "settings.conf")
		if err := os.WriteFile(cfgFile, []byte("timezone=Europe/Vienna\n"), 0o640); err != nil {
			t.Fatal(err)
		}
		httpDB := filepath.Join(httpDir, "openportfolio.sqlite")
		store, err := db.Open(ctx, httpDB)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		cases := []struct {
			name      string
			backupDir string
			cfgFiles  []string
			targetSub string
		}{
			{"AliasBackupDir", m43a3AliasPath(filepath.Join(httpDir, "backups")), []string{cfgFile}, ""},
			{"AliasConfigFiles", filepath.Join(httpDir, "backups"), []string{m43a3AliasPath(cfgFile)}, ""},
			{"L22ConfigSub", filepath.Join(httpCfgDir, "sub"), []string{cfgFile}, "sub"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				before := m43a3SnapshotTree(t, httpDir)
				srv, err := api.NewServer(store, api.Config{
					Environment: "development",
					BackupDir:   tc.backupDir,
					ReceiptsDir: httpRec,
					ConfigFiles: tc.cfgFiles,
				}, imports.NewAutoPdfExtractor())
				if err != nil {
					t.Fatal(err)
				}
				rr := httptest.NewRecorder()
				srv.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/v1/admin/backups", nil))
				if rr.Code != http.StatusUnprocessableEntity {
					t.Fatalf("HTTP %s expected 422, got %d body=%s", tc.name, rr.Code, rr.Body.String())
				}
				m43a3AssertSnapshot(t, "HTTP "+tc.name+" preserved data dir", httpDir, before)
				if tc.targetSub != "" {
					if _, stErr := os.Stat(filepath.Join(httpCfgDir, tc.targetSub)); !os.IsNotExist(stErr) {
						t.Fatalf("L-22 HTTP created %s despite 422", tc.targetSub)
					}
				}
			})
		}

		// Positive control: normal valid HTTP backup still succeeds.
		okDir := filepath.Join(tmp, "m43a3-http-valid-bk")
		srvOK, err := api.NewServer(store, api.Config{
			Environment: "development",
			BackupDir:   okDir,
			ReceiptsDir: httpRec,
			ConfigFiles: []string{cfgFile},
		}, imports.NewAutoPdfExtractor())
		if err != nil {
			t.Fatal(err)
		}
		rrOK := httptest.NewRecorder()
		srvOK.Handler().ServeHTTP(rrOK, httptest.NewRequest(http.MethodPost, "/api/v1/admin/backups", nil))
		if rrOK.Code != http.StatusCreated && rrOK.Code != http.StatusOK {
			t.Fatalf("positive HTTP backup expected 201/200, got %d body=%s", rrOK.Code, rrOK.Body.String())
		}
		var out struct {
			BundleID string `json:"bundleId"`
		}
		if err := json.Unmarshal(rrOK.Body.Bytes(), &out); err != nil || out.BundleID == "" {
			t.Fatalf("positive HTTP backup response missing bundleId: %v body=%s", err, rrOK.Body.String())
		}
	})
}
