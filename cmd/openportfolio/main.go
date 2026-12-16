package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"dev.openportfolio/app/internal/api"
	"dev.openportfolio/app/internal/backup"
	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/imports"
	"dev.openportfolio/app/internal/seed"
)

func main() {
	// N-21: Always route structured logs & warnings strictly to stderr so stdout remains clean machine-readable JSON.
	logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}

	switch cmd {
	case "serve":
		var serveArgs []string
		if len(os.Args) > 2 {
			serveArgs = os.Args[2:]
		}
		os.Exit(runServeCLI(serveArgs))
	case "backup":
		os.Exit(runBackupCLI(os.Args[2:]))
	case "verify-backup":
		os.Exit(runVerifyBackupCLI(os.Args[2:]))
	case "restore":
		os.Exit(runRestoreCLI(os.Args[2:]))
	case "recover-restore":
		os.Exit(runRecoverRestoreCLI(os.Args[2:]))
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q (supported: serve, backup, verify-backup, restore, recover-restore)\n", cmd)
		os.Exit(2)
	}
}

func runServeCLI(args []string) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: openportfolio serve")
		return 2
	}
	if err := runServe(); err != nil {
		slog.Error("server exited with error", "error", err.Error())
		return 1
	}
	return 0
}

func runBackupCLI(args []string) int {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: openportfolio backup")
		return 2
	}
	if err := runBackup(); err != nil {
		slog.Error("backup failed", "error", err.Error())
		return 1
	}
	return 0
}

func runServe() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// B-13: Parse strict backup policy env BEFORE lock, DB open, or HTTP listener!
	allowIncomplete, err := backup.ParseRequireAllReceiptsEnv(os.Getenv("OPENPORTFOLIO_BACKUP_REQUIRE_ALL_RECEIPTS"))
	if err != nil {
		return err
	}

	dataDir := envOr("OPENPORTFOLIO_DATA_DIR", "./data")
	dbPath := envOr("OPENPORTFOLIO_DB_PATH", filepath.Join(dataDir, "openportfolio.sqlite"))
	backupDir := envOr("OPENPORTFOLIO_BACKUP_DIR", filepath.Join(dataDir, "backups"))
	receiptsDir := envOr("OPENPORTFOLIO_RECEIPTS_DIR", filepath.Join(dataDir, "receipts"))
	configDir := envOr("OPENPORTFOLIO_CONFIG_DIR", filepath.Join(filepath.Dir(dbPath), "config"))
	listenAddr := envOr("OPENPORTFOLIO_LISTEN_ADDR", ":8080")
	tz := envOr("OPENPORTFOLIO_TIMEZONE", "Europe/Vienna")
	env := strings.ToLower(strings.TrimSpace(envOr("OPENPORTFOLIO_ENV", "production")))
	if env != "production" && env != "development" {
		return fmt.Errorf("invalid OPENPORTFOLIO_ENV %q: only 'production' or 'development' allowed", env)
	}
	authToken := strings.TrimSpace(os.Getenv("OPENPORTFOLIO_AUTH_TOKEN"))
	if env == "production" && authToken == "" {
		return errors.New("refusing to start in production mode without OPENPORTFOLIO_AUTH_TOKEN configured")
	}
	seedRequested := strings.EqualFold(strings.TrimSpace(os.Getenv("OPENPORTFOLIO_SEED_SYNTHETIC")), "true")
	if seedRequested && env != "development" {
		return errors.New("refusing OPENPORTFOLIO_SEED_SYNTHETIC=true outside explicit development mode")
	}

	// B-02 / D-04 / M-03 / M-04: Validate canonical TargetLayout, BackupDir, ScratchDir, and OPENPORTFOLIO_CONFIG_FILES
	// strictly BEFORE creating directories, acquiring lock, or running any recovery/cleanup!
	layout, err := backup.ResolveTargetLayout(dbPath, receiptsDir, configDir)
	if err != nil {
		return fmt.Errorf("invalid data directory layout: %w", err)
	}
	canonBackupDir, _, err := backup.ValidateBackupDirForLayout(layout, backupDir)
	if err != nil {
		return fmt.Errorf("invalid OPENPORTFOLIO_BACKUP_DIR: %w", err)
	}
	backupDir = canonBackupDir
	scratchDir := strings.TrimSpace(os.Getenv("OPENPORTFOLIO_VERIFY_SCRATCH_DIR"))
	if scratchDir != "" {
		if _, err := backup.ValidateScratchDir(scratchDir, layout.ReceiptsPath(), layout.ConfigPath()); err != nil {
			return fmt.Errorf("invalid OPENPORTFOLIO_VERIFY_SCRATCH_DIR: %w", err)
		}
	}
	cfgFiles := parseConfigFilesEnv()
	if err := backup.ValidateConfigFilesInLayout(layout, cfgFiles); err != nil {
		return fmt.Errorf("invalid OPENPORTFOLIO_CONFIG_FILES: %w", err)
	}

	// Acquire exclusive OS lock on canonical targetDir and execute 7-state Startup Guard (S1–S7) BEFORE opening SQLite!
	dataLock, err := backup.AcquireDataDirLock(layout.TargetDir)
	if err != nil {
		return fmt.Errorf("lock data directory: %w", err)
	}
	defer func() { _ = dataLock.Release() }()
	layout.TargetDir = dataLock.CanonicalDir()

	recRes, err := backup.PrepareDataDirForStartup(ctx, dataLock, backup.StartupOptions{
		Layout:     layout,
		BackupDir:  backupDir,
		ScratchDir: os.Getenv("OPENPORTFOLIO_VERIFY_SCRATCH_DIR"),
	})
	if err != nil {
		return fmt.Errorf("startup data integrity / restore recovery guard failed: %w", err)
	}
	if recRes.Action != "NONE" || recRes.CleanupPending {
		slog.Warn("recovered interrupted restore before startup",
			"action", recRes.Action,
			"cleanupPending", recRes.CleanupPending,
			"cleanupWarning", recRes.CleanupWarning,
		)
	}

	store, err := db.Open(ctx, layout.DBPath())
	if err != nil {
		return fmt.Errorf("open sqlite store: %w", err)
	}
	defer store.Close()

	// B-07 / D-07: Persist or adopt non-transactional installation marker (fail-closed on write error!).
	if _, err := backup.EnsureInstallationMarkerLocked(dataLock, layout); err != nil {
		return fmt.Errorf("ensure installation marker: %w", err)
	}

	syntheticEnabled := env == "development" && seedRequested
	extractor := imports.NewAutoPdfExtractor()
	if syntheticEnabled {
		if err := seed.SeedSyntheticPortfolioWithReceipts(ctx, store, extractor, layout.ReceiptsPath()); err != nil {
			return fmt.Errorf("seed synthetic portfolio: %w", err)
		}
		slog.Info("synthetic test portfolio ready", "asOf", seed.SyntheticAsOfDate)
	}
	srv, err := api.NewServer(store, api.Config{
		Environment:             env,
		AuthToken:               authToken,
		BackupDir:               backupDir,
		ReceiptsDir:             layout.ReceiptsPath(),
		ConfigFiles:             cfgFiles,
		AllowIncompleteReceipts: allowIncomplete,
		Timezone:                tz,
		SyntheticMode:           syntheticEnabled,
	}, extractor)
	if err != nil {
		return fmt.Errorf("init http server: %w", err)
	}

	httpServer := &http.Server{
		Addr:              listenAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		slog.Info("openportfolio listening",
			"addr", listenAddr,
			"pdfExtractor", extractor.BackendName(),
			"timezone", tz,
			"authEnabled", authToken != "",
			"backupStrictReceipts", !allowIncomplete,
		)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		slog.Info("shutting down openportfolio gracefully")
		shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return httpServer.Shutdown(shutCtx)
	case err := <-errCh:
		return err
	}
}

func runBackup() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// B-13: Parse strict backup policy env BEFORE lock or DB open!
	allowIncomplete, err := backup.ParseRequireAllReceiptsEnv(os.Getenv("OPENPORTFOLIO_BACKUP_REQUIRE_ALL_RECEIPTS"))
	if err != nil {
		return err
	}

	dataDir := envOr("OPENPORTFOLIO_DATA_DIR", "./data")
	dbPath := envOr("OPENPORTFOLIO_DB_PATH", filepath.Join(dataDir, "openportfolio.sqlite"))
	backupDir := envOr("OPENPORTFOLIO_BACKUP_DIR", filepath.Join(dataDir, "backups"))
	receiptsDir := envOr("OPENPORTFOLIO_RECEIPTS_DIR", filepath.Join(dataDir, "receipts"))
	configDir := envOr("OPENPORTFOLIO_CONFIG_DIR", filepath.Join(filepath.Dir(dbPath), "config"))

	// B-02 / M-03 / M-04: Complete path validation BEFORE creating targetDir, acquiring lock, or any cleanup!
	layout, err := backup.ResolveTargetLayout(dbPath, receiptsDir, configDir)
	if err != nil {
		return fmt.Errorf("invalid data directory layout: %w", err)
	}
	canonBackupDir, _, err := backup.ValidateBackupDirForLayout(layout, backupDir)
	if err != nil {
		return fmt.Errorf("invalid OPENPORTFOLIO_BACKUP_DIR: %w", err)
	}
	backupDir = canonBackupDir
	scratchDir := strings.TrimSpace(os.Getenv("OPENPORTFOLIO_VERIFY_SCRATCH_DIR"))
	if scratchDir != "" {
		if _, err := backup.ValidateScratchDir(scratchDir, layout.ReceiptsPath(), layout.ConfigPath()); err != nil {
			return fmt.Errorf("invalid OPENPORTFOLIO_VERIFY_SCRATCH_DIR: %w", err)
		}
	}
	cfgFiles := parseConfigFilesEnv()
	if err := backup.ValidateConfigFilesInLayout(layout, cfgFiles); err != nil {
		return fmt.Errorf("invalid OPENPORTFOLIO_CONFIG_FILES: %w", err)
	}

	dataLock, err := backup.AcquireDataDirLock(layout.TargetDir)
	if err != nil {
		return fmt.Errorf("lock data directory: %w", err)
	}
	defer func() { _ = dataLock.Release() }()
	layout.TargetDir = dataLock.CanonicalDir()

	recRes, err := backup.PrepareDataDirForStartup(ctx, dataLock, backup.StartupOptions{
		Layout:     layout,
		BackupDir:  backupDir,
		ScratchDir: os.Getenv("OPENPORTFOLIO_VERIFY_SCRATCH_DIR"),
	})
	if err != nil {
		return fmt.Errorf("recover interrupted restore: %w", err)
	}
	if recRes.Action != "NONE" || recRes.CleanupPending {
		slog.Warn("recovered interrupted restore before backup",
			"action", recRes.Action,
			"cleanupPending", recRes.CleanupPending,
			"cleanupWarning", recRes.CleanupWarning,
		)
	}

	store, err := db.Open(ctx, layout.DBPath())
	if err != nil {
		return err
	}
	defer store.Close()

	if _, err := backup.EnsureInstallationMarkerLocked(dataLock, layout); err != nil {
		return fmt.Errorf("ensure installation marker: %w", err)
	}

	res, err := backup.CreateBackup(ctx, store, backup.Options{
		BackupRootDir:           backupDir,
		ReceiptsDir:             layout.ReceiptsPath(),
		ConfigFiles:             cfgFiles,
		AllowIncompleteReceipts: allowIncomplete,
		ScratchDir:              os.Getenv("OPENPORTFOLIO_VERIFY_SCRATCH_DIR"),
	})
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(res)
}

func runVerifyBackupCLI(args []string) int {
	fs := flag.NewFlagSet("verify-backup", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	scratchDir := fs.String("scratch-dir", os.Getenv("OPENPORTFOLIO_VERIFY_SCRATCH_DIR"), "writable scratch directory outside bundle")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: openportfolio verify-backup [--scratch-dir <dir>] <backup-dir>")
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	m, err := backup.VerifyBackupWithOptions(ctx, fs.Arg(0), backup.VerifyOptions{
		ScratchDir: *scratchDir,
	})
	if err != nil {
		slog.Error("backup verification failed", "error", err.Error())
		return 1
	}
	_ = json.NewEncoder(os.Stdout).Encode(m)
	return 0
}

func runRestoreCLI(args []string) int {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	dryRun := fs.Bool("dry-run", false, "inspect bundle and target read-only and print RestorePlan JSON without mutating target")
	confirmPlan := fs.String("confirm-plan", "", "64-hex planDigest from --dry-run (mandatory when overriding any blocker)")
	allowIncomplete := fs.Bool("allow-incomplete-bundle", false, "explicitly allow restoring an incomplete backup bundle (requires --confirm-plan)")
	allowRemoveReceipts := fs.Bool("allow-remove-target-receipts", false, "explicitly allow removing existing target receipts absent from bundle (requires --confirm-plan)")
	allowReplaceReceipts := fs.Bool("allow-replace-target-receipts", false, "explicitly allow replacing modified target receipts (requires --confirm-plan)")
	allowRemoveConfig := fs.Bool("allow-remove-target-config", false, "explicitly allow removing existing target config files absent from bundle (requires --confirm-plan)")
	allowReplaceConfig := fs.Bool("allow-replace-target-config", false, "explicitly allow replacing modified target config files (requires --confirm-plan)")
	repairInstallMarker := fs.Bool("repair-install-marker", false, "explicitly repair a corrupt installation marker after committed restore (requires --confirm-plan)")
	scratchDir := fs.String("scratch-dir", os.Getenv("OPENPORTFOLIO_VERIFY_SCRATCH_DIR"), "writable scratch directory for bundle verification")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() < 2 || fs.NArg() > 4 {
		fmt.Fprintln(os.Stderr, "usage: openportfolio restore [--dry-run] [--confirm-plan <sha256>] [--allow-incomplete-bundle] [--allow-remove-target-receipts] [--allow-replace-target-receipts] [--allow-remove-target-config] [--allow-replace-target-config] [--repair-install-marker] [--scratch-dir <dir>] <backup-dir> <target-db-path> [target-receipts-dir] [target-config-dir]")
		return 2
	}
	opts := backup.RestoreOptions{
		BackupDir:                       fs.Arg(0),
		TargetDBPath:                    fs.Arg(1),
		ScratchDir:                      *scratchDir,
		ExpectedPlanDigest:              *confirmPlan,
		AllowIncompleteRestore:          *allowIncomplete,
		AllowRemoveTargetReceipts:       *allowRemoveReceipts,
		AllowReplaceTargetReceipts:      *allowReplaceReceipts,
		AllowRemoveTargetConfig:         *allowRemoveConfig,
		AllowReplaceTargetConfig:        *allowReplaceConfig,
		AllowRepairCorruptInstallMarker: *repairInstallMarker,
	}
	if fs.NArg() >= 3 {
		opts.TargetReceiptsDir = fs.Arg(2)
	}
	if fs.NArg() >= 4 {
		opts.TargetConfigDir = fs.Arg(3)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if *dryRun {
		plan, err := backup.PlanRestore(ctx, opts)
		if err != nil {
			slog.Error("restore dry-run failed", "error", err.Error())
			return 1
		}
		_ = json.NewEncoder(os.Stdout).Encode(plan)
		if !plan.RestoreAllowed {
			return 3
		}
		return 0
	}

	res, err := backup.RestoreFullDetailed(ctx, opts)
	if err != nil {
		slog.Error("restore failed", "error", err.Error())
		return 1
	}
	_ = json.NewEncoder(os.Stdout).Encode(res)
	return 0
}

func runRecoverRestoreCLI(args []string) int {
	fs := flag.NewFlagSet("recover-restore", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	legacyMode := fs.Bool("legacy", false, "inspect legacy M4.1e/M4.2 restore artifacts read-only (only cleans safe L0 .restore-stage-* dirs)")
	repairMarker := fs.Bool("repair-install-marker", false, "repair a corrupt .openportfolio.installation.json after verifying active DB is healthy")
	dbFile := fs.String("db-file", "openportfolio.sqlite", "expected active SQLite database filename inside targetDir")
	receiptsDir := fs.String("receipts-dir", "receipts", "expected active receipts directory name inside targetDir")
	configDir := fs.String("config-dir", "config", "expected active config directory name inside targetDir")
	scratchDir := fs.String("scratch-dir", os.Getenv("OPENPORTFOLIO_VERIFY_SCRATCH_DIR"), "writable scratch directory for verification")
	backupDir := fs.String("backup-dir", os.Getenv("OPENPORTFOLIO_BACKUP_DIR"), "configured backup root directory (protected from cleanup)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: openportfolio recover-restore [--legacy] [--repair-install-marker] [--db-file <name>] [--receipts-dir <name>] [--config-dir <name>] [--scratch-dir <dir>] [--backup-dir <dir>] <target-data-dir>")
		return 2
	}
	targetDir := fs.Arg(0)

	layout, err := backup.ResolveTargetLayoutFromDir(targetDir, *dbFile, *receiptsDir, *configDir)
	if err != nil {
		slog.Error("invalid target layout", "error", err.Error())
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if *legacyMode {
		report, err := backup.InspectLegacyRestoreArtifactsWithOptions(ctx, backup.LegacyInspectionOptions{
			Layout:         layout,
			BackupDir:      *backupDir,
			CleanSafeStage: true,
		})
		_ = json.NewEncoder(os.Stdout).Encode(report)
		if err != nil {
			slog.Error("legacy restore inspection requires manual recovery", "error", err.Error())
			return 1
		}
		return 0
	}

	if *repairMarker {
		marker, err := backup.RepairInstallationMarker(ctx, layout)
		if err != nil {
			slog.Error("installation marker repair failed", "error", err.Error())
			return 1
		}
		_ = json.NewEncoder(os.Stdout).Encode(marker)
		return 0
	}

	res, err := backup.RecoverInterruptedRestoreWithOptions(ctx, backup.RecoveryOptions{
		Layout:     layout,
		BackupDir:  *backupDir,
		ScratchDir: *scratchDir,
	})
	if err != nil {
		slog.Error("restore recovery failed", "error", err.Error())
		return 1
	}
	_ = json.NewEncoder(os.Stdout).Encode(res)
	return 0
}

func parseConfigFilesEnv() []string {
	var cfgFiles []string
	if rawCfg := strings.TrimSpace(os.Getenv("OPENPORTFOLIO_CONFIG_FILES")); rawCfg != "" {
		for _, part := range strings.Split(rawCfg, ",") {
			if p := strings.TrimSpace(part); p != "" {
				cfgFiles = append(cfgFiles, p)
			}
		}
	}
	return cfgFiles
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
