package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/raphi011/mise/internal/ai"
	"github.com/raphi011/mise/internal/assistant"
	"github.com/raphi011/mise/internal/i18n"
	"github.com/raphi011/mise/internal/photos/photostest"
	"github.com/raphi011/mise/internal/recipes"
	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/store/storetest"
)

// photoEnv is an assistantEnv that searches fake photo sites.
func photoEnv(t *testing.T, db *store.DB) (*assistantEnv, *photostest.Sites) {
	t.Helper()
	e, sites := newAssistantEnv(t, db), photostest.New(t)
	e.s.photos = sites.Service(func() time.Time { return e.s.now() })
	return e, sites
}

func (e *assistantEnv) pixabayKey(t *testing.T, key string) {
	t.Helper()
	if err := e.s.ai.SaveSettings(e.ctx, e.sc, e.user, ai.SettingsInput{Enabled: true, AllowAssistant: true, Provider: ai.ProviderOpenAI,
		Endpoint: "http://127.0.0.1:1/v1", Model: "m", PixabayKey: key}); err != nil {
		t.Fatal(err)
	}
}

// findPhotos has the assistant search for photos for the recipe.
func (e *assistantEnv) findPhotos(t *testing.T, recipe, query string) assistant.Turn {
	t.Helper()
	e.model.play(calls("search_photos", with(obj{"recipe_id": recipe, "query": query})), says("Choose one."))
	turn := e.ask(t, "Find a photo")
	e.s.assistantLimit.Refund(e.user.String())
	return turn
}

func (e *assistantEnv) photoOf(t *testing.T, id string) recipeJSON {
	t.Helper()
	rec, err := e.s.doGetRecipe(e.ctx, uuid.MustParse(id))
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

// currentPhoto is what the page's form says the recipe has.
func currentPhoto(t *testing.T, body string) string {
	t.Helper()
	m := regexp.MustCompile(`name="current" value="([^"]*)"`).FindStringSubmatch(body)
	if m == nil {
		t.Fatal("no form to choose a photo")
	}
	return m[1]
}

// From the search to the public page, without JavaScript.
func TestSearchPhotos(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		e, sites := photoEnv(t, db)
		var logged bytes.Buffer
		e.s.log = slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
		e.pixabayKey(t, photostest.Key)
		en := i18n.WithLocale(t.Context(), i18n.Match("en"))

		// For a recipe that was created a moment ago.
		e.model.play(calls("create_recipe", with(obj{"name": "Lasagne", "servings": 4})),
			calls("search_photos", func(last string) any {
				var rec recipeJSON
				_ = json.Unmarshal([]byte(last), &rec)
				return obj{"recipe_id": rec.ID, "query": "lasagne: classic", "language": "en"}
			}), says("Pick one."))
		turn := e.ask(t, "Lasagne with a photo")
		if len(turn.Steps) != 2 || turn.Steps[1].State != ai.StepDone || len(turn.Steps[1].Photos) != 8 || turn.Steps[1].Label != "lasagne classic" {
			t.Fatalf("steps %+v", turn.Steps)
		}
		id := turn.Steps[0].Ref.ID
		told := e.model.reqs[2].Messages
		said := told[len(told)-1].ToolResults[0].Content
		mustContain(t, "the model", said, "8 photos found", `"Lasagne 1" (Wikimedia Commons)`, "(Pixabay)", "Nothing is set yet")
		mustLack(t, "the model", said, "http", "replaces", photostest.Key)

		chat := "/assistant/chats/" + turn.Conversation.String()
		page := e.anna.get(chat).body
		pick := "1/wikimedia-1"
		thumb := "/assistant/turns/" + turn.ID.String() + "/photos/" + pick
		mustContain(t, "chat", page, `src="`+thumb+`"`, `name="photo" value="`+pick+`"`, "Cook &amp; Co 1", "Pix Cook", "https://commons.wikimedia.org/wiki/File:Lasagne_1.jpg",
			i18n.T(en, "assistant.photos.pick"), "lasagne classic")
		mustLack(t, "chat", page, i18n.T(en, "assistant.photos.replaces"), sites.URL, photostest.Key)
		if currentPhoto(t, page) != "" || e.photoOf(t, id).PhotoURL != nil {
			t.Error("the recipe has a photo before one was chosen")
		}
		img := e.anna.get(thumb).expect(t, "preview", 200)
		if img.header.Get("Content-Type") != "image/jpeg" || img.header.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(img.header.Get("Content-Security-Policy"), "sandbox") {
			t.Errorf("preview headers %v", img.header)
		}

		path := "/assistant/turns/" + turn.ID.String() + "/photo"
		e.anna.post(path, url.Values{"photo": {pick}, "current": {""}}).expect(t, "choose", 303, chat+"#turn-"+turn.ID.String())
		rec := e.photoOf(t, id)
		if rec.PhotoURL == nil || rec.PhotoCredit == nil || rec.PhotoCredit.Author != "Cook & Co 1" || rec.PhotoCredit.License != "CC BY-SA 4.0" {
			t.Fatalf("recipe %+v", rec)
		}
		if n := len(sites.Requests("/pics/thumb/Lasagne_1.jpg/1920px-")); n != 1 {
			t.Errorf("the large photo was fetched %d times", n)
		}
		page = e.anna.get(chat).body
		mustContain(t, "chosen", page, i18n.T(en, "assistant.photos.chosen"), i18n.T(en, "assistant.photos.other"), i18n.T(en, "assistant.photos.replaces"))
		credit := []string{`class="photo-credit"`, "Cook &amp; Co 1", `href="https://creativecommons.org/licenses/by-sa/4.0"`, "Wikimedia Commons"}
		mustContain(t, "recipe page", e.anna.open("/recipes/"+id).body, credit...)
		sh, err := e.s.recipes.CreateShare(e.ctx, e.sc, e.user, uuid.MustParse(id))
		if err != nil {
			t.Fatal(err)
		}
		mustContain(t, "public page", e.anna.get(sharePrefix+sh.Token).body, credit...)

		// Another one instead: the page said that it replaces the photo.
		now := currentPhoto(t, page)
		e.anna.post(path, url.Values{"photo": {"1/pixabay-2"}, "current": {now}}).expect(t, "choose another", 303)
		if rec = e.photoOf(t, id); rec.PhotoCredit.Source != "Pixabay" {
			t.Errorf("credit %+v", rec.PhotoCredit)
		}
		// Against what the recipe had before, nothing is replaced.
		p := e.anna.post(path, url.Values{"photo": {pick}, "current": {now}}).expect(t, "stale", 409)
		mustContain(t, "stale", p.body, i18n.T(en, "assistant.photos.changed"))
		if rec = e.photoOf(t, id); rec.PhotoCredit.Source != "Pixabay" {
			t.Errorf("replaced a photo the member had not seen: %+v", rec.PhotoCredit)
		}
		// Removing the photo removes its credit.
		if err := e.s.doRemoveRecipePhoto(e.ctx, uuid.MustParse(id)); err != nil {
			t.Fatal(err)
		}
		mustLack(t, "without a photo", e.anna.open("/recipes/"+id).body, `class="photo-credit"`)
		if strings.Contains(logged.String(), photostest.Key) || strings.Contains(logged.String(), "lasagne") {
			t.Errorf("the log has the key or the query:\n%s", logged.String())
		}
	})
}

func TestChoosePhotoDatastar(t *testing.T) {
	e, sites := photoEnv(t, storetest.SQLite(t))
	en := i18n.WithLocale(t.Context(), i18n.Match("en"))
	id := createRecipe(t, e.anna, soup("Dal"))
	turn := e.findPhotos(t, id, "dal")
	path := "/assistant/turns/" + turn.ID.String() + "/photo"
	st := e.anna.openStreamURL("/live?page=assistant&chat=" + turn.Conversation.String())
	mustContain(t, "stream", st.next("stream", liveDeadline, `id="assistant-log"`), `value="0/wikimedia-2"`)

	p := e.anna.datastar("POST", path, url.Values{"photo": {"0/wikimedia-2"}, "current": {""}})
	mustContain(t, "choose", p.body, i18n.T(en, "assistant.photos.chosen"), i18n.T(en, "assistant.photos.done"), `id="turn-`+turn.ID.String())
	st.next("other pages", liveDeadline, i18n.T(en, "assistant.photos.chosen"))
	if e.photoOf(t, id).PhotoCredit == nil {
		t.Error("not set")
	}

	// What can't be chosen: photos of no search, and any for a recipe that
	// is gone.
	for _, bad := range []string{"0/wikimedia-99", "1/wikimedia-2", "-1/wikimedia-2", "wikimedia-2", "https://example.com/x.jpg", ""} {
		mustContain(t, bad, e.anna.datastar("POST", path, url.Values{"photo": {bad}}).body, i18n.T(en, "assistant.error.notFound"))
		e.anna.post(path, url.Values{"photo": {bad}}).expect(t, bad, 404)
	}
	sites.Close()
	current := currentPhoto(t, e.anna.get("/assistant/chats/"+turn.Conversation.String()).body)
	mustContain(t, "site down", e.anna.datastar("POST", path, url.Values{"photo": {"0/wikimedia-3"}, "current": {current}}).body, i18n.T(en, "assistant.photos.failed"))
	e.anna.post("/recipes/"+id+"/delete", nil)
	mustContain(t, "recipe gone", e.anna.datastar("POST", path, url.Values{"photo": {"0/wikimedia-3"}, "current": {current}}).body, i18n.T(en, "assistant.photos.gone"))
	body := e.anna.get("/assistant/chats/" + turn.Conversation.String()).body
	mustContain(t, "recipe gone", body, i18n.T(en, "assistant.photos.gone"))
	mustLack(t, "recipe gone", body, `name="photo"`)
}

// Nobody sees or takes what another member's search found, and nothing of
// it is there while the assistant is off.
func TestPhotosIsolation(t *testing.T) {
	e, _ := photoEnv(t, storetest.SQLite(t))
	id := createRecipe(t, e.anna, soup("Dal"))
	turn := e.findPhotos(t, id, "dal")
	path := "/assistant/turns/" + turn.ID.String()
	form := url.Values{"photo": {"0/wikimedia-1"}, "current": {""}}
	e.anna.get(path+"/photos/0/wikimedia-1").expect(t, "mine", 200)
	e.ben.get(path+"/photos/0/wikimedia-1").expect(t, "preview", 404)
	e.ben.post(path+"/photo", form).expect(t, "choose", 404)
	for _, bad := range []string{"/photos/0/wikimedia-99", "/photos/7/wikimedia-1", "/photos/x/wikimedia-1"} {
		e.anna.get(path+bad).expect(t, bad, 404)
	}
	e.allow(t, false)
	e.anna.get(path+"/photos/0/wikimedia-1").expect(t, "off: preview", 404)
	e.anna.post(path+"/photo", form).expect(t, "off: choose", 403)
	if e.photoOf(t, id).PhotoURL != nil {
		t.Error("a photo was set")
	}
}

func TestSearchPhotosTool(t *testing.T) {
	e, sites := photoEnv(t, storetest.SQLite(t))
	id := createRecipe(t, e.anna, soup("Dal"))
	b := e.box(t)
	call := func(in obj) assistant.ToolOutput {
		t.Helper()
		if b.NeedsConfirm(e.ctx, "search_photos", raw(t, in), nil) {
			t.Error("a search waits for confirmation")
		}
		out, err := b.Call(e.ctx, "search_photos", raw(t, in))
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	// Refused before anything leaves, and not counted.
	for _, in := range []obj{{"recipe_id": id, "query": " !"}, {"recipe_id": "dal", "query": "dal"}, {"recipe_id": uuid.NewString(), "query": "dal"},
		{"recipe_id": id, "query": "dal", "url": "https://example.com"}, {"query": "dal"}} {
		if out := call(in); !out.IsError || len(out.Photos) != 0 {
			t.Errorf("%v: %+v", in, out)
		}
	}
	if n := len(sites.Requests("/")); n != 0 {
		t.Fatalf("%d requests", n)
	}
	out := call(obj{"recipe_id": id, "query": "dal"})
	mustContain(t, "without a key", out.Content, "6 photos found", "free Pixabay key")
	if len(sites.Requests("/api/")) != 0 {
		t.Error("asked Pixabay without a key")
	}
	mustContain(t, "none", call(obj{"recipe_id": id, "query": "nothing"}).Content, "No photos found", "once more in English")

	e.pixabayKey(t, "wrong-key")
	out = call(obj{"recipe_id": id, "query": "lentils"})
	mustContain(t, "wrong key", out.Content, "did not accept", "6 photos found")
	mustLack(t, "wrong key", out.Content, "wrong-key", "free Pixabay key")
	if out := call(obj{"recipe_id": id, "query": "rice"}); !out.IsError || !strings.Contains(out.Content, "only 3") {
		t.Errorf("a fourth search: %+v", out)
	}

	// All sources down is an error; the count starts anew per message.
	sites.OnWikimedia(func(url.Values) (int, any) { return 500, "" })
	b = e.box(t)
	if out := call(obj{"recipe_id": id, "query": "bread"}); !out.IsError || !strings.Contains(out.Content, "did not work") {
		t.Errorf("down: %+v", out)
	}
}

// Pixabay's addresses last a day; what is left of an old search says so.
func TestPhotosExpire(t *testing.T) {
	e, sites := photoEnv(t, storetest.SQLite(t))
	en := i18n.WithLocale(t.Context(), i18n.Match("en"))
	sites.OnWikimedia(func(url.Values) (int, any) { return 200, photostest.Pages() })
	e.pixabayKey(t, photostest.Key)
	id := createRecipe(t, e.anna, soup("Dal"))
	turn := e.findPhotos(t, id, "dal")
	later := time.Now().Add(25 * time.Hour)
	e.s.clock = func() time.Time { return later }
	body := e.anna.get("/assistant/chats/" + turn.Conversation.String()).body
	mustContain(t, "a day later", body, i18n.T(en, "assistant.photos.expired"))
	mustLack(t, "a day later", body, `name="photo"`)
	path := "/assistant/turns/" + turn.ID.String()
	e.anna.get(path+"/photos/0/pixabay-1").expect(t, "preview", 404)
	e.anna.post(path+"/photo", url.Values{"photo": {"0/pixabay-1"}, "current": {""}}).expect(t, "choose", 422)
}

// Two searches for a recipe are one choice, the later one's photos first.
func TestPhotosOfTwoSearches(t *testing.T) {
	e, sites := photoEnv(t, storetest.SQLite(t))
	id, other := createRecipe(t, e.anna, soup("Dal")), createRecipe(t, e.anna, soup("Naan"))
	sites.OnWikimedia(func(q url.Values) (int, any) {
		if strings.HasPrefix(q.Get("gsrsearch"), "first") {
			return 200, photostest.Pages(sites.File(1, nil), sites.File(2, nil))
		}
		return 200, photostest.Pages(sites.File(2, nil), sites.File(3, nil))
	})
	search := func(recipe, query string) func(string) ai.Response {
		return calls("search_photos", with(obj{"recipe_id": recipe, "query": query}))
	}
	e.model.play(search(id, "first"), search(other, "second"), search(id, "second"), says("Choose."))
	v := e.s.turnWithPhotos(e.ctx, e.ask(t, "photos"))
	var got []string
	for _, p := range v.Photos {
		for _, o := range p.Photos {
			got = append(got, p.Recipe+" "+o.Value)
		}
	}
	want := []string{"Naan 1/wikimedia-2", "Naan 1/wikimedia-3", "Dal 2/wikimedia-2", "Dal 2/wikimedia-3", "Dal 0/wikimedia-1"}
	if !slices.Equal(got, want) {
		t.Errorf("offered %q, want %q", got, want)
	}
}

// The tool is the assistant's: other MCP clients have nobody who looks at
// the photos in mise.
func TestSearchPhotosNotInMCP(t *testing.T) {
	e, _ := photoEnv(t, storetest.SQLite(t))
	cs := mcpSession(t, e.srv, makeToken(t, e.anna, "agent", "write"))
	for tool, err := range cs.Tools(t.Context(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		if tool.Name == "search_photos" {
			t.Error("search_photos is offered to MCP clients")
		}
	}
}

func TestPixabaySetting(t *testing.T) {
	e, _ := photoEnv(t, storetest.SQLite(t))
	form := url.Values{"enabled": {"on"}, "allow_assistant": {"on"}, "provider": {"openai"}, "endpoint": {"http://127.0.0.1:1/v1"}, "model": {"m"}}
	save := func(field, value string) string {
		t.Helper()
		f := url.Values{field: {value}}
		for k, v := range form {
			f[k] = v
		}
		e.anna.post("/settings/ai", f).expect(t, field, http.StatusSeeOther)
		return e.anna.get("/settings/ai").body
	}
	mustContain(t, "without a key", e.anna.get("/settings/ai").body, `name="pixabay_key"`, `href="https://pixabay.com/api/docs/"`)
	mustLack(t, "without a key", e.anna.get("/settings/ai").body, `name="remove_pixabay_key"`)
	body := save("pixabay_key", photostest.Key)
	mustContain(t, "stored", body, `name="remove_pixabay_key"`)
	mustLack(t, "stored", body, photostest.Key)
	mustContain(t, "blank keeps it", save("pixabay_key", ""), `name="remove_pixabay_key"`)
	bad := url.Values{"pixabay_key": {"not a key"}}
	for k, v := range form {
		bad[k] = v
	}
	mustLack(t, "refused", e.anna.post("/settings/ai", bad).expect(t, "bad key", 422).body, "not a key")
	mustLack(t, "removed", save("remove_pixabay_key", "on"), `name="remove_pixabay_key"`)
	e.ben.get("/settings/ai").expect(t, "a member", http.StatusForbidden)
	if key, err := e.s.ai.PixabayKey(e.ctx, e.sc); key != "" || err != nil {
		t.Error(fmt.Sprint(key != "", err))
	}
}

// choose taps the n-th photo Commons found in the turn's only search.
func (e *assistantEnv) choose(t *testing.T, turn assistant.Turn, n int) {
	t.Helper()
	page := e.anna.get("/assistant/chats/" + turn.Conversation.String()).body
	e.anna.post("/assistant/turns/"+turn.ID.String()+"/photo", url.Values{"photo": {fmt.Sprintf("0/wikimedia-%d", n)}, "current": {currentPhoto(t, page)}}).
		expect(t, "choose", http.StatusSeeOther)
}

func (e *assistantEnv) author(t *testing.T, id string) string {
	t.Helper()
	rec := e.photoOf(t, id)
	switch {
	case rec.PhotoURL == nil:
		return "no photo"
	case rec.PhotoCredit == nil:
		return "no credit"
	}
	return rec.PhotoCredit.Author
}

// An editor that doesn't touch the photo keeps the one the recipe has when
// it is saved, with its credit, not the one it was opened with.
func TestEditorKeepsPhoto(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		e, _ := photoEnv(t, db)
		id := createRecipe(t, e.anna, soup("Dal"))
		turn := e.findPhotos(t, id, "dal")
		path := "/recipes/" + id + "/edit"
		hidden := regexp.MustCompile(`<input type="hidden" name="((?:updated_at|remove_|photo)[a-z_]*)" value="([^"]*)"`)
		overwrite := regexp.MustCompile(`name="action" value="(overwrite:[^"]+)"`)
		// form is what the editor in body would send.
		form := func(body string) url.Values {
			f := soup("Dal, better")
			for _, m := range hidden.FindAllStringSubmatch(body, -1) {
				f.Set(m[1], html.UnescapeString(m[2]))
			}
			return f
		}
		// over saves the form over what changed meanwhile.
		over := func(p page, f url.Values) {
			t.Helper()
			p.expect(t, "conflict", http.StatusConflict)
			f.Set("action", html.UnescapeString(overwrite.FindStringSubmatch(p.body)[1]))
			e.ben.post(path, f).expect(t, "overwrite", http.StatusSeeOther)
		}
		want := func(when, author string) {
			t.Helper()
			if got := e.author(t, id); got != author {
				t.Errorf("%s: %s, want %s", when, got, author)
			}
		}

		e.choose(t, turn, 1)
		bens := form(e.ben.open(path).body)
		e.choose(t, turn, 2)
		p := e.ben.post(path, bens)
		p.expect(t, "a photo is a change", http.StatusConflict)
		over(p, form(p.body))
		want("saved over", "Cook & Co 2")
		e.choose(t, turn, 1)
		over(e.ben.post(path, bens), bens)
		want("saved over from the first form", "Cook & Co 1")
		// A form that names the photo it was opened with, as they did.
		old := soup("Dal")
		old.Set("photo", strings.Repeat("a", 64))
		e.ben.post(path, old).expect(t, "an old form", http.StatusSeeOther)
		want("an old form", "Cook & Co 1")

		// Without a change by others, neither does a save conflict nor a
		// row action lose the photo.
		row := form(e.ben.open(path).body)
		row.Set("action", "add-step")
		p = e.ben.post(path, row).expect(t, "row action", http.StatusOK)
		mustContain(t, "row action", p.body, "/thumb")
		e.ben.post(path, form(p.body)).expect(t, "save", http.StatusSeeOther)
		want("after a row action", "Cook & Co 1")

		// Removing and replacing it outlast a row action too.
		row = form(e.ben.open(path).body)
		row.Set("action", "add-step")
		p = e.ben.postMultipart(path, row, "soup.png", pngBytes(t)).expect(t, "upload with a row action", http.StatusOK)
		want("not saved yet", "Cook & Co 1")
		e.ben.post(path, form(p.body)).expect(t, "save the upload", http.StatusSeeOther)
		want("uploaded", "no credit")
		e.choose(t, turn, 3)
		row = form(e.ben.open(path).body)
		row.Set("action", "add-step")
		row.Set("remove_photo", "1")
		p = e.ben.post(path, row).expect(t, "remove with a row action", http.StatusOK)
		mustLack(t, "removed", p.body, "/thumb")
		e.ben.post(path, form(p.body)).expect(t, "save the removal", http.StatusSeeOther)
		want("removed", "no photo")
	})
}

// A photo that someone sets while the chosen one is fetched stays.
func TestChoosePhotoRace(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		e, sites := photoEnv(t, db)
		en := i18n.WithLocale(t.Context(), i18n.Match("en"))
		id := createRecipe(t, e.anna, soup("Dal"))
		turn := e.findPhotos(t, id, "dal")
		upload := pngBytes(t)
		sites.OnPicture(func(string) {
			e.ben.postMultipart("/recipes/"+id+"/edit", soup("Dal"), "soup.png", upload)
		})
		p := e.anna.post("/assistant/turns/"+turn.ID.String()+"/photo", url.Values{"photo": {"0/wikimedia-1"}, "current": {""}}).expect(t, "choose", http.StatusConflict)
		mustContain(t, "choose", p.body, i18n.T(en, "assistant.photos.changed"))
		mustLack(t, "choose", p.body, i18n.T(en, "assistant.photos.chosen"))
		if got := e.author(t, id); got != "no credit" {
			t.Errorf("the recipe has %s, want the upload", got)
		}
	})
}

// "Photo set" is said while the recipe has the photo; after that it can be
// chosen again. Open chats follow.
func TestChosenPhotoReplaced(t *testing.T) {
	e, _ := photoEnv(t, storetest.SQLite(t))
	en := i18n.WithLocale(t.Context(), i18n.Match("en"))
	id := createRecipe(t, e.anna, soup("Dal"))
	turn := e.findPhotos(t, id, "dal")
	chat := "/assistant/chats/" + turn.Conversation.String()
	set, pick := i18n.T(en, "assistant.photos.chosen"), `value="0/wikimedia-1"`
	e.choose(t, turn, 1)
	body := e.anna.get(chat).body
	mustContain(t, "chosen", body, set)
	mustLack(t, "chosen", body, pick)
	st := e.anna.openStreamURL("/live?page=assistant&chat=" + turn.Conversation.String())
	st.next("open chat", liveDeadline, set)

	if err := e.s.doRemoveRecipePhoto(e.ctx, uuid.MustParse(id)); err != nil {
		t.Fatal(err)
	}
	body = e.anna.get(chat).body
	mustContain(t, "removed", body, pick, i18n.T(en, "assistant.photos.pick"))
	mustLack(t, "removed", body, set)
	st.next("open chat, removed", liveDeadline, pick)

	e.choose(t, turn, 1)
	mustContain(t, "again", e.anna.get(chat).body, set)
	e.ben.postMultipart("/recipes/"+id+"/edit", soup("Dal"), "soup.png", pngBytes(t)).expect(t, "upload", http.StatusSeeOther)
	body = e.anna.get(chat).body
	mustContain(t, "replaced", body, pick, i18n.T(en, "assistant.photos.replaces"))
	mustLack(t, "replaced", body, set)
}

// The link to the photo's page is its title; the site is named as well.
func TestPhotoCreditTitle(t *testing.T) {
	e, sites := photoEnv(t, storetest.SQLite(t))
	long := strings.Repeat("Lasagne ", 12)
	sites.OnWikimedia(func(url.Values) (int, any) {
		f := sites.File(1, nil)
		f["title"] = "File:" + long + ".jpg"
		return 200, photostest.Pages(f, sites.File(2, nil))
	})
	id := createRecipe(t, e.anna, soup("Dal"))
	turn := e.findPhotos(t, id, "dal")
	link := func(title string) *regexp.Regexp {
		return regexp.MustCompile(`href="https://commons\.wikimedia\.org/wiki/File:Lasagne_\d\.jpg"[^>]*>` + title + `</a>[^<]*Wikimedia Commons`)
	}
	chat := e.anna.get("/assistant/chats/" + turn.Conversation.String()).body
	for _, title := range []string{"Lasagne 2", "(Lasagne ){3,7}?[^<]{0,8}…"} {
		if !link(title).MatchString(chat) {
			t.Errorf("chat: no link %q", title)
		}
	}
	e.choose(t, turn, 2)
	sh, err := e.s.recipes.CreateShare(e.ctx, e.sc, e.user, uuid.MustParse(id))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/recipes/" + id, sharePrefix + sh.Token} {
		if !link("Lasagne 2").MatchString(e.anna.open(path).body) {
			t.Errorf("%s: no title", path)
		}
	}
}

// Importing a public link takes the photo with its credit, saved as it is
// or through the editor.
func TestImportKeepsPhotoCredit(t *testing.T) {
	db := storetest.SQLite(t)
	s, srv := startImportServer(t, db)
	anna, _ := household(t, srv)
	other := storetest.NewHousehold(t, db, "other")
	osc := db.ScopeFor(other.ID)
	id, err := s.recipes.Create(t.Context(), osc, other.Admin, recipes.Input{Name: "Dal", Servings: 2,
		Ingredients: []recipes.IngredientInput{{Name: "Lentils"}}, Steps: []recipes.StepInput{{Text: "Cook."}}})
	if err != nil {
		t.Fatal(err)
	}
	hash, err := s.images.Save(t.Context(), other.ID, bytes.NewReader(pngBytes(t)))
	if err != nil {
		t.Fatal(err)
	}
	credit := recipes.PhotoCredit{Source: "Wikimedia Commons", Title: "Dal", PageURL: "https://commons.wikimedia.org/wiki/File:Dal.jpg", Author: "Cook",
		AuthorURL: "https://commons.wikimedia.org/wiki/User:Cook", License: "CC BY-SA 4.0", LicenseURL: "https://creativecommons.org/licenses/by-sa/4.0"}
	b, _ := json.Marshal(credit)
	if err := osc.Tx(t.Context(), func(ctx context.Context, q store.Querier) error {
		_, err := q.Exec(ctx, `UPDATE recipes SET photo = ?, photo_credit = ? WHERE household_id = ? AND id = ?`, hash, string(b), other.ID, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	sh, err := s.recipes.CreateShare(t.Context(), osc, other.Admin, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, through := range []string{"review", "editor"} {
		job := "/imports/" + startImport(t, anna, srv.URL+sharePrefix+sh.Token)
		waitForPage(t, anna, job, "Review import")
		var res page
		if through == "review" {
			res = anna.post(job+"/save", nil).expect(t, through, http.StatusSeeOther)
		} else {
			f := soup("Dal two")
			f.Set("import", strings.TrimPrefix(job, "/imports/"))
			f.Set("import_photo", "1")
			res = anna.post("/recipes", f).expect(t, through, http.StatusSeeOther)
		}
		newID := recipeIDAt(t, anna, res)
		var got string
		if err := db.System().Read().QueryRow(t.Context(), `SELECT COALESCE(photo_credit, '') FROM recipes WHERE id = ? AND photo IS NOT NULL`, newID).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != string(b) {
			t.Errorf("%s: credit %q, want %q", through, got, b)
		}
	}
}
