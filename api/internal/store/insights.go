package store

import (
	"context"
	"time"
)

// Insights summarizes answer quality and usage for a workspace, computed
// from the persisted transcripts — no extra bookkeeping, no LLM judging.
type Insights struct {
	Questions      int     `json:"questions"`
	Answers        int     `json:"answers"`
	Unanswered     int     `json:"unanswered"`
	CitedAnswers   int     `json:"cited_answers"`
	SourcedAnswers int     `json:"sourced_answers"`
	AvgSources     float64 `json:"avg_sources"`

	Channels  []ChannelCount  `json:"channels"`
	Documents []StatusCount   `json:"documents"`
	Daily     []DailyQuestion `json:"daily"`
}

// ChannelCount is question volume per conversation channel (app/widget/api).
type ChannelCount struct {
	Source    string `json:"source"`
	Questions int    `json:"questions"`
}

// StatusCount is document volume per ingestion status.
type StatusCount struct {
	Status string `json:"status"`
	Count  int    `json:"count"`
}

// DailyQuestion is question volume for one day.
type DailyQuestion struct {
	Day       time.Time `json:"day"`
	Questions int       `json:"questions"`
}

// WorkspaceInsights computes the workspace's quality metrics (members only).
func (s *Store) WorkspaceInsights(ctx context.Context, userID, workspaceID string) (Insights, error) {
	if _, err := s.GetWorkspaceForUser(ctx, userID, workspaceID); err != nil {
		return Insights{}, err
	}
	var in Insights

	// Core answer-quality counters. "Cited" means the answer carries [n]
	// markers; "sourced" means retrieval actually supplied context.
	err := s.pool.QueryRow(ctx,
		`SELECT
		   count(*) FILTER (WHERE m.role = 'user'),
		   count(*) FILTER (WHERE m.role = 'assistant'),
		   count(*) FILTER (WHERE m.role = 'assistant' AND m.content ~ '\[[0-9]+\]'),
		   count(*) FILTER (WHERE m.role = 'assistant' AND m.sources IS NOT NULL AND jsonb_array_length(m.sources) > 0),
		   COALESCE(avg(jsonb_array_length(m.sources)) FILTER (WHERE m.role = 'assistant' AND m.sources IS NOT NULL), 0)
		 FROM messages m
		 JOIN conversations c ON c.id = m.conversation_id
		 WHERE c.workspace_id = $1`,
		workspaceID,
	).Scan(&in.Questions, &in.Answers, &in.CitedAnswers, &in.SourcedAnswers, &in.AvgSources)
	if err != nil {
		return Insights{}, err
	}

	// A question is unanswered when no assistant turn follows it — failed
	// answers are deliberately kept out of transcripts, so this surfaces them.
	err = s.pool.QueryRow(ctx,
		`SELECT count(*) FROM (
		   SELECT m.role, lead(m.role) OVER (PARTITION BY m.conversation_id ORDER BY m.seq) AS next_role
		   FROM messages m
		   JOIN conversations c ON c.id = m.conversation_id
		   WHERE c.workspace_id = $1
		 ) t WHERE t.role = 'user' AND (t.next_role IS NULL OR t.next_role = 'user')`,
		workspaceID,
	).Scan(&in.Unanswered)
	if err != nil {
		return Insights{}, err
	}

	rows, err := s.pool.Query(ctx,
		`SELECT c.source, count(*) FILTER (WHERE m.role = 'user')
		 FROM messages m
		 JOIN conversations c ON c.id = m.conversation_id
		 WHERE c.workspace_id = $1
		 GROUP BY c.source ORDER BY 2 DESC`,
		workspaceID,
	)
	if err != nil {
		return Insights{}, err
	}
	defer rows.Close()
	in.Channels = []ChannelCount{}
	for rows.Next() {
		var c ChannelCount
		if err := rows.Scan(&c.Source, &c.Questions); err != nil {
			return Insights{}, err
		}
		in.Channels = append(in.Channels, c)
	}
	if err := rows.Err(); err != nil {
		return Insights{}, err
	}

	rows, err = s.pool.Query(ctx,
		`SELECT status, count(*) FROM documents WHERE workspace_id = $1 GROUP BY status ORDER BY 2 DESC`,
		workspaceID,
	)
	if err != nil {
		return Insights{}, err
	}
	defer rows.Close()
	in.Documents = []StatusCount{}
	for rows.Next() {
		var d StatusCount
		if err := rows.Scan(&d.Status, &d.Count); err != nil {
			return Insights{}, err
		}
		in.Documents = append(in.Documents, d)
	}
	if err := rows.Err(); err != nil {
		return Insights{}, err
	}

	rows, err = s.pool.Query(ctx,
		`SELECT date_trunc('day', m.created_at), count(*)
		 FROM messages m
		 JOIN conversations c ON c.id = m.conversation_id
		 WHERE c.workspace_id = $1 AND m.role = 'user' AND m.created_at >= now() - interval '14 days'
		 GROUP BY 1 ORDER BY 1`,
		workspaceID,
	)
	if err != nil {
		return Insights{}, err
	}
	defer rows.Close()
	in.Daily = []DailyQuestion{}
	for rows.Next() {
		var d DailyQuestion
		if err := rows.Scan(&d.Day, &d.Questions); err != nil {
			return Insights{}, err
		}
		in.Daily = append(in.Daily, d)
	}
	return in, rows.Err()
}
