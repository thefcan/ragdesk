package store_test

import (
	"context"
	"testing"

	"github.com/thefcan/ragdesk/api/internal/store"
)

func TestWorkspaceInsights(t *testing.T) {
	st, alice, mallory, ws := newConversationFixture(t)
	ctx := context.Background()

	// App thread: cited+sourced answer, then an unanswered follow-up.
	app, err := st.CreateConversation(ctx, alice.ID, ws.ID, "app thread", "app")
	if err != nil {
		t.Fatalf("app conv: %v", err)
	}
	mustAppend := func(convID, role, content string, sources []byte) {
		t.Helper()
		if _, err := st.AppendMessage(ctx, convID, role, content, sources); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	mustAppend(app.ID, "user", "How do refunds work?", nil)
	mustAppend(app.ID, "assistant", "Within 30 days [1].", []byte(`[{"document_id":"d","title":"Policy","snippet":"s"}]`))
	mustAppend(app.ID, "user", "This one never got an answer", nil)

	// Widget thread: an uncited, unsourced answer.
	widget, err := st.CreateWidgetConversation(ctx, ws.ID, "widget thread")
	if err != nil {
		t.Fatalf("widget conv: %v", err)
	}
	mustAppend(widget.ID, "user", "Hello?", nil)
	mustAppend(widget.ID, "assistant", "Hi there, no sources used.", nil)

	in, err := st.WorkspaceInsights(ctx, alice.ID, ws.ID)
	if err != nil {
		t.Fatalf("insights: %v", err)
	}
	if in.Questions != 3 || in.Answers != 2 {
		t.Fatalf("questions/answers = %d/%d, want 3/2", in.Questions, in.Answers)
	}
	if in.Unanswered != 1 {
		t.Fatalf("unanswered = %d, want 1", in.Unanswered)
	}
	if in.CitedAnswers != 1 || in.SourcedAnswers != 1 {
		t.Fatalf("cited/sourced = %d/%d, want 1/1", in.CitedAnswers, in.SourcedAnswers)
	}
	if in.AvgSources != 1 {
		t.Fatalf("avg sources = %v, want 1 (one sourced answer with one card)", in.AvgSources)
	}
	channels := map[string]int{}
	for _, c := range in.Channels {
		channels[c.Source] = c.Questions
	}
	if channels["app"] != 2 || channels["widget"] != 1 {
		t.Fatalf("channels = %v, want app=2 widget=1", channels)
	}
	if len(in.Daily) != 1 || in.Daily[0].Questions != 3 {
		t.Fatalf("daily = %+v, want one bucket with 3 questions", in.Daily)
	}

	// Tenant isolation holds for insights too.
	if _, err := st.WorkspaceInsights(ctx, mallory.ID, ws.ID); err != store.ErrNotFound {
		t.Fatalf("foreign insights err = %v, want ErrNotFound", err)
	}
}
