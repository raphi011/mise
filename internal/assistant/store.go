package assistant

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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
	ID             uuid.UUID
	ConversationID uuid.UUID
	Text           string
	Refs           string
	Status         Status
	Reply          string
	Steps          string
	Actions        string
	ErrorCode      *string
	ErrorDetail    *string
	InputTokens    int
	OutputTokens   int
	CreatedAt      store.Time
}

const turnSelect = `SELECT id, conversation_id, text, refs, status, reply, steps, actions, error_code, error_detail,
	input_tokens, output_tokens, created_at FROM assistant_turns WHERE household_id = ? AND user_id = ?`

func (r turnRow) turn() (Turn, error) {
	t := Turn{ID: r.ID, Conversation: r.ConversationID, Text: r.Text, Status: r.Status, Reply: r.Reply, InputTokens: r.InputTokens, OutputTokens: r.OutputTokens,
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

func (s *Service) list(ctx context.Context, sc store.Scoped, user, conversation uuid.UUID, p Page) (turns []Turn, older bool, err error) {
	var rows []turnRow
	hh := sc.HouseholdID()
	// at is where a turn of this conversation stands in it.
	const at = `(SELECT created_at, id FROM assistant_turns WHERE household_id = ? AND user_id = ? AND conversation_id = ? AND id = ?)`
	if p.Since != uuid.Nil {
		err := sc.Read().Select(ctx, &rows, turnSelect+` AND conversation_id = ? AND (created_at, id) >= `+at+` ORDER BY created_at, id`,
			hh, user, conversation, hh, user, conversation, p.Since)
		if err != nil {
			return nil, false, fmt.Errorf("assistant: turns: %w", err)
		}
	}
	if len(rows) == 0 {
		query, args := turnSelect+` AND conversation_id = ?`, []any{hh, user, conversation}
		if p.Before != uuid.Nil {
			query, args = query+` AND (created_at, id) < `+at, append(args, hh, user, conversation, p.Before)
		}
		// One more tells whether there are older ones.
		if err := sc.Read().Select(ctx, &rows, query+` ORDER BY created_at DESC, id DESC LIMIT ?`, append(args, p.Limit+1)...); err != nil {
			return nil, false, fmt.Errorf("assistant: turns: %w", err)
		}
		if older = len(rows) > p.Limit; older {
			rows = rows[:p.Limit]
		}
		slices.Reverse(rows)
	}
	turns = make([]Turn, len(rows))
	for i, r := range rows {
		if turns[i], err = r.turn(); err != nil {
			return nil, false, err
		}
	}
	return turns, older, s.withAttachments(ctx, sc, user, turns)
}

// get returns a turn as stored, with its actions as the exact text the
// table holds, for swapActions.
func (s *Service) get(ctx context.Context, sc store.Scoped, user, id uuid.UUID) (Turn, string, error) {
	t, row, err := s.getRow(ctx, sc, user, id)
	return t, row.Actions, err
}

func (s *Service) getRow(ctx context.Context, sc store.Scoped, user, id uuid.UUID) (Turn, turnRow, error) {
	var row turnRow
	err := sc.Read().Get(ctx, &row, turnSelect+` AND id = ?`, sc.HouseholdID(), user, id)
	if errors.Is(err, sql.ErrNoRows) {
		return Turn{}, row, ErrNotFound
	}
	if err != nil {
		return Turn{}, row, fmt.Errorf("assistant: turn: %w", err)
	}
	t, err := row.turn()
	if err != nil {
		return t, row, err
	}
	one := []Turn{t}
	err = s.withAttachments(ctx, sc, user, one)
	return one[0], row, err
}

// insert stores a new turn. fresh creates its conversation unless it
// exists; otherwise one that is gone, or someone else's, is
// ErrNoConversation.
func (s *Service) insert(ctx context.Context, sc store.Scoped, user uuid.UUID, t Turn, fresh bool) error {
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
		if fresh {
			if _, err := q.Exec(ctx, `INSERT INTO assistant_conversations (id, household_id, user_id, opening, created_at, active_at)
				VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT (id) DO NOTHING`,
				t.Conversation, sc.HouseholdID(), user, opening(t.Text), at, at); err != nil {
				return err
			}
		}
		res, err := q.Exec(ctx, `UPDATE assistant_conversations SET active_at = ? WHERE household_id = ? AND user_id = ? AND id = ?`,
			at, sc.HouseholdID(), user, t.Conversation)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return cmp.Or(err, ErrNoConversation)
		}
		_, err = q.Exec(ctx, `INSERT INTO assistant_turns (id, household_id, user_id, conversation_id, text, refs, status, reply, steps, actions,
				input_tokens, output_tokens, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, '', ?, '[]', 0, 0, ?, ?)`,
			t.ID, sc.HouseholdID(), user, t.Conversation, t.Text, refs, string(t.Status), steps, at, at)
		if err != nil {
			return err
		}
		return sendAttachments(ctx, q, sc, user, t)
	})
}

// save writes what a run has done so far. The row may be gone: the member
// deleted the conversation.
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
