package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// WidgetKey lets a website embed the workspace's chat widget. The key is a
// public identifier (it appears in page source); allowed origins, rate limits
// and plan quotas are the real gates.
type WidgetKey struct {
	ID             string     `json:"id"`
	WorkspaceID    string     `json:"workspace_id"`
	Key            string     `json:"key"`
	Name           string     `json:"name"`
	AllowedOrigins []string   `json:"allowed_origins"`
	CreatedAt      time.Time  `json:"created_at"`
	RevokedAt      *time.Time `json:"revoked_at,omitempty"`
}

// newWidgetKey mints an unguessable public identifier.
func newWidgetKey() (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return "rdw_" + hex.EncodeToString(buf), nil
}

// CreateWidgetKey mints a key for the workspace. Owner/admin only.
func (s *Store) CreateWidgetKey(ctx context.Context, requesterID, workspaceID, name string, allowedOrigins []string) (WidgetKey, error) {
	ws, err := s.GetWorkspaceForUser(ctx, requesterID, workspaceID)
	if err != nil {
		return WidgetKey{}, err
	}
	if ws.Role != "owner" && ws.Role != "admin" {
		return WidgetKey{}, ErrForbidden
	}
	key, err := newWidgetKey()
	if err != nil {
		return WidgetKey{}, err
	}
	var k WidgetKey
	err = s.pool.QueryRow(ctx,
		`INSERT INTO widget_keys (workspace_id, key, name, allowed_origins)
		 VALUES ($1, $2, $3, $4)
		 RETURNING id::text, workspace_id::text, key, name, allowed_origins, created_at, revoked_at`,
		workspaceID, key, name, allowedOrigins,
	).Scan(&k.ID, &k.WorkspaceID, &k.Key, &k.Name, &k.AllowedOrigins, &k.CreatedAt, &k.RevokedAt)
	if err != nil {
		return WidgetKey{}, err
	}
	return k, nil
}

// ListWidgetKeys returns the workspace's keys (members may view them).
func (s *Store) ListWidgetKeys(ctx context.Context, requesterID, workspaceID string) ([]WidgetKey, error) {
	if _, err := s.GetWorkspaceForUser(ctx, requesterID, workspaceID); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx,
		`SELECT id::text, workspace_id::text, key, name, allowed_origins, created_at, revoked_at
		 FROM widget_keys WHERE workspace_id = $1 ORDER BY created_at DESC`,
		workspaceID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WidgetKey{}
	for rows.Next() {
		var k WidgetKey
		if err := rows.Scan(&k.ID, &k.WorkspaceID, &k.Key, &k.Name, &k.AllowedOrigins, &k.CreatedAt, &k.RevokedAt); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// RevokeWidgetKey disables a key. Owner/admin only; revocation is kept (not
// deleted) so it stays auditable.
func (s *Store) RevokeWidgetKey(ctx context.Context, requesterID, workspaceID, keyID string) error {
	ws, err := s.GetWorkspaceForUser(ctx, requesterID, workspaceID)
	if err != nil {
		return err
	}
	if ws.Role != "owner" && ws.Role != "admin" {
		return ErrForbidden
	}
	tag, err := s.pool.Exec(ctx,
		`UPDATE widget_keys SET revoked_at = now()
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

// ActiveWidgetKey resolves a public widget key to its workspace, for the
// unauthenticated widget endpoint. Revoked or unknown keys read as not found.
func (s *Store) ActiveWidgetKey(ctx context.Context, key string) (WidgetKey, error) {
	var k WidgetKey
	err := s.pool.QueryRow(ctx,
		`SELECT id::text, workspace_id::text, key, name, allowed_origins, created_at, revoked_at
		 FROM widget_keys WHERE key = $1 AND revoked_at IS NULL`,
		key,
	).Scan(&k.ID, &k.WorkspaceID, &k.Key, &k.Name, &k.AllowedOrigins, &k.CreatedAt, &k.RevokedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return WidgetKey{}, ErrNotFound
	}
	if err != nil {
		return WidgetKey{}, err
	}
	return k, nil
}

// WorkspaceByID fetches a workspace without a membership check, for
// unauthenticated paths whose access was already authorized another way (a
// widget key naming the workspace). Callers must not expose more than they
// need.
func (s *Store) WorkspaceByID(ctx context.Context, workspaceID string) (Workspace, error) {
	var w Workspace
	err := s.pool.QueryRow(ctx,
		`SELECT id::text, name, slug, owner_id::text, plan, subscription_status, created_at
		 FROM workspaces WHERE id = $1`,
		workspaceID,
	).Scan(&w.ID, &w.Name, &w.Slug, &w.OwnerID, &w.Plan, &w.SubscriptionStatus, &w.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Workspace{}, ErrNotFound
	}
	if err != nil {
		return Workspace{}, notFoundOnBadUUID(err)
	}
	return w, nil
}

// WidgetConversation returns a conversation only if it belongs to the
// workspace AND was started by the widget — the public endpoint must never
// read or extend in-app threads.
func (s *Store) WidgetConversation(ctx context.Context, workspaceID, conversationID string) (Conversation, error) {
	var c Conversation
	err := s.pool.QueryRow(ctx,
		`SELECT id::text, workspace_id::text, title, source, created_at, updated_at
		 FROM conversations
		 WHERE id = $1 AND workspace_id = $2 AND source = 'widget'`,
		conversationID, workspaceID,
	).Scan(&c.ID, &c.WorkspaceID, &c.Title, &c.Source, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Conversation{}, ErrNotFound
	}
	if err != nil {
		return Conversation{}, notFoundOnBadUUID(err)
	}
	return c, nil
}

// CreateWidgetConversation starts a widget-sourced thread (no user attached).
func (s *Store) CreateWidgetConversation(ctx context.Context, workspaceID, title string) (Conversation, error) {
	var c Conversation
	err := s.pool.QueryRow(ctx,
		`INSERT INTO conversations (workspace_id, title, source)
		 VALUES ($1, $2, 'widget')
		 RETURNING id::text, workspace_id::text, title, source, created_at, updated_at`,
		workspaceID, title,
	).Scan(&c.ID, &c.WorkspaceID, &c.Title, &c.Source, &c.CreatedAt, &c.UpdatedAt)
	if err != nil {
		return Conversation{}, notFoundOnBadUUID(err)
	}
	return c, nil
}
