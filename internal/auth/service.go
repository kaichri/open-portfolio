package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"dev.openportfolio/app/internal/db"
	"github.com/google/uuid"
)

const (
	// OwnerUsername is the single fixed owner account for the MVP.
	OwnerUsername = "owner"

	defaultSessionTTL = 12 * time.Hour
	dbTimeLayout      = "2006-01-02T15:04:05.000000000Z"
)

var (
	ErrNoSession = errors.New("no valid session")
)

type Options struct {
	PasswordHash         string
	SessionTTL           time.Duration
	Now                  func() time.Time
	MaxFailuresPerClient int
	MaxFailuresGlobal    int
	FailureWindow        time.Duration
}

type Session struct {
	ID        string
	CSRF      string
	CreatedAt time.Time
	ExpiresAt time.Time
}

type Service struct {
	store       *db.Store
	password    *PasswordHash
	fingerprint string
	ttl         time.Duration
	now         func() time.Time
	limiter     *LoginLimiter
}

// InvalidateSessions removes all persisted browser sessions, including any from a restored backup.
func InvalidateSessions(ctx context.Context, store *db.Store) error {
	return store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM owner_sessions`)
		return err
	})
}

func NewService(store *db.Store, opts Options) (*Service, error) {
	if store == nil {
		return nil, errors.New("auth store must not be nil")
	}
	parsed, err := ParsePasswordHash(opts.PasswordHash)
	if err != nil {
		return nil, err
	}
	fingerprint, err := CredentialFingerprint(opts.PasswordHash)
	if err != nil {
		return nil, err
	}
	ttl := opts.SessionTTL
	if ttl <= 0 {
		ttl = defaultSessionTTL
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	limiter := NewLoginLimiter(nowFn)
	limiter.Configure(opts.MaxFailuresPerClient, opts.MaxFailuresGlobal, opts.FailureWindow)
	return &Service{
		store:       store,
		password:    parsed,
		fingerprint: fingerprint,
		ttl:         ttl,
		now:         nowFn,
		limiter:     limiter,
	}, nil
}

func (s *Service) SessionTTL() time.Duration {
	if s == nil {
		return 0
	}
	return s.ttl
}

func (s *Service) VerifyPassword(password string) bool {
	if s == nil || s.password == nil {
		return false
	}
	return verifyParsed(s.password, password)
}

func (s *Service) CheckLoginAllowed(clientKey string) (bool, time.Duration) {
	return s.limiter.Check(clientKey)
}

func (s *Service) RecordLoginFailure(clientKey string) {
	s.limiter.RecordFailure(clientKey)
}

func (s *Service) RecordLoginSuccess(clientKey string) {
	s.limiter.RecordSuccess(clientKey)
}

// CreateSession persists only a SHA-256 digest of the random session token and returns the raw token once.
func (s *Service) CreateSession(ctx context.Context, userAgent string) (string, Session, error) {
	rawToken, err := randomToken(32)
	if err != nil {
		return "", Session{}, fmt.Errorf("generate session token: %w", err)
	}
	csrfToken, err := randomToken(32)
	if err != nil {
		return "", Session{}, fmt.Errorf("generate csrf token: %w", err)
	}
	now := s.now().UTC()
	expires := now.Add(s.ttl)
	sess := Session{
		ID:        uuid.NewString(),
		CSRF:      csrfToken,
		CreatedAt: now,
		ExpiresAt: expires,
	}
	_ = userAgent // deliberately not persisted (minimize private metadata)
	tokenHash := hashSessionToken(rawToken)
	err = s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM owner_sessions WHERE expires_at <= ? OR revoked_at IS NOT NULL`,
			formatDBTime(now)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO owner_sessions (id, token_hash, csrf_token, credential_fingerprint, created_at, expires_at, revoked_at)
			VALUES (?, ?, ?, ?, ?, ?, NULL)
		`, sess.ID, tokenHash, sess.CSRF, s.fingerprint, formatDBTime(sess.CreatedAt), formatDBTime(sess.ExpiresAt))
		return err
	})
	if err != nil {
		return "", Session{}, fmt.Errorf("persist session: %w", err)
	}
	return rawToken, sess, nil
}

func (s *Service) LookupSession(ctx context.Context, rawToken string) (*Session, error) {
	if rawToken == "" {
		return nil, ErrNoSession
	}
	tokenHash := hashSessionToken(rawToken)
	var (
		sess        Session
		fingerprint string
		createdRaw  string
		expiresRaw  string
		revokedRaw  sql.NullString
		found       bool
	)
	err := s.store.WithReadTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, `
			SELECT id, csrf_token, credential_fingerprint, created_at, expires_at, revoked_at
			FROM owner_sessions WHERE token_hash = ?
		`, tokenHash)
		if err := row.Scan(&sess.ID, &sess.CSRF, &fingerprint, &createdRaw, &expiresRaw, &revokedRaw); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		found = true
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("lookup session: %w", err)
	}
	if !found || revokedRaw.Valid || fingerprint != s.fingerprint {
		return nil, ErrNoSession
	}
	created, err := time.Parse(time.RFC3339Nano, createdRaw)
	if err != nil {
		return nil, ErrNoSession
	}
	expires, err := time.Parse(time.RFC3339Nano, expiresRaw)
	if err != nil {
		return nil, ErrNoSession
	}
	now := s.now().UTC()
	if !now.Before(expires) {
		return nil, ErrNoSession
	}
	sess.CreatedAt = created
	sess.ExpiresAt = expires
	return &sess, nil
}

func (s *Service) RevokeSession(ctx context.Context, rawToken string) error {
	if rawToken == "" {
		return nil
	}
	tokenHash := hashSessionToken(rawToken)
	now := formatDBTime(s.now().UTC())
	return s.store.WithWriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`UPDATE owner_sessions SET revoked_at = ? WHERE token_hash = ? AND revoked_at IS NULL`,
			now, tokenHash)
		return err
	})
}

func formatDBTime(t time.Time) string {
	return t.UTC().Format(dbTimeLayout)
}
