package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/domain"
	_ "modernc.org/sqlite"
)

// SQLiteHealth is the Tri-State (+ SchemaTooNew) classification of Scratch-only SQLite verification (D-06, B-08).
type SQLiteHealth string

const (
	SQLiteHealthHealthy               SQLiteHealth = "HEALTHY"
	SQLiteHealthCorrupt               SQLiteHealth = "CORRUPT"
	SQLiteHealthIncomplete            SQLiteHealth = "VERIFICATION_INCOMPLETE"
	SQLiteHealthSchemaTooNew          SQLiteHealth = "SCHEMA_VERSION_TOO_NEW"
	SQLiteHealthUninitializedBootstrap SQLiteHealth = "UNINITIALIZED_BOOTSTRAP"
)

type sqliteInspection struct {
	sqliteVersion       string
	maxMigrationVersion int
	migrationCount      int
	inputRevision       int64
	ledgerEventCount    int
	importDocuments     map[string]string // docID -> sha256_hash
}

type sqliteScratchResult struct {
	Health      SQLiteHealth
	Inspection  sqliteInspection
	DBHash      string
	WALHash     string
	JournalHash string
	HadWAL      bool
	HadJournal  bool
	Reason      string
	Err         error
}

// checkSQLiteHeader inspects the 100-byte SQLite header without opening SQLite.
// Returns validMagic=true for "SQLite format 3\x00" and isWAL=true if file format write/read version == 2 (D-01).
func checkSQLiteHeader(root *os.Root, rel string) (size int64, validMagic bool, isWAL bool, err error) {
	info, err := root.Lstat(rel)
	if err != nil {
		return 0, false, false, err
	}
	size = info.Size()
	if size < 100 {
		return size, false, false, nil
	}
	f, err := root.Open(rel)
	if err != nil {
		return size, false, false, err
	}
	defer f.Close()
	var hdr [100]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return size, false, false, err
	}
	validMagic = string(hdr[:16]) == "SQLite format 3\x00"
	isWAL = validMagic && (hdr[18] == 2 || hdr[19] == 2)
	return size, validMagic, isWAL, nil
}

// verifySQLiteOnScratch executes 100% non-destructive SQLite verification on an isolated scratch copy (B-05, D-01, D-06, D-11).
// NEVER opens source DB/WAL/Journal/SHM in-place (not even mode=ro).
// - When allowSidecars == false (backup bundles per D-01): rejects WAL-header DBs and any -wal/-journal sidecars.
// - When allowSidecars == true (active/prev/legacy generations): copies DB + present -wal/-journal atomically
//   using pre-copy + post-copy multi-file source hash binding (D-11), ignores derived -shm, opens mode=rw in scratch,
//   runs integrity_check, foreign_key_check, full embedded migration checksum validation (D-06), domain_state,
//   ledger_events, and import_documents (fail-closed on query error).
func verifySQLiteOnScratch(
	ctx context.Context,
	srcRoot *os.Root,
	absSrcDir string,
	dbFile string,
	scratchParentDir string,
	allowSidecars bool,
	ioH fsIOHooks,
) sqliteScratchResult {
	if err := ctx.Err(); err != nil {
		return sqliteScratchResult{Health: SQLiteHealthIncomplete, Reason: "context canceled", Err: err}
	}

	// 1. Inspect authoritative source file existence & pre-copy hashes (D-11 multi-file snapshot).
	dbInfo, dbExists, err := statStrictRoot(srcRoot, absSrcDir, dbFile, ioH)
	if err != nil {
		return sqliteScratchResult{Health: SQLiteHealthIncomplete, Reason: "stat source db failed", Err: err}
	}
	if !dbExists || !isRegularSafeMode(dbInfo.Mode()) {
		return sqliteScratchResult{Health: SQLiteHealthIncomplete, Reason: "source db missing or non-regular", Err: os.ErrNotExist}
	}

	walFile := dbFile + "-wal"
	jrnFile := dbFile + "-journal"
	walInfo, hadWAL, err := statStrictRoot(srcRoot, absSrcDir, walFile, ioH)
	if err != nil {
		return sqliteScratchResult{Health: SQLiteHealthIncomplete, Reason: "stat source wal failed", Err: err}
	}
	jrnInfo, hadJrn, err := statStrictRoot(srcRoot, absSrcDir, jrnFile, ioH)
	if err != nil {
		return sqliteScratchResult{Health: SQLiteHealthIncomplete, Reason: "stat source journal failed", Err: err}
	}
	if !allowSidecars && (hadWAL || hadJrn) {
		return sqliteScratchResult{
			Health: SQLiteHealthCorrupt,
			Reason: "BUNDLE_SQLITE_SIDECARS_FORBIDDEN: backup bundle must not contain -wal or -journal sidecars",
			Err:    domain.ValidationError("BUNDLE_SQLITE_SIDECARS_FORBIDDEN", "backup bundle must not contain SQLite sidecars"),
		}
	}
	if hadWAL && !isRegularSafeMode(walInfo.Mode()) {
		return sqliteScratchResult{Health: SQLiteHealthIncomplete, Reason: "source wal is not a regular file", Err: domain.ValidationError("UNSAFE_FILESYSTEM_ENTRY", "non-regular wal")}
	}
	if hadJrn && !isRegularSafeMode(jrnInfo.Mode()) {
		return sqliteScratchResult{Health: SQLiteHealthIncomplete, Reason: "source journal is not a regular file", Err: domain.ValidationError("UNSAFE_FILESYSTEM_ENTRY", "non-regular journal")}
	}

	// Check 0-byte DB or WAL-mode header before copying.
	dbSize, validMagic, isWALHeader, hdrErr := checkSQLiteHeader(srcRoot, dbFile)
	if hdrErr != nil {
		return sqliteScratchResult{Health: SQLiteHealthIncomplete, Reason: "read sqlite header failed", Err: hdrErr}
	}
	if dbSize == 0 || !validMagic {
		// Still compute source hashes so caller has forensic evidence if needed.
		preDB, _ := hashRegularFileFromRootSafe(srcRoot, absSrcDir, dbFile, ioH)
		var preWAL, preJrn string
		if hadWAL {
			preWAL, _ = hashRegularFileFromRootSafe(srcRoot, absSrcDir, walFile, ioH)
		}
		if hadJrn {
			preJrn, _ = hashRegularFileFromRootSafe(srcRoot, absSrcDir, jrnFile, ioH)
		}
		return sqliteScratchResult{
			Health:      SQLiteHealthCorrupt,
			DBHash:      preDB,
			WALHash:     preWAL,
			JournalHash: preJrn,
			HadWAL:      hadWAL,
			HadJournal:  hadJrn,
			Reason:      "file is empty or not a valid SQLite 3 database header",
			Err:         domain.ValidationError("SQLITE_CORRUPT", "file is empty or lacks valid SQLite 3 header"),
		}
	}
	if !allowSidecars && isWALHeader {
		return sqliteScratchResult{
			Health: SQLiteHealthCorrupt,
			Reason: "BUNDLE_SQLITE_WAL_MODE_FORBIDDEN: backup bundle DB must be standalone VACUUM INTO (non-WAL)",
			Err:    domain.ValidationError("BUNDLE_SQLITE_WAL_MODE_FORBIDDEN", "backup bundle database must be standalone checkpointed non-WAL SQLite file"),
		}
	}

	// Pre-copy hashes across ALL authoritative files (D-11).
	preDBHash, err := hashRegularFileFromRootSafe(srcRoot, absSrcDir, dbFile, ioH)
	if err != nil {
		return sqliteScratchResult{Health: SQLiteHealthIncomplete, Reason: "pre-hash source db failed", Err: err}
	}
	var preWALHash, preJrnHash string
	if hadWAL {
		preWALHash, err = hashRegularFileFromRootSafe(srcRoot, absSrcDir, walFile, ioH)
		if err != nil {
			return sqliteScratchResult{Health: SQLiteHealthIncomplete, Reason: "pre-hash source wal failed", Err: err}
		}
	}
	if hadJrn {
		preJrnHash, err = hashRegularFileFromRootSafe(srcRoot, absSrcDir, jrnFile, ioH)
		if err != nil {
			return sqliteScratchResult{Health: SQLiteHealthIncomplete, Reason: "pre-hash source journal failed", Err: err}
		}
	}

	// Free-space check for scratch copy (DB + WAL + Journal + 8 MiB overhead).
	needBytes := uint64(dbInfo.Size()) + 8<<20
	if hadWAL {
		needBytes += uint64(walInfo.Size())
	}
	if hadJrn {
		needBytes += uint64(jrnInfo.Size())
	}
	if err := checkFreeSpaceWithHooks(scratchParentDir, needBytes, ioH); err != nil {
		return sqliteScratchResult{Health: SQLiteHealthIncomplete, Reason: "insufficient scratch space", Err: err}
	}

	// 2. Create isolated private scratch directory & copy authoritative files exclusively.
	nonce, err := newNonce()
	if err != nil {
		return sqliteScratchResult{Health: SQLiteHealthIncomplete, Reason: "generate scratch nonce", Err: err}
	}
	scratchName := "verify-" + nonce
	scratchDir := filepath.Join(scratchParentDir, scratchName)
	if err := os.Mkdir(scratchDir, 0o700); err != nil {
		return sqliteScratchResult{Health: SQLiteHealthIncomplete, Reason: "create scratch dir", Err: err}
	}
	defer func() {
		_ = os.RemoveAll(scratchDir)
	}()

	scratchRoot, err := os.OpenRoot(scratchDir)
	if err != nil {
		return sqliteScratchResult{Health: SQLiteHealthIncomplete, Reason: "open scratch root", Err: err}
	}
	defer scratchRoot.Close()

	copyDBHash, err := copyFileExclusiveWithHash(srcRoot, absSrcDir, dbFile, scratchRoot, scratchDir, dbFile, 0o600, ioH)
	if err != nil {
		return sqliteScratchResult{Health: SQLiteHealthIncomplete, Reason: "copy db to scratch", Err: err}
	}
	if copyDBHash != preDBHash {
		return sqliteScratchResult{
			Health: SQLiteHealthIncomplete,
			Reason: "CONCURRENT_SOURCE_MODIFICATION: db changed during scratch copy",
			Err:    domain.ConflictError("CONCURRENT_SOURCE_MODIFICATION", "database modified concurrently during verification snapshot"),
		}
	}
	if hadWAL {
		copyWALHash, err := copyFileExclusiveWithHash(srcRoot, absSrcDir, walFile, scratchRoot, scratchDir, walFile, 0o600, ioH)
		if err != nil {
			return sqliteScratchResult{Health: SQLiteHealthIncomplete, Reason: "copy wal to scratch", Err: err}
		}
		if copyWALHash != preWALHash {
			return sqliteScratchResult{
				Health: SQLiteHealthIncomplete,
				Reason: "CONCURRENT_SOURCE_MODIFICATION: wal changed during scratch copy",
				Err:    domain.ConflictError("CONCURRENT_SOURCE_MODIFICATION", "WAL modified concurrently during verification snapshot"),
			}
		}
	}
	if hadJrn {
		copyJrnHash, err := copyFileExclusiveWithHash(srcRoot, absSrcDir, jrnFile, scratchRoot, scratchDir, jrnFile, 0o600, ioH)
		if err != nil {
			return sqliteScratchResult{Health: SQLiteHealthIncomplete, Reason: "copy journal to scratch", Err: err}
		}
		if copyJrnHash != preJrnHash {
			return sqliteScratchResult{
				Health: SQLiteHealthIncomplete,
				Reason: "CONCURRENT_SOURCE_MODIFICATION: journal changed during scratch copy",
				Err:    domain.ConflictError("CONCURRENT_SOURCE_MODIFICATION", "rollback journal modified concurrently during verification snapshot"),
			}
		}
	}

	// 3. Post-copy multi-file source consistency re-check (D-11: catches concurrent writer between DB and WAL copy!).
	postDBHash, err := hashRegularFileFromRootSafe(srcRoot, absSrcDir, dbFile, ioH)
	if err != nil {
		return sqliteScratchResult{Health: SQLiteHealthIncomplete, Reason: "post-hash source db failed", Err: err}
	}
	if postDBHash != preDBHash {
		return sqliteScratchResult{
			Health: SQLiteHealthIncomplete,
			Reason: "CONCURRENT_SOURCE_MODIFICATION: db drifted across multi-file snapshot",
			Err:    domain.ConflictError("CONCURRENT_SOURCE_MODIFICATION", "database modified during multi-file snapshot"),
		}
	}
	_, postHadWAL, err := statStrictRoot(srcRoot, absSrcDir, walFile, ioH)
	if err != nil {
		return sqliteScratchResult{Health: SQLiteHealthIncomplete, Reason: "post-stat source wal failed", Err: err}
	}
	if postHadWAL != hadWAL {
		return sqliteScratchResult{
			Health: SQLiteHealthIncomplete,
			Reason: "CONCURRENT_SOURCE_MODIFICATION: wal appearance/disappearance during snapshot",
			Err:    domain.ConflictError("CONCURRENT_SOURCE_MODIFICATION", "WAL presence changed during multi-file snapshot"),
		}
	}
	if hadWAL {
		postWALHash, err := hashRegularFileFromRootSafe(srcRoot, absSrcDir, walFile, ioH)
		if err != nil {
			return sqliteScratchResult{Health: SQLiteHealthIncomplete, Reason: "post-hash source wal failed", Err: err}
		}
		if postWALHash != preWALHash {
			return sqliteScratchResult{
				Health: SQLiteHealthIncomplete,
				Reason: "CONCURRENT_SOURCE_MODIFICATION: wal drifted across multi-file snapshot",
				Err:    domain.ConflictError("CONCURRENT_SOURCE_MODIFICATION", "WAL modified during multi-file snapshot"),
			}
		}
	}
	_, postHadJrn, err := statStrictRoot(srcRoot, absSrcDir, jrnFile, ioH)
	if err != nil {
		return sqliteScratchResult{Health: SQLiteHealthIncomplete, Reason: "post-stat source journal failed", Err: err}
	}
	if postHadJrn != hadJrn {
		return sqliteScratchResult{
			Health: SQLiteHealthIncomplete,
			Reason: "CONCURRENT_SOURCE_MODIFICATION: journal appearance/disappearance during snapshot",
			Err:    domain.ConflictError("CONCURRENT_SOURCE_MODIFICATION", "journal presence changed during multi-file snapshot"),
		}
	}
	if hadJrn {
		postJrnHash, err := hashRegularFileFromRootSafe(srcRoot, absSrcDir, jrnFile, ioH)
		if err != nil {
			return sqliteScratchResult{Health: SQLiteHealthIncomplete, Reason: "post-hash source journal failed", Err: err}
		}
		if postJrnHash != preJrnHash {
			return sqliteScratchResult{
				Health: SQLiteHealthIncomplete,
				Reason: "CONCURRENT_SOURCE_MODIFICATION: journal drifted across multi-file snapshot",
				Err:    domain.ConflictError("CONCURRENT_SOURCE_MODIFICATION", "journal modified during multi-file snapshot"),
			}
		}
	}

	// Close scratchRoot before SQLite opens files inside scratchDir (keeps Windows handles clean).
	_ = scratchRoot.Close()

	// 4. Open ONLY the isolated scratch copy in mode=rw so WAL replay / hot-journal rollback runs safely in scratch!
	scratchDBPath := filepath.Join(scratchDir, dbFile)
	res := inspectOpenScratchSQLite(ctx, scratchDBPath)
	res.DBHash = preDBHash
	res.WALHash = preWALHash
	res.JournalHash = preJrnHash
	res.HadWAL = hadWAL
	res.HadJournal = hadJrn
	return res
}

func inspectOpenScratchSQLite(ctx context.Context, scratchDBPath string) sqliteScratchResult {
	uriPath := filepath.ToSlash(scratchDBPath)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	u := url.URL{Scheme: "file", Path: uriPath}
	q := u.Query()
	q.Add("mode", "rw")
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "busy_timeout(5000)")
	u.RawQuery = q.Encode()

	conn, err := sql.Open("sqlite", u.String())
	if err != nil {
		return sqliteScratchResult{Health: classifySQLiteError(ctx, err), Reason: "open scratch db", Err: err}
	}
	conn.SetMaxOpenConns(1)
	defer conn.Close()

	// 4a. PRAGMA integrity_check (must return single row "ok").
	intRows, err := conn.QueryContext(ctx, "PRAGMA integrity_check")
	if err != nil {
		return sqliteScratchResult{Health: classifySQLiteError(ctx, err), Reason: "PRAGMA integrity_check query failed", Err: err}
	}
	var intMessages []string
	for intRows.Next() {
		var msg string
		if sErr := intRows.Scan(&msg); sErr != nil {
			_ = intRows.Close()
			return sqliteScratchResult{Health: classifySQLiteError(ctx, sErr), Reason: "scan integrity_check", Err: sErr}
		}
		intMessages = append(intMessages, msg)
	}
	if rErr := intRows.Err(); rErr != nil {
		_ = intRows.Close()
		return sqliteScratchResult{Health: classifySQLiteError(ctx, rErr), Reason: "iterate integrity_check", Err: rErr}
	}
	_ = intRows.Close()
	if len(intMessages) != 1 || !strings.EqualFold(intMessages[0], "ok") {
		return sqliteScratchResult{
			Health: SQLiteHealthCorrupt,
			Reason: fmt.Sprintf("PRAGMA integrity_check failed: %s", strings.Join(intMessages, "; ")),
			Err:    fmt.Errorf("PRAGMA integrity_check failed: %s", strings.Join(intMessages, "; ")),
		}
	}

	// 4b. PRAGMA foreign_key_check (must return 0 rows).
	fkRows, err := conn.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return sqliteScratchResult{Health: classifySQLiteError(ctx, err), Reason: "PRAGMA foreign_key_check query failed", Err: err}
	}
	fkViolations := 0
	for fkRows.Next() {
		fkViolations++
	}
	if rErr := fkRows.Err(); rErr != nil {
		_ = fkRows.Close()
		return sqliteScratchResult{Health: classifySQLiteError(ctx, rErr), Reason: "iterate foreign_key_check", Err: rErr}
	}
	_ = fkRows.Close()
	if fkViolations > 0 {
		return sqliteScratchResult{
			Health: SQLiteHealthCorrupt,
			Reason: fmt.Sprintf("PRAGMA foreign_key_check reported %d violation(s)", fkViolations),
			Err:    fmt.Errorf("PRAGMA foreign_key_check reported %d violation(s)", fkViolations),
		}
	}

	// 4c. Full schema_migrations validation (contiguous versions, exact names, exact SHA-256 checksums, TooNew separate, D-06).
	migRes, err := db.ValidateAppliedMigrations(ctx, conn)
	if err != nil {
		// B2-L13-01 / L-13(a): Detect a genuinely empty, valid SQLite file left behind by an interrupted first-time db.Open
		// BEFORE any migration ran (0 user tables, valid integrity_check, no schema_migrations table yet).
		// Always evaluate & close sqlite_master rows BEFORE any secondary query on MaxOpenConns(1)!
		isEmpty, emptyErr := checkEmptyUninitializedSQLite(ctx, conn)
		if emptyErr != nil {
			return sqliteScratchResult{Health: classifySQLiteError(ctx, emptyErr), Reason: "inspect empty uninitialized sqlite failed", Err: emptyErr}
		}
		if isEmpty {
			return sqliteScratchResult{
				Health: SQLiteHealthUninitializedBootstrap,
				Reason: "empty uninitialized SQLite database with zero tables/migrations (interrupted first init)",
				Err:    err,
			}
		}
		return sqliteScratchResult{Health: classifySQLiteError(ctx, err), Reason: "validate schema_migrations failed", Err: err}
	}
	if migRes.TooNew {
		return sqliteScratchResult{
			Health: SQLiteHealthSchemaTooNew,
			Reason: fmt.Sprintf("SCHEMA_VERSION_TOO_NEW: database migration version %d exceeds supported version %d", migRes.MaxVersion, migRes.MaxSupported),
			Err:    domain.ValidationError("SCHEMA_VERSION_TOO_NEW", fmt.Sprintf("database schema migration version %d exceeds supported version %d", migRes.MaxVersion, migRes.MaxSupported)),
		}
	}
	if migRes.Mismatch != "" {
		if migRes.Count == 0 {
			isEmpty, emptyErr := checkEmptyUninitializedSQLite(ctx, conn)
			if emptyErr != nil {
				return sqliteScratchResult{Health: classifySQLiteError(ctx, emptyErr), Reason: "inspect empty schema_migrations failed", Err: emptyErr}
			}
			if isEmpty {
				return sqliteScratchResult{
					Health: SQLiteHealthUninitializedBootstrap,
					Reason: "empty uninitialized SQLite database with zero applied migrations (interrupted first init)",
				}
			}
		}
		return sqliteScratchResult{
			Health: SQLiteHealthCorrupt,
			Reason: migRes.Mismatch,
			Err:    fmt.Errorf("schema_migrations integrity failed: %s", migRes.Mismatch),
		}
	}

	out := sqliteInspection{
		migrationCount:      migRes.Count,
		maxMigrationVersion: migRes.MaxVersion,
		importDocuments:     map[string]string{},
	}
	if err := conn.QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&out.sqliteVersion); err != nil {
		return sqliteScratchResult{Health: classifySQLiteError(ctx, err), Reason: "query sqlite_version", Err: err}
	}

	// 4d. Required domain tables: domain_state (schema >= 5), ledger_events, import_documents (ALL fail-closed, D-06!).
	if out.maxMigrationVersion >= 5 {
		if err := conn.QueryRowContext(ctx, "SELECT input_revision FROM domain_state WHERE id = 1").Scan(&out.inputRevision); err != nil {
			return sqliteScratchResult{Health: classifySQLiteError(ctx, err), Reason: "query domain_state.input_revision", Err: err}
		}
	}
	if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM ledger_events").Scan(&out.ledgerEventCount); err != nil {
		return sqliteScratchResult{Health: classifySQLiteError(ctx, err), Reason: "query ledger_events count", Err: err}
	}
	docRows, err := conn.QueryContext(ctx, "SELECT id, sha256_hash FROM import_documents")
	if err != nil {
		return sqliteScratchResult{Health: classifySQLiteError(ctx, err), Reason: "query import_documents failed", Err: err}
	}
	for docRows.Next() {
		var id, sha string
		if sErr := docRows.Scan(&id, &sha); sErr != nil {
			_ = docRows.Close()
			return sqliteScratchResult{Health: classifySQLiteError(ctx, sErr), Reason: "scan import_documents", Err: sErr}
		}
		out.importDocuments[id] = sha
	}
	if rErr := docRows.Err(); rErr != nil {
		_ = docRows.Close()
		return sqliteScratchResult{Health: classifySQLiteError(ctx, rErr), Reason: "iterate import_documents", Err: rErr}
	}
	_ = docRows.Close()

	return sqliteScratchResult{
		Health:     SQLiteHealthHealthy,
		Inspection: out,
	}
}

// classifySQLiteError separates infrastructure/I/O/resource errors (VERIFICATION_INCOMPLETE)
// from genuine database corruption/schema defects (CORRUPT) per D-06.
func classifySQLiteError(ctx context.Context, err error) SQLiteHealth {
	if err == nil {
		return SQLiteHealthHealthy
	}
	if ctx != nil && ctx.Err() != nil {
		return SQLiteHealthIncomplete
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return SQLiteHealthIncomplete
	}
	if isOutOfSpaceError(err) {
		return SQLiteHealthIncomplete
	}
	if errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EIO) ||
		errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EROFS) {
		return SQLiteHealthIncomplete
	}
	// Check modernc.org/sqlite error code interface (`Code() int`) when available.
	type sqliteCoder interface{ Code() int }
	var sc sqliteCoder
	if errors.As(err, &sc) {
		primary := sc.Code() & 0xff
		switch primary {
		case 3, // SQLITE_PERM
			5,  // SQLITE_BUSY
			6,  // SQLITE_LOCKED
			7,  // SQLITE_NOMEM
			8,  // SQLITE_READONLY
			10, // SQLITE_IOERR
			13, // SQLITE_FULL
			14, // SQLITE_CANTOPEN
			15: // SQLITE_PROTOCOL
			return SQLiteHealthIncomplete
		case 11, // SQLITE_CORRUPT
			19, // SQLITE_CONSTRAINT
			24, // SQLITE_FORMAT
			26: // SQLITE_NOTADB
			return SQLiteHealthCorrupt
		}
	}
	lower := strings.ToLower(err.Error())
	for _, pat := range []string{
		"sqlite_ioerr", "disk i/o error",
		"sqlite_full", "database or disk is full", "no space left",
		"sqlite_busy", "database is locked", "sqlite_locked",
		"sqlite_cantopen", "unable to open database file",
		"sqlite_perm", "permission denied", "access is denied",
		"sqlite_nomem", "out of memory",
		"sqlite_readonly", "readonly database",
	} {
		if strings.Contains(lower, pat) {
			return SQLiteHealthIncomplete
		}
	}
	return SQLiteHealthCorrupt
}

// checkEmptyUninitializedSQLite returns (true, nil) ONLY when a scratch DB that already passed integrity_check
// contains zero user objects OR exclusively an empty schema_migrations table matching db.Migrate's expected columns
// (version, name, checksum, applied_at).
//
// B2-L13-01 structural deadlock fix: all rows from sqlite_master are read and rows.Close() is completed
// BEFORE issuing any secondary query on the MaxOpenConns(1) connection!
// Context cancellation and SQLite I/O/resource errors are returned in err so callers classify them as
// VERIFICATION_INCOMPLETE rather than misclassifying them as CORRUPT.
func checkEmptyUninitializedSQLite(ctx context.Context, conn *sql.DB) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	rows, err := conn.QueryContext(ctx, `SELECT type, name FROM sqlite_master WHERE name NOT LIKE 'sqlite_%'`)
	if err != nil {
		if classifySQLiteError(ctx, err) == SQLiteHealthIncomplete {
			return false, err
		}
		return false, nil
	}
	type masterObj struct {
		typ  string
		name string
	}
	var objects []masterObj
	for rows.Next() {
		var obj masterObj
		if scanErr := rows.Scan(&obj.typ, &obj.name); scanErr != nil {
			_ = rows.Close()
			if classifySQLiteError(ctx, scanErr) == SQLiteHealthIncomplete {
				return false, scanErr
			}
			return false, nil
		}
		objects = append(objects, obj)
	}
	if rErr := rows.Err(); rErr != nil {
		_ = rows.Close()
		if classifySQLiteError(ctx, rErr) == SQLiteHealthIncomplete {
			return false, rErr
		}
		return false, nil
	}
	if cErr := rows.Close(); cErr != nil {
		if classifySQLiteError(ctx, cErr) == SQLiteHealthIncomplete {
			return false, cErr
		}
		return false, nil
	}

	// Case 1: Genuinely empty valid SQLite file with zero tables/views/triggers/indexes.
	if len(objects) == 0 {
		return true, nil
	}
	// Case 2: Only a single table named schema_migrations is permitted (interrupted right after CREATE TABLE schema_migrations).
	if len(objects) != 1 || objects[0].typ != "table" || objects[0].name != "schema_migrations" {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	// Single connection is now completely free! Verify both expected columns AND zero rows in one query.
	var ver int
	var name, checksum, appliedAt string
	qErr := conn.QueryRowContext(ctx, `SELECT version, name, checksum, applied_at FROM schema_migrations LIMIT 1`).Scan(&ver, &name, &checksum, &appliedAt)
	if errors.Is(qErr, sql.ErrNoRows) {
		return true, nil
	}
	if qErr == nil {
		// At least one row present -> not uninitialized empty.
		return false, nil
	}
	if classifySQLiteError(ctx, qErr) == SQLiteHealthIncomplete {
		return false, qErr
	}
	// Malformed schema_migrations (e.g. missing expected columns) -> NOT empty bootstrap, fail-closed as CORRUPT!
	return false, nil
}

// isPathInsideOrEqualDir checks whether candidate is equal to or nested inside dir
// (comparing both cleaned paths and resolved real paths when present) BEFORE any MkdirAll (B1, L-06).
func isPathInsideOrEqualDir(candidate, dir string) bool {
	if dir == "" || candidate == "" {
		return false
	}
	checkPair := func(c, d string) bool {
		cClean := filepath.Clean(c)
		dClean := filepath.Clean(d)
		if sameCanonicalDirPath(cClean, dClean) {
			return true
		}
		cFold := strings.ToLower(cClean)
		dFold := strings.ToLower(dClean)
		if !strings.HasSuffix(dFold, string(filepath.Separator)) {
			dFold += string(filepath.Separator)
		}
		return strings.HasPrefix(cFold, dFold)
	}
	if checkPair(candidate, dir) {
		return true
	}
	realDir, errD := filepath.EvalSymlinks(dir)
	if errD != nil {
		realDir = dir
	}
	// Resolve deepest existing ancestor of candidate to catch symlink escapes into bundle!
	cur := filepath.Clean(candidate)
	var suffix []string
	for {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			rebuilt := resolved
			for i := len(suffix) - 1; i >= 0; i-- {
				rebuilt = filepath.Join(rebuilt, suffix[i])
			}
			return checkPair(rebuilt, realDir)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		suffix = append(suffix, filepath.Base(cur))
		cur = parent
	}
	return false
}

// resolveVerifyScratchParent chooses a writable scratch parent directory OUTSIDE the bundle itself (B-05, B1, L-06, L-17, D-12, D-13).
// Preference order: (1) explicit preferredDir, (2) OPENPORTFOLIO_VERIFY_SCRATCH_DIR,
// (3) parent of backupDir (using .verify-scratch-* prefix) if writable, (4) os.TempDir().
// CRITICAL (L-06 / L-17): Full ancestor symlink/junction/reparse validation AND inside-bundle validation
// run STRICTLY BEFORE os.MkdirAll so verification NEVER follows reparse ancestors or creates any directory
// or temporary artifact inside a bundle! Explicitly configured unsafe scratch paths fail closed immediately.
func resolveVerifyScratchParent(preferredDir, absBundleDir string) (scratchParent string, cleanupDir bool, err error) {
	var absBundleClean string
	if strings.TrimSpace(absBundleDir) != "" {
		if b, bErr := filepath.Abs(absBundleDir); bErr == nil {
			absBundleClean = filepath.Clean(b)
		} else {
			absBundleClean = filepath.Clean(absBundleDir)
		}
	}

	type scratchCandidate struct {
		path     string
		explicit bool
	}
	var candidates []scratchCandidate
	if p := strings.TrimSpace(preferredDir); p != "" {
		candidates = append(candidates, scratchCandidate{path: p, explicit: true})
	}
	if envDir := strings.TrimSpace(os.Getenv("OPENPORTFOLIO_VERIFY_SCRATCH_DIR")); envDir != "" {
		candidates = append(candidates, scratchCandidate{path: envDir, explicit: true})
	}
	// Try parent directory of the bundle (typically /data/backups) if writable.
	if absBundleClean != "" {
		parent := filepath.Dir(absBundleClean)
		if parent != "" && parent != absBundleClean {
			candidates = append(candidates, scratchCandidate{path: parent, explicit: false})
		}
	}
	candidates = append(candidates, scratchCandidate{path: os.TempDir(), explicit: false})

	for _, cand := range candidates {
		canonBase, vErr := ValidateScratchDir(cand.path, absBundleClean)
		if vErr != nil {
			if cand.explicit {
				// Fail closed on explicitly configured unsafe scratch path (symlink/junction ancestor, invalid segment, or inside bundle)!
				return "", false, vErr
			}
			continue
		}
		if err := os.MkdirAll(canonBase, 0o750); err != nil {
			continue
		}
		// Re-check canonical chain after MkdirAll to guard against races before creating private scratch dir.
		if err := validatePathChainSafe(canonBase, true, "UNSAFE_FILESYSTEM_ENTRY"); err != nil {
			if cand.explicit {
				return "", false, err
			}
			continue
		}
		nonce, nErr := newNonce()
		if nErr != nil {
			return "", false, nErr
		}
		dir := filepath.Join(canonBase, verifyScratchPrefix+nonce)
		if err := os.Mkdir(dir, 0o700); err == nil {
			return dir, true, nil
		}
	}
	return "", false, domain.PreconditionError("VERIFY_SCRATCH_UNAVAILABLE", "no writable scratch directory available for SQLite verification")
}
