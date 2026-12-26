package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/raphi011/mise/internal/ai"
	"github.com/raphi011/mise/internal/discover"
	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/store/storetest"
	"github.com/raphi011/mise/internal/ui"
)

// addedPages adds pages of a site that is not on a loopback server to a
// fetcher.
type addedPages struct {
	discover.Fetcher
	pages map[string]string
}

func (f addedPages) Fetch(ctx context.Context, rawURL string, kind ai.Kind) (ai.Fetched, error) {
	body, ok := f.pages[rawURL]
	if !ok {
		return f.Fetcher.Fetch(ctx, rawURL, kind)
	}
	u, err := url.Parse(rawURL)
	return ai.Fetched{URL: u, ContentType: "text/html; charset=utf-8", Body: []byte(body), Header: http.Header{}}, err
}

// TestRecipeSites: admins turn the household's recipe sites on and off,
// remove them and add their own; the search asks only the sites on.
func TestRecipeSites(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		s, srv := startImportServer(t, db)
		ss := withSites(t, s)
		card := func(name string) string {
			return `<div><a href="/recipes/` + name + `"><img src="/1.jpg"><h2>Best ` + name + `</h2></a></div>`
		}
		s.discover = discover.New(addedPages{ss.fetcher, map[string]string{
			"https://cook.example/":               `<html lang="fr"><form action="/find"><input type="search" name="q"></form></html>`,
			"https://cook.example/find?q=pasta":   card("pasta"),
			"https://cook.example/find?q=poulet":  card("poulet"),
			"https://cook.example/find?q=tofu":    card("tofu"),
			"https://plain.example/":              `<html><body>Hello</body></html>`,
			"https://plain.example/s/pasta":       card("pasta"),
			"https://plain.example/s/chicken":     card("chicken"),
			"https://plain.example/s/kitchen%20x": card("x"),
		}}, ss.builtin, nil)
		anna, ben := household(t, srv)
		const path = ui.RecipeSitesPath

		// Admins only.
		ben.get(path).expect(t, "member page", http.StatusForbidden)
		for _, p := range []string{path, path + "/add", path + "/remove"} {
			ben.post(p, url.Values{"site": {"kochbar.test"}}).expect(t, "member post "+p, http.StatusForbidden)
		}
		if body := ben.get("/settings").body; strings.Contains(body, path) {
			t.Error("member sees the recipe sites")
		}

		// By default the sites in the household's language (English) are on.
		if body := anna.get("/settings").body; !strings.Contains(body, `href="`+path+`"`) || !strings.Contains(body, "Recipe sites searched: 1") {
			t.Errorf("settings overview:\n%.6000s", body)
		}
		body := anna.get(path).expect(t, "page", http.StatusOK).body
		for _, want := range []string{
			`German <span class="lang-badge" aria-hidden="true">DE</span>`, `English <span class="lang-badge" aria-hidden="true">EN</span>`,
			`name="sites" value="ichkoche.at">`, `name="sites" value="kochbar.test" checked>`,
			`form="site-remove" name="site" value="ichkoche.at" aria-label="Remove ichkoche.at"`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("page lacks %q", want)
			}
		}
		if !inOrder(body, "German", "ichkoche.at", "English", "kochbar.test") || strings.Contains(body, "Added by you") || strings.Contains(body, "Submits the form") {
			t.Error("sites not grouped by language")
		}
		if t.Failed() {
			t.Fatalf("page:\n%.8000s", body)
		}

		// The search asks only the sites that are on; a filter for a site
		// that is off searches the others.
		for _, q := range []string{"tofu", "tofu&site=ichkoche.at"} {
			body = anna.get("/recipes/search?q=" + q).body
			if !strings.Contains(body, "Tofu curry") || strings.Contains(body, "Crispy tofu") || strings.Contains(body, "chip--on") {
				t.Errorf("search %s:\n%.6000s", q, body)
			}
		}
		if ss.ichHits.Load() != 0 {
			t.Errorf("searched a site that is off %d times", ss.ichHits.Load())
		}

		// Sites that cannot be added say why and keep what was entered.
		for _, tc := range []struct{ site, search, want string }{
			{"not a site", "", "Enter a website address"},
			{"http://127.0.0.1/", "", "Enter a website address"},
			{"https://www.kochbar.test/x", "", "already on the list"},
			{"plain.example", "", "couldn’t find a search on this site"},
			{"plain.example", "https://other.example/?q={query}", "with {query} in place of the search term"},
		} {
			res := anna.post(path+"/add", url.Values{"site": {tc.site}, "search_url": {tc.search}}).expect(t, "add "+tc.site, http.StatusUnprocessableEntity)
			if !strings.Contains(res.body, tc.want) || !strings.Contains(res.body, `value="`+tc.site+`"`) {
				t.Errorf("add %s lacks %q:\n%.6000s", tc.site, tc.want, res.body)
			}
		}

		// A site is added from any address on it, and searched at once.
		anna.post(path+"/add", url.Values{"site": {"https://www.cook.example/about/"}}).expect(t, "add", http.StatusSeeOther, path+"?done=added")
		body = anna.get(path + "?done=added").body
		if !inOrder(body, "Site added.", "Added by you", `cook.example <abbr class="lang-badge" title="French">FR</abbr>`, `value="cook.example" checked>`, "German") {
			t.Errorf("page with an added site:\n%.8000s", body)
		}
		body = anna.get("/recipes/search?q=tofu").body
		if !inOrder(body, "Tofu curry", "Best tofu") || !strings.Contains(body, `site=cook.example`) || !strings.Contains(body, ">FR</") {
			t.Errorf("search with an added site:\n%.8000s", body)
		}
		// Its pages can be previewed; this one is not really there.
		anna.get(ui.DiscoverPreviewHref("https://cook.example/recipes/tofu", ui.WebSearch{})).expect(t, "preview", http.StatusOK)
		// A search address given by hand works for a site without a form.
		anna.post(path+"/add", url.Values{"site": {"plain.example"}, "search_url": {"https://plain.example/s/{query}"}}).
			expect(t, "add with search address", http.StatusSeeOther, path+"?done=added")

		// Removed sites are no longer searched or previewed.
		for _, name := range []string{"cook.example", "plain.example", "kochbar.test"} {
			anna.post(path+"/remove", url.Values{"site": {name}}).expect(t, "remove "+name, http.StatusSeeOther, path+"?done=removed")
		}
		anna.post(path+"/remove", url.Values{"site": {"cook.example"}}).expect(t, "remove twice", http.StatusNotFound)
		anna.get(ui.DiscoverPreviewHref("https://cook.example/recipes/tofu", ui.WebSearch{})).expect(t, "preview of a removed site", http.StatusNotFound)

		// With no site on the search says so; admins get a link to the list.
		before := ss.searches()
		if body := anna.get("/recipes/search?q=tofu").body; !strings.Contains(body, "No recipe sites are turned on") || !strings.Contains(body, `href="`+path+`"`) {
			t.Errorf("no sites, admin:\n%.6000s", body)
		}
		if body := ben.get("/recipes/search?q=tofu").body; !strings.Contains(body, "No recipe sites are turned on") || strings.Contains(body, path) {
			t.Errorf("no sites, member:\n%.6000s", body)
		}
		live := ben.openLive("page=search-web&datastar=" + url.QueryEscape(`{"wq":"tofu","site":"","wpages":1}`))
		if first := live.next("no sites", 5*time.Second, `id="search-web"`); strings.Contains(first, "web-hit--skeleton") {
			t.Errorf("no sites on the stream:\n%.3000s", first)
		}
		if ss.searches() != before {
			t.Errorf("searched with every site off: %d", ss.searches()-before)
		}

		// An emptied list stays empty, and offers the built-in sites back.
		anna.post(path+"/remove", url.Values{"site": {"ichkoche.at"}}).expect(t, "remove the last", http.StatusSeeOther)
		body = anna.get(path).body
		if !strings.Contains(body, "The recipe search only looks in your own recipes") || strings.Contains(body, `name="sites"`) ||
			!inOrder(body, "Removed", `aria-label="Add back ichkoche.at"`, `aria-label="Add back kochbar.test"`) {
			t.Errorf("empty list:\n%.8000s", body)
		}
		anna.post(path+"/add", url.Values{"site": {"kochbar.test"}}).expect(t, "add back", http.StatusSeeOther)
		if body := anna.get("/recipes/search?q=tofu").body; !strings.Contains(body, "Tofu curry") {
			t.Errorf("search after adding back:\n%.6000s", body)
		}
	})
}

// TestRecipeSitesSave: saving changes the sites the page showed, and keeps
// every one of them against a later change of the household's language.
func TestRecipeSitesSave(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		s, srv := startImportServer(t, db)
		withSites(t, s)
		anna, _ := household(t, srv)
		const path = ui.RecipeSitesPath
		shown := func(name string, on bool) bool {
			mark := `name="sites" value="` + name + `"`
			if on {
				mark += " checked"
			}
			return strings.Contains(anna.get(path).body, mark+">")
		}

		if body := anna.get(path).body; strings.Count(body, `type="hidden" name="listed"`) != 2 || !strings.Contains(body, `name="listed" value="ichkoche.at"`) {
			t.Errorf("page does not say which sites it lists:\n%.6000s", body)
		}
		// A page opened when kochbar.test (on) was not on the list yet.
		anna.post(path, url.Values{"listed": {"ichkoche.at"}, "sites": {"ichkoche.at"}}).expect(t, "stale save", http.StatusSeeOther)
		if !shown("ichkoche.at", true) || !shown("kochbar.test", true) {
			t.Error("stale save turned off a site it did not show")
		}
		// Choices equal to the defaults are choices too.
		anna.post(path, url.Values{"listed": {"ichkoche.at", "kochbar.test"}, "sites": {"kochbar.test"}}).expect(t, "save", http.StatusSeeOther)
		anna.post("/settings/household", url.Values{"household": {"Home"}, "timezone": {"Europe/Vienna"}, "week_start": {"mon"}, "language": {"de"}}).
			expect(t, "language", http.StatusSeeOther)
		if !shown("ichkoche.at", false) || !shown("kochbar.test", true) {
			t.Error("language change rewrote saved choices")
		}
	})
}

// TestWebSearchManyHits: more hits than a query takes bind variables.
func TestWebSearchManyHits(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		s, srv := startImportServer(t, db)
		anna, _ := household(t, srv)
		sites := make([]discover.Site, 30)
		pages := map[string]string{}
		for i := range sites {
			base := &url.URL{Scheme: "https", Host: fmt.Sprintf("s%d.example", i)}
			st := listSite{base.Host, base}
			sites[i] = st
			for p := range discover.MaxPages {
				var b strings.Builder
				for h := range 60 {
					fmt.Fprintf(&b, `<a class="hit" href="/r/p%d-%d">Dish</a>`, p, h)
				}
				addr, _ := st.SearchURL("tofu", p+1)
				pages[addr] = b.String() + `<a rel="next" href="?">next</a>`
			}
		}
		s.discover = discover.New(addedPages{s.fetcher, pages}, sites, nil)
		if res := anna.get("/recipes/search?q=tofu&wp=50"); res.status != http.StatusOK {
			t.Errorf("status %d", res.status)
		}
	})
}
