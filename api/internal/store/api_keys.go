package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// APIKey grants programmatic access to a workspace. Only the SHA-256 hash of
// the secret is stored; Key is populated exclusively by CreateAPIKey, once.
type APIKey struct {
	ID          string     `json:"id"`
	WorkspaceID string     `json:"workspace_id"`
	Key         string     `json:"key,omitempty"` // full secret, creation response only
	KeyPrefix   string     `json:"key_prefix"`
	Name        string     `json:"name"`
	Scopes      []string   `json:"scopes"`
	CreatedAt   time.Time  `json:"created_at"`
	LastUsedAt  *time.Time `json:"last_used_at,omitempty"`
	RevokedAt   *time.Time `json:"revoked_at,omitempty"`
}

// HasScope reports whether the key may perform actions under scope.
func (k APIKey) HasScope(scope string) bool {
	return slices.Contains(k.Scopes, scope)
}

// HashAPIKey derives the stored lookup hash for a presented secret.
func HashAPIKey(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func newAPIKeySecret() (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return "rd_live_" + hex.EncodeToString(buf), nil
}

// CreateAPIKey mints a key for the workspace. Owner/admin only. The returned
// value carries the full secret — the only time it is ever available.
func (s *Store) CreateAPIKey(ctx context.Context, requesterID, workspaceID, name string, scopes []string) (APIKey, error) {
	ws, err := s.GetWorkspaceForUser(ctx, requesterID, workspaceID)
	if err != nil {
		return APIKey{}, err
	}
	if ws.Role != "owner" && ws.Role != "admin" {
		return APIKey{}, ErrForbidden
	}
	secret, err := newAPIKeySecret()
	if err != nil {
		return APIKey{}, err
	}
	var k APIKey
	err = s.pool.QueryRow(ctx,
		`INSERT INTO api_keys (workspace_id, key_hash, key_prefix, name, scopes)
		 VALUES ($1, $2, $3, $4, $5)
		 RETURNING id::text, workspace_id::text, key_prefix, name, scopes, created_at, last_used_at, revoked_at`,
		workspaceID, HashAPIKey(secret), secret[:12]+"…", name, scopes,
	).Scan(&k.ID, &k.WorkspaceID, &k.KeyPrefix, &k.Name, &k.Scopes, &k.CreatedAt, &k.LastUsedAt, &k.RevokedAt)
	if err != nil {
		return APIKey{}, err
	}
	k.Key = secret
	return k, nil
}

// ListAPIKeys returns the workspace's keys without secrets (members may view).
func (s *Store) ListAPIKeys(ctx context.Context, requesterID, workspaceID string) ([]APIKey, error) {
	if _, err := s.GetWorkspaceForUser(ctx, requesterID, workspaceID); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx,
		`SELECT id::text, workspace_id::text, key_prefix, name, scopes, created_at, last_used_at, revoked_at
		 FROM api_keys WHERE workspace_id = $1 ORDER BY created_at DESC`,
		workspaceID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []APIKey{}
	for rows.Next() {
		var k APIKey
		if err := rows.Scan(&k.ID, &k.WorkspaceID, &k.KeyPrefix, &k.Name, &k.Scopes, &k.CreatedAt, &k.LastUsedAt, &k.RevokedAt); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// RevokeAPIKey disables a key immediately. Owner/admin only; the row is kept
// so revocation stays auditable.
func (s *Store) RevokeAPIKey(ctx context.Context, requesterID, workspaceID, keyID string) error {
	ws, err := s.GetWorkspaceForUser(ctx, requesterID, workspaceID)
	if err != nil {
		return err
	}
	if ws.Role != "owner" && ws.Role != "admin" {
		return ErrForbidden
	}
	tag, err := s.pool.Exec(ctx,
		`UPDATE api_keys SET revoked_at = now()
		 WHERE id = $1 AND workspace_id = $2 AND revoked_at IS NULL`,
		keyID, workspaceID,
	)
	if err != nil {
		return notFoundOnBadUUID(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ActiveAPIKeyByHash resolves a presented secret's hash to its key, for the
// programmatic auth middleware. Unknown and revoked keys read the same.
func (s *Store) ActiveAPIKeyByHash(ctx context.Context, hash string) (APIKey, error) {
	var k APIKey
	err := s.pool.QueryRow(ctx,
		`SELECT id::text, workspace_id::text, key_prefix, name, scopes, created_at, last_used_at, revoked_at
		 FROM api_keys WHERE key_hash = $1 AND revoked_at IS NULL`,
		hash,
	).Scan(&k.ID, &k.WorkspaceID, &k.KeyPrefix, &k.Name, &k.Scopes, &k.CreatedAt, &k.LastUsedAt, &k.RevokedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return APIKey{}, ErrNotFound
	}
	if err != nil {
		return APIKey{}, err
	}
	return k, nil
}

// TouchAPIKey records key activity; best-effort by design.
func (s *Store) TouchAPIKey(ctx context.Context, keyID string) {
	_, _ = s.pool.Exec(ctx, `UPDATE api_keys SET last_used_at = now() WHERE id = $1`, keyID)
}

// CreateDocumentInWorkspace inserts a pending document under the plan cap,
// for callers already authorized at the workspace level (an API key). Same
// atomic cap semantics as CreateDocument.
func (s *Store) CreateDocumentInWorkspace(ctx context.Context, workspaceID, title, sourceText string, maxDocuments int) (Document, error) {
	var d Document
	err := s.pool.QueryRow(ctx,
		`INSERT INTO documents (workspace_id, title, source_text)
		 SELECT $1, $2, $3
		 WHERE $4 < 0 OR (SELECT count(*) FROM documents WHERE workspace_id = $1) < $4
		 RETURNING id::text, workspace_id::text, title, status, chunk_count, COALESCE(error, ''), source_type, COALESCE(source_url, ''), created_at`,
		workspaceID, title, sourceText, maxDocuments,
	).Scan(&d.ID, &d.WorkspaceID, &d.Title, &d.Status, &d.ChunkCount, &d.Error, &d.SourceType, &d.SourceURL, &d.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Document{}, ErrLimitReached
	}
	if err != nil {
		return Document{}, notFoundOnBadUUID(err)
	}
	return d, nil
}

// ListDocumentsInWorkspace lists documents for workspace-level callers.
func (s *Store) ListDocumentsInWorkspace(ctx context.Context, workspaceID string) ([]Document, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT id::text, workspace_id::text, title, status, chunk_count, COALESCE(error, ''), source_type, COALESCE(source_url, ''), created_at
		 FROM documents WHERE workspace_id = $1 ORDER BY created_at DESC`,
		workspaceID,
	)
	if err != nil {
		return nil, notFoundOnBadUUID(err)
	}
	defer rows.Close()
	out := []Document{}
	for rows.Next() {
		var d Document
		if err := rows.Scan(&d.ID, &d.WorkspaceID, &d.Title, &d.Status, &d.ChunkCount, &d.Error, &d.SourceType, &d.SourceURL, &d.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
