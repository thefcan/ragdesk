-- Where a document came from: manual upload (default) or the crawler. A
-- crawled page is unique per workspace by URL, so re-crawling refreshes the
-- same document instead of duplicating it.

ALTER TABLE documents ADD COLUMN IF NOT EXISTS source_type TEXT NOT NULL DEFAULT 'upload';
ALTER TABLE documents ADD COLUMN IF NOT EXISTS source_url  TEXT;
CREATE UNIQUE INDEX IF NOT EXISTS idx_documents_workspace_source_url
    ON documents (workspace_id, source_url) WHERE source_url IS NOT NULL;
