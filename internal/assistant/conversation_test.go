package assistant

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/raphi011/mise/internal/store"
)

func TestConversations(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		started := make(chan struct{})
		e := newEnv(t, db, says("One."), says("Two."), says("Three."), blocks(started, "x"))
		var clock time.Time
		e.s.cfg.Now = func() time.Time { clock = clock.Add(time.Minute); return clock }
		clock = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

		// Without a conversation the first message starts one and the next
		// one goes on in it.
		first := e.ask(t, "Plan *the* week")
		a, b := first.Conversation, store.NewID()
		if a == uuid.Nil {
			t.Fatal("no conversation")
		}
		e.wait(t, e.sendTo(t, b, true, "# Bread").ID)
		list, more, err := e.s.Conversations(ctx, e.sc, e.hh.Admin, 10)
		if err != nil || more || len(list) != 2 || list[0].ID != b || list[1].ID != a || list[0].Title != "Bread" {
			t.Fatalf("list %+v, %v, %v", list, more, err)
		}
		if one, more, _ := e.s.Conversations(ctx, e.sc, e.hh.Admin, 1); len(one) != 1 || !more {
			t.Errorf("one of two: %+v, more %v", one, more)
		}

		// The older one comes first again once it goes on, and the model
		// sees nothing of the other.
		e.wait(t, e.sendTo(t, a, false, "And then?").ID)
		if c, err := e.s.Latest(ctx, e.sc, e.hh.Admin); err != nil || c.ID != a || c.Title != "Plan *the* week" {
			t.Errorf("latest %+v, %v", c, err)
		}
		msgs := e.model.requests()[2].Messages
		if text := fmt.Sprint(msgs); len(msgs) != 3 || !strings.Contains(text, "Plan *the* week") || strings.Contains(text, "Bread") || strings.Contains(text, "Two.") {
			t.Errorf("history %+v", msgs)
		}

		// One answer at a time, stopped only from its own conversation.
		e.sendTo(t, b, false, "More bread")
		<-started
		if _, err := e.s.Send(ctx, e.sc, e.hh.Admin, SendInput{ID: store.NewID(), Conversation: a, Text: "x"}); !errors.Is(err, ErrBusy) {
			t.Errorf("message to another conversation: %v", err)
		}
		if err := e.s.Stop(ctx, e.sc, e.hh.Admin, a); err != nil {
			t.Fatal(err)
		}
		if r, ok := e.s.Running(e.hh.Admin, e.hh.ID); !ok || r.Conversation != b {
			t.Errorf("running %+v, %v", r, ok)
		}
		if err := e.s.Delete(ctx, e.sc, e.hh.Admin, a); err != nil {
			t.Fatal(err)
		}
		if _, ok := e.s.Running(e.hh.Admin, e.hh.ID); !ok {
			t.Error("deleting one conversation stopped the answer in another")
		}
		if err := e.s.Stop(ctx, e.sc, e.hh.Admin, b); err != nil {
			t.Fatal(err)
		}
		if n := len(turnsOf(t, e.s, e.sc, e.hh.Admin, b)); n != 2 {
			t.Errorf("%d turns left in the other conversation", n)
		}

		// A deleted one stays deleted: only a new chat's first message
		// makes one.
		if _, err := e.s.Send(ctx, e.sc, e.hh.Admin, SendInput{ID: store.NewID(), Conversation: a, Text: "x"}); !errors.Is(err, ErrNoConversation) {
			t.Errorf("message to a deleted conversation: %v", err)
		}
		if _, ok := e.s.Running(e.hh.Admin, e.hh.ID); ok {
			t.Error("the refused message runs")
		}
	})
}

func TestTurnPages(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		e := newEnv(t, db)
		at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		// Two at a time in the same instant: the id decides.
		conv, now := store.NewID(), at
		var all []uuid.UUID
		for i := range 7 {
			if i%2 == 0 {
				now = now.Add(time.Second)
			}
			turn := Turn{ID: store.NewID(), Conversation: conv, Text: "m", Status: StatusDone, CreatedAt: now}
			if err := e.s.insert(ctx, e.sc, e.hh.Admin, turn, i == 0); err != nil {
				t.Fatal(err)
			}
			all = append(all, turn.ID)
		}
		get := func(p Page) ([]uuid.UUID, bool) {
			t.Helper()
			turns, older, err := e.s.Turns(ctx, e.sc, e.hh.Admin, conv, p)
			if err != nil {
				t.Fatal(err)
			}
			var got []uuid.UUID
			for _, turn := range turns {
				got = append(got, turn.ID)
			}
			return got, older
		}
		for _, tt := range []struct {
			name  string
			page  Page
			want  []uuid.UUID
			older bool
		}{
			{"latest", Page{Limit: 3}, all[4:], true},
			{"before", Page{Before: all[4], Limit: 3}, all[1:4], true},
			{"the rest", Page{Before: all[1], Limit: 3}, all[:1], false},
			{"exactly", Page{Before: all[3], Limit: 3}, all[:3], false},
			{"since", Page{Since: all[1], Limit: 3}, all[1:], false},
			{"since an unknown one", Page{Since: store.NewID(), Limit: 3}, all[4:], true},
			{"before an unknown one", Page{Before: store.NewID(), Limit: 3}, nil, false},
		} {
			if got, older := get(tt.page); !slices.Equal(got, tt.want) || older != tt.older {
				t.Errorf("%s: %v, older %v; want %v, %v", tt.name, got, older, tt.want, tt.older)
			}
		}
	})
}

func TestTitle(t *testing.T) {
	for _, tt := range []struct{ in, want string }{
		{"Plan the week", "Plan the week"},
		{"  # Plan\n\n- the   week ", "Plan the week"},
		{"Cook @Leek soup, mail me@example.com", "Cook Leek soup, mail me@example.com"},
		{"Import https://www.Example.com/a/very/long?path=1 please", "Import example.com please"},
		{"**Bold** `code`", "Bold code"},
		{"What goes with 3 * 4 and snake_case?", "What goes with 3 * 4 and snake_case?"},
		{strings.Repeat("word ", 30), strings.TrimSpace(strings.Repeat("word ", 12)) + "…"},
		{strings.Repeat("ä", 100), strings.Repeat("ä", 60) + "…"},
		{"safe\u202etxt", "safetxt"},
		{"🍕", "🍕"},
		{" ?! \n", ""},
		{"", ""},
	} {
		if got := title(tt.in); got != tt.want {
			t.Errorf("title(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
	if got := opening(strings.Repeat("ü", 600)); got != strings.Repeat("ü", 500) {
		t.Errorf("opening has %d bytes", len(got))
	}
}
