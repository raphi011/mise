package assistant

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/raphi011/mise/internal/store"
)

const (
	// maxOpening is how many characters of the first message are kept for
	// the title. Migration 00024 cuts at the same length.
	maxOpening = 500
	// maxTitle is the length of a title, in characters.
	maxTitle = 60
)

// Conversation is one chat of a member.
type Conversation struct {
	ID uuid.UUID
	// Title is made from the first message, and empty when that has nothing
	// to make one from.
	Title string
	// ActiveAt is when its last message was sent.
	ActiveAt time.Time
}

type conversationRow struct {
	ID       uuid.UUID
	Opening  string
	ActiveAt store.Time
}

func (r conversationRow) conversation() Conversation {
	return Conversation{ID: r.ID, Title: title(r.Opening), ActiveAt: r.ActiveAt.Time}
}

const conversationSelect = `SELECT id, opening, active_at FROM assistant_conversations WHERE household_id = ? AND user_id = ?`

// Conversations returns the member's latest conversations, the last active
// first, and whether there are more than limit.
func (s *Service) Conversations(ctx context.Context, sc store.Scoped, user uuid.UUID, limit int) (list []Conversation, more bool, err error) {
	var rows []conversationRow
	if err := sc.Read().Select(ctx, &rows, conversationSelect+` ORDER BY active_at DESC, id DESC LIMIT ?`,
		sc.HouseholdID(), user, limit+1); err != nil {
		return nil, false, fmt.Errorf("assistant: conversations: %w", err)
	}
	if more = len(rows) > limit; more {
		rows = rows[:limit]
	}
	for _, r := range rows {
		list = append(list, r.conversation())
	}
	return list, more, nil
}

// Latest returns the conversation with the last message, or
// ErrNoConversation when the member has none.
func (s *Service) Latest(ctx context.Context, sc store.Scoped, user uuid.UUID) (Conversation, error) {
	list, _, err := s.Conversations(ctx, sc, user, 1)
	if err != nil {
		return Conversation{}, err
	}
	if len(list) == 0 {
		return Conversation{}, ErrNoConversation
	}
	return list[0], nil
}

// Conversation returns one conversation, or ErrNoConversation.
func (s *Service) Conversation(ctx context.Context, sc store.Scoped, user, id uuid.UUID) (Conversation, error) {
	var row conversationRow
	err := sc.Read().Get(ctx, &row, conversationSelect+` AND id = ?`, sc.HouseholdID(), user, id)
	if errors.Is(err, sql.ErrNoRows) {
		return Conversation{}, ErrNoConversation
	}
	if err != nil {
		return Conversation{}, fmt.Errorf("assistant: conversation: %w", err)
	}
	return row.conversation(), nil
}

// deleteConversation deletes a conversation; its turns go with it (ON
// DELETE CASCADE).
func (s *Service) deleteConversation(ctx context.Context, sc store.Scoped, user, id uuid.UUID) error {
	return sc.Tx(ctx, func(ctx context.Context, q store.Querier) error {
		res, err := q.Exec(ctx, `DELETE FROM assistant_conversations WHERE household_id = ? AND user_id = ? AND id = ?`, sc.HouseholdID(), user, id)
		if err != nil {
			return fmt.Errorf("assistant: delete conversation: %w", err)
		}
		n, err := res.RowsAffected()
		if err == nil && n == 0 {
			err = ErrNoConversation
		}
		return err
	})
}

// opening is what is kept of a conversation's first message.
func opening(text string) string {
	if utf8.RuneCountInString(text) <= maxOpening {
		return text
	}
	return string([]rune(text)[:maxOpening])
}

var (
	titleURL = regexp.MustCompile(`(?i)\bhttps?://[^\s<>"]+`)
	// titleMark is what Markdown puts before a line.
	titleMark = regexp.MustCompile("(?m)^\\s*(?:#{1,6}\\s+|[-*•>]\\s+|`{3,}.*$)")
	// titleAt is the @ of a reference, not that of an email address.
	titleAt = regexp.MustCompile(`(^|[\s([{"'„“])@(\S)`)
)

// title makes a title from the start of a conversation's first message: one
// line without marks, web addresses as their site, cut between words.
func title(text string) string {
	text = titleURL.ReplaceAllStringFunc(text, func(raw string) string {
		if u, err := url.Parse(raw); err == nil && u.Hostname() != "" {
			return strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
		}
		return raw
	})
	text = titleMark.ReplaceAllString(text, "")
	text = strings.NewReplacer("**", "", "`", "").Replace(text)
	text = titleAt.ReplaceAllString(text, "$1$2")
	text = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Bidi_Control, r):
			return -1
		}
		return r
	}, text)
	text = strings.Join(strings.Fields(text), " ")
	if !strings.ContainsFunc(text, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsSymbol(r) }) {
		return ""
	}
	if utf8.RuneCountInString(text) <= maxTitle {
		return text
	}
	cut := string([]rune(text)[:maxTitle])
	// A word much longer than the rest is cut itself.
	if i := strings.LastIndexByte(cut, ' '); i > len(cut)/2 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,;:.-–—(") + "…"
}
