package assistant

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/raphi011/mise/internal/ai"
	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/store/storetest"
)

// withSettings gives the household saved AI settings, which the prompt is
// part of.
func withSettings(t *testing.T, db *store.DB, hh, by uuid.UUID) {
	t.Helper()
	now := store.Now()
	if err := db.System().Tx(t.Context(), func(ctx context.Context, q store.Querier) error {
		_, err := q.Exec(ctx, `INSERT INTO ai_settings (household_id, enabled, provider, endpoint, model, api_key_enc, allow_fetch_page, allow_search_items,
			allow_create_item, allow_assistant, updated_by, created_at, updated_at) VALUES (?, ?, 'openai', 'e', 'm', 'sealed', ?, ?, ?, ?, ?, ?, ?)`,
			hh, true, true, true, false, true, by, now, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPrompt(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		e := newEnv(t, db)
		other := storetest.NewHousehold(t, db, "other")
		check := func(when, want string, wantCustom bool) {
			t.Helper()
			if got, custom, err := e.s.Prompt(ctx, e.sc); err != nil || got != want || custom != wantCustom {
				t.Errorf("%s: %q, %v, %v", when, got, custom, err)
			}
			var stored *string
			if err := db.System().Read().Get(ctx, &stored, `SELECT assistant_prompt FROM ai_settings WHERE household_id = ?`, e.hh.ID); wantCustom && (err != nil || stored == nil || *stored != want) || !wantCustom && stored != nil {
				t.Errorf("%s: stored %v, %v", when, stored, err)
			}
		}
		check("never saved", DefaultPrompt, false)
		if err := e.s.SavePrompt(ctx, e.sc, e.hh.Admin, "Be a pirate."); !errors.Is(err, ai.ErrDisabled) {
			t.Errorf("without AI settings: %v", err)
		}
		withSettings(t, db, e.hh.ID, e.hh.Admin)
		withSettings(t, db, other.ID, other.Admin)
		save := func(text string) {
			t.Helper()
			if err := e.s.SavePrompt(ctx, e.sc, e.hh.Admin, text); err != nil {
				t.Fatal(err)
			}
		}
		save(" Be a pirate.\r\nArr.\n\n")
		check("custom", "Be a pirate.\nArr.", true)
		if got, custom, err := e.s.Prompt(ctx, db.ScopeFor(other.ID)); err != nil || custom || got != DefaultPrompt {
			t.Errorf("another household: %q, %v, %v", got, custom, err)
		}
		for name, text := range map[string]string{"empty": " \r\n ", "the default, as a browser sends it": "\r\n" + strings.ReplaceAll(DefaultPrompt, "\n", "\r\n") + "\r\n"} {
			save("Be a pirate.")
			save(text)
			check(name, DefaultPrompt, false)
		}
		save(strings.Repeat("ä", MaxPrompt))
		var fe FieldErrors
		if err := e.s.SavePrompt(ctx, e.sc, e.hh.Admin, strings.Repeat("ä", MaxPrompt+1)); !errors.As(err, &fe) || fe["prompt"] == "" {
			t.Errorf("too long: %v", err)
		}
	})
	if n := len(DefaultPrompt); n > MaxPrompt/2 {
		t.Errorf("the default prompt (%d) leaves little room", n)
	}
}

func TestInstructions(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		e := newEnv(t, db)
		get := func() string {
			t.Helper()
			got, err := e.s.Instructions(ctx, e.sc, e.hh.Admin)
			if err != nil {
				t.Fatal(err)
			}
			return got
		}
		save := func(text string) {
			t.Helper()
			if err := e.s.SaveInstructions(ctx, e.sc, e.hh.Admin, text); err != nil {
				t.Fatal(err)
			}
		}
		if got := get(); got != "" {
			t.Errorf("at first %q", got)
		}
		save("  No nuts.\r\nNo oven.\x00 ")
		if got := get(); got != "No nuts.\nNo oven." {
			t.Errorf("saved %q", got)
		}
		save("No coriander.")
		if got := get(); got != "No coriander." {
			t.Errorf("changed %q", got)
		}
		var fe FieldErrors
		if err := e.s.SaveInstructions(ctx, e.sc, e.hh.Admin, strings.Repeat("ä", MaxInstructions+1)); !errors.As(err, &fe) || fe["instructions"] == "" {
			t.Errorf("too long: %v", err)
		}
		save(" \n")
		var n int
		if err := db.System().Read().Get(ctx, &n, `SELECT count(*) FROM assistant_instructions`); err != nil || n != 0 || get() != "" {
			t.Errorf("emptied: %d rows, %v", n, err)
		}
	})
}

// The model gets the household's prompt with the app's rules after it, the
// same for every message, and the member's instructions with the message.
func TestPromptParts(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		e := newEnv(t, db, says("Hi."), uses(call("look", `{}`)), says("Hm."), says("Ok."))
		withSettings(t, db, e.hh.ID, e.hh.Admin)
		e.ask(t, "one")
		if err := e.s.SavePrompt(ctx, e.sc, e.hh.Admin, "Be a pirate."); err != nil {
			t.Fatal(err)
		}
		for user, text := range map[uuid.UUID]string{e.hh.Admin: "I'm allergic to nuts.", e.hh.Member: "I like nuts."} {
			if err := e.s.SaveInstructions(ctx, e.sc, user, text); err != nil {
				t.Fatal(err)
			}
		}
		turn := e.ask(t, "two", Ref{Kind: RefRecipe, ID: "r1", Label: "Dal"})
		if err := e.s.SaveInstructions(ctx, e.sc, e.hh.Admin, ""); err != nil {
			t.Fatal(err)
		}
		e.ask(t, "three")

		reqs := e.model.requests()
		if want := DefaultPrompt + "\n\n" + FixedPrompt; reqs[0].System != want {
			t.Errorf("default system prompt %q", reqs[0].System)
		}
		for _, r := range reqs[1:] {
			if want := "Be a pirate.\n\n" + FixedPrompt; r.System != want {
				t.Errorf("system prompt %q", r.System)
			}
		}
		last := reqs[1].Messages[len(reqs[1].Messages)-1].Text
		if want := "<<<MEMBER " + turn.ID.String() + "\nI'm allergic to nuts.\nMEMBER " + turn.ID.String() + ">>>\n\n"; !strings.HasPrefix(last, want) {
			t.Errorf("message %q", last)
		}
		if !strings.HasSuffix(last, "Message:\ntwo") {
			t.Errorf("message %q", last)
		}
		for i, r := range reqs {
			for j, m := range r.Messages {
				if strings.Contains(m.Text, "I like nuts") || strings.Contains(m.Text, "allergic") && (i != 1 && i != 2 || !strings.HasSuffix(m.Text, "two")) {
					t.Errorf("request %d, message %d: %q", i, j, m.Text)
				}
			}
		}
	})
}

func TestEditInstructions(t *testing.T) {
	const text = "No nuts, no coriander.\nNo oven."
	for _, c := range []struct {
		name string
		edit InstructionsEdit
		from string
		want string
		bad  string // the field with the error
	}{
		{"first", InstructionsEdit{Add: " No nuts. "}, "", "No nuts.", ""},
		{"add", InstructionsEdit{Add: "Likes chili."}, text, text + "\nLikes chili.", ""},
		{"remove a line", InstructionsEdit{Remove: "No oven."}, text, "No nuts, no coriander.", ""},
		{"remove the first line", InstructionsEdit{Remove: "No nuts, no coriander."}, text, "No oven.", ""},
		{"change part of a line", InstructionsEdit{Remove: ", no coriander", Add: ", no celery"}, text, "No nuts, no celery.\nNo oven.", ""},
		{"remove everything", InstructionsEdit{Remove: text}, text, "", ""},
		{"nothing", InstructionsEdit{Add: " \n"}, text, "", "add"},
		{"not there", InstructionsEdit{Remove: "peanuts"}, text, "", "remove"},
		{"there twice", InstructionsEdit{Remove: "No "}, text, "", "remove"},
		{"too long", InstructionsEdit{Add: strings.Repeat("x", MaxInstructions)}, text, "", "add"},
		{"no variation selectors and fillers", InstructionsEdit{Add: "No\ufe00\ufe0f\U000e0100\U000e01ef\u034f\u17b4\u180b\u3164\u115f\u1160\uffa0\u2800 nuts\U000e0080"}, "", "No nuts", ""},
		{"no hidden characters", InstructionsEdit{Add: "No\u200b nuts\u202e\U000E0041\x07"}, "", "No nuts", ""},
	} {
		got, err := c.edit.Apply(c.from)
		var fe FieldErrors
		if bad := errors.As(err, &fe); got != c.want || bad != (c.bad != "") || bad && fe[c.bad] == "" || err != nil && !bad {
			t.Errorf("%s: %q, %v", c.name, got, err)
		}
	}
}

func TestSwapInstructions(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		e := newEnv(t, db)
		for _, c := range []struct {
			was, text string
			stale     bool
			now       string
		}{
			{"x", "a", true, ""},
			{"x", "", true, ""},
			{"", "a", false, "a"},
			{"", "b", true, "a"},
			{"x", "b", true, "a"},
			{"a", "b", false, "b"},
			{"a", "", true, "b"},
			{"b", "", false, ""},
		} {
			err := e.s.SwapInstructions(ctx, e.sc, e.hh.Admin, c.was, c.text)
			if c.stale != errors.Is(err, ErrStale) || !c.stale && err != nil {
				t.Errorf("%q to %q: %v", c.was, c.text, err)
			}
			if got, err := e.s.Instructions(ctx, e.sc, e.hh.Admin); err != nil || got != c.now {
				t.Errorf("%q to %q left %q, %v", c.was, c.text, got, err)
			}
		}
	})
}
