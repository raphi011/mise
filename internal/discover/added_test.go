package discover_test

import (
	"errors"
	"maps"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/raphi011/mise/internal/discover"
	"github.com/raphi011/mise/internal/i18n"
	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/store/storetest"
)

// wpSearch is the address blog.example's posts are searched at.
func wpSearch(q string) string {
	return "https://blog.example/wp-json/wp/v2/posts?" + url.Values{"search": {q}, "per_page": {"20"},
		"_embed": {"wp:featuredmedia"}, "_fields": {"link,title,excerpt,_links,_embedded"}}.Encode()
}

// blog is a WordPress blog at blog.example, with photos of its own and on
// a CDN.
func blog() *fakeFetcher {
	return &fakeFetcher{pages: map[string]string{
		"https://blog.example/": `<html lang="de-AT"><head><link rel="https://api.w.org/" href="https://blog.example/wp-json/"></head></html>`,
		wpSearch("pasta"): `[{"link":"https://blog.example/pasta-bake/","title":{"rendered":"Pasta bake"},
			"_embedded":{"wp:featuredmedia":[{"source_url":"https://cdn.example/bake.jpg"}]}}]`,
		wpSearch("kuchen"): `[]`,
		// No trailing slash: added blogs may use any form of address.
		wpSearch("tofu"): `[{"link":"https://blog.example/2026/10/tofu","title":{"rendered":"Tofu"},
			"_embedded":{"wp:featuredmedia":[{"source_url":"https://blog.example/tofu.jpg"}]}},
			{"link":"https://blog.example/category/tofu/","title":{"rendered":"All tofu"}}]`,
	}}
}

// resultPage is a result page as many sites have them: a menu, a list page
// and an article among the results, a card with a label for a heading, and
// recipes named by term.
func resultPage(term string) string {
	return `<html><body><header><nav><a href="/recipes/menu-` + term + `"><img src="/m.jpg">Menu</a></nav></header><main>
		<div class="card"><a href="/recipes/` + term + `-lasagne?sid=1#top"><img data-src="https://img.example.net/1.jpg" alt="A plate of food"></a>
			<h3>Popular today</h3><a href="/recipes/` + term + `-lasagne">` + strings.ToUpper(term[:1]) + term[1:] + ` lasagne</a></div>
		<div class="card"><a href="/recipes/` + term + `-soup"><img src="/2.jpg"><h3>Soup</h3></a></div>
		<div class="card"><a href="/` + term + `-recipes"><img src="/3.jpg"><h3>All of them</h3></a></div>
		<div class="card"><a href="/stories/about-` + term + `"><img src="/4.jpg"><h3>A story</h3></a></div>
		<div class="card"><a href="https://elsewhere.example/recipes/ad"><img src="/5.jpg"><h3>Ad</h3></a></div>
		</main></body></html>`
}

// fieldError is err's message for field, or empty.
func fieldError(err error, field string) i18n.Key {
	var fe discover.FieldErrors
	if !errors.As(err, &fe) {
		return ""
	}
	return fe.Fields()[field]
}

// TestAddWordPress adds a blog by its address, finding its REST API, and
// searches it.
func TestAddWordPress(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		sc := db.ScopeFor(storetest.NewHousehold(t, db, "home").ID)
		s := discover.New(blog(), []discover.Site{discover.Ichkoche()}, nil)

		name, err := s.Add(ctx, sc, " HTTPS://www.Blog.example/rezepte/?x=1 ", "")
		if err != nil || name != "blog.example" {
			t.Fatalf("add: %q, %v", name, err)
		}
		l, err := s.List(ctx, sc)
		if err != nil || len(l.Sites) != 2 {
			t.Fatalf("list %+v, %v", l, err)
		}
		st := l.Sites[1]
		if !st.Added || !st.Enabled || l.Sites[0].Added || st.Site.Name() != "blog.example" || st.Site.Language().String() != "de" {
			t.Errorf("added site %+v", st)
		}
		res := s.Search(ctx, "tofu", l.Enabled(), 1)
		if want := []discover.Hit{{Site: "blog.example", URL: "https://blog.example/2026/10/tofu", Title: "Tofu", Photo: "https://blog.example/tofu.jpg"}}; !slices.Equal(res.Hits, want) || res.Err != nil {
			t.Errorf("hits %+v, %v", res.Hits, res.Err)
		}
		// Photos come from the site and the hosts its results used.
		for u, want := range map[string]bool{"https://cdn.example/x.jpg": true, "https://img.blog.example/x.jpg": true, "https://evil.example/x.jpg": false, "https://notblog.example/x.jpg": false, "https://cdn.example:8080/x.jpg": false} {
			if l.IsPhoto(u) != want {
				t.Errorf("photo %s: %v", u, !want)
			}
		}

		// The same site in another spelling is a duplicate.
		for _, again := range []string{"blog.example", "www.blog.example/", "http://BLOG.example."} {
			if _, err := s.Add(ctx, sc, again, ""); fieldError(err, "site") != "sites.error.duplicate" {
				t.Errorf("add %s again: %v", again, err)
			}
		}

		// It can be turned off and removed for good.
		if err := s.SaveEnabled(ctx, sc, []string{"blog.example", "ichkoche.at"}, nil); err != nil {
			t.Fatal(err)
		}
		if got, _ := enabled(ctx, s, sc); got != nil {
			t.Errorf("turned off: %q", got)
		}
		if err := s.Remove(ctx, sc, "blog.example"); err != nil {
			t.Fatal(err)
		}
		if l, _ := s.List(ctx, sc); len(l.Sites) != 1 || l.Removed != nil {
			t.Errorf("after removing: %+v", l)
		}
		if err := s.Remove(ctx, sc, "blog.example"); !errors.Is(err, discover.ErrNotListed) {
			t.Errorf("removed twice: %v", err)
		}
	})
}

// TestRemoveBuiltin: a removed built-in site stays off, whatever is saved
// after, until it is added again; an emptied list stays empty.
func TestRemoveBuiltin(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		sc := db.ScopeFor(storetest.NewHousehold(t, db, "home").ID)
		f := &fakeFetcher{}
		s := discover.New(f, discover.Sites(), nil)
		var all []string
		for _, st := range discover.Sites() {
			all = append(all, st.Name())
			if err := s.Remove(ctx, sc, st.Name()); err != nil {
				t.Fatal(err)
			}
		}
		// A page opened before still offers the sites.
		if err := s.SaveEnabled(ctx, sc, all, all); err != nil {
			t.Fatal(err)
		}
		// Another instance, as after a restart.
		l, err := discover.New(f, discover.Sites(), nil).List(ctx, sc)
		if err != nil || l.Sites != nil || !slices.Equal(l.Removed, all) {
			t.Fatalf("emptied list: %+v, %v", l, err)
		}
		if _, _, ok := l.RecipeURL("https://www.ichkoche.at/semmelknoedel-rezept-101"); ok {
			t.Error("recipe of a removed site")
		}

		// Any address on a built-in site brings it back, turned on, with its
		// own reader: nothing is fetched.
		for raw, name := range map[string]string{"https://www.chefkoch.de/rs/s0/x/Rezepte.html": "chefkoch.de", "ricette.giallozafferano.it": "giallozafferano.it"} {
			if got, err := s.Add(ctx, sc, raw, ""); err != nil || got != name {
				t.Errorf("add %s: %q, %v", raw, got, err)
			}
			if _, err := s.Add(ctx, sc, name, ""); fieldError(err, "site") != "sites.error.duplicate" {
				t.Errorf("add %s again: %v", name, err)
			}
		}
		if got, _ := enabled(ctx, s, sc); !slices.Equal(got, []string{"chefkoch.de", "giallozafferano.it"}) || len(f.took()) != 0 {
			t.Errorf("restored %q, fetched %q", got, f.took())
		}
	})
}

// TestAddPage adds sites searched through their result page: found in the
// home page's JSON-LD or form, or given by the admin.
func TestAddPage(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		pages := map[string]string{
			// Only the www. host answers; the menu's own form comes first.
			"https://www.cook.example/": `<html lang="en"><body><form method="post" action="/login"><input name="q"></form>
				<form action="/find"><input type="hidden" name="type" value="recipe"><input type="text" name="q"></form></body></html>`,
			"https://ld.example/": `<html><head><script type="application/ld+json">{"@graph":[{"@type":"WebSite","potentialAction":
				{"@type":"SearchAction","target":{"@type":"EntryPoint","urlTemplate":"https://ld.example/s/{search_term_string}/"}}}]}</script></head></html>`,
			"https://xn--kstlich-90a.example/": `<html lang="de"></html>`,
		}
		for _, w := range []string{"pasta", "chicken", "kuchen", "red onion"} {
			q := url.QueryEscape(w)
			term := strings.ReplaceAll(w, " ", "-")
			pages["https://www.cook.example/find?q="+q+"&type=recipe"] = resultPage(term)
			pages["https://ld.example/s/"+url.PathEscape(w)+"/"] = resultPage(term)
			pages["https://suche.xn--kstlich-90a.example/?q="+q] = resultPage(term)
		}
		f := &fakeFetcher{pages: pages}
		sc := db.ScopeFor(storetest.NewHousehold(t, db, "home").ID)
		s := discover.New(f, nil, nil)
		for _, tc := range []struct{ site, search, name, origin string }{
			{"cook.example", "", "cook.example", "https://www.cook.example"},
			{"ld.example", "", "ld.example", "https://ld.example"},
			{"köstlich.example", "https://suche.köstlich.example/?q=%s#results", "köstlich.example", "https://suche.xn--kstlich-90a.example"},
		} {
			name, err := s.Add(ctx, sc, tc.site, tc.search)
			if err != nil || name != tc.name {
				t.Errorf("add %s: %q, %v", tc.site, name, err)
				continue
			}
			l, err := s.List(ctx, sc)
			if err != nil {
				t.Fatal(err)
			}
			res := s.Search(ctx, "red onion", []discover.Site{l.Sites[len(l.Sites)-1].Site}, 2)
			want := []discover.Hit{
				{Site: tc.name, URL: tc.origin + "/recipes/red-onion-lasagne", Title: "Red-onion lasagne", Photo: "https://img.example.net/1.jpg"},
				{Site: tc.name, URL: tc.origin + "/recipes/red-onion-soup", Title: "Soup", Photo: tc.origin + "/2.jpg"},
			}
			if !slices.Equal(res.Hits, want) || res.More || res.Err != nil {
				t.Errorf("%s:\n got %+v, %v\nwant %+v", tc.name, res.Hits, res.Err, want)
			}
		}
	})
}

// TestAddErrors: sites that cannot be added say why, and are not.
func TestAddErrors(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		same := resultPage("pasta")
		f := &fakeFetcher{pages: map[string]string{
			"https://plain.example/":                `<html><body>Hello</body></html>`,
			"https://script.example/":               `<form><input type="search" name="q"></form>`,
			"https://script.example/?q=pasta":       `<div id="app"></div>`,
			"https://script.example/?q=chicken":     `<div id="app"></div>`,
			"https://static.example/":               `<form><input type="search" name="q"></form>`,
			"https://static.example/?q=pasta":       same,
			"https://static.example/?q=chicken":     same,
			"https://broken.example/":               `<form action="/find"><input type="search" name="q"></form>`,
			"https://external.example/":             `<form action="https://google.example/"><input type="search" name="q"></form>`,
			"https://listed.example/find?q=pasta":   `<script type="application/ld+json">{"@type":"ItemList","itemListElement":[{"url":"/recipes/x","name":"X"}]}</script>`,
			"https://listed.example/find?q=chicken": `<script type="application/ld+json">{"@type":"ItemList","itemListElement":[{"url":"/recipes/y","name":"X"}]}</script>`,
		}}
		sc := db.ScopeFor(storetest.NewHousehold(t, db, "home").ID)
		s := discover.New(f, discover.Sites(), nil)
		for _, tc := range []struct {
			site, search, field string
			want                i18n.Key
		}{
			{"plain.example", "", "search_url", "sites.error.noSearch"},
			{"external.example", "", "search_url", "sites.error.noSearch"},
			{"script.example", "", "search_url", "sites.error.noResults"},
			// The same page for every search is not a search.
			{"static.example", "", "search_url", "sites.error.noResults"},
			{"broken.example", "", "search_url", "sites.error.searchFailed"},
			{"gone.example", "", "site", "sites.error.unreachable"},
			{"gone.example", "https://gone.example/?q={query}", "search_url", "sites.error.searchFailed"},
			// A listed result that is not linked is no hit, nor a crash.
			{"listed.example", "https://listed.example/find?q={query}", "search_url", "sites.error.noResults"},
			{"plain.example", "https://plain.example/?q=pasta", "search_url", "sites.error.searchURL"},
			{"plain.example", "https://plain.example/{query}?q={query}", "search_url", "sites.error.searchURL"},
			{"plain.example", "https://plain.example/#q={query}", "search_url", "sites.error.searchURL"},
			{"plain.example", "https://evil.example/?q={query}", "search_url", "sites.error.searchURL"},
			{"plain.example", "https://notplain.example/?q={query}", "search_url", "sites.error.searchURL"},
			{"plain.example", "https://{query}.plain.example/", "search_url", "sites.error.searchURL"},
			{"plain.example", "https://plain.example:8080/?q={query}", "search_url", "sites.error.searchURL"},
			{"plain.example", "ftp://plain.example/?q={query}", "search_url", "sites.error.searchURL"},
		} {
			if _, err := s.Add(ctx, sc, tc.site, tc.search); fieldError(err, tc.field) != tc.want {
				t.Errorf("add %s %s: %v, want %s", tc.site, tc.search, err, tc.want)
			}
		}

		// Nothing that cannot be a public website is even fetched.
		f.reset()
		for _, site := range []string{"", " ", "example", "localhost", "http://localhost:8080", "127.0.0.1", "https://127.1/", "http://2130706433/", "[::1]", "http://[fd00::1]/",
			"192.168.1.1", "nas.local", "db.internal", "router.lan", "blog.example:8080", "ftp://blog.example", "file:///etc/passwd", "https://me:pw@blog.example",
			"blog .example", "-.example", "a..example", "javascript:alert(1)", "{query}.example", strings.Repeat("a", 600) + ".example"} {
			if _, err := s.Add(ctx, sc, site, ""); fieldError(err, "site") != "sites.error.host" {
				t.Errorf("add %q: %v", site, err)
			}
		}
		if got := f.took(); len(got) != 0 {
			t.Errorf("fetched %q", got)
		}
		if l, _ := s.List(ctx, sc); len(l.Sites) != len(discover.Sites()) {
			t.Errorf("list has %d sites", len(l.Sites))
		}
	})
}

// TestAddLimit: a household adds MaxAdded sites at most.
func TestAddLimit(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		f := blog()
		pages := maps.Clone(f.pages)
		for i := range discover.MaxAdded + 1 {
			for u, body := range pages {
				host := string(rune('a'+i)) + ".example"
				f.pages[strings.ReplaceAll(u, "blog.example", host)] = strings.ReplaceAll(body, "blog.example", host)
			}
		}
		sc := db.ScopeFor(storetest.NewHousehold(t, db, "home").ID)
		s := discover.New(f, nil, nil)
		for i := range discover.MaxAdded {
			if _, err := s.Add(ctx, sc, string(rune('a'+i))+".example", ""); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.Add(ctx, sc, string(rune('a'+discover.MaxAdded))+".example", ""); fieldError(err, "site") != "sites.error.tooMany" {
			t.Errorf("one too many: %v", err)
		}
	})
}
