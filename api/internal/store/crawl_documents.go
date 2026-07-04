package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// UpsertCrawledDocument stores a crawled page as a document. Re-crawling the
// same URL refreshes the existing document (back to pending for re-ingestion)
// without counting against the plan cap; only genuinely new pages do.
func (s *Store) UpsertCrawledDocument(ctx context.Context, workspaceID, sourceURL, title, text string, maxDocuments int) (Document, error) {
	var d Document

	// Refresh first: an existing page must never be blocked by the cap.
	err := s.pool.QueryRow(ctx,
		`UPDATE documents
		 SET title = $3, source_text = $4, status = 'pending', error = NULL
		 WHERE workspace_id = $1 AND source_url = $2
		 RETURNING id::text, workspace_id::text, title, status, chunk_count, COALESCE(error, ''), source_type, COALESCE(source_url, ''), created_at`,
		workspaceID, sourceURL, title, text,
	).Scan(&d.ID, &d.WorkspaceID, &d.Title, &d.Status, &d.ChunkCount, &d.Error, &d.SourceType, &d.SourceURL, &d.CreatedAt)
	if err == nil {
		return d, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Document{}, notFoundOnBadUUID(err)
	}

	// New page: insert under the same atomic cap the uploads use.
	err = s.pool.QueryRow(ctx,
		`INSERT INTO documents (workspace_id, title, source_text, source_type, source_url)
		 SELECT $1, $2, $3, 'crawl', $4
		 WHERE $5 < 0 OR (SELECT count(*) FROM documents WHERE workspace_id = $1) < $5
		 RETURNING id::text, workspace_id::text, title, status, chunk_count, COALESCE(error, ''), source_type, COALESCE(source_url, ''), created_at`,
		workspaceID, title, text, sourceURL, maxDocuments,
	).Scan(&d.ID, &d.WorkspaceID, &d.Title, &d.Status, &d.ChunkCount, &d.Error, &d.SourceType, &d.SourceURL, &d.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Document{}, ErrLimitReached
	}
	if err != nil {
		return Document{}, notFoundOnBadUUID(err)
	}
	return d, nil
}
