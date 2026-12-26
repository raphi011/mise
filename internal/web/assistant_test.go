package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/raphi011/mise/internal/ai"
	"github.com/raphi011/mise/internal/assistant"
	"github.com/raphi011/mise/internal/i18n"
	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/store/storetest"
	"github.com/raphi011/mise/internal/ui"
)

func (e *assistantEnv) turnsOf(t *testing.T, chat uuid.UUID) []assistant.Turn {
	t.Helper()
	turns, _, err := e.s.assistant.Turns(e.ctx, e.sc, e.user, chat, assistant.Page{Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	return turns
}

// latest is the id of the latest chat.
func (e *assistantEnv) latest(t *testing.T) string {
	t.Helper()
	c, err := e.s.assistant.Latest(e.ctx, e.sc, e.user)
	if err != nil {
		t.Fatal(err)
	}
	return c.ID.String()
}

// settled waits until nothing is being answered and returns the latest
// chat.
func (e *assistantEnv) settled(t *testing.T) []assistant.Turn {
	t.Helper()
	for end := time.Now().Add(liveDeadline); ; time.Sleep(5 * time.Millisecond) {
		if _, running := e.s.assistant.Running(e.user, e.sc.HouseholdID()); !running {
			break
		}
		if time.Now().After(end) {
			t.Fatal("still answering")
		}
	}
	c, err := e.s.assistant.Latest(e.ctx, e.sc, e.user)
	if errors.Is(err, assistant.ErrNoConversation) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return e.turnsOf(t, c.ID)
}

// blocks is a model call that lasts until the returned function is called.
func blocks() (step func(string) ai.Response, release func()) {
	ch := make(chan struct{})
	return func(string) ai.Response { <-ch; return says("At last.")("") }, sync.OnceFunc(func() { close(ch) })
}

func mustContain(t *testing.T, what, body string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(body, w) {
			t.Errorf("%s: no %q in\n%s", what, w, body)
		}
	}
}

func mustLack(t *testing.T, what, body string, bad ...string) {
	t.Helper()
	for _, w := range bad {
		if strings.Contains(body, w) {
			t.Errorf("%s: %q in\n%s", what, w, body)
		}
	}
}

var actionField = regexp.MustCompile(`name="action" value="([^"]+)"`)

// The whole conversation without JavaScript: ask, confirm, dismiss, delete.
func TestAssistantPlain(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		e := newAssistantEnv(t, db)
		dal := createRecipe(t, e.anna, soup("Dal"))

		body := e.anna.get("/assistant/new?ref=recipe:"+dal).expect(t, "page", 200).body
		mustContain(t, "page", body, `value="recipe:`+dal+`:Dal"`, `action="/assistant/messages"`)
		mustLack(t, "page", body, `id="assistant-open"`)

		e.model.play(calls("delete_recipe", with(map[string]any{"id": dal})), says("Shall I?"))
		id := uuid.NewString()
		p := e.anna.post("/assistant/messages", url.Values{"id": {id}, "text": {"Delete @dal, please"}, "current": {"recipe:" + dal + ":Dal"}})
		turns := e.settled(t)
		chat := "/assistant/chats/" + turns[0].Conversation.String()
		p.expect(t, "send", 303, chat+"?ref=recipe%3A"+dal+"#turn-"+id)
		if len(turns) != 1 || len(turns[0].Refs) != 1 || turns[0].Refs[0].ID != dal {
			t.Fatalf("turns %+v", turns)
		}
		body = e.anna.get(chat).body
		mustContain(t, "pending", body, "Delete @dal, please", "Shall I?", "/assistant/turns/"+id+"/confirm", "/assistant/turns/"+id+"/dismiss")
		if got := actionField.FindAllStringSubmatch(body, -1); len(got) != 2 || got[0][1] != turns[0].Actions[0].ID || got[1][1] != got[0][1] {
			t.Errorf("action fields %v, want %s in both forms", got, turns[0].Actions[0].ID)
		}

		form := url.Values{"action": {turns[0].Actions[0].ID}}
		e.anna.post("/assistant/turns/"+id+"/dismiss", form).expect(t, "dismiss", 303, chat+"#turn-"+id)
		mustLack(t, "dismissed", e.anna.get(chat).body, "/confirm")
		mustContain(t, "library after dismissing", e.anna.get("/recipes").body, ">Dal<")

		e.model.play(calls("delete_recipe", with(map[string]any{"id": dal})), says("Again?"))
		again := e.ask(t, "again")
		form = url.Values{"action": {again.Actions[0].ID}}
		for range 2 { // a double click is harmless
			e.anna.post("/assistant/turns/"+again.ID.String()+"/confirm", form).expect(t, "confirm", 303, chat+"#turn-"+again.ID.String())
		}
		mustLack(t, "library after confirming", e.anna.get("/recipes").body, ">Dal<")

		e.anna.post(chat+"/delete", nil).expect(t, "delete", 303, "/assistant")
		mustLack(t, "deleted", e.anna.get("/assistant").body, "Delete dal, please")
		e.anna.get(chat).expect(t, "the deleted chat", 404)
	})
}

func TestAssistantDatastar(t *testing.T) {
	e := newAssistantEnv(t, storetest.SQLite(t))
	st := e.anna.openStreamURL("/live?page=assistant")
	st.next("first", liveDeadline, `id="assistant-log"`)

	hold, release := blocks()
	e.model.play(hold)
	id := uuid.NewString()
	form := url.Values{"id": {id}, "text": {"Hello <there>"}}
	res := e.anna.datastar("POST", "/assistant/messages", form)
	mustContain(t, "send", res.body, `id="assistant-note"`, `data-sent="`+id+`"`)
	mustLack(t, "send", res.body, "assistant-log")
	st.next("running", liveDeadline, `data-running="`+id+`"`, "Hello &lt;there&gt;")

	// Sent twice is one message; another has to wait.
	mustContain(t, "repeat", e.anna.datastar("POST", "/assistant/messages", form).body, `data-sent="`+id+`"`)
	en := i18n.WithLocale(t.Context(), i18n.Match("en"))
	busy := url.Values{"id": {uuid.NewString()}, "text": {"More"}}
	mustContain(t, "busy", e.anna.datastar("POST", "/assistant/messages", busy).body, i18n.T(en, "assistant.error.busy"))
	p := e.anna.post("/assistant/messages", busy).expect(t, "busy, plain", 409)
	// The text stays, so the page must not reload itself.
	chat := "/assistant/chats/" + e.latest(t)
	mustContain(t, "busy, plain", p.body, ">More</textarea>", `<a href="`+chat+`">`)
	mustLack(t, "busy, plain", p.body, `http-equiv="refresh"`)
	// The page that does reload takes no text meanwhile.
	field := regexp.MustCompile(`<textarea[^>]*>`)
	if tag := field.FindString(e.anna.get(chat).body); !strings.Contains(tag, " disabled") {
		t.Errorf("field while waiting: %s", tag)
	}
	mustContain(t, "waiting", e.anna.get(chat).body, `http-equiv="refresh"`)
	mustLack(t, "busy, plain", field.FindString(p.body), " disabled")

	release()
	st.next("done", liveDeadline, "At last.")
	e.settled(t)

	empty := e.anna.datastar("POST", "/assistant/messages", url.Values{"id": {uuid.NewString()}, "text": {" "}}).body
	mustContain(t, "empty", empty, `id="assistant-note"`, i18n.T(en, "form.error.required"))
	mustLack(t, "empty", empty, "data-sent")
	p = e.anna.post("/assistant/messages", url.Values{"text": {" "}}).expect(t, "empty, plain", 422)
	mustContain(t, "empty, plain", p.body, i18n.T(en, "form.error.required"))

	hold, release = blocks()
	defer release()
	e.model.play(hold)
	e.anna.datastar("POST", "/assistant/messages", url.Values{"id": {uuid.NewString()}, "text": {"Long"}})
	time.AfterFunc(50*time.Millisecond, release) // the model takes its time to notice
	mustContain(t, "stop", e.anna.datastar("POST", "/assistant/stop", nil).body, `id="assistant-note"`)
	if turns := e.settled(t); len(turns) != 2 || turns[1].Status != assistant.StatusCanceled {
		t.Errorf("after stopping %+v", turns)
	}
}

// The card offers its buttons only when the turn is over, and names the
// actions they are about.
func TestAssistantCard(t *testing.T) {
	ctx := i18n.WithLocale(t.Context(), i18n.Match("en"))
	long := "https://evil.example/" + strings.Repeat("x", 3000)
	turn := assistant.Turn{ID: store.NewID(), Text: "t", Status: assistant.StatusRunning, Actions: []assistant.Action{
		{ID: "one", Tool: "import_recipe", State: assistant.ActionPending, Changes: []assistant.Change{{Field: changeURL, After: long}}},
		{ID: "two", Tool: "tool_from_tomorrow", State: assistant.ActionPending, Changes: []assistant.Change{{Field: "field_from_tomorrow", Before: "a", After: "b"}}},
		{ID: "three", Tool: "update_recipe", State: assistant.ActionFailed, ErrorCode: assistant.CodeStale},
	}}
	html := func() string {
		var b strings.Builder
		if err := ui.AssistantTurn(turnView(ctx, turn)).Render(ctx, &b); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	mustContain(t, "running", html(), long)
	mustLack(t, "running", html(), "/confirm", "/dismiss")
	turn.Status = assistant.StatusDone
	got := html()
	mustContain(t, "done", got, "/confirm", "/dismiss", i18n.T(ctx, "assistant.change.other"), i18n.T(ctx, "assistant.action.stale"))
	mustLack(t, "done", got, "field_from_tomorrow", `value="three"`)
	if n := strings.Count(got, `name="action"`); n != 4 {
		t.Errorf("%d action fields, want both actions in both forms", n)
	}
}

// Only what the member was shown is decided. The rest waits, and they are
// told so.
func TestAssistantDecidesShown(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		e := newAssistantEnv(t, db)
		waiting := i18n.T(i18n.WithLocale(t.Context(), i18n.Match("en")), "assistant.actions.waiting")
		send := map[string]func(path string, form url.Values) string{
			"plain": func(path string, form url.Values) string {
				p := e.anna.post(path, form).expect(t, path, 303)
				return e.anna.get(p.location).body
			},
			"datastar": func(path string, form url.Values) string { return e.anna.datastar("POST", path, form).body },
		}
		for name, post := range send {
			for _, verb := range []string{"confirm", "dismiss"} {
				a := createRecipe(t, e.anna, soup("Shown "+name+verb))
				b := createRecipe(t, e.anna, soup("Hidden "+name+verb))
				e.model.play(calls("delete_recipe", with(map[string]any{"id": a})), calls("delete_recipe", with(map[string]any{"id": b})), says("Shall I?"))
				turn := e.ask(t, "delete both")
				path := "/assistant/turns/" + turn.ID.String() + "/" + verb
				states := func() []assistant.ActionState {
					turns := e.settled(t)
					acts := turns[len(turns)-1].Actions
					return []assistant.ActionState{acts[0].State, acts[1].State}
				}
				want := assistant.ActionDone
				if verb == "dismiss" {
					want = assistant.ActionDismissed
				}

				post(path, nil)
				if got := states(); got[0] != assistant.ActionPending || got[1] != assistant.ActionPending {
					t.Fatalf("%s %s of nothing: %v", name, verb, got)
				}
				body := post(path, url.Values{"action": {turn.Actions[0].ID, "unknown"}})
				if got := states(); got[0] != want || got[1] != assistant.ActionPending {
					t.Fatalf("%s %s of the first: %v", name, verb, got)
				}
				mustContain(t, name+" "+verb, body, waiting, `value="`+turn.Actions[1].ID+`"`)
				mustLack(t, name+" "+verb, body, `value="`+turn.Actions[0].ID+`"`)
				body = post(path, url.Values{"action": {turn.Actions[1].ID}})
				mustLack(t, name+" "+verb+" of the rest", body, waiting)
			}
		}
	})
}

// The card of an update_entry says how many recipes a rename reaches, and a
// step what it replaced.
func TestAssistantEntryCard(t *testing.T) {
	ctx := i18n.WithLocale(t.Context(), i18n.Match("en"))
	turn := assistant.Turn{ID: store.NewID(), Status: assistant.StatusDone,
		Steps: []assistant.Step{{Tool: "rename_shopping_list", Label: "Party", Before: "<Weekend>", State: ai.StepDone}},
		Actions: []assistant.Action{
			{ID: "one", Tool: "update_entry", State: assistant.ActionPending, Changes: []assistant.Change{
				{Field: changeName, Before: "Milk", After: "Oat milk"}, {Field: changeList, Before: "Weekly", After: "Party"}, {Field: changeRecipes, After: "3"}}},
			{ID: "two", Tool: "remove_entry", State: assistant.ActionPending, Changes: []assistant.Change{{Field: changeList, Before: "Weekly"}}},
		}}
	var b strings.Builder
	if err := ui.AssistantTurn(turnView(ctx, turn)).Render(ctx, &b); err != nil {
		t.Fatal(err)
	}
	mustContain(t, "card", b.String(), "in 3 recipes", "<dt>List</dt>", "<dt>From the list</dt>", "was “&lt;Weekend&gt;”")
}

func TestAssistantOff(t *testing.T) {
	e := newAssistantEnv(t, storetest.SQLite(t))
	mustContain(t, "on", e.anna.get("/recipes").body, `id="assistant-open"`)
	e.model.play(calls("clear_cart", with(map[string]any{})), says("Hm."))
	turn := e.ask(t, "secret words")
	chat := "/assistant/chats/" + turn.Conversation.String()
	mustContain(t, "on", e.anna.get("/recipes").body, `href="/assistant"`)
	e.allow(t, false)
	mustLack(t, "off", e.anna.get("/recipes").body, `id="assistant`, `href="/assistant`)
	// The chats are named, to delete them, and nothing of them opens.
	for _, path := range []string{"/assistant", "/assistant/new", "/assistant/current", chat} {
		body := e.anna.get(path).expect(t, path, 200).body
		mustContain(t, path, body, "/settings/ai", "secret words", chat+"/delete")
		mustLack(t, path, body, "Hm.", "/assistant/messages", `id="assistant`, `href="`+chat+`"`)
	}
	mustLack(t, "member", e.ben.get("/assistant").body, `class="btn btn--primary" href="/settings/ai"`, "secret words", "/delete")
	mustContain(t, "account", e.anna.get("/settings/account").body, `href="/assistant"`)
	mustLack(t, "account without chats", e.ben.get("/settings/account").body, `href="/assistant"`)
	e.anna.get("/assistant/refs?q=").expect(t, "refs", 404)
	e.anna.get("/live?page=assistant").expect(t, "live", 404)
	e.anna.post("/assistant/messages", url.Values{"text": {"x"}}).expect(t, "send", 403)
	mustContain(t, "send", e.anna.datastar("POST", "/assistant/messages", url.Values{"text": {"x"}}).body, `id="assistant-note"`)
	e.ben.post(chat+"/delete", nil).expect(t, "someone else's", 404)
	// Off hides the chats; on, they are back.
	e.allow(t, true)
	mustContain(t, "on again", e.anna.get(chat).body, "Hm.")

	e.allow(t, false)
	mustContain(t, "ask", e.anna.get(chat+"/delete").expect(t, "ask", 200).body, "secret words", `action="`+chat+`/delete"`)
	mustContain(t, "ask", e.anna.datastar("GET", chat+"/delete", nil).body, `id="chat-delete"`)
	e.anna.post(chat+"/delete", nil).expect(t, "delete", 303, "/assistant")
	mustLack(t, "deleted", e.anna.get("/assistant").expect(t, "list", 200).body, "secret words")
	mustLack(t, "deleted", e.anna.get("/settings/account").body, `href="/assistant"`)
	e.allow(t, true)
	e.anna.get(chat).expect(t, "deleted", 404)
}

// Nobody sees or decides another member's conversation.
func TestAssistantIsolation(t *testing.T) {
	e := newAssistantEnv(t, storetest.SQLite(t))
	dal := createRecipe(t, e.anna, soup("Dal"))
	e.model.play(calls("delete_recipe", with(map[string]any{"id": dal})), says("Shall I?"))
	turn := e.ask(t, "secret words")
	path := "/assistant/turns/" + turn.ID.String()
	form := url.Values{"action": {turn.Actions[0].ID}}

	chat := "/assistant/chats/" + turn.Conversation.String()
	mustLack(t, "ben", e.ben.get("/assistant").body, "secret words")
	for _, p := range []string{chat, chat + "/delete", chat + "?before=" + turn.ID.String()} {
		mustLack(t, p, e.ben.get(p).expect(t, p, 404).body, "secret words")
	}
	e.ben.post(chat+"/delete", nil).expect(t, "delete", 404)
	e.ben.get("/assistant/current").expect(t, "current", 302, "/assistant/new")
	e.ben.post("/assistant/messages", url.Values{"id": {uuid.NewString()}, "chat": {turn.Conversation.String()}, "new": {"1"}, "text": {"x"}}).expect(t, "foreign chat", 404)
	st := e.ben.openStreamURL("/live?page=assistant&view=page&chat=" + turn.Conversation.String())
	if got := st.next("stream", liveDeadline, `id="assistant-log"`); strings.Contains(got, "secret words") {
		t.Errorf("ben's stream: %s", got)
	}
	for _, do := range []string{"/confirm", "/dismiss"} {
		e.ben.post(path+do, form).expect(t, do, 404)
		mustLack(t, do, e.ben.datastar("POST", path+do, form).body, "secret words")
	}
	e.ben.post("/assistant/stop", url.Values{"chat": {turn.Conversation.String()}})
	if turns := e.settled(t); len(turns) != 1 || !turns[0].Pending() {
		t.Errorf("turns after ben's try: %+v", turns)
	}
	// Someone else's turn id is not theirs to use either.
	e.ben.post("/assistant/messages", url.Values{"id": {turn.ID.String()}, "text": {"x"}}).expect(t, "foreign id", 404)

	addHousehold(t, e.db, "Other", "cleo")
	cleo := newBrowser(t, e.srv)
	cleo.post("/signin", url.Values{"username": {"cleo"}, "password": {adminPassword}}).expect(t, "sign in", 303)
	mustLack(t, "other household", cleo.get(chat).body, "secret words")
	mustLack(t, "other household", cleo.get("/assistant/refs?q=dal").body, "Dal")
}

// Pages say what they are about; the copies devices keep of them hold
// nothing of the conversation.
func TestAssistantReferences(t *testing.T) {
	e := newAssistantEnv(t, storetest.SQLite(t))
	dal := createRecipe(t, e.anna, soup("Dal"))
	createRecipe(t, e.anna, soup("Sandalwood tea"))
	createRecipe(t, e.anna, soup("Red dal"))
	lists, err := e.s.groceries.Lists(e.ctx, e.sc)
	if err != nil {
		t.Fatal(err)
	}
	list := lists[0].ID.String()
	e.model.play(says("private answer"))
	e.ask(t, "private question")

	for path, want := range map[string]string{
		e.anna.recipePath(dal):           `data-current="recipe:` + dal + `:Dal"`,
		e.anna.recipePath(dal) + "/cook": `data-current="recipe:` + dal + `:Dal"`,
		e.anna.recipePath(dal) + "/edit": `data-current="recipe:` + dal + `:Dal"`,
		"/groceries/lists/" + list:       `data-current="list:` + list + `:`,
	} {
		body := e.anna.open(path).body
		mustContain(t, path, body, want)
		mustLack(t, path, body, "private question", "private answer")
	}
	for _, path := range []string{"/recipes", "/plan", "/settings", "/recipes/new"} {
		body := e.anna.open(path).body
		mustContain(t, path, body, `id="assistant-open"`)
		mustLack(t, path, body, `data-current="`, "private")
	}

	var got []struct{ Value, Detail string }
	if err := json.Unmarshal([]byte(e.anna.get("/assistant/refs?q=dal").expect(t, "refs", 200).body), &got); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, g := range got {
		names = append(names, g.Value[strings.LastIndex(g.Value, ":")+1:])
	}
	if want := []string{"Dal", "Red dal", "Sandalwood tea"}; !slices.Equal(names, want) {
		t.Errorf("suggestions %v, want %v", names, want)
	}
}

// Every tool and every kind of change has words.
func TestAssistantWords(t *testing.T) {
	e := newAssistantEnv(t, storetest.SQLite(t))
	box, err := e.s.openToolbox(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer box.Close()
	for _, tool := range box.Tools() {
		v, ok := toolViews[tool.Name]
		if !ok {
			t.Errorf("no label for the tool %s", tool.Name)
		}
		if v.lookup != box.readOnly[tool.Name] {
			t.Errorf("%s: lookup %v, read-only %v", tool.Name, v.lookup, box.readOnly[tool.Name])
		}
	}
	files, err := os.ReadFile("assistant_tools.go")
	if err != nil {
		t.Fatal(err)
	}
	fields := regexp.MustCompile(`(?m)^\tchange[A-Z]\w+\s+= "(\w+)"`).FindAllStringSubmatch(string(files), -1)
	if len(fields) == 0 {
		t.Fatal("no change codes found")
	}
	for _, f := range fields {
		if _, ok := changeKeys[f[1]]; !ok {
			t.Errorf("no label for the change %s", f[1])
		}
	}
}

func TestAssistantSetting(t *testing.T) {
	e := newAssistantEnv(t, storetest.SQLite(t))
	e.allow(t, false)
	form := url.Values{"enabled": {"on"}, "provider": {"openai"}, "endpoint": {"http://127.0.0.1:1/v1"}, "model": {"m"}}
	for _, on := range []bool{true, false} {
		if form.Del("allow_assistant"); on {
			form.Set("allow_assistant", "on")
		}
		if p := e.anna.post("/settings/ai", form); p.status != http.StatusSeeOther {
			t.Fatalf("save: %d", p.status)
		}
		if got := strings.Contains(e.anna.get("/recipes").body, `id="assistant-open"`); got != on {
			t.Errorf("saved %v, button shows %v", on, got)
		}
	}
}

// An @name typed in full counts when it stands for one thing, and was not
// taken off.
func TestAssistantTypedNames(t *testing.T) {
	e := newAssistantEnv(t, storetest.SQLite(t))
	dal := createRecipe(t, e.anna, soup("Dal"))
	dalSoup := createRecipe(t, e.anna, soup("Dal soup"))
	createRecipe(t, e.anna, soup("Pie"))
	createRecipe(t, e.anna, soup("Pie"))
	for _, tt := range []struct {
		name, text   string
		ref, removed []string
		want         []string
	}{
		{name: "one", text: "Cook @dal, please", want: []string{dal}},
		{name: "longest", text: "Cook @Dal soup", want: []string{dalSoup}},
		{name: "both", text: "@Dal or @Dal soup?", want: []string{dal, dalSoup}},
		{name: "longer word", text: "@Dalma"},
		{name: "address", text: "mail me@dal"},
		{name: "two of that name", text: "@Pie"},
		{name: "picked as well", text: "@Dal", ref: []string{"recipe:" + dal + ":Dal"}, want: []string{dal}},
		{name: "taken off", text: "@Dal and @Dal soup", removed: []string{"recipe:" + dal + ":"}, want: []string{dalSoup}},
	} {
		for _, js := range []bool{true, false} {
			e.model.play(says("ok"))
			id := uuid.NewString()
			form := url.Values{"id": {id}, "text": {tt.text}, "ref": tt.ref, "removed": tt.removed}
			if js {
				mustContain(t, tt.name, e.anna.datastar("POST", "/assistant/messages", form).body, `data-sent="`+id+`"`)
			} else {
				e.anna.post("/assistant/messages", form).expect(t, tt.name, 303)
			}
			turns := e.settled(t)
			var got []string
			for _, r := range turns[len(turns)-1].Refs {
				got = append(got, r.ID)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("%s (datastar %v): refs %v, want %v", tt.name, js, got, tt.want)
			}
			if err := e.s.assistant.Delete(e.ctx, e.sc, e.user, turns[0].Conversation); err != nil {
				t.Fatal(err)
			}
			e.s.assistantLimit.Refund(e.user.String())
		}
	}
}

// A failed action says why in the member's words.
func TestAssistantFieldText(t *testing.T) {
	fields := map[string]string{"image_url": "The image is gone.", "servings": "Too many.", "steps.3.timer": "Too long."}
	for lang, want := range map[string]string{
		"en": "The image is gone. Servings: Too many. Method: Too long.",
		"de": "The image is gone. Portionen: Too many. Zubereitung: Too long.",
	} {
		if got := fieldText(i18n.WithLocale(t.Context(), i18n.Match(lang)), fields); got != want {
			t.Errorf("%s: %q, want %q", lang, got, want)
		}
	}
}
