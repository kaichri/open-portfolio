package db

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"log/slog"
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
	path      string
	writeDB   *sql.DB
	readDB    *sql.DB
	writeMu   sync.Mutex // Coordinates Go-level BEGIN IMMEDIATE transactions cleanly across goroutines
	closeOnce sync.Once
	closeErr  error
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
	var ver string
	if err := db.QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&ver); err != nil {
		return fmt.Errorf("verify sqlite_version: %w", err)
	}
	if !sqliteVersionAtLeast(ver, 3, 51, 3) {
		return fmt.Errorf("unsupported sqlite runtime %q: require >= 3.51.3 for WAL-reset fix (K43)", ver)
	}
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
	var busyTimeout int
	if err := db.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
		return fmt.Errorf("verify busy_timeout: %w", err)
	}
	if busyTimeout < 5000 {
		return fmt.Errorf("expected busy_timeout>=5000, got %d", busyTimeout)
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
	var busyTimeout int
	if err := db.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
		return fmt.Errorf("verify read busy_timeout: %w", err)
	}
	if busyTimeout < 5000 {
		return fmt.Errorf("expected read busy_timeout>=5000, got %d", busyTimeout)
	}
	return nil
}

func sqliteVersionAtLeast(actual string, minMaj, minMin, minPat int) bool {
	parts := strings.Split(strings.TrimSpace(actual), ".")
	if len(parts) < 3 {
		return false
	}
	maj, err1 := strconv.Atoi(parts[0])
	min, err2 := strconv.Atoi(parts[1])
	pat, err3 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil || err3 != nil {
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

// SQLiteVersion returns the active SQLite runtime version string.
func (s *Store) SQLiteVersion(ctx context.Context) (string, error) {
	var ver string
	err := s.readDB.QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&ver)
	return ver, err
}

// BumpInputRevisionTx atomically increments the persistent monotonic domain input_revision
// inside the caller's write transaction. Cache-only writes must never call this.
func BumpInputRevisionTx(ctx context.Context, tx *sql.Tx) (int64, error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var rev int64
	err := tx.QueryRowContext(ctx, `
		UPDATE domain_state
		SET input_revision = input_revision + 1, updated_at = ?
		WHERE id = 1
		RETURNING input_revision
	`, now).Scan(&rev)
	if err != nil {
		return 0, fmt.Errorf("bump domain input_revision: %w", err)
	}
	return rev, nil
}

// InputRevisionTx reads the current persistent domain input_revision using any transaction or DB handle.
func InputRevisionTx(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (int64, error) {
	var rev int64
	if err := q.QueryRowContext(ctx, `SELECT input_revision FROM domain_state WHERE id = 1`).Scan(&rev); err != nil {
		return 0, fmt.Errorf("read domain input_revision: %w", err)
	}
	return rev, nil
}

// WithReadTx runs fn inside a consistent read-only SQLite snapshot transaction on a single read connection (K11).
func (s *Store) WithReadTx(ctx context.Context, fn func(ctx context.Context, tx *sql.Tx) error) error {
	tx, err := s.readDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	return fn(ctx, tx)
}

// WithWriterLock serializes non-transactional writer operations (such as VACUUM INTO + receipt snapshotting)
// against all active WithWriteTx callers so backup snapshots stay consistent with committed metadata (K13).
func (s *Store) WithWriterLock(ctx context.Context, fn func(writeDB *sql.DB) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	return fn(s.writeDB)
}

// EmbeddedMigration describes a versioned embedded SQL schema migration.
type EmbeddedMigration struct {
	Version  int
	Name     string
	SQL      string
	Checksum string
}

// LoadEmbeddedMigrations returns all embedded SQL migrations sorted by version ascending.
func LoadEmbeddedMigrations() ([]EmbeddedMigration, error) {
	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		return nil, fmt.Errorf("read embedded migrations: %w", err)
	}
	var list []EmbeddedMigration
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		parts := strings.SplitN(entry.Name(), "_", 2)
		if len(parts) < 2 {
			return nil, fmt.Errorf("invalid migration filename %q", entry.Name())
		}
		ver, err := strconv.Atoi(parts[0])
		if err != nil {
			return nil, fmt.Errorf("parse migration version in %q: %w", entry.Name(), err)
		}
		raw, err := migrationsFS.ReadFile("migrations/" + entry.Name())
		if err != nil {
			return nil, fmt.Errorf("read migration %q: %w", entry.Name(), err)
		}
		list = append(list, EmbeddedMigration{
			Version:  ver,
			Name:     entry.Name(),
			SQL:      string(raw),
			Checksum: domain.SHA256Hex(raw),
		})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Version < list[j].Version })
	return list, nil
}

// MigrationValidationResult captures full schema_migrations verification against embedded migrations (D-06).
type MigrationValidationResult struct {
	Count        int
	MaxVersion   int
	MaxSupported int
	TooNew       bool
	Mismatch     string // non-empty when schema_migrations has gaps, wrong names, or wrong checksums
}

// ValidateAppliedMigrations verifies schema_migrations on an open SQLite handle against all embedded migrations:
// - contiguous versions starting at 1 (no gaps),
// - exact migration name and SHA-256 checksum for every applied version <= maxSupported,
// - classifies maxVersion > maxSupported distinctly via TooNew=true (SCHEMA_VERSION_TOO_NEW, not CORRUPT).
func ValidateAppliedMigrations(ctx context.Context, conn *sql.DB) (MigrationValidationResult, error) {
	embedded, err := LoadEmbeddedMigrations()
	if err != nil {
		return MigrationValidationResult{}, err
	}
	byVer := make(map[int]EmbeddedMigration, len(embedded))
	maxSupported := 0
	for _, m := range embedded {
		byVer[m.Version] = m
		if m.Version > maxSupported {
			maxSupported = m.Version
		}
	}
	res := MigrationValidationResult{MaxSupported: maxSupported}

	rows, err := conn.QueryContext(ctx, "SELECT version, name, checksum FROM schema_migrations ORDER BY version ASC")
	if err != nil {
		return res, err
	}
	defer rows.Close()

	expectedVer := 1
	for rows.Next() {
		var ver int
		var name, sum string
		if err := rows.Scan(&ver, &name, &sum); err != nil {
			return res, err
		}
		res.Count++
		if ver > res.MaxVersion {
			res.MaxVersion = ver
		}
		if ver > maxSupported {
			res.TooNew = true
			continue
		}
		if ver != expectedVer {
			res.Mismatch = fmt.Sprintf("non-contiguous schema_migrations: expected version %d, found %d", expectedVer, ver)
			return res, nil
		}
		exp, ok := byVer[ver]
		if !ok {
			res.Mismatch = fmt.Sprintf("unknown schema migration version %d", ver)
			return res, nil
		}
		if name != exp.Name {
			res.Mismatch = fmt.Sprintf("migration %d name mismatch: applied=%q expected=%q", ver, name, exp.Name)
			return res, nil
		}
		if sum != exp.Checksum {
			res.Mismatch = fmt.Sprintf("migration %d (%s) checksum mismatch", ver, name)
			return res, nil
		}
		expectedVer++
	}
	if err := rows.Err(); err != nil {
		return res, err
	}
	if res.Count == 0 {
		res.Mismatch = "schema_migrations contains zero applied migrations"
	}
	return res, nil
}

// MaxSupportedMigrationVersion returns the highest versioned SQL migration embedded in this binary (K13).
func MaxSupportedMigrationVersion() (int, error) {
	list, err := LoadEmbeddedMigrations()
	if err != nil {
		return 0, err
	}
	maxVer := 0
	for _, m := range list {
		if m.Version > maxVer {
			maxVer = m.Version
		}
	}
	return maxVer, nil
}

// InputRevision returns the current persistent domain input_revision.
func (s *Store) InputRevision(ctx context.Context) (int64, error) {
	return InputRevisionTx(ctx, s.readDB)
}

// Path returns the absolute path of the SQLite database file.
func (s *Store) Path() string { return s.path }

// ReadDB returns the read-only connection pool for concurrent queries.
func (s *Store) ReadDB() *sql.DB { return s.readDB }

// WriteDB returns the serialized write connection pool (prefer WithWriteTx for writes).
func (s *Store) WriteDB() *sql.DB { return s.writeDB }

// Close cleanly closes read and write pools after inspecting a TRUNCATE WAL checkpoint.
// Repeated calls are idempotent and return the first error.
func (s *Store) Close() error {
	s.closeOnce.Do(func() {
		var firstErr error
		if s.readDB != nil {
			if err := s.readDB.Close(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		if s.writeDB != nil {
			var busy, logFrames, checkpointed int
			if err := s.writeDB.QueryRow("PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logFrames, &checkpointed); err != nil {
				slog.Warn("wal checkpoint on close failed", "errorType", fmt.Sprintf("%T", err))
			} else if busy != 0 {
				slog.Warn("wal checkpoint on close was busy", "busy", busy, "logFrames", logFrames, "checkpointedFrames", checkpointed)
			}
			if err := s.writeDB.Close(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		s.closeErr = firstErr
	})
	return s.closeErr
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

// CheckpointResult captures all three columns returned by PRAGMA wal_checkpoint(...).
type CheckpointResult struct {
	Busy               int
	LogFrames          int
	CheckpointedFrames int
}

// CheckpointTruncateResult runs PRAGMA wal_checkpoint(TRUNCATE) and returns its busy/log/checkpointed counters.
func (s *Store) CheckpointTruncateResult(ctx context.Context) (CheckpointResult, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	var res CheckpointResult
	if err := s.writeDB.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(
		&res.Busy, &res.LogFrames, &res.CheckpointedFrames,
	); err != nil {
		return res, fmt.Errorf("wal_checkpoint(TRUNCATE): %w", err)
	}
	if res.Busy != 0 {
		slog.Warn("wal_checkpoint(TRUNCATE) incomplete due to active reader/writer",
			"busy", res.Busy, "logFrames", res.LogFrames, "checkpointedFrames", res.CheckpointedFrames)
	}
	return res, nil
}

// CheckpointTruncate bounds WAL growth explicitly after backups or shutdown.
func (s *Store) CheckpointTruncate(ctx context.Context) error {
	_, err := s.CheckpointTruncateResult(ctx)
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
