package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/store/storetest"
)

func bechamel() url.Values {
	return url.Values{"name": {"Béchamel Sauce"}, "servings": {"4"}, "step": {"Melt the butter."}, "step_timer": {""},
		"ing_key": {"r0"}, "ing_amount": {"50 g"}, "ing_name": {"Butter"}}
}

func lasagne(links ...string) url.Values {
	return url.Values{"name": {"Lasagne"}, "servings": {"4"}, "link": links,
		"step":       {"Heat the oven to 180°C.", "Layer the sheets with béchamel.", "Top with the Béchamelsoße."},
		"step_timer": {"", "", ""},
		"ing_key":    {"r0"}, "ing_amount": {"12"}, "ing_name": {"Lasagne sheets"}}
}

// TestStepRecipeLinks: a step that names a linked recipe links to it on the
// recipe page and in cook mode, by its short name too, follows renames and removed links live, and
// on a public page only while the linked recipe is public too.
func TestStepRecipeLinks(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		_, srv := startTimedServer(t, db)
		anna, ben := household(t, srv)
		sauce := createRecipe(t, anna, bechamel())
		id := createRecipe(t, anna, lasagne(sauce))
		const link = `class="recipe-link" href="/recipes/bechamel-sauce" data-recipe-link="`

		page := anna.open("/recipes/"+id).expect(t, "recipe", http.StatusOK)
		if n := strings.Count(page.body, link+sauce+`"`); n != 1 {
			t.Errorf("recipe page links the sauce %d times, want once:\n%.6000s", n, page.body)
		}
		if !strings.Contains(page.body, `<span class="recipe-link__name">béchamel</span>`) || !strings.Contains(page.body, ">Recipe: </span>") {
			t.Error("the link does not carry the step's words and what it is")
		}
		if !strings.Contains(page.body, "</a>.") || strings.Contains(page.body, "</a> .") {
			t.Error("the full stop is set apart from the link before it")
		}
		cook := anna.open("/recipes/"+id+"/cook").expect(t, "cook mode", http.StatusOK)
		if n := strings.Count(cook.body, `class="recipe-link recipe-link--cook" href="/recipes/bechamel-sauce"`); n != 2 {
			t.Errorf("cook mode links the sauce in %d steps, want 2", n)
		}

		// The public page: no trace of the link until the sauce is public.
		anna.post("/recipes/"+id+"/share", nil).expect(t, "share", http.StatusSeeOther)
		public := publicLink(t, anna.get("/recipes/"+id+"/menu").body)
		visitor := newBrowser(t, srv.URL)
		if body := visitor.get(public).expect(t, "public page", http.StatusOK).body; strings.Contains(body, "recipe-link") || strings.Contains(body, "bechamel-sauce") {
			t.Error("public page shows that a private recipe is linked")
		}
		anna.post("/recipes/"+sauce+"/share", nil).expect(t, "share sauce", http.StatusSeeOther)
		publicSauce := publicLink(t, anna.get("/recipes/"+sauce+"/menu").body)
		body := visitor.get(public).expect(t, "public page", http.StatusOK).body
		if !strings.Contains(body, `class="recipe-link" href="`+publicSauce+`">`) || strings.Contains(body, sauce) || strings.Contains(body, `href="/recipes`) {
			t.Errorf("public page does not lead to the public sauce alone:\n%.6000s", body)
		}
		visitor.get(publicSauce).expect(t, "public sauce", http.StatusOK)
		anna.post("/recipes/"+sauce+"/share/revoke", nil).expect(t, "revoke", http.StatusSeeOther)
		if body := visitor.get(public).body; strings.Contains(body, "recipe-link") {
			t.Error("public page links a recipe that is private again")
		}

		// Ben's open page follows a rename, the bin and the link's removal.
		live := ben.openLive("page=recipe&id=" + id + "&datastar=" + url.QueryEscape(`{"servings":4}`))
		live.next("initial", liveDeadline, link)
		renamed := bechamel()
		renamed.Set("name", "White sauce")
		renamed["link"] = []string{id}
		anna.post("/recipes/"+sauce+"/edit", renamed).expect(t, "rename", http.StatusSeeOther)
		if got := live.next("renamed", liveDeadline, "White sauce"); strings.Contains(got, `class="recipe-link"`) {
			t.Error("a renamed recipe is still linked by its old name")
		}
		back := bechamel()
		back["link"] = []string{id}
		anna.post("/recipes/"+sauce+"/edit", back).expect(t, "rename back", http.StatusSeeOther)
		live.next("renamed back", liveDeadline, link)
		anna.post("/recipes/"+sauce+"/delete", nil).expect(t, "delete", http.StatusSeeOther)
		if got := live.next("deleted", liveDeadline, `id="recipe-live"`); strings.Contains(got, `class="recipe-link"`) {
			t.Error("a deleted recipe is still linked")
		}
		anna.post("/recipes/"+sauce+"/restore", nil).expect(t, "restore", http.StatusSeeOther)
		live.next("restored", liveDeadline, link)
		anna.post("/recipes/"+id+"/edit", lasagne()).expect(t, "unlink", http.StatusSeeOther)
		if got := live.next("unlinked", liveDeadline, `id="recipe-live"`); strings.Contains(got, `class="recipe-link"`) {
			t.Error("a recipe is still linked after its link was removed")
		}
	})
}

// TestBrowserCookBack: a recipe opened from a step in cook mode leads back to
// that step, also after its own cook mode, and only until cook mode is open
// again.
func TestBrowserCookBack(t *testing.T) {
	c := startChrome(t)
	st := newSite(t)
	anna, _ := household(t, st.Server)
	d := c.device(t, st)
	d.signIn("anna", adminPassword)
	sauce := createRecipe(t, anna, bechamel())
	id := createRecipe(t, anna, lasagne(sauce))
	tb := d.tab()
	const back = `document.querySelector("[data-cook-back]:not([hidden])")`

	tb.open(anna.recipePath(sauce))
	tb.want("no way back without cook mode", "!"+back)
	tb.open(anna.recipePath(id) + "/cook?servings=6")
	tb.do(`document.querySelector(".cook__step:not(.cook__step--off) .cook__next").click()`)
	tb.do(`document.querySelector(".cook__step:not(.cook__step--off) .recipe-link").click()`)
	tb.want("the sauce, with a way back", back+`?.textContent.includes("Back to cooking: Lasagne")`)
	tb.open(anna.recipePath(sauce) + "/cook")
	tb.do(`document.querySelector(".cook__exit").click()`)
	tb.want("a way back after the sauce's cook mode", back)
	tb.do(back + ".click()")
	tb.want("the step that was left", `location.pathname.endsWith("/lasagne/cook") && new URLSearchParams(location.search).get("servings") === "6" &&
		document.querySelector("[data-cook-step='1']:not(.cook__step--off)")`)
	tb.open(anna.recipePath(sauce))
	tb.want("no way back once there", "!"+back)

	// A timer goes on, and rings, on the recipe and in its own cook mode.
	form := lasagne(sauce)
	form["step_timer"] = []string{"", "1", ""}
	anna.post("/recipes/"+id+"/edit", form).expect(t, "timer", http.StatusSeeOther)
	key := `"mise.cook.` + id + `"`
	leave := func() {
		tb.open(anna.recipePath(id) + "/cook?step=2")
		tb.do(`document.querySelector("[data-cook-step='1'] [data-timer-toggle]").click()`)
		tb.do(`document.querySelector("[data-cook-step='1'] .recipe-link").click()`)
		tb.want("the time left", back+`?.querySelector("[data-cook-back-time]:not([hidden])")?.textContent.startsWith("0:")`)
	}
	leave()
	tb.open(anna.recipePath(sauce) + "/cook")
	tb.do(`window.rang = 0; const start = OscillatorNode.prototype.start; OscillatorNode.prototype.start = function (...a) { window.rang++; return start.apply(this, a) }`)
	tb.do(`sessionStorage.setItem(` + key + `, JSON.stringify({ 1: { end: Date.now() + 300 } }))`)
	tb.want("the alarm", `window.rang === 3 && `+back+`.textContent.includes("Timer done") &&
		document.querySelector("[data-cook-back-announce]").textContent === "Lasagne, step 2: timer done"`)
	tb.do(back + ".click()")
	tb.want("the timer that is over", `document.querySelector("[data-cook-step='1'] .cook-timer--done")`)

	// The way back ends with the cooking, the recipe, time and the member.
	tb.do(`sessionStorage.removeItem(` + key + `)`)
	leave()
	tb.do(`const b = JSON.parse(sessionStorage.getItem("mise.cookBack")); for (const k in b) b[k].at -= 7 * 60 * 60 * 1000; sessionStorage.setItem("mise.cookBack", JSON.stringify(b))`)
	tb.open(anna.recipePath(sauce))
	tb.want("nothing after some hours", "!"+back+` && !sessionStorage.getItem("mise.cookBack")`)
	tb.do(`sessionStorage.removeItem(` + key + `)`)
	leave()
	tb.do(`const b = JSON.parse(sessionStorage.getItem("mise.cookBack")); for (const k in b) b[k].viewer = "someone"; sessionStorage.setItem("mise.cookBack", JSON.stringify(b))`)
	tb.open(anna.recipePath(sauce))
	tb.want("nothing for someone else", "!"+back)
	tb.do(`sessionStorage.removeItem(` + key + `)`)
	leave()
	anna.post("/recipes/"+id+"/delete", nil).expect(t, "delete", http.StatusSeeOther)
	tb.open(anna.recipePath(sauce))
	tb.want("nothing for a deleted recipe", "!"+back+` && !sessionStorage.getItem("mise.cookBack")`)
	anna.post("/recipes/"+id+"/restore", nil).expect(t, "restore", http.StatusSeeOther)
	tb.do(`sessionStorage.removeItem(` + key + `)`)
	leave()
	tb.open("/settings/account")
	tb.do(`document.querySelector("form[action='/signout']").requestSubmit()`)
	tb.want("signed out with nothing left", `location.pathname === "/signin" && !Object.keys(sessionStorage).some((k) => k.startsWith("mise.cook"))`)
}

// TestBrowserCookBackChain: timers ring, and the way back stays, any number
// of linked recipes away from the one being cooked.
func TestBrowserCookBackChain(t *testing.T) {
	c := startChrome(t)
	st := newSite(t)
	anna, _ := household(t, st.Server)
	d := c.device(t, st)
	d.signIn("anna", adminPassword)
	roux := createRecipe(t, anna, url.Values{"name": {"Brown roux"}, "servings": {"4"}, "step": {"Brown the flour."}, "step_timer": {""}})
	form := bechamel()
	form["link"], form["step"] = []string{roux}, []string{"Whisk the milk into the brown roux."}
	sauce := createRecipe(t, anna, form)
	form = lasagne(sauce)
	form["step_timer"] = []string{"", "1", ""}
	id := createRecipe(t, anna, form)
	tb := d.tab()
	const back = `document.querySelector("[data-cook-back]:not([hidden])")`
	key := `"mise.cook.` + id + `"`
	follow := func(to string) {
		tb.do(`document.querySelector(".recipe-link").click()`)
		tb.want("the linked recipe", `location.pathname === "`+anna.recipePath(to)+`"`)
		tb.want("a way back", back)
	}
	start := func() {
		tb.open(anna.recipePath(id) + "/cook?step=2")
		tb.do(`sessionStorage.removeItem(` + key + `)`)
		tb.want("no timer", `!document.querySelector("[data-cook-step='1'] .cook-timer--running, [data-cook-step='1'] .cook-timer--done")`)
		tb.do(`document.querySelector("[data-cook-step='1'] [data-timer-toggle]").click()`)
		follow(sauce)
	}
	rings := func() {
		t.Helper()
		tb.do(`window.rang = 0; const start = OscillatorNode.prototype.start; OscillatorNode.prototype.start = function (...a) { window.rang++; return start.apply(this, a) }`)
		tb.do(`sessionStorage.setItem(` + key + `, JSON.stringify({ 1: { end: Date.now() + 300 } }))`)
		tb.want("the alarm", `window.rang === 3 && `+back+`.textContent.includes("Timer done") &&
			document.querySelector("[data-cook-back-announce]").textContent === "Lasagne, step 2: timer done"`)
	}

	// Over the sauce's page: straight back to the lasagne.
	start()
	follow(roux)
	tb.want("the lasagne's time", back+`?.textContent.includes("Back to cooking: Lasagne") && !`+back+`.querySelector("[data-cook-back-time]").hidden`)
	rings()
	tb.do(back + ".click()")
	tb.want("the lasagne", `location.pathname.endsWith("/lasagne/cook") && location.search.includes("step=2")`)

	// Through the sauce's cook mode: back there, and from there on.
	start()
	tb.open(anna.recipePath(sauce) + "/cook")
	follow(roux)
	tb.want("the sauce, with the lasagne's time", back+`?.querySelector("[data-cook-back-name]").textContent === "Back to cooking: Béchamel Sauce · Lasagne" &&
		`+back+`.querySelector("[data-cook-back-time]").textContent.startsWith("0:")`)
	rings()
	tb.do(back + ".click()")
	tb.want("the sauce's cook mode", `location.pathname.endsWith("/bechamel-sauce/cook") && `+back+`?.textContent.includes("Back to cooking: Lasagne")`)
	tb.do(back + ".click()")
	tb.want("the lasagne again", `location.pathname.endsWith("/lasagne/cook") && document.querySelector("[data-cook-step='1'] .cook-timer--done")`)

	// Without the recipe in between, the way back skips it.
	start()
	tb.open(anna.recipePath(sauce) + "/cook")
	follow(roux)
	anna.post("/recipes/"+sauce+"/delete", nil).expect(t, "delete", http.StatusSeeOther)
	tb.open(anna.recipePath(roux))
	tb.want("the way back past a deleted recipe", back+`?.querySelector("[data-cook-back-name]").textContent === "Back to cooking: Lasagne"`)

	// The same timer in a duplicated tab does not sound a second time.
	tb.do(`document.dispatchEvent(new Event("pointerdown")); const end = Date.now() - 1; const k = ` + key + `;
		localStorage.setItem("mise.cookRang", JSON.stringify([[k.slice("mise.cook.".length), 1, end].join(":")]));
		window.rang = 0; const start = OscillatorNode.prototype.start; OscillatorNode.prototype.start = function (...a) { window.rang++; return start.apply(this, a) };
		sessionStorage.setItem(k, JSON.stringify({ 1: { end } }))`)
	tb.want("the timer done", back+`.textContent.includes("Timer done")`)
	tb.want("no second sound", `window.rang === 0`)
}
