-- Embeddable widget: a public key identifies which workspace a website's
-- "Ask AI" widget answers from. The key appears in page source, so it is an
-- identifier rather than a secret — the origin allowlist, rate limits and the
-- workspace's plan quota are the actual gates.

CREATE TABLE IF NOT EXISTS widget_keys (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id    UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    key             TEXT NOT NULL UNIQUE,
    name            TEXT NOT NULL,
    -- Exact origins (scheme://host[:port]) allowed to use this key.
    allowed_origins TEXT[] NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    revoked_at      TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_widget_keys_workspace ON widget_keys (workspace_id);
