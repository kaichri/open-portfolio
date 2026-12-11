package db

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"dev.openportfolio/app/internal/domain"
	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Store manages a single-writer + concurrent-reader SQLite WAL database with strict PRAGMAs.
type Store struct {
	path    string
	writeDB *sql.DB
	readDB  *sql.DB
	writeMu sync.Mutex // Coordinates Go-level BEGIN IMMEDIATE transactions cleanly across goroutines
}

// Open opens (or creates) a local SQLite database with WAL, FULL sync, foreign_keys, and runs migrations.
// SQLite must reside on a local filesystem (never SMB/NFS).
func Open(ctx context.Context, dbPath string) (*Store, error) {
	if strings.TrimSpace(dbPath) == "" {
		return nil, fmt.Errorf("database path must not be empty")
	}
	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, fmt.Errorf("resolve db path: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(absPath), 0o750); err != nil {
		return nil, fmt.Errorf("create db directory: %w", err)
	}

	writeDSN := buildDSN(absPath, false)
	writeDB, err := sql.Open("sqlite", writeDSN)
	if err != nil {
		return nil, fmt.Errorf("open write db: %w", err)
	}
	// Single serialized writer prevents SQLITE_BUSY write-lock thrashing.
	writeDB.SetMaxOpenConns(1)
	writeDB.SetMaxIdleConns(1)
	writeDB.SetConnMaxLifetime(0)

	if err := verifyWriteConnection(ctx, writeDB); err != nil {
		_ = writeDB.Close()
		return nil, err
	}

	s := &Store{
		path:    absPath,
		writeDB: writeDB,
	}

	if err := s.Migrate(ctx); err != nil {
		_ = writeDB.Close()
		return nil, fmt.Errorf("run migrations: %w", err)
	}

	readDSN := buildDSN(absPath, true)
	readDB, err := sql.Open("sqlite", readDSN)
	if err != nil {
		_ = writeDB.Close()
		return nil, fmt.Errorf("open read db: %w", err)
	}
	readDB.SetMaxOpenConns(4)
	readDB.SetMaxIdleConns(2)
	readDB.SetConnMaxLifetime(0)

	if err := verifyReadConnection(ctx, readDB); err != nil {
		_ = readDB.Close()
		_ = writeDB.Close()
		return nil, err
	}

	s.readDB = readDB
	return s, nil
}

// buildDSN configures connection-level PRAGMAs applied automatically to every new SQLite connection.
func buildDSN(absPath string, readOnly bool) string {
	// Convert Windows backslashes to forward slashes for file: URI safety.
	uriPath := filepath.ToSlash(absPath)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	u := url.URL{
		Scheme: "file",
		Path:   uriPath,
	}
	q := u.Query()
	if readOnly {
		q.Add("mode", "ro")
	} else {
		q.Add("mode", "rwc")
	}
	// modernc.org/sqlite executes each _pragma parameter on every newly opened connection.
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "synchronous(FULL)")
	q.Add("_pragma", "temp_store(MEMORY)")
	q.Add("_pragma", "wal_autocheckpoint(1000)")
	if !readOnly {
		q.Add("_pragma", "journal_mode(WAL)")
		q.Add("_txlock", "immediate")
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func verifyWriteConnection(ctx context.Context, db *sql.DB) error {
	var journalMode string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journalMode); err != nil {
		return fmt.Errorf("verify journal_mode: %w", err)
	}
	if !strings.EqualFold(journalMode, "wal") {
		return fmt.Errorf("expected journal_mode=wal, got %q", journalMode)
	}
	var fk int
	if err := db.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fk); err != nil {
		return fmt.Errorf("verify foreign_keys: %w", err)
	}
	if fk != 1 {
		return fmt.Errorf("expected foreign_keys=1, got %d", fk)
	}
	var syncMode int
	if err := db.QueryRowContext(ctx, "PRAGMA synchronous").Scan(&syncMode); err != nil {
		return fmt.Errorf("verify synchronous: %w", err)
	}
	if syncMode != 2 { // 2 = FULL
		return fmt.Errorf("expected synchronous=FULL (2), got %d", syncMode)
	}
	return nil
}

func verifyReadConnection(ctx context.Context, db *sql.DB) error {
	var fk int
	if err := db.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fk); err != nil {
		return fmt.Errorf("verify read foreign_keys: %w", err)
	}
	if fk != 1 {
		return fmt.Errorf("expected read foreign_keys=1, got %d", fk)
	}
	return nil
}

// Path returns the absolute path of the SQLite database file.
func (s *Store) Path() string { return s.path }

// ReadDB returns the read-only connection pool for concurrent queries.
func (s *Store) ReadDB() *sql.DB { return s.readDB }

// WriteDB returns the serialized write connection pool (prefer WithWriteTx for writes).
func (s *Store) WriteDB() *sql.DB { return s.writeDB }

// Close cleanly closes read and write pools after a passive WAL checkpoint.
func (s *Store) Close() error {
	var firstErr error
	if s.readDB != nil {
		if err := s.readDB.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if s.writeDB != nil {
		_, _ = s.writeDB.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
		if err := s.writeDB.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// WithWriteTx runs fn inside an atomic BEGIN IMMEDIATE transaction with controlled SQLITE_BUSY retries.
func (s *Store) WithWriteTx(ctx context.Context, fn func(ctx context.Context, tx *sql.Tx) error) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	const maxAttempts = 6
	backoff := 20 * time.Millisecond

	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		err := s.runImmediateTx(ctx, fn)
		if err == nil {
			return nil
		}
		if !IsBusyError(err) || attempt == maxAttempts {
			if IsBusyError(err) {
				return domain.BusyError("SQLITE_BUSY", "database temporarily busy, please retry", err)
			}
			return err
		}
		lastErr = err
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
			backoff *= 2
		}
	}
	return lastErr
}

func (s *Store) runImmediateTx(ctx context.Context, fn func(ctx context.Context, tx *sql.Tx) error) error {
	// Because the write DSN specifies _txlock=immediate, BeginTx issues BEGIN IMMEDIATE.
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(ctx, tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		_ = tx.Rollback()
		return err
	}
	return nil
}

// IsBusyError reports whether err is a transient SQLITE_BUSY or SQLITE_LOCKED error.
func IsBusyError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "sqlite_busy") ||
		strings.Contains(msg, "database is locked") ||
		strings.Contains(msg, "database table is locked") ||
		strings.Contains(msg, "sqlite_locked")
}

// CheckpointTruncate bounds WAL growth explicitly after backups or shutdown.
func (s *Store) CheckpointTruncate(ctx context.Context) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.writeDB.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)")
	return err
}

// DefaultWALThresholdBytes avoids unnecessary fsync/truncate I/O on small writes
// while guaranteeing the WAL file stays bounded on a shared NAS.
const DefaultWALThresholdBytes int64 = 4 * 1024 * 1024 // 4 MiB

// WALSizeBytes returns the current size of the SQLite -wal file (0 if absent).
func (s *Store) WALSizeBytes() int64 {
	st, err := os.Stat(s.path + "-wal")
	if err != nil {
		return 0
	}
	return st.Size()
}

// CheckpointIfWALExceeds runs PRAGMA wal_checkpoint(TRUNCATE) only when the WAL file exceeds thresholdBytes,
// minimizing unnecessary disk I/O on a shared Synology NAS while preventing unbounded WAL growth.
func (s *Store) CheckpointIfWALExceeds(ctx context.Context, thresholdBytes int64) (bool, error) {
	if thresholdBytes <= 0 {
		thresholdBytes = DefaultWALThresholdBytes
	}
	if s.WALSizeBytes() < thresholdBytes {
		return false, nil
	}
	return true, s.CheckpointTruncate(ctx)
}

// Migrate applies all embedded versioned SQL migrations in order and verifies checksums of existing ones.
func (s *Store) Migrate(ctx context.Context) error {
	if _, err := s.writeDB.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version     INTEGER PRIMARY KEY,
			name        TEXT NOT NULL,
			checksum    TEXT NOT NULL CHECK (length(checksum) = 64),
			applied_at  TEXT NOT NULL
		) STRICT
	`); err != nil {
		return fmt.Errorf("create schema_migrations table: %w", err)
	}

	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		return fmt.Errorf("read embedded migrations: %w", err)
	}

	type migration struct {
		version int
		name    string
		sql     string
		sum     string
	}
	var list []migration
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		parts := strings.SplitN(entry.Name(), "_", 2)
		if len(parts) < 2 {
			return fmt.Errorf("invalid migration filename %q", entry.Name())
		}
		ver, err := strconv.Atoi(parts[0])
		if err != nil {
			return fmt.Errorf("parse migration version in %q: %w", entry.Name(), err)
		}
		raw, err := migrationsFS.ReadFile("migrations/" + entry.Name())
		if err != nil {
			return fmt.Errorf("read migration %q: %w", entry.Name(), err)
		}
		list = append(list, migration{
			version: ver,
			name:    entry.Name(),
			sql:     string(raw),
			sum:     domain.SHA256Hex(raw),
		})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].version < list[j].version })

	for _, m := range list {
		var existingSum string
		err := s.writeDB.QueryRowContext(ctx, "SELECT checksum FROM schema_migrations WHERE version = ?", m.version).Scan(&existingSum)
		if err == nil {
			if existingSum != m.sum {
				return fmt.Errorf("migration %d (%s) checksum mismatch: applied=%s current=%s", m.version, m.name, existingSum, m.sum)
			}
			continue
		}
		if err != sql.ErrNoRows {
			return fmt.Errorf("check migration %d: %w", m.version, err)
		}

		tx, err := s.writeDB.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin migration %d: %w", m.version, err)
		}
		if _, err := tx.ExecContext(ctx, m.sql); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("apply migration %d (%s): %w", m.version, m.name, err)
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO schema_migrations (version, name, checksum, applied_at) VALUES (?, ?, ?, ?)",
			m.version, m.name, m.sum, time.Now().UTC().Format(time.RFC3339Nano),
		); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("record migration %d: %w", m.version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migration %d: %w", m.version, err)
		}
	}
	return nil
}
