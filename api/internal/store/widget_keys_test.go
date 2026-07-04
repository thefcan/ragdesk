package store_test

import (
	"context"
	"strings"
	"testing"

	"github.com/thefcan/ragdesk/api/internal/store"
)

func TestWidgetKeyLifecycle(t *testing.T) {
	st, alice, _, ws := newConversationFixture(t)
	ctx := context.Background()

	k, err := st.CreateWidgetKey(ctx, alice.ID, ws.ID, "Docs site", []string{"https://docs.acme.com"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if !strings.HasPrefix(k.Key, "rdw_") || len(k.Key) < 20 {
		t.Fatalf("key = %q, want an rdw_-prefixed identifier", k.Key)
	}
	if len(k.AllowedOrigins) != 1 || k.AllowedOrigins[0] != "https://docs.acme.com" {
		t.Fatalf("origins = %v", k.AllowedOrigins)
	}

	got, err := st.ActiveWidgetKey(ctx, k.Key)
	if err != nil || got.WorkspaceID != ws.ID {
		t.Fatalf("active lookup = %+v, %v", got, err)
	}

	if err := st.RevokeWidgetKey(ctx, alice.ID, ws.ID, k.ID); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if _, err := st.ActiveWidgetKey(ctx, k.Key); err != store.ErrNotFound {
		t.Fatalf("revoked lookup err = %v, want ErrNotFound", err)
	}
	list, err := st.ListWidgetKeys(ctx, alice.ID, ws.ID)
	if err != nil || len(list) != 1 || list[0].RevokedAt == nil {
		t.Fatalf("list after revoke = %+v, %v (want one entry with revoked_at)", list, err)
	}
	// Revoking twice reads as not found (already inactive).
	if err := st.RevokeWidgetKey(ctx, alice.ID, ws.ID, k.ID); err != store.ErrNotFound {
		t.Fatalf("double revoke err = %v, want ErrNotFound", err)
	}
}

func TestWidgetKeyRoles(t *testing.T) {
	st, alice, mallory, ws := newConversationFixture(t)
	ctx := context.Background()

	// Outsiders read as not-found; plain members may look but not manage.
	if _, err := st.CreateWidgetKey(ctx, mallory.ID, ws.ID, "x", []string{"https://a"}); err != store.ErrNotFound {
		t.Fatalf("outsider create err = %v, want ErrNotFound", err)
	}
	if _, err := st.AddMemberByEmail(ctx, alice.ID, ws.ID, "mallory@example.com", "member"); err != nil {
		t.Fatalf("add member: %v", err)
	}
	if _, err := st.CreateWidgetKey(ctx, mallory.ID, ws.ID, "x", []string{"https://a"}); err != store.ErrForbidden {
		t.Fatalf("member create err = %v, want ErrForbidden", err)
	}
	k, err := st.CreateWidgetKey(ctx, alice.ID, ws.ID, "Docs", []string{"https://a"})
	if err != nil {
		t.Fatalf("owner create: %v", err)
	}
	if err := st.RevokeWidgetKey(ctx, mallory.ID, ws.ID, k.ID); err != store.ErrForbidden {
		t.Fatalf("member revoke err = %v, want ErrForbidden", err)
	}
	if list, err := st.ListWidgetKeys(ctx, mallory.ID, ws.ID); err != nil || len(list) != 1 {
		t.Fatalf("member list = %+v, %v (members may view)", list, err)
	}
}

func TestWidgetConversationIsolation(t *testing.T) {
	st, alice, _, ws := newConversationFixture(t)
	ctx := context.Background()

	appConv, err := st.CreateConversation(ctx, alice.ID, ws.ID, "in-app", "app")
	if err != nil {
		t.Fatalf("app conv: %v", err)
	}
	// The public path must never resolve an in-app thread.
	if _, err := st.WidgetConversation(ctx, ws.ID, appConv.ID); err != store.ErrNotFound {
		t.Fatalf("app conv via widget path err = %v, want ErrNotFound", err)
	}

	wConv, err := st.CreateWidgetConversation(ctx, ws.ID, "visitor question")
	if err != nil {
		t.Fatalf("widget conv: %v", err)
	}
	if wConv.Source != "widget" {
		t.Fatalf("source = %q, want widget", wConv.Source)
	}
	if _, err := st.WidgetConversation(ctx, ws.ID, wConv.ID); err != nil {
		t.Fatalf("widget conv lookup: %v", err)
	}
	// Wrong workspace never resolves.
	if _, err := st.WidgetConversation(ctx, appConv.ID /* not a workspace id */, wConv.ID); err != store.ErrNotFound {
		t.Fatalf("cross-workspace lookup err = %v, want ErrNotFound", err)
	}
	// Widget threads are visible to the workspace owner in the app.
	list, err := st.ListConversations(ctx, alice.ID, ws.ID)
	if err != nil || len(list) != 2 {
		t.Fatalf("owner list = %d convs, %v (want both app and widget)", len(list), err)
	}
}
