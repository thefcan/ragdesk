package store_test

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/thefcan/ragdesk/api/internal/store"
)

// newConversationFixture prepares a clean store with a user+workspace and a
// second user who is NOT a member (for isolation checks).
func newConversationFixture(t *testing.T) (*store.Store, store.User, store.User, store.Workspace) {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL not set; skipping integration test")
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)

	st := store.New(pool)
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if _, err := pool.Exec(context.Background(),
		`TRUNCATE users, workspaces, workspace_members, conversations, messages RESTART IDENTITY CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}

	ctx := context.Background()
	alice, err := st.CreateUser(ctx, "alice@example.com", "h")
	if err != nil {
		t.Fatalf("alice: %v", err)
	}
	mallory, err := st.CreateUser(ctx, "mallory@example.com", "h")
	if err != nil {
		t.Fatalf("mallory: %v", err)
	}
	ws, err := st.CreateWorkspace(ctx, alice.ID, "WS", "ws")
	if err != nil {
		t.Fatalf("workspace: %v", err)
	}
	return st, alice, mallory, ws
}

func TestConversationLifecycle(t *testing.T) {
	st, alice, _, ws := newConversationFixture(t)
	ctx := context.Background()

	conv, err := st.CreateConversation(ctx, alice.ID, ws.ID, "How do refunds work?", "app")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if conv.Title != "How do refunds work?" || conv.Source != "app" {
		t.Fatalf("conversation = %+v", conv)
	}

	if _, err := st.AppendMessage(ctx, conv.ID, "user", "How do refunds work?", nil); err != nil {
		t.Fatalf("append user: %v", err)
	}
	srcJSON := []byte(`[{"document_id":"d","title":"Policy","snippet":"..."}]`)
	if _, err := st.AppendMessage(ctx, conv.ID, "assistant", "Within 30 days [1].", srcJSON); err != nil {
		t.Fatalf("append assistant: %v", err)
	}

	msgs, err := st.ConversationMessages(ctx, alice.ID, ws.ID, conv.ID)
	if err != nil {
		t.Fatalf("messages: %v", err)
	}
	if len(msgs) != 2 || msgs[0].Role != "user" || msgs[1].Role != "assistant" {
		t.Fatalf("messages = %+v, want user then assistant", msgs)
	}
	if string(msgs[1].Sources) == "" {
		t.Fatal("assistant message lost its sources")
	}

	list, err := st.ListConversations(ctx, alice.ID, ws.ID)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 1 || list[0].ID != conv.ID {
		t.Fatalf("list = %+v, want the one conversation", list)
	}
	if !list[0].UpdatedAt.After(conv.UpdatedAt) {
		t.Fatalf("updated_at did not advance after appends: %v vs %v", list[0].UpdatedAt, conv.UpdatedAt)
	}

	if err := st.DeleteConversation(ctx, alice.ID, ws.ID, conv.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if list, _ := st.ListConversations(ctx, alice.ID, ws.ID); len(list) != 0 {
		t.Fatalf("after delete list = %+v, want empty", list)
	}
}

func TestConversationTenantIsolation(t *testing.T) {
	st, alice, mallory, ws := newConversationFixture(t)
	ctx := context.Background()

	conv, err := st.CreateConversation(ctx, alice.ID, ws.ID, "secret", "app")
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	if _, err := st.CreateConversation(ctx, mallory.ID, ws.ID, "intrusion", "app"); err != store.ErrNotFound {
		t.Fatalf("foreign create err = %v, want ErrNotFound", err)
	}
	if _, err := st.ListConversations(ctx, mallory.ID, ws.ID); err != store.ErrNotFound {
		t.Fatalf("foreign list err = %v, want ErrNotFound", err)
	}
	if _, err := st.ConversationMessages(ctx, mallory.ID, ws.ID, conv.ID); err != store.ErrNotFound {
		t.Fatalf("foreign messages err = %v, want ErrNotFound", err)
	}
	if err := st.DeleteConversation(ctx, mallory.ID, ws.ID, conv.ID); err != store.ErrNotFound {
		t.Fatalf("foreign delete err = %v, want ErrNotFound", err)
	}
	// Malformed ids read as not-found, never as SQL errors.
	if _, err := st.GetConversation(ctx, alice.ID, ws.ID, "not-a-uuid"); err != store.ErrNotFound {
		t.Fatalf("bad uuid err = %v, want ErrNotFound", err)
	}
}

func TestRecentTurnsReturnsLastNInOrder(t *testing.T) {
	st, alice, _, ws := newConversationFixture(t)
	ctx := context.Background()

	conv, err := st.CreateConversation(ctx, alice.ID, ws.ID, "long chat", "app")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	for i := 1; i <= 6; i++ {
		role := "user"
		if i%2 == 0 {
			role = "assistant"
		}
		if _, err := st.AppendMessage(ctx, conv.ID, role, fmt.Sprintf("turn %d", i), nil); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}

	turns, err := st.RecentTurns(ctx, conv.ID, 4)
	if err != nil {
		t.Fatalf("recent: %v", err)
	}
	if len(turns) != 4 {
		t.Fatalf("got %d turns, want 4", len(turns))
	}
	for i, want := range []string{"turn 3", "turn 4", "turn 5", "turn 6"} {
		if turns[i].Content != want {
			t.Fatalf("turns[%d] = %q, want %q (chronological order of the last 4)", i, turns[i].Content, want)
		}
	}
}
