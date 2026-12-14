-- OpenPortfolio M4.1c Schema: Authoritative External Identities, Persistent Sync Checkpoints & Sync Conflicts
-- Strictly versioned SQLite STRICT tables (K04, K42, K15, K17, K48).

CREATE TABLE external_tx_identities (
    id                   TEXT PRIMARY KEY,
    provider             TEXT NOT NULL CHECK (provider IN ('COINBASE_API', 'COINBASE_CSV', 'PARQET_MIGRATION')),
    account_id           TEXT NOT NULL REFERENCES accounts(id) ON DELETE RESTRICT,
    id_kind              TEXT NOT NULL CHECK (id_kind IN ('AUTHORITATIVE_TX_ID', 'CSV_DERIVED_ID')),
    external_id          TEXT NOT NULL CHECK (length(external_id) > 0),
    payload_hash         TEXT NOT NULL CHECK (length(payload_hash) = 64),
    semantic_fingerprint TEXT NOT NULL CHECK (length(semantic_fingerprint) = 64),
    observed_at          TEXT NOT NULL,
    ledger_event_id      TEXT NOT NULL REFERENCES ledger_events(id) ON DELETE RESTRICT,
    created_at           TEXT NOT NULL
) STRICT;

-- Same provider + account + id_kind + external_id can never be booked twice.
CREATE UNIQUE INDEX ux_ext_tx_identities_provider_acct_id
    ON external_tx_identities (provider, account_id, id_kind, external_id);

-- Cross-source authoritative external IDs (e.g. COINBASE_API and COINBASE_CSV carrying the same Coinbase TX ID)
-- map to exactly one canonical ledger event per account.
CREATE UNIQUE INDEX ux_ext_tx_identities_authoritative_acct_id
    ON external_tx_identities (account_id, external_id)
    WHERE id_kind = 'AUTHORITATIVE_TX_ID';

CREATE INDEX ix_ext_tx_identities_fingerprint
    ON external_tx_identities (account_id, semantic_fingerprint);

CREATE INDEX ix_ext_tx_identities_event
    ON external_tx_identities (ledger_event_id);

CREATE TABLE sync_checkpoints (
    provider                  TEXT NOT NULL CHECK (provider IN ('COINBASE_API', 'COINBASE_CSV')),
    account_id                TEXT NOT NULL REFERENCES accounts(id) ON DELETE RESTRICT,
    cursor_value              TEXT,
    last_observed_at          TEXT,
    last_external_id          TEXT,
    pending_floor_observed_at TEXT,
    version                   INTEGER NOT NULL DEFAULT 0 CHECK (version >= 0),
    updated_at                TEXT NOT NULL,
    PRIMARY KEY (provider, account_id)
) STRICT;

CREATE TABLE sync_conflicts (
    id                   TEXT PRIMARY KEY,
    sync_run_id          TEXT REFERENCES sync_runs(id) ON DELETE SET NULL,
    provider             TEXT NOT NULL CHECK (provider IN ('COINBASE_API', 'COINBASE_CSV', 'PARQET_MIGRATION')),
    account_id           TEXT NOT NULL REFERENCES accounts(id) ON DELETE RESTRICT,
    id_kind              TEXT NOT NULL CHECK (id_kind IN ('AUTHORITATIVE_TX_ID', 'CSV_DERIVED_ID')),
    external_id          TEXT NOT NULL,
    reason_code          TEXT NOT NULL CHECK (reason_code IN (
        'AUTHORITATIVE_PAYLOAD_CHANGED',
        'CROSS_SOURCE_AMBIGUOUS_MATCH',
        'CROSS_SOURCE_CONFLICT',
        'VALIDATION_CONFLICT'
    )),
    reason_message       TEXT NOT NULL,
    payload_hash         TEXT NOT NULL CHECK (length(payload_hash) = 64),
    semantic_fingerprint TEXT NOT NULL CHECK (length(semantic_fingerprint) = 64),
    existing_event_id    TEXT REFERENCES ledger_events(id) ON DELETE SET NULL,
    status               TEXT NOT NULL DEFAULT 'OPEN' CHECK (status IN ('OPEN', 'RESOLVED', 'IGNORED')),
    created_at           TEXT NOT NULL,
    resolved_at          TEXT
) STRICT;

CREATE UNIQUE INDEX ux_sync_conflicts_open_dedup
    ON sync_conflicts (provider, account_id, external_id, reason_code, payload_hash)
    WHERE status = 'OPEN';

CREATE INDEX ix_sync_conflicts_status_created
    ON sync_conflicts (status, created_at DESC);
