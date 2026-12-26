package assistant

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/raphi011/mise/internal/ai"
	"github.com/raphi011/mise/internal/store"
)

// writeTimeout bounds the writes that record what happened after a run's or
// request's own context has ended.
const writeTimeout = 10 * time.Second

type turnRow struct {
	ID           uuid.UUID
	Text         string
	Refs         string
	Status       Status
	Reply        string
	Steps        string
	Actions      string
	ErrorCode    *string
	ErrorDetail  *string
	InputTokens  int
	OutputTokens int
	CreatedAt    store.Time
}

const turnSelect = `SELECT id, text, refs, status, reply, steps, actions, error_code, error_detail,
	input_tokens, output_tokens, created_at FROM assistant_turns WHERE household_id = ? AND user_id = ?`

func (r turnRow) turn() (Turn, error) {
	t := Turn{ID: r.ID, Text: r.Text, Status: r.Status, Reply: r.Reply, InputTokens: r.InputTokens, OutputTokens: r.OutputTokens,
		CreatedAt: r.CreatedAt.Time}
	if r.ErrorCode != nil {
		t.ErrorCode = ai.ErrorCode(*r.ErrorCode)
	}
	if r.ErrorDetail != nil {
		t.ErrorDetail = *r.ErrorDetail
	}
	for _, f := range []struct {
		raw string
		dst any
	}{{r.Refs, &t.Refs}, {r.Steps, &t.Steps}, {r.Actions, &t.Actions}} {
		if err := json.Unmarshal([]byte(f.raw), f.dst); err != nil {
			return Turn{}, fmt.Errorf("assistant: turn %s: %w", r.ID, err)
		}
	}
	return t, nil
}

// encode returns v, a slice, as the JSON the table holds.
func encode[T any](v []T) (string, error) {
	if v == nil {
		return "[]", nil
	}
	b, err := json.Marshal(v)
	return string(b), err
}

func (s *Service) list(ctx context.Context, sc store.Scoped, user uuid.UUID) ([]Turn, error) {
	var rows []turnRow
	if err := sc.Read().Select(ctx, &rows, turnSelect+` ORDER BY created_at, id`, sc.HouseholdID(), user); err != nil {
		return nil, fmt.Errorf("assistant: turns: %w", err)
	}
	out := make([]Turn, len(rows))
	for i, r := range rows {
		var err error
		if out[i], err = r.turn(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// get returns a turn as stored, with its actions as the exact text the
// table holds, for swapActions.
func (s *Service) get(ctx context.Context, sc store.Scoped, user, id uuid.UUID) (Turn, string, error) {
	var row turnRow
	err := sc.Read().Get(ctx, &row, turnSelect+` AND id = ?`, sc.HouseholdID(), user, id)
	if errors.Is(err, sql.ErrNoRows) {
		return Turn{}, "", ErrNotFound
	}
	if err != nil {
		return Turn{}, "", fmt.Errorf("assistant: turn: %w", err)
	}
	t, err := row.turn()
	return t, row.Actions, err
}

func (s *Service) insert(ctx context.Context, sc store.Scoped, user uuid.UUID, t Turn) error {
	refs, err := encode(t.Refs)
	if err != nil {
		return err
	}
	steps, err := encode(t.Steps)
	if err != nil {
		return err
	}
	at := store.T(t.CreatedAt)
	return sc.Tx(ctx, func(ctx context.Context, q store.Querier) error {
		_, err := q.Exec(ctx, `INSERT INTO assistant_turns (id, household_id, user_id, text, refs, status, reply, steps, actions,
				input_tokens, output_tokens, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, '', ?, '[]', 0, 0, ?, ?)`,
			t.ID, sc.HouseholdID(), user, t.Text, refs, string(t.Status), steps, at, at)
		return err
	})
}

// save writes what a run has done so far. The row may be gone: the member
// started a new chat.
func (s *Service) save(ctx context.Context, sc store.Scoped, user uuid.UUID, t Turn) error {
	steps, err := encode(t.Steps)
	if err != nil {
		return err
	}
	actions, err := encode(t.Actions)
	if err != nil {
		return err
	}
	now := s.now()
	var finished *store.Time
	if t.Status != StatusRunning {
		finished = &now
	}
	return sc.Tx(ctx, func(ctx context.Context, q store.Querier) error {
		_, err := q.Exec(ctx, `UPDATE assistant_turns SET status = ?, reply = ?, steps = ?, actions = ?, error_code = ?, error_detail = ?,
				input_tokens = ?, output_tokens = ?, updated_at = ?, finished_at = ?
			WHERE household_id = ? AND user_id = ? AND id = ?`,
			string(t.Status), storable(t.Reply), steps, actions, nullable(string(t.ErrorCode)), nullable(storable(t.ErrorDetail)),
			t.InputTokens, t.OutputTokens, now, finished, sc.HouseholdID(), user, t.ID)
		return err
	})
}

// swapActions replaces a turn's actions if they are still old, and reports
// whether they were.
func (s *Service) swapActions(ctx context.Context, sc store.Scoped, user uuid.UUID, t Turn, old string) (bool, error) {
	actions, err := encode(t.Actions)
	if err != nil {
		return false, err
	}
	var n int64
	err = sc.Tx(ctx, func(ctx context.Context, q store.Querier) error {
		res, err := q.Exec(ctx, `UPDATE assistant_turns SET actions = ?, updated_at = ?
			WHERE household_id = ? AND user_id = ? AND id = ? AND actions = ?`,
			actions, s.now(), sc.HouseholdID(), user, t.ID, old)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	return n > 0, err
}

func (s *Service) deleteAll(ctx context.Context, sc store.Scoped, user uuid.UUID) error {
	return sc.Tx(ctx, func(ctx context.Context, q store.Querier) error {
		_, err := q.Exec(ctx, `DELETE FROM assistant_turns WHERE household_id = ? AND user_id = ?`, sc.HouseholdID(), user)
		return err
	})
}

// storable makes model text safe for both engines: Postgres stores neither
// NUL characters nor invalid UTF-8.
func storable(s string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "")
}

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
