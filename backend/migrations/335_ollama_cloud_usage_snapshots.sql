-- V09-T33a: persist the official Ollama Cloud usage snapshot per account.
-- generation is bumped on every successful write so refreshes can use
-- compare-and-swap and a stale probe cannot overwrite a newer snapshot.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '10min';

CREATE TABLE IF NOT EXISTS ollama_cloud_usage_snapshots (
    account_id                  BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
    generation                  BIGINT NOT NULL DEFAULT 0 CHECK (generation >= 0),
    -- SHA-256 hex of the API key that produced this snapshot. A different key
    -- means the stored windows belong to another key and must be discarded.
    key_group                   VARCHAR(64) NOT NULL DEFAULT '',
    status                     VARCHAR(20) NOT NULL CHECK (status IN ('ok', 'unauthorized', 'failed')),
    plan                        VARCHAR(64) NOT NULL DEFAULT '',
    five_hour_used_percent      DOUBLE PRECISION,
    five_hour_reset_at          TIMESTAMPTZ,
    five_hour_reset_text        VARCHAR(120) NOT NULL DEFAULT '',
    seven_day_used_percent      DOUBLE PRECISION,
    seven_day_reset_at          TIMESTAMPTZ,
    seven_day_reset_text        VARCHAR(120) NOT NULL DEFAULT '',
    fetched_at                  TIMESTAMPTZ,
    next_due_at                 TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at                  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_ollama_cloud_usage_snapshots_next_due_at
    ON ollama_cloud_usage_snapshots (next_due_at);
