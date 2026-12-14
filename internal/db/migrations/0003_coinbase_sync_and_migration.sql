-- OpenPortfolio M3 Schema: Coinbase Read-Only Sync, Balance Reconciliation, Pending Transfers & Parqet Migration Cutover Policies
-- Strictly versioned SQLite STRICT tables; all quantities and EUR values are canonical decimal TEXT strings.

CREATE TABLE sync_runs (
    id              TEXT PRIMARY KEY,
    provider        TEXT NOT NULL CHECK (provider IN ('COINBASE_API', 'COINBASE_CSV', 'PARQET_MIGRATION')),
    mode            TEXT NOT NULL CHECK (mode IN ('BACKFILL', 'INCREMENTAL', 'CSV_FALLBACK', 'RECONCILE', 'DRY_RUN')),
    status          TEXT NOT NULL CHECK (status IN ('RUNNING', 'COMPLETED', 'PARTIAL', 'FAILED')),
    cursor_from     TEXT,
    cursor_to       TEXT,
    coverage_start  TEXT,
    coverage_end    TEXT,
    items_seen      INTEGER NOT NULL DEFAULT 0 CHECK (items_seen >= 0),
    items_imported  INTEGER NOT NULL DEFAULT 0 CHECK (items_imported >= 0),
    items_duplicate INTEGER NOT NULL DEFAULT 0 CHECK (items_duplicate >= 0),
    items_pending   INTEGER NOT NULL DEFAULT 0 CHECK (items_pending >= 0),
    items_conflict  INTEGER NOT NULL DEFAULT 0 CHECK (items_conflict >= 0),
    error_code      TEXT,
    error_message   TEXT,
    started_at      TEXT NOT NULL,
    finished_at     TEXT
) STRICT;

CREATE INDEX ix_sync_runs_provider_started
    ON sync_runs (provider, started_at DESC);

CREATE TABLE pending_external_transfers (
    id                  TEXT PRIMARY KEY,
    provider            TEXT NOT NULL CHECK (provider IN ('COINBASE_API', 'COINBASE_CSV')),
    external_reference  TEXT NOT NULL,
    account_id          TEXT NOT NULL REFERENCES accounts(id) ON DELETE RESTRICT,
    instrument_id       TEXT REFERENCES instruments(id) ON DELETE RESTRICT,
    asset_symbol        TEXT NOT NULL,
    direction           TEXT NOT NULL CHECK (direction IN ('IN', 'OUT')),
    quantity            TEXT NOT NULL CHECK (length(quantity) > 0 AND quantity NOT GLOB '*[^0-9.-]*'),
    estimated_eur       TEXT CHECK (estimated_eur IS NULL OR (length(estimated_eur) > 0 AND estimated_eur NOT GLOB '*[^0-9.-]*')),
    observed_at         TEXT NOT NULL,
    status              TEXT NOT NULL CHECK (status IN ('PENDING', 'SETTLED', 'CANCELLED')),
    settled_event_id    TEXT REFERENCES ledger_events(id) ON DELETE RESTRICT,
    note                TEXT,
    updated_at          TEXT NOT NULL
) STRICT;

CREATE UNIQUE INDEX ux_pending_transfers_provider_ref
    ON pending_external_transfers (provider, external_reference);

CREATE INDEX ix_pending_transfers_status
    ON pending_external_transfers (account_id, status);

CREATE TABLE balance_reconciliation_snapshots (
    id                  TEXT PRIMARY KEY,
    sync_run_id         TEXT REFERENCES sync_runs(id) ON DELETE SET NULL,
    account_id          TEXT NOT NULL REFERENCES accounts(id) ON DELETE RESTRICT,
    instrument_id       TEXT REFERENCES instruments(id) ON DELETE RESTRICT,
    asset_symbol        TEXT NOT NULL,
    as_of               TEXT NOT NULL,
    ledger_quantity     TEXT NOT NULL CHECK (length(ledger_quantity) > 0 AND ledger_quantity NOT GLOB '*[^0-9.-]*'),
    external_quantity   TEXT NOT NULL CHECK (length(external_quantity) > 0 AND external_quantity NOT GLOB '*[^0-9.-]*'),
    pending_quantity    TEXT NOT NULL CHECK (length(pending_quantity) > 0 AND pending_quantity NOT GLOB '*[^0-9.-]*'),
    delta_quantity      TEXT NOT NULL CHECK (length(delta_quantity) > 0 AND delta_quantity NOT GLOB '*[^0-9.-]*'),
    status              TEXT NOT NULL CHECK (status IN ('MATCHED', 'PENDING_TRANSFER', 'DISCREPANCY')),
    note                TEXT,
    created_at          TEXT NOT NULL
) STRICT;

CREATE INDEX ix_reconciliation_account_created
    ON balance_reconciliation_snapshots (account_id, created_at DESC);

CREATE TABLE source_cutover_policies (
    id                  TEXT PRIMARY KEY,
    policy_key          TEXT NOT NULL UNIQUE,
    historical_source   TEXT NOT NULL,
    primary_source      TEXT NOT NULL,
    target_account_id   TEXT REFERENCES accounts(id) ON DELETE SET NULL,
    cutover_date        TEXT NOT NULL,
    format_verified     INTEGER NOT NULL DEFAULT 0 CHECK (format_verified IN (0, 1)),
    notes               TEXT,
    updated_at          TEXT NOT NULL
) STRICT;
