-- Durable job queue in Postgres (FOR UPDATE SKIP LOCKED), replacing the Redis
-- list. One table serves every job kind (ingest today, crawl next); claiming
-- deletes the row, and recovery re-enqueues from domain state (e.g. documents
-- still pending), so a crash between claim and completion loses nothing.

CREATE TABLE IF NOT EXISTS jobs (
    id         BIGSERIAL PRIMARY KEY,
    kind       TEXT NOT NULL,
    payload    JSONB NOT NULL,
    attempts   INT NOT NULL DEFAULT 0,
    run_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_jobs_run_at ON jobs (run_at, id);
