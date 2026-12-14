-- OpenPortfolio M4.1a Schema Hardening (SQLite STRICT + WAL)
-- Adds persistent monotonic input_revision, document-row commit claims (K03),
-- and FIFO lot transfer carryovers (K20/R14). Existing migrations 0001-0004 remain untouched.

CREATE TABLE domain_state (
    id              INTEGER PRIMARY KEY CHECK (id = 1),
    input_revision  INTEGER NOT NULL DEFAULT 1 CHECK (input_revision >= 1),
    updated_at      TEXT NOT NULL
) STRICT;

INSERT INTO domain_state (id, input_revision, updated_at)
VALUES (1, 1, '2026-01-01T00:00:00Z');

-- Enforces at the SQLite level that the same (account, document SHA-256, row index) cannot be
-- committed twice across independent previews (K03 / R3), even without an external broker reference
-- and independent of parser version upgrades.
CREATE TABLE import_document_row_claims (
    id                  TEXT PRIMARY KEY,
    target_account_id   TEXT NOT NULL REFERENCES accounts(id) ON DELETE RESTRICT,
    document_sha256     TEXT NOT NULL CHECK (length(document_sha256) = 64),
    row_index           INTEGER NOT NULL CHECK (row_index >= 0),
    source_type         TEXT NOT NULL,
    ledger_event_id     TEXT NOT NULL REFERENCES ledger_events(id) ON DELETE RESTRICT,
    import_batch_id     TEXT NOT NULL REFERENCES import_batches(id) ON DELETE RESTRICT,
    import_item_id      TEXT NOT NULL,
    created_at          TEXT NOT NULL,
    UNIQUE (target_account_id, document_sha256, row_index)
) STRICT;

CREATE INDEX ix_import_doc_row_claims_event ON import_document_row_claims (ledger_event_id);

-- Preserves original lot acquisition dates, quantities, and exact FIFO costs across paired
-- depot-to-depot position transfers (K20 / R14).
CREATE TABLE lot_transfer_carryovers (
    id                  TEXT PRIMARY KEY,
    transfer_group_id   TEXT NOT NULL,
    out_event_id        TEXT NOT NULL REFERENCES ledger_events(id) ON DELETE RESTRICT,
    in_event_id         TEXT NOT NULL REFERENCES ledger_events(id) ON DELETE RESTRICT,
    from_account_id     TEXT NOT NULL REFERENCES accounts(id) ON DELETE RESTRICT,
    to_account_id       TEXT NOT NULL REFERENCES accounts(id) ON DELETE RESTRICT,
    instrument_id       TEXT NOT NULL REFERENCES instruments(id) ON DELETE RESTRICT,
    seq_index           INTEGER NOT NULL CHECK (seq_index >= 0),
    acquired_date       TEXT NOT NULL,
    quantity            TEXT NOT NULL,
    cost_eur            TEXT NOT NULL,
    unit_cost_eur       TEXT NOT NULL,
    created_at          TEXT NOT NULL
) STRICT;

CREATE INDEX ix_lot_transfer_carryovers_in ON lot_transfer_carryovers (in_event_id, seq_index);
CREATE INDEX ix_lot_transfer_carryovers_out ON lot_transfer_carryovers (out_event_id);
