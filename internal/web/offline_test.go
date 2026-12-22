package web

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/raphi011/mise/internal/config"
	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/store/storetest"
)

// queued posts a write the way the page's queue does.
func (b *browser) queued(path, op string, form url.Values, header ...string) page {
	b.t.Helper()
	req, err := http.NewRequestWithContext(b.t.Context(), http.MethodPost, b.url(path), strings.NewReader(form.Encode()))
	if err != nil {
		b.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Datastar-Request", "true")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set(opHeader, op)
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	return b.do(req)
}

func (p page) result(t *testing.T, what, want string) page {
	t.Helper()
	if got := p.header.Get(opResultHeader); p.status != http.StatusOK || got != want {
		t.Fatalf("%s: status %d, result %q; want %q\n%.400s", what, p.status, got, want, p.body)
	}
	return p
}

func TestQueuedWrites(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		_, srv := startServer(t, db)
		anna, _ := household(t, srv)
		list := "/groceries/lists/" + firstList(t, anna)
		viewer := anna.get(list).header.Get(viewerHeader)
		newOp := func() string { return "1:" + uuid.NewString() + ":1" }

		add, form := newOp(), url.Values{"text": {"2 lemons"}}
		p := anna.queued(list+"/entries", add+":open", form, viewerHeader, viewer).result(t, "add", opApplied)
		if !strings.Contains(p.body, "groceries-live") || !strings.Contains(p.body, `<span class="entry__name">Lemons</span>`) {
			t.Errorf("answer does not carry the list:\n%.600s", p.body)
		}
		anna.queued(list+"/entries", add+":open", form).result(t, "add again", opRepeat)
		if body := anna.get(list).body; !strings.Contains(body, ">2</span>") && !strings.Contains(body, ", 2\"") || strings.Contains(body, ", 4\"") {
			t.Error("a repeated add counted twice")
		}
		anna.queued(list+"/entries", newOp(), url.Values{"text": {strings.Repeat("x", 200)}}).result(t, "invalid add", opInvalid)

		id := entryRe.FindStringSubmatch(anna.get(list).body)[1]
		check := newOp()
		if p := anna.queued("/groceries/entries/"+id+"/check", check, nil).result(t, "check", opApplied); !strings.Contains(p.body, "checked off") {
			t.Error("no toast for a check")
		}
		if p := anna.queued("/groceries/entries/"+id+"/check", check, nil).result(t, "check again", opRepeat); strings.Contains(p.body, "checked off") {
			t.Error("toast for a repeat")
		}
		anna.queued("/groceries/entries/"+id+"/uncheck", newOp(), nil).result(t, "uncheck", opApplied)
		anna.queued("/groceries/entries/"+id+"/remove", newOp(), nil).result(t, "remove", opApplied)
		anna.queued("/groceries/entries/"+id+"/check", newOp(), nil).result(t, "check removed", opGone)

		for _, bad := range []string{"2:" + uuid.NewString() + ":1", "1:x:1", "1:" + uuid.NewString() + ":0", add + ":maybe", "1"} {
			anna.queued(list+"/entries", bad, form).expect(t, "op "+bad, http.StatusBadRequest)
		}
		anna.queued(list+"/entries", newOp(), form, viewerHeader, "someone").expect(t, "another viewer's write", http.StatusConflict)
	})
}

func TestViewerHeader(t *testing.T) {
	_, srv := startServer(t, storetest.SQLite(t))
	anna, ben := household(t, srv)
	a, b := anna.get("/recipes").header.Get(viewerHeader), ben.get("/recipes").header.Get(viewerHeader)
	if a == "" || a == noViewer || a == b {
		t.Errorf("viewers %q and %q", a, b)
	}
	if p := anna.get("/recipes"); !strings.Contains(p.body, `data-viewer="`+a+`"`) || !strings.Contains(p.body, "data-offline") {
		t.Error("page does not name its viewer")
	}
	anna.post("/signout", nil).expect(t, "sign out", http.StatusSeeOther)
	for _, path := range []string{"/recipes", "/signin", "/offline/index"} {
		if got := anna.get(path).header.Get(viewerHeader); got != noViewer {
			t.Errorf("%s after sign-out: viewer %q", path, got)
		}
	}
	for _, path := range []string{"/sw.js", "/healthz", "/s/x", "/api/v1/me"} {
		if got := anna.get(path).header.Get(viewerHeader); got != "" {
			t.Errorf("%s says viewer %q without looking for a session", path, got)
		}
	}
}

func TestOfflineIndex(t *testing.T) {
	_, srv := startServer(t, storetest.SQLite(t))
	anna, ben := household(t, srv)
	list := "/groceries/lists/" + firstList(t, anna)
	id := createRecipe(t, anna, url.Values{"name": {"Käsespätzle"}, "servings": {"4"}, "step": {"Boil."}, "step_timer": {""}})
	recipe := anna.recipePath(id)

	index := func(b *browser) (offlineIndexView, map[string]string) {
		t.Helper()
		p := b.get("/offline/index").expect(t, "index", http.StatusOK)
		var v offlineIndexView
		if err := json.Unmarshal([]byte(p.body), &v); err != nil {
			t.Fatal(err)
		}
		versions := map[string]string{}
		for _, pg := range v.Pages {
			versions[pg.URL] = pg.Version
		}
		return v, versions
	}
	v, before := index(anna)
	if v.Viewer != anna.get("/recipes").header.Get(viewerHeader) || len(v.Recipes) != 1 || v.Recipes[0].URL != recipe {
		t.Errorf("index: %+v", v)
	}
	for _, u := range []string{"/groceries", list, "/recipes", "/recipes/search", "/offline", recipe, recipe + "/cook"} {
		if before[u] == "" {
			t.Errorf("%s not in the index", u)
			continue
		}
		p := anna.get(u)
		if u != recipe+"/cook" {
			p.expect(t, u, http.StatusOK)
		}
		if p.header.Get(storeHeader) == "" {
			t.Errorf("%s may not be kept", u)
		}
	}
	if _, again := index(anna); again[recipe] != before[recipe] || again[list] != before[list] || again["/recipes"] != before["/recipes"] {
		t.Error("versions change without a change")
	}
	if _, bens := index(ben); bens[recipe] == before[recipe] {
		t.Error("two viewers' copies have the same version")
	}

	ben.post(list+"/entries", url.Values{"text": {"milk"}}).expect(t, "add", http.StatusSeeOther)
	_, after := index(anna)
	if after[list] == before[list] || after["/groceries"] == before["/groceries"] {
		t.Error("list changed, its version did not")
	}
	if after[recipe] != before[recipe] {
		t.Error("a list change makes every recipe load again")
	}
	ben.post("/recipes/"+id+"/favourite", url.Values{"on": {"true"}}).expect(t, "favourite", http.StatusSeeOther)
	if _, got := index(anna); got[recipe] != after[recipe] {
		t.Error("another member's favourite changes this viewer's version")
	}
	anna.post("/recipes/"+id+"/cooked", url.Values{}).expect(t, "cooked", http.StatusSeeOther)
	if _, got := index(anna); got[recipe] == after[recipe] {
		t.Error("recipe was cooked, its version stayed")
	}

	// A device that has the current index is told so.
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/offline/index", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("If-None-Match", anna.get("/offline/index").header.Get("ETag"))
	if p := anna.do(req); p.status != http.StatusNotModified || p.header.Get(viewerHeader) != v.Viewer {
		t.Errorf("unchanged index: status %d, viewer %q", p.status, p.header.Get(viewerHeader))
	}

	// The service worker's load leaves the Undo toast for the member, and
	// a page with a toast is not kept.
	req, err = http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+recipe, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(backgroundHeader, "1")
	if p := anna.do(req); strings.Contains(p.body, `/undo"`) || p.header.Get(storeHeader) == "" {
		t.Error("background load used up the toast")
	}
	if p := anna.get(recipe); !strings.Contains(p.body, "/undo") || p.header.Get(storeHeader) != "" {
		t.Error("toast missing, or its page may be kept")
	}
}

func TestNotStorable(t *testing.T) {
	_, srv := startServer(t, storetest.SQLite(t))
	anna, _ := household(t, srv)
	recipe := anna.recipePath(createRecipe(t, anna, url.Values{"name": {"Soup"}, "servings": {"4"}}))
	for _, path := range []string{recipe + "?servings=6", recipe + "/edit", "/recipes?fav=1", "/settings", "/signin"} {
		if anna.get(path).header.Get(storeHeader) != "" {
			t.Errorf("%s may be kept", path)
		}
	}
	share := anna.post(recipe+"/share", nil)
	if share.header.Get(storeHeader) != "" {
		t.Error("share answer may be kept")
	}
}

func TestOfflineTurnedOff(t *testing.T) {
	s := newServer(t, config.Config{NoOffline: true}, storetest.SQLite(t), slog.New(slog.DiscardHandler))
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	anna := newBrowser(t, srv.URL)
	anna.post("/setup", setupForm(srv.URL)).expect(t, "setup", http.StatusSeeOther)
	if body := anna.get("/sw.js").body; !strings.Contains(body, "unregister()") || strings.Contains(body, `"fetch"`) {
		t.Error("service worker does not remove itself")
	}
	if strings.Contains(anna.get("/recipes").body, "data-offline ") || strings.Contains(anna.get("/recipes").body, "data-offline>") {
		t.Error("pages still ask for offline use")
	}
	anna.get("/offline/index").expect(t, "index", http.StatusNotFound)
}
