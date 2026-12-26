package assistant

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/raphi011/mise/internal/ai"
	"github.com/raphi011/mise/internal/store"
)

// Limits on the texts that go to the model with every message, in
// characters.
const (
	MaxPrompt       = 8000
	MaxInstructions = 2000
)

// Prompt returns the part of the system prompt that the household's admins
// can change, and whether they did. FixedPrompt always follows it.
func (s *Service) Prompt(ctx context.Context, sc store.Scoped) (text string, custom bool, err error) {
	var stored *string
	err = sc.Read().Get(ctx, &stored, `SELECT assistant_prompt FROM ai_settings WHERE household_id = ?`, sc.HouseholdID())
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", false, fmt.Errorf("assistant: prompt: %w", err)
	}
	if stored == nil {
		return DefaultPrompt, false, nil
	}
	return *stored, true, nil
}

// SavePrompt replaces the household's part of the system prompt. An empty
// text and the default itself go back to the default, also to that of later
// releases. The last save wins, as for the other AI settings. It fails with
// FieldErrors, or ai.ErrDisabled for a household without AI settings.
func (s *Service) SavePrompt(ctx context.Context, sc store.Scoped, by uuid.UUID, text string) error {
	text = cleanText(text)
	if utf8.RuneCountInString(text) > MaxPrompt {
		return FieldErrors{"prompt": "form.error.tooLong"}
	}
	var stored *string
	if text != "" && text != DefaultPrompt {
		stored = &text
	}
	return sc.Tx(ctx, func(ctx context.Context, q store.Querier) error {
		res, err := q.Exec(ctx, `UPDATE ai_settings SET assistant_prompt = ?, updated_by = ?, updated_at = ? WHERE household_id = ?`,
			stored, by, s.now(), sc.HouseholdID())
		if err != nil {
			return fmt.Errorf("assistant: save prompt: %w", err)
		}
		n, err := res.RowsAffected()
		if err == nil && n == 0 {
			err = ai.ErrDisabled
		}
		return err
	})
}

// Instructions returns what the member wants the assistant to keep in mind,
// or "". It may be about their health: show it to nobody else and don't log
// it.
func (s *Service) Instructions(ctx context.Context, sc store.Scoped, user uuid.UUID) (string, error) {
	var text string
	err := sc.Read().Get(ctx, &text, `SELECT text FROM assistant_instructions WHERE household_id = ? AND user_id = ?`, sc.HouseholdID(), user)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("assistant: instructions: %w", err)
	}
	return text, nil
}

// SaveInstructions replaces the member's instructions; an empty text
// deletes them. It fails with FieldErrors.
func (s *Service) SaveInstructions(ctx context.Context, sc store.Scoped, user uuid.UUID, text string) error {
	text = cleanText(text)
	if utf8.RuneCountInString(text) > MaxInstructions {
		return FieldErrors{"instructions": "form.error.tooLong"}
	}
	return sc.Tx(ctx, func(ctx context.Context, q store.Querier) error {
		var err error
		if text == "" {
			_, err = q.Exec(ctx, `DELETE FROM assistant_instructions WHERE household_id = ? AND user_id = ?`, sc.HouseholdID(), user)
		} else {
			_, err = q.Exec(ctx, `INSERT INTO assistant_instructions (household_id, user_id, text, updated_at) VALUES (?, ?, ?, ?)
				ON CONFLICT (household_id, user_id) DO UPDATE SET text = excluded.text, updated_at = excluded.updated_at`,
				sc.HouseholdID(), user, text, s.now())
		}
		if err != nil {
			return fmt.Errorf("assistant: save instructions: %w", err)
		}
		return nil
	})
}

// cleanText normalises a submitted text: browsers send CRLF line ends, and
// Postgres stores no NUL characters.
func cleanText(s string) string {
	s = strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "")
	return strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
}

// InstructionsEdit is a change to a member's instructions that the
// assistant proposes: Remove is a part of the text, and Add takes its place
// or, without one, goes to the end.
type InstructionsEdit struct {
	Remove, Add string
}

// Apply returns text with the change made. It fails with FieldErrors.
func (e InstructionsEdit) Apply(text string) (string, error) {
	remove, add := cleanText(e.Remove), cleanText(visible(e.Add))
	switch n := strings.Count(text, remove); {
	case remove == "" && add == "":
		return "", FieldErrors{"add": "form.error.required"}
	case remove == "" && text == "":
		text = add
	case remove == "":
		text += "\n" + add
	case n == 0:
		return "", FieldErrors{"remove": "instructions.error.notThere"}
	case n > 1:
		return "", FieldErrors{"remove": "instructions.error.twice"}
	default:
		before, after, _ := strings.Cut(text, remove)
		if add == "" && (before == "" || strings.HasSuffix(before, "\n")) {
			after = strings.TrimPrefix(after, "\n") // the line is gone
		}
		text = cleanText(before + add + after)
	}
	if utf8.RuneCountInString(text) > MaxInstructions {
		return "", FieldErrors{"add": "instructions.error.full"}
	}
	return text, nil
}

// visible drops the characters of s that the member would not see when
// they confirm it.
func visible(s string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && Hidden(r) {
			return -1
		}
		return r
	}, s)
}

// SwapInstructions replaces the member's instructions if they are still
// was. It fails with ErrStale when they are not.
func (s *Service) SwapInstructions(ctx context.Context, sc store.Scoped, user uuid.UUID, was, text string) error {
	return sc.Tx(ctx, func(ctx context.Context, q store.Querier) error {
		var res sql.Result
		var err error
		switch {
		case was == "":
			res, err = q.Exec(ctx, `INSERT INTO assistant_instructions (household_id, user_id, text, updated_at) VALUES (?, ?, ?, ?)
				ON CONFLICT (household_id, user_id) DO NOTHING`, sc.HouseholdID(), user, text, s.now())
		case text == "":
			res, err = q.Exec(ctx, `DELETE FROM assistant_instructions WHERE household_id = ? AND user_id = ? AND text = ?`, sc.HouseholdID(), user, was)
		default:
			res, err = q.Exec(ctx, `UPDATE assistant_instructions SET text = ?, updated_at = ? WHERE household_id = ? AND user_id = ? AND text = ?`,
				text, s.now(), sc.HouseholdID(), user, was)
		}
		if err != nil {
			return fmt.Errorf("assistant: change instructions: %w", err)
		}
		n, err := res.RowsAffected()
		if err == nil && n == 0 {
			err = ErrStale
		}
		return err
	})
}
