package web

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/raphi011/mise/internal/assistant"
	"github.com/raphi011/mise/internal/i18n"
	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/store/storetest"
	"github.com/raphi011/mise/internal/ui"
)

// askIn sends a message to a chat of anna's, a new one without an id, and
// waits for the answer.
func (e *assistantEnv) askIn(t *testing.T, chat, text, answer string) (id string) {
	t.Helper()
	form := url.Values{"id": {uuid.NewString()}, "chat": {chat}, "text": {text}}
	if chat == "" {
		form.Set("chat", uuid.NewString())
		form.Set("new", "1")
	}
	e.model.play(says(answer))
	e.anna.post("/assistant/messages", form).expect(t, text, 303)
	e.settled(t)
	e.s.assistantLimit.Refund(e.user.String())
	return form.Get("chat")
}

// Several chats without JavaScript: start, open, go on, delete.
func TestChatsPlain(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		e := newAssistantEnv(t, db)
		en := i18n.WithLocale(t.Context(), i18n.Match("en"))
		mustContain(t, "no chats", e.anna.get("/assistant").expect(t, "list", 200).body, i18n.T(en, "chat.empty"), `href="/assistant/new"`)
		e.anna.get("/assistant/current").expect(t, "current", 302, "/assistant/new")

		bread := e.askIn(t, "", "# Bread for @Sunday", "Rye.")
		week := e.askIn(t, "", "Plan <the> week", "Seven dinners.")
		list := e.anna.get("/assistant").body
		if a, b := strings.Index(list, "Plan &lt;the&gt; week"), strings.Index(list, "Bread for Sunday"); a < 0 || b < a {
			t.Errorf("list: week at %d, bread at %d", a, b)
		}
		mustLack(t, "list", list, "Seven dinners.", "Rye.")
		e.anna.get("/assistant/current?ref=plan:2026-W01").expect(t, "current", 302, "/assistant/chats/"+week+"?ref=plan%3A2026-W01")
		e.anna.get("/assistant/current?ref=x:y").expect(t, "current, nonsense", 302, "/assistant/chats/"+week)

		page := e.anna.get("/assistant/chats/"+bread).expect(t, "chat", 200).body
		mustContain(t, "chat", page, "Rye.", `name="chat" value="`+bread+`"`, `<title>Bread for Sunday · mise</title>`)
		mustLack(t, "chat", page, "Seven dinners.", `id="assistant-open"`)

		e.askIn(t, bread, "And rolls?", "Sure.")
		if got := e.latest(t); got != bread {
			t.Errorf("latest %s, want the one that went on", got)
		}

		ask := e.anna.get("/assistant/chats/"+week+"/delete?from="+bread).expect(t, "ask", 200).body
		mustContain(t, "ask", ask, i18n.T(en, "chat.delete.body", "Plan <the> week")[len("“Plan <the> week”"):], `href="/assistant/chats/`+bread+`"`)
		e.anna.get("/assistant/chats/"+week).expect(t, "only asked", 200)
		e.anna.post("/assistant/chats/"+week+"/delete", url.Values{"from": {bread}}).expect(t, "delete", 303, "/assistant/chats/"+bread)
		mustContain(t, "deleted", e.anna.get("/assistant/chats/"+week).expect(t, "deleted", 404).body, i18n.T(en, "chat.notFound.body"), `href="/assistant"`)
		e.anna.post("/assistant/chats/"+week+"/delete", nil).expect(t, "delete twice", 404)
		e.anna.get("/assistant/chats/nonsense").expect(t, "nonsense", 404)

		// A message for the deleted chat is refused, and its text kept for a
		// new one.
		p := e.anna.post("/assistant/messages", url.Values{"id": {uuid.NewString()}, "chat": {week}, "text": {"Still there?"}}).expect(t, "to a deleted chat", 404)
		mustContain(t, "to a deleted chat", p.body, "Still there?</textarea>", i18n.T(en, "assistant.error.chatGoneNew"))
		mustLack(t, "to a deleted chat", p.body, `name="chat" value="`+week+`"`)
		p = e.anna.datastar("POST", "/assistant/messages", url.Values{"id": {uuid.NewString()}, "chat": {week}, "text": {"Still there?"}})
		mustContain(t, "to a deleted chat", p.body, i18n.T(en, "assistant.error.chatGone"))
	})
}

func TestChatsDatastar(t *testing.T) {
	e := newAssistantEnv(t, storetest.SQLite(t))
	en := i18n.WithLocale(t.Context(), i18n.Match("en"))
	first := e.askIn(t, "", "First chat", "One.")
	second := uuid.NewString()
	other := e.anna.openStreamURL("/live?page=assistant&view=page&chat=" + first)
	other.next("first", liveDeadline, `id="assistant-log"`, "One.")
	st := e.anna.openStreamURL("/live?page=assistant&view=page&new=1&chat=" + second)
	st.next("a new chat", liveDeadline, `id="assistant-log"`)

	hold, release := blocks()
	defer release()
	e.model.play(hold)
	form := url.Values{"id": {uuid.NewString()}, "chat": {second}, "new": {"1"}, "text": {"Second chat"}}
	mustContain(t, "send", e.anna.datastar("POST", "/assistant/messages", form).body, `data-chat="`+second+`"`)
	st.next("its title", liveDeadline, `id="page-title"`, "Second chat")
	st.next("the list", liveDeadline, `id="chat-list"`, i18n.T(en, "chat.running"), `aria-current="page"`)
	// The other chat's page points here, and shows nothing of it.
	other.next("the banner", liveDeadline, `id="assistant-elsewhere"`, "/assistant/chats/"+second)
	mustLack(t, "the other log", other.next("log", liveDeadline, `id="assistant-log"`), "Second chat")

	busy := url.Values{"id": {uuid.NewString()}, "chat": {first}, "text": {"Me too"}}
	mustContain(t, "busy elsewhere", e.anna.datastar("POST", "/assistant/messages", busy).body,
		i18n.T(en, "assistant.error.busyElsewhere"), "/assistant/chats/"+second)
	mustContain(t, "busy elsewhere, plain", e.anna.post("/assistant/messages", busy).expect(t, "busy", 409).body,
		i18n.T(en, "assistant.error.busyElsewhere"), "Me too</textarea>", "/assistant/chats/"+second)
	e.anna.datastar("POST", "/assistant/stop", url.Values{"chat": {first}})
	if _, ok := e.s.assistant.Running(e.user, e.sc.HouseholdID()); !ok {
		t.Fatal("stopped from another chat")
	}

	mustContain(t, "ask", e.anna.datastar("GET", "/assistant/chats/"+second+"/delete?from="+second, nil).body,
		`id="chat-delete"`, i18n.T(en, "chat.delete.running"))
	time.AfterFunc(50*time.Millisecond, release)
	mustContain(t, "delete", e.anna.datastar("POST", "/assistant/chats/"+second+"/delete", url.Values{"from": {second}}).body, "/assistant")
	st.next("gone", liveDeadline, "data-gone")
	other.next("the banner gone", liveDeadline, `<p id="assistant-elsewhere" class="assistant__elsewhere" role="status"></p>`)
}

// Long chats and long lists come in parts.
func TestChatPages(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		e := newAssistantEnv(t, db)
		chat := e.askIn(t, "", "m-0.", "ok")
		n := 2*assistant.PageTurns + 5
		insert := func(query string, args ...any) {
			t.Helper()
			if err := e.db.System().Tx(t.Context(), func(ctx context.Context, q store.Querier) error {
				_, err := q.Exec(ctx, query, args...)
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		at := time.Now().Add(time.Hour)
		for i := 1; i < n; i++ {
			now := store.T(at.Add(time.Duration(i) * time.Second))
			insert(`INSERT INTO assistant_turns (id, household_id, user_id, conversation_id, text, refs, status, reply, steps, actions, input_tokens, output_tokens, created_at, updated_at, finished_at)
				VALUES (?, ?, ?, ?, ?, '[]', 'done', 'ok', '[]', '[]', 0, 0, ?, ?, ?)`, store.NewID(), e.sc.HouseholdID(), e.user, uuid.MustParse(chat), fmt.Sprintf("m-%d.", i), now, now, now)
		}
		href := func(body string) string {
			t.Helper()
			_, rest, ok := strings.Cut(body, `id="assistant-more"`)
			_, rest, ok2 := strings.Cut(rest, `href="`)
			link, _, _ := strings.Cut(rest, `"`)
			if !ok || !ok2 || !strings.Contains(link, "before=") {
				t.Fatalf("no link to older messages in\n%s", body)
			}
			return link
		}
		page := e.anna.get("/assistant/chats/" + chat).body
		mustContain(t, "newest", page, fmt.Sprintf("m-%d.", n-1), fmt.Sprintf("m-%d.", n-assistant.PageTurns))
		mustLack(t, "newest", page, fmt.Sprintf("m-%d.", n-assistant.PageTurns-1), "m-1.")
		older := e.anna.get(href(page)).expect(t, "older", 200).body
		mustContain(t, "older", older, fmt.Sprintf("m-%d.", n-assistant.PageTurns-1), `href="/assistant/chats/`+chat+`"`)
		mustLack(t, "older", older, fmt.Sprintf("m-%d.", n-1), `name="text"`)
		patch := e.anna.datastar("GET", href(older), nil).body
		mustContain(t, "oldest", patch, "m-1.", "assistant-older", "prepend")
		mustLack(t, "oldest", patch, "before=")

		// A stream that starts where the page does leaves no gap, however
		// much came in since.
		var since uuid.UUID
		if err := e.db.System().Read().QueryRow(t.Context(), `SELECT id FROM assistant_turns WHERE text = 'm-3.'`).Scan(&since); err != nil {
			t.Fatal(err)
		}
		got := e.anna.openStreamURL("/live?page=assistant&chat="+chat+"&from="+since.String()).next("since", liveDeadline, `id="assistant-log"`)
		mustContain(t, "since", got, "m-3.", "m-4.", fmt.Sprintf("m-%d.", n-1))
		mustLack(t, "since", got, "m-2.")

		for i := range chatsShown {
			now := store.T(at.Add(time.Duration(-i) * time.Hour))
			insert(`INSERT INTO assistant_conversations (id, household_id, user_id, opening, created_at, active_at) VALUES (?, ?, ?, ?, ?, ?)`,
				store.NewID(), e.sc.HouseholdID(), e.user, fmt.Sprintf("c-%d.", i), now, now)
		}
		list := e.anna.get("/assistant").body
		mustContain(t, "list", list, `href="/assistant?chats=60"`)
		if got := strings.Count(list, `class="chats__item"`); got != chatsShown {
			t.Errorf("%d chats shown", got)
		}
		list = e.anna.get("/assistant?chats=60").body
		if got := strings.Count(list, `class="chats__item"`); got != chatsShown+1 || strings.Contains(list, "chats=120") {
			t.Errorf("%d chats shown after asking for more", got)
		}
	})
}

// The page of a site without recipe data only offers what a model could
// read when there is one.
func TestPreviewWithoutModel(t *testing.T) {
	ctx := i18n.WithLocale(t.Context(), i18n.Match("en"))
	for _, tt := range []struct {
		name            string
		noRecipe, model bool
		want            bool
	}{{"recipe data", false, false, true}, {"none, no model", true, false, false}, {"none, model", true, true, true}} {
		var b strings.Builder
		if err := ui.DiscoverPreviewAction(ui.DiscoverPreviewView{NoRecipe: tt.noRecipe, AI: tt.model}).Render(ctx, &b); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(b.String(), "/import"); got != tt.want {
			t.Errorf("%s: import offered %v, want %v", tt.name, got, tt.want)
		}
	}
}
