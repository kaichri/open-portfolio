package main

import (
	"context"
	"encoding/json"
	"errors"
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
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}

	switch cmd {
	case "serve":
		if err := runServe(); err != nil {
			slog.Error("server exited with error", "error", err.Error())
			os.Exit(1)
		}
	case "backup":
		if err := runBackup(); err != nil {
			slog.Error("backup failed", "error", err.Error())
			os.Exit(1)
		}
	case "verify-backup":
		if len(os.Args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: openportfolio verify-backup <backup-dir>")
			os.Exit(2)
		}
		m, err := backup.VerifyBackup(context.Background(), os.Args[2])
		if err != nil {
			slog.Error("backup verification failed", "error", err.Error())
			os.Exit(1)
		}
		_ = json.NewEncoder(os.Stdout).Encode(m)
	case "restore":
		if len(os.Args) < 4 {
			fmt.Fprintln(os.Stderr, "usage: openportfolio restore <backup-dir> <target-db-path> [target-receipts-dir] [target-config-dir]")
			os.Exit(2)
		}
		opts := backup.RestoreOptions{
			BackupDir:    os.Args[2],
			TargetDBPath: os.Args[3],
		}
		if len(os.Args) >= 5 {
			opts.TargetReceiptsDir = os.Args[4]
		}
		if len(os.Args) >= 6 {
			opts.TargetConfigDir = os.Args[5]
		}
		m, err := backup.RestoreFull(context.Background(), opts)
		if err != nil {
			slog.Error("restore failed", "error", err.Error())
			os.Exit(1)
		}
		_ = json.NewEncoder(os.Stdout).Encode(m)
	case "recover-restore":
		if len(os.Args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: openportfolio recover-restore <target-data-dir>")
			os.Exit(2)
		}
		action, err := backup.RecoverInterruptedRestore(context.Background(), os.Args[2])
		if err != nil {
			slog.Error("restore recovery failed", "error", err.Error())
			os.Exit(1)
		}
		_ = json.NewEncoder(os.Stdout).Encode(map[string]string{"action": action})
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q (supported: serve, backup, verify-backup, restore, recover-restore)\n", cmd)
		os.Exit(2)
	}
}

func runServe() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	dataDir := envOr("OPENPORTFOLIO_DATA_DIR", "./data")
	dbPath := envOr("OPENPORTFOLIO_DB_PATH", filepath.Join(dataDir, "openportfolio.sqlite"))
	backupDir := envOr("OPENPORTFOLIO_BACKUP_DIR", filepath.Join(dataDir, "backups"))
	receiptsDir := envOr("OPENPORTFOLIO_RECEIPTS_DIR", filepath.Join(dataDir, "receipts"))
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

	// Acquire exclusive OS lock on target DB directory and recover any interrupted offline restore BEFORE opening SQLite (K13).
	dbDir := filepath.Dir(dbPath)
	dataLock, err := backup.AcquireDataDirLock(dbDir)
	if err != nil {
		return fmt.Errorf("lock data directory: %w", err)
	}
	defer func() { _ = dataLock.Release() }()
	if action, err := backup.RecoverInterruptedRestoreLocked(ctx, dbDir); err != nil {
		return fmt.Errorf("recover interrupted restore: %w", err)
	} else if action != "NONE" {
		slog.Warn("recovered interrupted restore before startup", "action", action)
	}

	store, err := db.Open(ctx, dbPath)
	if err != nil {
		return fmt.Errorf("open sqlite store: %w", err)
	}
	defer store.Close()

	syntheticEnabled := env == "development" && seedRequested
	extractor := imports.NewAutoPdfExtractor()
	if syntheticEnabled {
		if err := seed.SeedSyntheticPortfolio(ctx, store, extractor); err != nil {
			return fmt.Errorf("seed synthetic portfolio: %w", err)
		}
		slog.Info("synthetic test portfolio ready", "asOf", seed.SyntheticAsOfDate)
	}
	srv, err := api.NewServer(store, api.Config{
		Environment:   env,
		AuthToken:     authToken,
		BackupDir:     backupDir,
		ReceiptsDir:   receiptsDir,
		ConfigFiles:   parseConfigFilesEnv(),
		Timezone:      tz,
		SyntheticMode: syntheticEnabled,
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
	ctx := context.Background()
	dataDir := envOr("OPENPORTFOLIO_DATA_DIR", "./data")
	dbPath := envOr("OPENPORTFOLIO_DB_PATH", filepath.Join(dataDir, "openportfolio.sqlite"))
	backupDir := envOr("OPENPORTFOLIO_BACKUP_DIR", filepath.Join(dataDir, "backups"))
	receiptsDir := envOr("OPENPORTFOLIO_RECEIPTS_DIR", filepath.Join(dataDir, "receipts"))

	// Acquire exclusive OS lock on target DB directory and recover any interrupted offline restore BEFORE opening SQLite (K13).
	dbDir := filepath.Dir(dbPath)
	dataLock, err := backup.AcquireDataDirLock(dbDir)
	if err != nil {
		return fmt.Errorf("lock data directory: %w", err)
	}
	defer func() { _ = dataLock.Release() }()
	if action, err := backup.RecoverInterruptedRestoreLocked(ctx, dbDir); err != nil {
		return fmt.Errorf("recover interrupted restore: %w", err)
	} else if action != "NONE" {
		slog.Warn("recovered interrupted restore before startup", "action", action)
	}

	store, err := db.Open(ctx, dbPath)
	if err != nil {
		return err
	}
	defer store.Close()

	reqAllReceipts := strings.EqualFold(strings.TrimSpace(os.Getenv("OPENPORTFOLIO_BACKUP_REQUIRE_ALL_RECEIPTS")), "true")
	res, err := backup.CreateBackup(ctx, store, backup.Options{
		BackupRootDir:            backupDir,
		ReceiptsDir:              receiptsDir,
		ConfigFiles:              parseConfigFilesEnv(),
		RequireAllImportReceipts: reqAllReceipts,
	})
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(res)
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
