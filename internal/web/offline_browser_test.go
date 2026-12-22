package web

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// What the page script (offline.js) and the service worker (sw.js) do, in a
// real browser. See startChrome for how to run these.

const (
	// ops is the stored queue.
	jsOps = `await new Promise((r) => { const q = indexedDB.open("mise"); q.onsuccess = () => { const d = q.result; if (!d.objectStoreNames.contains("ops")) return r([]); const g = d.transaction("ops").objectStore("ops").getAll(); g.onsuccess = () => { d.close(); r(g.result); }; }; })`
	// jsKept are the addresses of the kept pages.
	jsKept = `(await Promise.all((await caches.keys()).filter((k) => k.startsWith("mise-pages-")).map(async (k) => (await (await caches.open(k)).keys()).map((r) => new URL(r.url).pathname)))).flat()`
	// jsBar is the text of the bar on top, if it shows.
	jsBar = `(document.querySelector("#offline-bar:not([hidden]) [data-bar-text]")?.textContent ?? "")`
	// jsWaiting is the text of the list of waiting adds, if it shows.
	jsWaiting = `(document.querySelector("#waiting:not([hidden])")?.innerText ?? "")`
)

func row(name string) string {
	return fmt.Sprintf(`[...document.querySelectorAll("#groceries-live [data-entry]")].find((li) => !li.hidden && li.dataset.name === %q)`, name)
}

func inCart(name string) string {
	return fmt.Sprintf(`[...document.querySelectorAll("#groceries-live [data-cart] li")].some((li) => !li.hidden && li.innerText.trim() === %q)`, name)
}

func (tb *tab) add(text string) {
	tb.t.Helper()
	tb.do(fmt.Sprintf(`const i = document.getElementById("add-input"); i.value = %q; i.dispatchEvent(new Event("input", { bubbles: true })); document.getElementById("add-form").requestSubmit()`, text))
}

func (tb *tab) check(name string) {
	tb.t.Helper()
	tb.do(row(name) + `.querySelector(".entry__main").click()`)
}

// sent waits until nothing is queued any more.
func (tb *tab) sent() {
	tb.t.Helper()
	tb.want("queue sent", "("+jsOps+").length === 0")
}

// kept waits until the device has copies of the pages.
func (tb *tab) kept(paths ...string) {
	tb.t.Helper()
	for _, p := range paths {
		if !tb.is(fmt.Sprintf("(%s).includes(%q)", jsKept, p), 20*time.Second) {
			tb.t.Fatalf("no copy of %s, only %s", p, tb.str(jsKept))
		}
	}
}

// retry makes the page look for the server now rather than in a while.
func (tb *tab) retry() {
	tb.t.Helper()
	tb.do(`window.dispatchEvent(new Event("online"))`)
}

func soup(name string) url.Values {
	return url.Values{"name": {name}, "servings": {"4"}, "step": {"Boil the water."}, "step_timer": {""},
		"ing_key": {"r0"}, "ing_amount": {"400 g"}, "ing_name": {"Leeks"}}
}

func TestBrowserOffline(t *testing.T) {
	c := startChrome(t)
	limit := make(chan struct{}, 4)
	type env struct {
		st        *site
		anna, ben *browser
		tb        *tab
		list      string
	}
	run := func(name string, fn func(t *testing.T, e env)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			limit <- struct{}{}
			defer func() { <-limit }()
			st := newSite(t)
			anna, ben := household(t, st.Server)
			d := c.device(t, st)
			d.signIn("anna", adminPassword)
			fn(t, env{st: st, anna: anna, ben: ben, tb: d.tab(), list: "/groceries/lists/" + firstList(t, anna)})
		})
	}

	run("flow", func(t *testing.T, e env) {
		tb := e.tb
		recipe := e.anna.recipePath(createRecipe(t, e.anna, soup("Leek soup")))
		for _, text := range []string{"2 lemons", "milk"} {
			e.anna.post(e.list+"/entries", url.Values{"text": {text}}).expect(t, "add", http.StatusSeeOther)
		}
		tb.open(e.list)
		tb.kept(e.list, "/groceries", "/recipes", "/recipes/search", "/offline", recipe, recipe+"/cook")

		e.st.down()
		tb.open(recipe)
		tb.want("recipe", `document.body.innerText.includes("Leeks") && `+jsBar+`.startsWith("Offline")`)
		tb.open(recipe + "/cook")
		tb.want("cook mode", `document.body.innerText.includes("Boil the water")`)
		tb.open(recipe + "?servings=6")
		tb.want("no base amounts for other servings", `document.querySelector("[data-offline-page]") && !document.body.innerText.includes("400")`)
		tb.open("/recipes/search")
		tb.do(`const i = document.getElementById("search-input"); i.value = "leek"; i.dispatchEvent(new Event("input", { bubbles: true }))`)
		tb.want("search", `document.getElementById("search-results").innerText.includes("Leek soup")`)

		tb.open(e.list)
		tb.check("Milk")
		tb.add("3 lemons")
		shown := "!(" + row("Milk") + ") && " + inCart("Milk") + " && " + jsWaiting + `.includes("3 lemons")`
		tb.want("queued changes", shown)
		tb.open(e.list)
		tb.want("queued changes after a reload", shown)
		tb.want("count", jsBar+`.includes("2 changes")`)

		e.st.up()
		tb.retry()
		tb.sent()
		tb.want("the server's list", row("Lemons")+`?.innerText.includes("5") && `+inCart("Milk")+" && !"+jsWaiting)
		if body := e.ben.get(e.list).body; !strings.Contains(body, "data-cart-entry") {
			t.Error("the check did not reach the server")
		}

		tb.open("/settings")
		tb.do(`document.querySelector('form[action="/signout"]').requestSubmit()`)
		tb.want("signed out", `location.pathname === "/signin"`)
		tb.want("copies deleted", `!(await caches.keys()).some((k) => /^mise-(pages|photos|meta)/.test(k))`)
	})

	// Finding 1: the copy has every answered write, however soon mise is
	// closed.
	run("copy has the last write", func(t *testing.T, e env) {
		tb := e.tb
		tb.open(e.list)
		tb.kept(e.list, "/groceries")
		time.Sleep(time.Second)
		tb.add("butter")
		tb.want("butter", row("Butter"))
		tb.add("flour")
		tb.want("flour", row("Flour"))
		tb.sent()
		tb.close()
		e.st.down()
		for _, path := range []string{e.list, "/groceries"} {
			tb = tb.tab()
			tb.open(path)
			tb.want("both on "+path, row("Butter")+" && "+row("Flour"))
		}
	})

	run("copy has others' changes", func(t *testing.T, e env) {
		tb := e.tb
		tb.open(e.list)
		tb.kept(e.list)
		e.ben.post(e.list+"/entries", url.Values{"text": {"rice"}}).expect(t, "add", http.StatusSeeOther)
		tb.want("rice", row("Rice"))
		e.st.down()
		tb = tb.tab()
		tb.open(e.list)
		tb.want("rice offline", row("Rice"))
	})

	// A page that goes away still has what it wanted fetched.
	run("closing asks for a refresh", func(t *testing.T, e env) {
		tb := e.tb
		tb.open("/recipes")
		tb.kept("/recipes")
		time.Sleep(500 * time.Millisecond)
		recipe := e.ben.recipePath(createRecipe(t, e.ben, soup("Late soup")))
		tb.want("live", `document.body.innerText.includes("Late soup")`)
		before := e.st.count("GET " + recipe)
		tb.close()
		for end := time.Now().Add(5 * time.Second); e.st.count("GET "+recipe) == before; time.Sleep(50 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("not fetched after closing")
			}
		}
	})

	// Finding 2.
	run("no reload loop", func(t *testing.T, e env) {
		tb := e.tb
		tb.open(e.list)
		tb.kept("/offline")
		e.st.through(func(w http.ResponseWriter, r *http.Request, mise http.Handler) {
			if r.URL.Path == "/recipes/new" {
				w.WriteHeader(http.StatusGatewayTimeout)
				return
			}
			mise.ServeHTTP(w, r)
		})
		tb.must(tb.c.send("Page.navigate", map[string]any{"url": e.st.URL + "/recipes/new"}, tb.session, nil))
		time.Sleep(3 * time.Second)
		if n := e.st.count("GET /recipes/new"); n > 2 {
			t.Fatalf("asked for the page %d times", n)
		}
		tb.want("reload link", `!document.querySelector("[data-bar-reload]").hidden`)
		e.st.up()
		tb.do(`document.querySelector("[data-bar-reload]").click()`)
		tb.want("the page", `document.querySelector("form") && !document.querySelector("[data-offline-page]")`)
	})

	// Finding 3.
	run("add to a deleted list", func(t *testing.T, e env) {
		tb := e.tb
		e.anna.post("/settings/lists", url.Values{"name": {"Hardware"}}).expect(t, "list", http.StatusSeeOther)
		var second string
		for _, m := range regexp.MustCompile(`/groceries/lists/[0-9a-f-]{36}`).FindAllString(e.anna.get("/groceries").body, -1) {
			if m != e.list {
				second = m
			}
		}
		tb.open(second)
		e.st.down()
		tb.add("screws")
		tb.want("queued", jsWaiting+`.includes("screws")`)
		e.st.up()
		e.ben.post("/settings/lists/"+strings.TrimPrefix(second, "/groceries/lists/")+"/delete", nil)
		// Long after it was typed, on another page.
		tb.do(`await new Promise((r) => { const q = indexedDB.open("mise"); q.onsuccess = () => { const t = q.result.transaction("ops", "readwrite"); t.objectStore("ops").openCursor().onsuccess = (e) => { const c = e.target.result; if (c) { c.update({ ...c.value, created: Date.now() - 60000 }); c.continue(); } }; t.oncomplete = () => { q.result.close(); r(); }; }; })`)
		tb.open(e.list)
		tb.want("said so", jsBar+`.includes("screws was not added")`)
		tb.sent()
	})

	run("rejected add on another page", func(t *testing.T, e env) {
		tb := e.tb
		tb.open(e.list)
		e.st.down()
		tb.add(strings.Repeat("long ", 60))
		tb.want("queued", jsWaiting+`.includes("long")`)
		e.st.up()
		tb.open("/recipes")
		tb.want("says what is wrong", jsBar+`.includes("was not added") && !document.querySelector("[data-bar-discard]").hidden`)
		tb.want("links to its list", fmt.Sprintf(`document.querySelector("[data-bar-edit]").getAttribute("href") === %q`, e.list))
		tb.open(e.list)
		tb.want("on its list", `!document.querySelector("[data-waiting-edit]").hidden && !`+jsBar)
		tb.open("/recipes")
		tb.want("still there", jsBar+`.includes("was not added")`)
		tb.do(`document.querySelector("[data-bar-discard]").click()`)
		tb.want("discarded", "!"+jsBar)
		tb.sent()
	})

	// Finding 4.
	run("lost storage", func(t *testing.T, e env) {
		tb := e.tb
		tb.open(e.list)
		closeDB := `await new Promise((r) => { const q = indexedDB.deleteDatabase("mise"); q.onsuccess = q.onerror = q.onblocked = r; })`
		tb.do(closeDB)
		tb.add("honey")
		tb.want("honey added", row("Honey"))
		if bar := tb.str(jsBar); bar != "" {
			t.Errorf("bar says %q", bar)
		}

		// It cannot be opened again either.
		tb.do(closeDB + `; indexedDB.open = () => { throw new Error("no") };`)
		tb.add("jam")
		tb.want("jam added directly", row("Jam"))
		tb.add("tea")
		tb.want("tea added by Datastar", row("Tea"))
	})

	run("lost storage and connection", func(t *testing.T, e env) {
		tb := e.tb
		tb.open(e.list)
		tb.do(`await new Promise((r) => { const q = indexedDB.deleteDatabase("mise"); q.onsuccess = q.onerror = q.onblocked = r; }); indexedDB.open = () => { throw new Error("no") };`)
		e.st.through(func(w http.ResponseWriter, r *http.Request, mise http.Handler) {
			if r.Method == http.MethodPost {
				panic(http.ErrAbortHandler)
			}
			mise.ServeHTTP(w, r)
		})
		tb.add("3 plums")
		tb.want("the text is back", `document.getElementById("add-input").value === "3 plums"`)
	})

	// Finding 5.
	run("focus", func(t *testing.T, e env) {
		tb := e.tb
		for _, text := range []string{"apples", "bananas", "carrots"} {
			e.anna.post(e.list+"/entries", url.Values{"text": {text}}).expect(t, "add", http.StatusSeeOther)
		}
		tb.open(e.list)
		tb.kept(e.list)
		e.st.down()
		tb.add("dates")
		tb.want("queued", jsWaiting+`.includes("dates")`)

		still := func(what string) {
			t.Helper()
			tb.do("window.focused = document.activeElement")
			for range 3 {
				tb.retry()
				time.Sleep(200 * time.Millisecond)
			}
			tb.want(what, "document.activeElement === window.focused && document.activeElement !== document.body")
		}
		tb.do(`document.querySelector("[data-waiting-check]").focus()`)
		still("waiting add keeps the focus")
		tb.key("Enter", "\r")
		tb.want("checked, focus stays", `document.activeElement.matches('[data-waiting-check][aria-pressed="true"]')`)

		tb.do(row("Apples") + `.querySelector(".entry__main").focus()`)
		tb.key("Enter", "\r")
		tb.want("focus moves to the next entry", `!(`+row("Apples")+`) && document.activeElement.closest("[data-entry]")?.dataset.name === "Bananas"`)
		tb.do(`document.querySelector("[data-cart] li button").focus()`)
		still("chip keeps the focus")

		// A new list from the server.
		tb.do(row("Bananas") + `.querySelector(".entry__main").focus()`)
		e.st.up()
		tb.retry()
		tb.sent()
		e.ben.post(e.list+"/entries", url.Values{"text": {"eggs"}}).expect(t, "add", http.StatusSeeOther)
		tb.want("eggs", row("Eggs"))
		tb.want("focus after a patch", `document.activeElement.closest("[data-entry]")?.dataset.name === "Bananas"`)
	})

	// Finding 6.
	run("cheap refreshes", func(t *testing.T, e env) {
		tb := e.tb
		for i := range 30 {
			createRecipe(t, e.anna, soup(fmt.Sprintf("Soup %02d", i)))
		}
		tb.open("/recipes")
		tb.want("all kept", "("+jsKept+").length >= 66") // 60 of recipes, 5 others, the index
		time.Sleep(time.Second)

		// app is what the index says the release is, if not the real one.
		var mu sync.Mutex
		app, background, full, same := "", 0, 0, 0
		e.st.through(func(w http.ResponseWriter, r *http.Request, mise http.Handler) {
			mu.Lock()
			defer mu.Unlock()
			if r.Header.Get(backgroundHeader) != "" {
				background++
			}
			if r.URL.Path != "/offline/index" {
				mu.Unlock()
				defer mu.Lock()
				mise.ServeHTTP(w, r)
				return
			}
			rec := httptest.NewRecorder()
			if app != "" {
				r.Header.Del("If-None-Match")
			}
			mise.ServeHTTP(rec, r)
			if rec.Code == http.StatusNotModified {
				same++
			} else {
				full++
			}
			body := rec.Body.String()
			if app != "" {
				body = regexp.MustCompile(`"app":"[^"]*"`).ReplaceAllString(body, `"app":"`+app+`"`)
				rec.Header().Set("ETag", `"`+app+`"`)
				rec.Header().Del("Content-Length")
			}
			maps.Copy(w.Header(), rec.Header())
			w.WriteHeader(rec.Code)
			_, _ = w.Write([]byte(body))
		})
		visit := func() (bg, f, s int) {
			mu.Lock()
			background, full, same = 0, 0, 0
			mu.Unlock()
			tb.open("/recipes/search")
			time.Sleep(6 * time.Second)
			mu.Lock()
			defer mu.Unlock()
			return background, full, same
		}
		if bg, f, s := visit(); bg != 0 || f != 0 || s == 0 {
			t.Errorf("nothing changed: %d pages, %d whole indexes, %d unchanged ones", bg, f, s)
		}
		mu.Lock()
		app = "next"
		mu.Unlock()
		// Hiding the page before may have asked once more.
		if bg, _, _ := visit(); bg == 0 || bg > 40 {
			t.Errorf("after an update %d pages loaded at once", bg)
		}
	})

	// Finding 7.
	run("join by invite", func(t *testing.T, e env) {
		tb := e.tb
		addHousehold(t, e.st.db, "Parents", "paul")
		paul := newBrowser(t, e.st.URL)
		paul.post("/signin", url.Values{"username": {"paul"}, "password": {adminPassword}}).expect(t, "paul signs in", http.StatusSeeOther)
		paul.post("/settings/invites", url.Values{"role": {"member"}}).expect(t, "invite", http.StatusSeeOther)
		link := inviteLinkRe.FindStringSubmatch(paul.get("/settings/invite").body)[1]
		link = strings.TrimPrefix(link, e.st.URL)
		join := `document.querySelector('form[action^="/invite/"]').requestSubmit()`

		tb.open(e.list)
		e.st.through(func(w http.ResponseWriter, r *http.Request, mise http.Handler) {
			if r.Header.Get(opHeader) != "" {
				// Reachable, but in trouble.
				w.Header().Set(viewerHeader, r.Header.Get(viewerHeader))
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			mise.ServeHTTP(w, r)
		})
		tb.add("candles")
		tb.want("stored", "("+jsOps+").length === 1")
		tb.open(link)
		tb.do(join)
		tb.want("asks first", `document.querySelector("dialog[open] [data-leave]")`)
		tb.do(`document.querySelector('dialog[open] [data-leave="no"]').click()`)
		tb.want("stays", `!document.querySelector("dialog") && location.pathname.startsWith("/invite/") && (`+jsOps+`).length === 1`)
		// With the connection back it is sent, then the member joins.
		e.st.up()
		tb.do(join)
		tb.want("joined", `location.pathname === "/recipes"`)
		if !strings.Contains(e.ben.get(e.list).body, "Candles") {
			t.Error("the change is lost")
		}
	})

	// Finding 8.
	run("text like an asset", func(t *testing.T, e env) {
		f := soup("Slash")
		f.Set("step", `See /static/foo.js, src="/static/bar.js" and url(/static/baz.png)`)
		recipe := e.anna.recipePath(createRecipe(t, e.anna, f))
		e.tb.open("/recipes")
		e.tb.kept(recipe, recipe+"/cook")
	})

	// Finding 9.
	run("proxy errors", func(t *testing.T, e env) {
		tb := e.tb
		tb.open(e.list)
		tb.kept(e.list)
		for _, status := range []int{404, 500, 521, 530} {
			e.st.through(func(w http.ResponseWriter, _ *http.Request, _ http.Handler) { http.Error(w, "proxy says no", status) })
			tb.must(tb.c.send("Page.navigate", map[string]any{"url": e.st.URL + e.list}, tb.session, nil))
			tb.want(fmt.Sprint("saved copy on ", status), jsBar+`.startsWith("Offline") && document.getElementById("add-form")`)
		}
		// A proxy that wants the member to sign in, and mise's own errors.
		e.st.through(func(w http.ResponseWriter, _ *http.Request, _ http.Handler) {
			http.Error(w, "proxy sign-in", http.StatusUnauthorized)
		})
		tb.must(tb.c.send("Page.navigate", map[string]any{"url": e.st.URL + e.list}, tb.session, nil))
		tb.want("proxy's sign-in", `document.body.innerText.includes("proxy sign-in")`)
		e.st.up()
		tb.open("/recipes/no-such-recipe")
		tb.want("mise's own 404", `!document.querySelector("[data-offline-page]") && !`+jsBar)
	})

	// Finding 10.
	run("slow page after a write", func(t *testing.T, e env) {
		tb := e.tb
		id := createRecipe(t, e.anna, soup("Slow soup"))
		recipe := e.anna.recipePath(id)
		slow := func(w http.ResponseWriter, r *http.Request, mise http.Handler) {
			if r.URL.Path == recipe && r.Header.Get(backgroundHeader) == "" {
				time.Sleep(4 * time.Second)
			}
			mise.ServeHTTP(w, r)
		}
		tb.open(recipe)
		tb.kept(recipe)
		e.st.through(slow)
		tb.do(fmt.Sprintf(`window.old = true; const f = document.createElement("form"); f.method = "post"; f.action = "/recipes/%s/cooked"; document.body.append(f); HTMLFormElement.prototype.submit.call(f)`, id))
		tb.want("the toast", `!window.old && document.querySelector("#toast")?.innerText.trim() && !document.documentElement.dataset.savedWhy`)

		// Merely opening it still shows the copy.
		tb.must(tb.c.send("Page.navigate", map[string]any{"url": e.st.URL + recipe}, tb.session, nil))
		tb.want("copy while slow", `document.documentElement.dataset.savedWhy === "slow"`)
	})

	// The Content-Security-Policy must allow what a Datastar write answers
	// with, and the page it leads to is not a stale copy.
	run("redirect after a Datastar write", func(t *testing.T, e env) {
		tb := e.tb
		id := createRecipe(t, e.anna, soup("Gone soup"))
		tb.open(e.anna.recipePath(id))
		tb.do(fmt.Sprintf(`document.querySelector('a[href="/recipes/%s/menu"]').click()`, id))
		del := fmt.Sprintf(`document.querySelector('a[href="/recipes/%s/delete"]')`, id)
		tb.want("the menu", del)
		tb.do(del + ".click()")
		tb.want("the dialog", `document.querySelector("#recipe-delete[open]")`)
		e.st.through(func(w http.ResponseWriter, r *http.Request, mise http.Handler) {
			if r.URL.Path == "/recipes" && r.Header.Get(backgroundHeader) == "" {
				time.Sleep(4 * time.Second)
			}
			mise.ServeHTTP(w, r)
		})
		tb.do(`document.querySelector("#recipe-delete button[type=submit]").click()`)
		tb.want("the library", `location.pathname === "/recipes" && location.search.startsWith("?deleted=") && !document.documentElement.dataset.savedWhy && !document.querySelector("[data-offline-page]")`)
	})

	// The editor's script, without anything offline about it.
	run("group editor", func(t *testing.T, e env) {
		tb := e.tb
		tb.open("/recipes/new")
		tb.do(`document.querySelector("[data-group-add]").click()`)
		tb.do(`const i = document.activeElement; i.value = "Marinade"; i.dispatchEvent(new InputEvent("input", { bubbles: true }))`)
		tb.want("the button names the group", `document.querySelector('#ing-rows [data-row-move="remove"]').getAttribute("aria-label").includes("“Marinade”")`)
		tb.key("Enter", "\r")
		tb.want("on to the ingredients", `document.activeElement.id === "ing-new" && location.pathname === "/recipes/new"`)
	})

	// Finding 12.
	run("sign out while sending", func(t *testing.T, e env) {
		tb := e.tb
		tb.open(e.list)
		e.st.through(func(w http.ResponseWriter, r *http.Request, mise http.Handler) {
			if r.Header.Get(opHeader) != "" {
				time.Sleep(2 * time.Second)
			}
			mise.ServeHTTP(w, r)
		})
		tb.do(`const f = document.createElement("form"); f.method = "post"; f.setAttribute("action", "/signout"); document.body.append(f);
			const t = document.createElement("template"); t.id = "offline-leave"; t.innerHTML = '<dialog><button data-leave="yes"></button></dialog>'; if (!document.getElementById(t.id)) document.body.append(t);`)
		tb.add("milk")
		tb.want("queued", "("+jsOps+").length === 1")
		time.Sleep(200 * time.Millisecond)
		tb.do(`[...document.querySelectorAll('form[action="/signout"]')].at(-1).requestSubmit()`)
		time.Sleep(500 * time.Millisecond)
		if tb.is(`document.querySelector("dialog[open]")`, 0) {
			t.Error("warns about a change that is being sent")
		}
		tb.want("signed out", `location.pathname === "/signin"`)
		if !strings.Contains(e.ben.get(e.list).body, "Milk") {
			t.Error("the change is lost")
		}
	})

	// Finding 13.
	run("sign-out stops downloads", func(t *testing.T, e env) {
		tb := e.tb
		for i := range 20 {
			createRecipe(t, e.anna, soup(fmt.Sprintf("Soup %02d", i)))
		}
		e.st.through(func(w http.ResponseWriter, r *http.Request, mise http.Handler) {
			if r.Header.Get(backgroundHeader) != "" {
				time.Sleep(200 * time.Millisecond)
			}
			mise.ServeHTTP(w, r)
		})
		tb.open("/settings")
		tb.want("downloading", "("+jsKept+").length > 3")
		tb.do(`document.querySelector('form[action="/signout"]').requestSubmit()`)
		tb.want("signed out", `location.pathname === "/signin"`)
		time.Sleep(time.Second)
		before := e.st.count("GET /recipes/soup-")
		time.Sleep(2 * time.Second)
		if n := e.st.count("GET /recipes/soup-") - before; n > 0 {
			t.Errorf("%d recipes asked for after sign-out", n)
		}
		tb.want("no copies", "("+jsKept+").length === 0")
	})
}
