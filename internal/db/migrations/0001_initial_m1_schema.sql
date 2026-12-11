-- OpenPortfolio M1 Schema (SQLite STRICT + WAL)
-- All financial values are persisted as canonical decimal TEXT strings (never REAL or SQLite NUMERIC affinity).
-- Coinbase accounts are strictly excluded from Flatex credit facility collateral via CHECK constraints and triggers.

CREATE TABLE portfolios (
    id              TEXT PRIMARY KEY,
    name            TEXT NOT NULL,
    base_currency   TEXT NOT NULL DEFAULT 'EUR' CHECK (length(base_currency) = 3),
    archived        INTEGER NOT NULL DEFAULT 0 CHECK (archived IN (0, 1)),
    version         INTEGER NOT NULL DEFAULT 0 CHECK (version >= 0),
    created_at      TEXT NOT NULL,
    updated_at      TEXT NOT NULL
) STRICT;

CREATE TABLE accounts (
    id                  TEXT PRIMARY KEY,
    name                TEXT NOT NULL,
    provider            TEXT NOT NULL CHECK (provider IN ('FLATEX', 'COINBASE', 'MANUAL')),
    account_type        TEXT NOT NULL CHECK (account_type IN ('DEPOT', 'CRYPTO', 'CASH', 'CREDIT_FACILITY')),
    external_id         TEXT,
    currency            TEXT NOT NULL CHECK (length(currency) = 3),
    collateral_eligible INTEGER NOT NULL DEFAULT 0 CHECK (collateral_eligible IN (0, 1)),
    opened_on           TEXT,
    archived            INTEGER NOT NULL DEFAULT 0 CHECK (archived IN (0, 1)),
    version             INTEGER NOT NULL DEFAULT 0 CHECK (version >= 0),
    created_at          TEXT NOT NULL,
    updated_at          TEXT NOT NULL,
    CONSTRAINT chk_coinbase_never_collateral
        CHECK (NOT (provider = 'COINBASE' AND collateral_eligible = 1)),
    CONSTRAINT chk_non_collateral_account_types
        CHECK (NOT (account_type IN ('CRYPTO', 'CREDIT_FACILITY') AND collateral_eligible = 1))
) STRICT;

CREATE TABLE portfolio_accounts (
    portfolio_id    TEXT NOT NULL REFERENCES portfolios(id) ON DELETE CASCADE,
    account_id      TEXT NOT NULL REFERENCES accounts(id) ON DELETE RESTRICT,
    valid_from      TEXT NOT NULL,
    valid_to        TEXT,
    PRIMARY KEY (portfolio_id, account_id)
) STRICT;

CREATE TABLE saved_views (
    id              TEXT PRIMARY KEY,
    name            TEXT NOT NULL,
    filter_json     TEXT,
    version         INTEGER NOT NULL DEFAULT 0 CHECK (version >= 0),
    created_at      TEXT NOT NULL,
    updated_at      TEXT NOT NULL
) STRICT;

CREATE TABLE saved_view_accounts (
    view_id         TEXT NOT NULL REFERENCES saved_views(id) ON DELETE CASCADE,
    account_id      TEXT NOT NULL REFERENCES accounts(id) ON DELETE RESTRICT,
    PRIMARY KEY (view_id, account_id)
) STRICT;

CREATE TABLE instruments (
    id              TEXT PRIMARY KEY,
    name            TEXT NOT NULL,
    asset_class     TEXT NOT NULL CHECK (asset_class IN ('ETF', 'EQUITY', 'ETC', 'BOND', 'CRYPTO', 'CASH_EQUIVALENT', 'OTHER')),
    isin            TEXT,
    wkn             TEXT,
    crypto_network  TEXT,
    crypto_asset_id TEXT,
    quantity_scale  INTEGER NOT NULL DEFAULT 6 CHECK (quantity_scale BETWEEN 0 AND 12),
    created_at      TEXT NOT NULL
) STRICT;

CREATE UNIQUE INDEX ux_instruments_isin
    ON instruments (isin)
    WHERE isin IS NOT NULL;

CREATE UNIQUE INDEX ux_instruments_crypto_id
    ON instruments (crypto_network, crypto_asset_id)
    WHERE crypto_asset_id IS NOT NULL;

CREATE TABLE credit_facilities (
    id                  TEXT PRIMARY KEY,
    name                TEXT NOT NULL,
    credit_account_id   TEXT NOT NULL UNIQUE REFERENCES accounts(id) ON DELETE RESTRICT,
    provider            TEXT NOT NULL CHECK (provider = 'FLATEX'),
    contract_currency   TEXT NOT NULL DEFAULT 'EUR' CHECK (length(contract_currency) = 3),
    credit_limit        TEXT NOT NULL CHECK (length(credit_limit) > 0 AND credit_limit NOT GLOB '*[^0-9.]*'),
    rule_version        TEXT NOT NULL,
    version             INTEGER NOT NULL DEFAULT 0 CHECK (version >= 0),
    created_at          TEXT NOT NULL,
    updated_at          TEXT NOT NULL
) STRICT;

CREATE TABLE credit_facility_collateral_accounts (
    facility_id     TEXT NOT NULL REFERENCES credit_facilities(id) ON DELETE CASCADE,
    account_id      TEXT NOT NULL REFERENCES accounts(id) ON DELETE RESTRICT,
    created_at      TEXT NOT NULL,
    PRIMARY KEY (facility_id, account_id)
) STRICT;

CREATE TRIGGER trg_enforce_flatex_collateral_only_insert
BEFORE INSERT ON credit_facility_collateral_accounts
FOR EACH ROW
BEGIN
    SELECT RAISE(ABORT, 'Only collateral-eligible Flatex DEPOT/CASH accounts may secure a Flatex credit facility (Coinbase is strictly excluded)')
    WHERE NOT EXISTS (
        SELECT 1 FROM accounts
        WHERE id = NEW.account_id
          AND provider = 'FLATEX'
          AND collateral_eligible = 1
          AND account_type IN ('DEPOT', 'CASH')
    );
END;

CREATE TRIGGER trg_enforce_flatex_collateral_only_update
BEFORE UPDATE ON credit_facility_collateral_accounts
FOR EACH ROW
BEGIN
    SELECT RAISE(ABORT, 'Only collateral-eligible Flatex DEPOT/CASH accounts may secure a Flatex credit facility (Coinbase is strictly excluded)')
    WHERE NOT EXISTS (
        SELECT 1 FROM accounts
        WHERE id = NEW.account_id
          AND provider = 'FLATEX'
          AND collateral_eligible = 1
          AND account_type IN ('DEPOT', 'CASH')
    );
END;

CREATE TABLE import_batches (
    id                  TEXT PRIMARY KEY,
    source_type         TEXT NOT NULL,
    target_account_id   TEXT NOT NULL REFERENCES accounts(id) ON DELETE RESTRICT,
    cash_account_id     TEXT REFERENCES accounts(id) ON DELETE RESTRICT,
    status              TEXT NOT NULL CHECK (status IN ('PREVIEW_READY', 'COMMITTED', 'FAILED')),
    cutover_date        TEXT,
    version             INTEGER NOT NULL DEFAULT 0 CHECK (version >= 0),
    committed_at        TEXT,
    created_at          TEXT NOT NULL,
    updated_at          TEXT NOT NULL
) STRICT;

CREATE TABLE import_documents (
    id              TEXT PRIMARY KEY,
    batch_id        TEXT NOT NULL REFERENCES import_batches(id) ON DELETE CASCADE,
    filename        TEXT NOT NULL,
    content_type    TEXT,
    size_bytes      INTEGER NOT NULL CHECK (size_bytes >= 0),
    sha256_hash     TEXT NOT NULL CHECK (length(sha256_hash) = 64),
    parser_version  TEXT NOT NULL,
    parse_status    TEXT NOT NULL,
    error_code      TEXT,
    error_message   TEXT,
    created_at      TEXT NOT NULL
) STRICT;

CREATE INDEX ix_import_documents_sha256 ON import_documents (sha256_hash);
CREATE INDEX ix_import_documents_batch ON import_documents (batch_id);

CREATE TABLE ledger_events (
    id                      TEXT PRIMARY KEY,
    event_type              TEXT NOT NULL CHECK (event_type IN (
        'BUY', 'SELL', 'DIVIDEND', 'DEPOSIT', 'WITHDRAWAL',
        'TRANSFER', 'TRANSFER_IN', 'TRANSFER_OUT',
        'FEE', 'TAX', 'TAX_REFUND', 'INTEREST',
        'CREDIT_DRAW', 'CREDIT_REPAY', 'CRYPTO_SWAP',
        'SPLIT', 'REVERSAL'
    )),
    trade_date              TEXT NOT NULL,
    booking_date            TEXT NOT NULL,
    value_date              TEXT,
    status                  TEXT NOT NULL CHECK (status IN ('POSTED', 'REVERSED')),
    revision_number         INTEGER NOT NULL DEFAULT 1 CHECK (revision_number >= 1),
    correction_group_id     TEXT NOT NULL,
    reverses_event_id       TEXT REFERENCES ledger_events(id) ON DELETE RESTRICT,
    transfer_group_id       TEXT,
    primary_account_id      TEXT NOT NULL REFERENCES accounts(id) ON DELETE RESTRICT,
    source_type             TEXT NOT NULL,
    external_reference      TEXT,
    semantic_fingerprint    TEXT NOT NULL CHECK (length(semantic_fingerprint) = 64),
    import_batch_id         TEXT REFERENCES import_batches(id) ON DELETE RESTRICT,
    import_item_id          TEXT,
    notes                   TEXT,
    created_at              TEXT NOT NULL
) STRICT;

-- Prevents duplicate posting of the same external broker reference for active events even under concurrency.
CREATE UNIQUE INDEX ux_ledger_events_active_source_ref
    ON ledger_events (source_type, primary_account_id, external_reference)
    WHERE status = 'POSTED' AND external_reference IS NOT NULL;

-- Prevents reversing the same ledger event twice.
CREATE UNIQUE INDEX ux_ledger_events_single_reversal
    ON ledger_events (reverses_event_id)
    WHERE reverses_event_id IS NOT NULL;

CREATE INDEX ix_ledger_events_fingerprint ON ledger_events (semantic_fingerprint);
CREATE INDEX ix_ledger_events_correction_group ON ledger_events (correction_group_id);
CREATE INDEX ix_ledger_events_transfer_group ON ledger_events (transfer_group_id);
CREATE INDEX ix_ledger_events_account_date ON ledger_events (primary_account_id, trade_date, created_at);

CREATE TABLE import_items (
    id                      TEXT PRIMARY KEY,
    batch_id                TEXT NOT NULL REFERENCES import_batches(id) ON DELETE CASCADE,
    document_id             TEXT NOT NULL REFERENCES import_documents(id) ON DELETE CASCADE,
    item_index              INTEGER NOT NULL CHECK (item_index >= 0),
    status                  TEXT NOT NULL CHECK (status IN (
        'READY', 'DUPLICATE_EXACT', 'CONFLICT_REVIEW',
        'UNSUPPORTED_FORMAT', 'PARSE_FAILED', 'VALIDATION_FAILED',
        'COMMITTED', 'SKIPPED'
    )),
    reason_code             TEXT,
    reason_message          TEXT,
    external_reference      TEXT,
    semantic_fingerprint    TEXT,
    matched_event_id        TEXT REFERENCES ledger_events(id) ON DELETE RESTRICT,
    resolution              TEXT CHECK (resolution IS NULL OR resolution IN ('SKIP_AS_DUPLICATE', 'IMPORT_AS_DISTINCT')),
    preview_payload_json    TEXT,
    committed_event_id      TEXT REFERENCES ledger_events(id) ON DELETE RESTRICT,
    created_at              TEXT NOT NULL
) STRICT;

CREATE INDEX ix_import_items_batch ON import_items (batch_id, item_index);

CREATE TABLE ledger_legs (
    id                  TEXT PRIMARY KEY,
    event_id            TEXT NOT NULL REFERENCES ledger_events(id) ON DELETE CASCADE,
    account_id          TEXT NOT NULL REFERENCES accounts(id) ON DELETE RESTRICT,
    instrument_id       TEXT REFERENCES instruments(id) ON DELETE RESTRICT,
    leg_role            TEXT NOT NULL CHECK (leg_role IN (
        'POSITION', 'CASH', 'GROSS_INCOME', 'FEE', 'TAX', 'INTEREST'
    )),
    quantity            TEXT CHECK (quantity IS NULL OR (length(quantity) > 0 AND quantity NOT GLOB '*[^0-9.-]*')),
    unit_price          TEXT CHECK (unit_price IS NULL OR (length(unit_price) > 0 AND unit_price NOT GLOB '*[^0-9.-]*')),
    amount              TEXT NOT NULL CHECK (length(amount) > 0 AND amount NOT GLOB '*[^0-9.-]*'),
    currency            TEXT NOT NULL CHECK (length(currency) = 3),
    original_amount     TEXT CHECK (original_amount IS NULL OR (length(original_amount) > 0 AND original_amount NOT GLOB '*[^0-9.-]*')),
    original_currency   TEXT CHECK (original_currency IS NULL OR length(original_currency) = 3),
    fx_rate             TEXT CHECK (fx_rate IS NULL OR (length(fx_rate) > 0 AND fx_rate NOT GLOB '*[^0-9.]*')),
    fx_convention       TEXT CHECK (fx_convention IS NULL OR fx_convention IN ('QUOTE_PER_EUR', 'EUR_PER_QUOTE')),
    subtype             TEXT,
    created_at          TEXT NOT NULL
) STRICT;

CREATE INDEX ix_ledger_legs_event ON ledger_legs (event_id);
CREATE INDEX ix_ledger_legs_account_instrument ON ledger_legs (account_id, instrument_id);

CREATE TABLE cost_basis_lots (
    id                  TEXT PRIMARY KEY,
    account_id          TEXT NOT NULL REFERENCES accounts(id) ON DELETE RESTRICT,
    instrument_id       TEXT NOT NULL REFERENCES instruments(id) ON DELETE RESTRICT,
    source_event_id     TEXT NOT NULL REFERENCES ledger_events(id) ON DELETE RESTRICT,
    rule_version        TEXT NOT NULL DEFAULT 'FIFO_V1',
    acquired_date       TEXT NOT NULL,
    initial_quantity    TEXT NOT NULL CHECK (length(initial_quantity) > 0 AND initial_quantity NOT GLOB '*[^0-9.]*'),
    remaining_quantity  TEXT NOT NULL CHECK (length(remaining_quantity) > 0 AND remaining_quantity NOT GLOB '*[^0-9.]*'),
    initial_cost_eur    TEXT NOT NULL CHECK (length(initial_cost_eur) > 0 AND initial_cost_eur NOT GLOB '*[^0-9.]*'),
    remaining_cost_eur  TEXT NOT NULL CHECK (length(remaining_cost_eur) > 0 AND remaining_cost_eur NOT GLOB '*[^0-9.]*'),
    unit_cost_eur       TEXT NOT NULL CHECK (length(unit_cost_eur) > 0 AND unit_cost_eur NOT GLOB '*[^0-9.]*'),
    created_at          TEXT NOT NULL
) STRICT;

CREATE INDEX ix_cost_basis_lots_acct_inst ON cost_basis_lots (account_id, instrument_id, acquired_date);

CREATE TABLE realized_pnl_entries (
    id                  TEXT PRIMARY KEY,
    account_id          TEXT NOT NULL REFERENCES accounts(id) ON DELETE RESTRICT,
    instrument_id       TEXT NOT NULL REFERENCES instruments(id) ON DELETE RESTRICT,
    sell_event_id       TEXT NOT NULL REFERENCES ledger_events(id) ON DELETE RESTRICT,
    rule_version        TEXT NOT NULL DEFAULT 'FIFO_V1',
    trade_date          TEXT NOT NULL,
    quantity_sold       TEXT NOT NULL CHECK (length(quantity_sold) > 0 AND quantity_sold NOT GLOB '*[^0-9.]*'),
    net_proceeds_eur    TEXT NOT NULL CHECK (length(net_proceeds_eur) > 0 AND net_proceeds_eur NOT GLOB '*[^0-9.-]*'),
    cost_basis_eur      TEXT NOT NULL CHECK (length(cost_basis_eur) > 0 AND cost_basis_eur NOT GLOB '*[^0-9.]*'),
    realized_pnl_eur    TEXT NOT NULL CHECK (length(realized_pnl_eur) > 0 AND realized_pnl_eur NOT GLOB '*[^0-9.-]*'),
    created_at          TEXT NOT NULL
) STRICT;

CREATE INDEX ix_realized_pnl_acct_inst ON realized_pnl_entries (account_id, instrument_id, trade_date);

CREATE TABLE idempotency_keys (
    scope_key           TEXT NOT NULL,
    idempotency_key     TEXT NOT NULL,
    request_hash        TEXT NOT NULL CHECK (length(request_hash) = 64),
    response_status     INTEGER NOT NULL,
    response_body       TEXT NOT NULL,
    created_at          TEXT NOT NULL,
    PRIMARY KEY (scope_key, idempotency_key)
) STRICT;
