package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Conversation is one chat thread inside a workspace.
type Conversation struct {
	ID          string    `json:"id"`
	WorkspaceID string    `json:"workspace_id"`
	Title       string    `json:"title"`
	Source      string    `json:"source"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// Message is one turn in a conversation. Sources carries the citation cards
// shown with an assistant answer, verbatim as they were streamed.
type Message struct {
	ID             string          `json:"id"`
	ConversationID string          `json:"conversation_id"`
	Role           string          `json:"role"`
	Content        string          `json:"content"`
	Sources        json.RawMessage `json:"sources,omitempty"`
	CreatedAt      time.Time       `json:"created_at"`
}

// notFoundOnBadUUID maps pgx's invalid-uuid error to ErrNotFound, matching how
// the rest of the store treats malformed ids.
func notFoundOnBadUUID(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "22P02" {
		return ErrNotFound
	}
	return err
}

// CreateConversation starts a thread, enforcing workspace membership
// atomically (the INSERT only happens when the requester is a member).
func (s *Store) CreateConversation(ctx context.Context, userID, workspaceID, title, source string) (Conversation, error) {
	var c Conversation
	err := s.pool.QueryRow(ctx,
		`INSERT INTO conversations (workspace_id, created_by, title, source)
		 SELECT $1, $2, $3, $4
		 WHERE EXISTS (SELECT 1 FROM workspace_members WHERE workspace_id = $1 AND user_id = $2)
		 RETURNING id::text, workspace_id::text, title, source, created_at, updated_at`,
		workspaceID, userID, title, source,
	).Scan(&c.ID, &c.WorkspaceID, &c.Title, &c.Source, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Conversation{}, ErrNotFound
	}
	if err != nil {
		return Conversation{}, notFoundOnBadUUID(err)
	}
	return c, nil
}

// ListConversations returns the workspace's threads, most recently active
// first, if the user is a member.
func (s *Store) ListConversations(ctx context.Context, userID, workspaceID string) ([]Conversation, error) {
	if _, err := s.GetWorkspaceForUser(ctx, userID, workspaceID); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx,
		`SELECT id::text, workspace_id::text, title, source, created_at, updated_at
		 FROM conversations WHERE workspace_id = $1
		 ORDER BY updated_at DESC
		 LIMIT 200`,
		workspaceID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Conversation{}
	for rows.Next() {
		var c Conversation
		if err := rows.Scan(&c.ID, &c.WorkspaceID, &c.Title, &c.Source, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// GetConversation returns a thread if it belongs to the workspace and the
// user is a member.
func (s *Store) GetConversation(ctx context.Context, userID, workspaceID, conversationID string) (Conversation, error) {
	var c Conversation
	err := s.pool.QueryRow(ctx,
		`SELECT c.id::text, c.workspace_id::text, c.title, c.source, c.created_at, c.updated_at
		 FROM conversations c
		 JOIN workspace_members m ON m.workspace_id = c.workspace_id
		 WHERE c.id = $1 AND c.workspace_id = $2 AND m.user_id = $3`,
		conversationID, workspaceID, userID,
	).Scan(&c.ID, &c.WorkspaceID, &c.Title, &c.Source, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Conversation{}, ErrNotFound
	}
	if err != nil {
		return Conversation{}, notFoundOnBadUUID(err)
	}
	return c, nil
}

// ConversationMessages returns all turns of a visible conversation in order.
func (s *Store) ConversationMessages(ctx context.Context, userID, workspaceID, conversationID string) ([]Message, error) {
	if _, err := s.GetConversation(ctx, userID, workspaceID, conversationID); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx,
		`SELECT id::text, conversation_id::text, role, content, sources, created_at
		 FROM messages WHERE conversation_id = $1
		 ORDER BY seq`,
		conversationID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Message{}
	for rows.Next() {
		var m Message
		if err := rows.Scan(&m.ID, &m.ConversationID, &m.Role, &m.Content, &m.Sources, &m.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ConversationFrom returns a conversation only if it belongs to the workspace
// AND was started from the given source — channel endpoints (widget, api)
// must never read or extend threads from another channel.
func (s *Store) ConversationFrom(ctx context.Context, workspaceID, conversationID, source string) (Conversation, error) {
	var c Conversation
	err := s.pool.QueryRow(ctx,
		`SELECT id::text, workspace_id::text, title, source, created_at, updated_at
		 FROM conversations
		 WHERE id = $1 AND workspace_id = $2 AND source = $3`,
		conversationID, workspaceID, source,
	).Scan(&c.ID, &c.WorkspaceID, &c.Title, &c.Source, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Conversation{}, ErrNotFound
	}
	if err != nil {
		return Conversation{}, notFoundOnBadUUID(err)
	}
	return c, nil
}

// CreateConversationFrom starts a thread attributed to a non-user channel
// (widget, api); workspace authorization happened upstream (key checks).
func (s *Store) CreateConversationFrom(ctx context.Context, workspaceID, title, source string) (Conversation, error) {
	var c Conversation
	err := s.pool.QueryRow(ctx,
		`INSERT INTO conversations (workspace_id, title, source)
		 VALUES ($1, $2, $3)
		 RETURNING id::text, workspace_id::text, title, source, created_at, updated_at`,
		workspaceID, title, source,
	).Scan(&c.ID, &c.WorkspaceID, &c.Title, &c.Source, &c.CreatedAt, &c.UpdatedAt)
	if err != nil {
		return Conversation{}, notFoundOnBadUUID(err)
	}
	return c, nil
}

// AppendMessage adds a turn and bumps the conversation's activity time.
// Visibility must have been checked by the caller; this runs in one
// transaction so a thread can never gain a message without a bumped
// updated_at.
func (s *Store) AppendMessage(ctx context.Context, conversationID, role, content string, sources []byte) (Message, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Message{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var m Message
	err = tx.QueryRow(ctx,
		`INSERT INTO messages (conversation_id, role, content, sources)
		 VALUES ($1, $2, $3, $4)
		 RETURNING id::text, conversation_id::text, role, content, sources, created_at`,
		conversationID, role, content, sources,
	).Scan(&m.ID, &m.ConversationID, &m.Role, &m.Content, &m.Sources, &m.CreatedAt)
	if err != nil {
		return Message{}, notFoundOnBadUUID(err)
	}
	if _, err := tx.Exec(ctx,
		`UPDATE conversations SET updated_at = now() WHERE id = $1`, conversationID); err != nil {
		return Message{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Message{}, err
	}
	return m, nil
}

// RecentTurns returns the last n turns of a conversation in chronological
// order, for building the model's follow-up context. Visibility must have
// been checked by the caller.
func (s *Store) RecentTurns(ctx context.Context, conversationID string, n int) ([]Message, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT role, content FROM (
		   SELECT role, content, seq FROM messages
		   WHERE conversation_id = $1
		   ORDER BY seq DESC
		   LIMIT $2
		 ) latest ORDER BY seq`,
		conversationID, n,
	)
	if err != nil {
		return nil, notFoundOnBadUUID(err)
	}
	defer rows.Close()
	out := []Message{}
	for rows.Next() {
		var m Message
		if err := rows.Scan(&m.Role, &m.Content); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// DeleteConversation removes a thread (messages cascade) if the user is a
// member of its workspace.
func (s *Store) DeleteConversation(ctx context.Context, userID, workspaceID, conversationID string) error {
	tag, err := s.pool.Exec(ctx,
		`DELETE FROM conversations c
		 USING workspace_members m
		 WHERE c.id = $1 AND c.workspace_id = $2
		   AND m.workspace_id = c.workspace_id AND m.user_id = $3`,
		conversationID, workspaceID, userID,
	)
	if err != nil {
		return notFoundOnBadUUID(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
