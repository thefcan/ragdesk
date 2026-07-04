package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Job is one unit of asynchronous work.
type Job struct {
	ID       int64
	Kind     string
	Payload  json.RawMessage
	Attempts int
}

// EnqueueJob schedules work of the given kind, optionally delayed.
func (s *Store) EnqueueJob(ctx context.Context, kind string, payload any, delay time.Duration) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx,
		`INSERT INTO jobs (kind, payload, run_at) VALUES ($1, $2, now() + $3)`,
		kind, body, delay,
	)
	return err
}

// RequeueJob puts a claimed job back with a delay and a bumped attempt count.
func (s *Store) RequeueJob(ctx context.Context, j Job, delay time.Duration) error {
	_, err := s.pool.Exec(ctx,
		`INSERT INTO jobs (kind, payload, attempts, run_at) VALUES ($1, $2, $3, now() + $4)`,
		j.Kind, j.Payload, j.Attempts+1, delay,
	)
	return err
}

// ClaimJob atomically takes the oldest due job off the queue, or returns nil
// when none is due. FOR UPDATE SKIP LOCKED keeps concurrent workers from ever
// blocking on (or double-claiming) the same row; deleting on claim keeps the
// table small, and recovery rebuilds lost work from domain state.
func (s *Store) ClaimJob(ctx context.Context) (*Job, error) {
	var j Job
	err := s.pool.QueryRow(ctx,
		`DELETE FROM jobs WHERE id = (
		   SELECT id FROM jobs WHERE run_at <= now()
		   ORDER BY id
		   FOR UPDATE SKIP LOCKED
		   LIMIT 1
		 )
		 RETURNING id, kind, payload, attempts`,
	).Scan(&j.ID, &j.Kind, &j.Payload, &j.Attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &j, nil
}
