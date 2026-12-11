-- OpenPortfolio M2b Schema: Market Data (Listings, Price Quotes, FX Quotes) & Valuation Snapshots
-- Strictly versioned SQLite STRICT tables; all prices, FX rates, and amounts are canonical decimal TEXT strings.

CREATE TABLE instrument_listings (
    id              TEXT PRIMARY KEY,
    instrument_id   TEXT NOT NULL REFERENCES instruments(id) ON DELETE CASCADE,
    venue           TEXT NOT NULL,
    currency        TEXT NOT NULL CHECK (length(currency) = 3),
    provider_symbol TEXT NOT NULL,
    priority        INTEGER NOT NULL DEFAULT 50 CHECK (priority >= 1),
    quote_kind      TEXT NOT NULL DEFAULT 'RAW_CLOSE' CHECK (quote_kind IN ('RAW_CLOSE', 'ADJUSTED_BENCHMARK')),
    is_crypto_24_7  INTEGER NOT NULL DEFAULT 0 CHECK (is_crypto_24_7 IN (0, 1)),
    valid_from      TEXT NOT NULL,
    valid_to        TEXT,
    created_at      TEXT NOT NULL
) STRICT;

CREATE UNIQUE INDEX ux_instrument_listings_key
    ON instrument_listings (instrument_id, venue, currency, quote_kind);

CREATE TABLE price_quotes (
    id              TEXT PRIMARY KEY,
    instrument_id   TEXT NOT NULL REFERENCES instruments(id) ON DELETE CASCADE,
    venue           TEXT NOT NULL,
    source          TEXT NOT NULL,
    quote_date      TEXT NOT NULL,
    observed_at     TEXT NOT NULL,
    fetched_at      TEXT NOT NULL,
    currency        TEXT NOT NULL CHECK (length(currency) = 3),
    price           TEXT NOT NULL CHECK (length(price) > 0 AND price NOT GLOB '*[^0-9.]*'),
    quote_kind      TEXT NOT NULL DEFAULT 'RAW_CLOSE' CHECK (quote_kind IN ('RAW_CLOSE', 'ADJUSTED_BENCHMARK')),
    revision        INTEGER NOT NULL DEFAULT 1 CHECK (revision >= 1)
) STRICT;

CREATE UNIQUE INDEX ux_price_quotes_unique
    ON price_quotes (instrument_id, venue, source, quote_date, quote_kind, revision);

CREATE INDEX ix_price_quotes_lookup
    ON price_quotes (instrument_id, quote_kind, quote_date DESC, revision DESC);

CREATE TABLE fx_quotes (
    id              TEXT PRIMARY KEY,
    base_currency   TEXT NOT NULL CHECK (length(base_currency) = 3),
    quote_currency  TEXT NOT NULL CHECK (length(quote_currency) = 3),
    source          TEXT NOT NULL,
    quote_date      TEXT NOT NULL,
    observed_at     TEXT NOT NULL,
    fetched_at      TEXT NOT NULL,
    rate            TEXT NOT NULL CHECK (length(rate) > 0 AND rate NOT GLOB '*[^0-9.]*'),
    convention      TEXT NOT NULL CHECK (convention IN ('QUOTE_PER_EUR', 'EUR_PER_QUOTE')),
    revision        INTEGER NOT NULL DEFAULT 1 CHECK (revision >= 1)
) STRICT;

CREATE UNIQUE INDEX ux_fx_quotes_unique
    ON fx_quotes (base_currency, quote_currency, source, quote_date, revision);

CREATE INDEX ix_fx_quotes_lookup
    ON fx_quotes (quote_currency, quote_date DESC, revision DESC);

CREATE TABLE valuation_snapshots (
    id                  TEXT PRIMARY KEY,
    scope_key           TEXT NOT NULL,
    as_of_date          TEXT NOT NULL,
    method_version      TEXT NOT NULL,
    input_revision      TEXT NOT NULL,
    status              TEXT NOT NULL CHECK (status IN ('COMPLETE', 'PARTIAL', 'MISSING')),
    missing_count       INTEGER NOT NULL CHECK (missing_count >= 0),
    stale_count         INTEGER NOT NULL CHECK (stale_count >= 0),
    assets_eur          TEXT NOT NULL CHECK (length(assets_eur) > 0 AND assets_eur NOT GLOB '*[^0-9.-]*'),
    cash_eur            TEXT NOT NULL CHECK (length(cash_eur) > 0 AND cash_eur NOT GLOB '*[^0-9.-]*'),
    gross_eur           TEXT NOT NULL CHECK (length(gross_eur) > 0 AND gross_eur NOT GLOB '*[^0-9.-]*'),
    liabilities_eur     TEXT NOT NULL CHECK (length(liabilities_eur) > 0 AND liabilities_eur NOT GLOB '*[^0-9.-]*'),
    net_eur             TEXT NOT NULL CHECK (length(net_eur) > 0 AND net_eur NOT GLOB '*[^0-9.-]*'),
    payload_json        TEXT NOT NULL,
    valid               INTEGER NOT NULL DEFAULT 1 CHECK (valid IN (0, 1)),
    created_at          TEXT NOT NULL
) STRICT;

CREATE UNIQUE INDEX ux_valuation_snapshots_active
    ON valuation_snapshots (scope_key, as_of_date, method_version)
    WHERE valid = 1;

CREATE INDEX ix_valuation_snapshots_date
    ON valuation_snapshots (as_of_date, valid);
