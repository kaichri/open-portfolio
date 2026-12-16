-- M5: server-side owner sessions for single-user browser authentication.
-- Session tokens are persisted only as SHA-256 hex digests; raw tokens live exclusively in HttpOnly cookies.
CREATE TABLE owner_sessions (
    id TEXT PRIMARY KEY,
    token_hash TEXT NOT NULL UNIQUE,
    csrf_token TEXT NOT NULL,
    credential_fingerprint TEXT NOT NULL,
    created_at TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    revoked_at TEXT
) STRICT;

CREATE INDEX ix_owner_sessions_expires_at ON owner_sessions (expires_at);
CREATE INDEX ix_owner_sessions_revoked_at ON owner_sessions (revoked_at);
