package store_test

import (
	"context"
	"strings"
	"testing"

	"github.com/thefcan/ragdesk/api/internal/store"
)

func TestAPIKeyLifecycle(t *testing.T) {
	st, alice, _, ws := newConversationFixture(t)
	ctx := context.Background()

	k, err := st.CreateAPIKey(ctx, alice.ID, ws.ID, "CI pipeline", []string{"chat", "documents"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if !strings.HasPrefix(k.Key, "rd_live_") {
		t.Fatalf("key = %q, want rd_live_ prefix", k.Key)
	}
	if !strings.HasPrefix(k.Key, strings.TrimSuffix(k.KeyPrefix, "…")) {
		t.Fatalf("prefix %q does not match key %q", k.KeyPrefix, k.Key)
	}
	if !k.HasScope("chat") || !k.HasScope("documents") || k.HasScope("admin") {
		t.Fatalf("scopes = %v", k.Scopes)
	}

	// The secret never comes back from listings.
	list, err := st.ListAPIKeys(ctx, alice.ID, ws.ID)
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if list[0].Key != "" {
		t.Fatal("listing leaked the full secret")
	}

	// The hash resolves the key; wrong secrets do not.
	got, err := st.ActiveAPIKeyByHash(ctx, store.HashAPIKey(k.Key))
	if err != nil || got.ID != k.ID || got.WorkspaceID != ws.ID {
		t.Fatalf("hash lookup = %+v, %v", got, err)
	}
	if _, err := st.ActiveAPIKeyByHash(ctx, store.HashAPIKey("rd_live_wrong")); err != store.ErrNotFound {
		t.Fatalf("wrong secret err = %v, want ErrNotFound", err)
	}

	// Revocation cuts access immediately and stays auditable.
	if err := st.RevokeAPIKey(ctx, alice.ID, ws.ID, k.ID); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if _, err := st.ActiveAPIKeyByHash(ctx, store.HashAPIKey(k.Key)); err != store.ErrNotFound {
		t.Fatalf("revoked lookup err = %v, want ErrNotFound", err)
	}
	list, _ = st.ListAPIKeys(ctx, alice.ID, ws.ID)
	if len(list) != 1 || list[0].RevokedAt == nil {
		t.Fatalf("list after revoke = %+v", list)
	}
}

func TestAPIKeyRoles(t *testing.T) {
	st, alice, mallory, ws := newConversationFixture(t)
	ctx := context.Background()

	if _, err := st.CreateAPIKey(ctx, mallory.ID, ws.ID, "x", []string{"chat"}); err != store.ErrNotFound {
		t.Fatalf("outsider create err = %v, want ErrNotFound", err)
	}
	if _, err := st.AddMemberByEmail(ctx, alice.ID, ws.ID, "mallory@example.com", "member"); err != nil {
		t.Fatalf("add member: %v", err)
	}
	if _, err := st.CreateAPIKey(ctx, mallory.ID, ws.ID, "x", []string{"chat"}); err != store.ErrForbidden {
		t.Fatalf("member create err = %v, want ErrForbidden", err)
	}
	k, err := st.CreateAPIKey(ctx, alice.ID, ws.ID, "ok", []string{"chat"})
	if err != nil {
		t.Fatalf("owner create: %v", err)
	}
	if err := st.RevokeAPIKey(ctx, mallory.ID, ws.ID, k.ID); err != store.ErrForbidden {
		t.Fatalf("member revoke err = %v, want ErrForbidden", err)
	}
}

func TestAPIConversationIsolation(t *testing.T) {
	st, alice, _, ws := newConversationFixture(t)
	ctx := context.Background()

	appConv, _ := st.CreateConversation(ctx, alice.ID, ws.ID, "in-app", "app")
	widgetConv, _ := st.CreateWidgetConversation(ctx, ws.ID, "widget thread")
	apiConv, err := st.CreateConversationFrom(ctx, ws.ID, "api thread", "api")
	if err != nil {
		t.Fatalf("api conv: %v", err)
	}

	// Each channel only resolves its own threads.
	if _, err := st.ConversationFrom(ctx, ws.ID, appConv.ID, "api"); err != store.ErrNotFound {
		t.Fatalf("app thread via api err = %v, want ErrNotFound", err)
	}
	if _, err := st.ConversationFrom(ctx, ws.ID, widgetConv.ID, "api"); err != store.ErrNotFound {
		t.Fatalf("widget thread via api err = %v, want ErrNotFound", err)
	}
	if _, err := st.ConversationFrom(ctx, ws.ID, apiConv.ID, "api"); err != nil {
		t.Fatalf("api thread via api: %v", err)
	}
}
