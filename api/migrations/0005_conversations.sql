-- Server-side chat history: conversations own an ordered list of messages.
-- Until now history lived only in the browser tab (refresh lost it) and was
-- round-tripped by the client on every request.

CREATE TABLE IF NOT EXISTS conversations (
    id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id UUID NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    created_by   UUID REFERENCES users(id) ON DELETE SET NULL,
    -- Where the conversation came from: the app UI today; widget/api later.
    source       TEXT NOT NULL DEFAULT 'app',
    title        TEXT NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_conversations_workspace
    ON conversations (workspace_id, updated_at DESC);

CREATE TABLE IF NOT EXISTS messages (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    conversation_id UUID NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
    -- seq gives a total order within a conversation; created_at alone can tie.
    seq             BIGSERIAL UNIQUE,
    role            TEXT NOT NULL CHECK (role IN ('user', 'assistant')),
    content         TEXT NOT NULL,
    -- The citation cards shown with an assistant answer, as sent to the client.
    sources         JSONB,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_messages_conversation
    ON messages (conversation_id, seq);
