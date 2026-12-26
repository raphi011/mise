package discover_test

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/raphi011/mise/internal/ai"
	"github.com/raphi011/mise/internal/discover"
	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/store/storetest"
)

// cook is cook.example, searched at /find?q=, whose result page for a term
// is page(term); the pages for the words tried on adding are resultPage's.
func cook(pages map[string]string) *fakeFetcher {
	f := &fakeFetcher{pages: map[string]string{
		"https://cook.example/": `<html lang="en"><form action="/find"><input type="search" name="q"></form></html>`,
	}}
	for _, w := range []string{"pasta", "chicken"} {
		f.pages["https://cook.example/find?q="+w] = resultPage(w)
	}
	for w, body := range pages {
		f.pages["https://cook.example/find?q="+w] = body
	}
	return f
}

// added adds site to a new household of s and returns it.
func added(t *testing.T, s *discover.Service, sc store.Scoped, site, search string) discover.Site {
	t.Helper()
	if _, err := s.Add(t.Context(), sc, site, search); err != nil {
		t.Fatal(err)
	}
	l, err := s.List(t.Context(), sc)
	if err != nil {
		t.Fatal(err)
	}
	return l.Sites[len(l.Sites)-1].Site
}

// maxTime is far more than reading a page takes, also with the race
// detector, and less than it took when links were compared with each other.
const maxTime = 8 * time.Second

// TestHostilePages: whatever an added site answers, reading it takes a
// moment and gives a bounded number of hits of bounded size.
func TestHostilePages(t *testing.T) {
	const n = 30000
	link := func(href, inner string) string { return `<a href="` + href + `">` + inner + `</a>` }
	var many strings.Builder
	for i := range n / 4 {
		many.WriteString("<div>" + link("/recipes/r"+strconv.Itoa(i), `<img src="/`+strconv.Itoa(i)+`.jpg"><h3>R</h3>`) + "</div>")
	}
	pages := map[string]string{
		"samelinks": "<div>" + strings.Repeat(link("/recipes/x", "x"), n) + "</div>",
		"nested":    strings.Repeat("<div>"+link("/recipes/x", "x"), 400) + strings.Repeat("<b></b>", 2*n),
		"words":     link("/recipes/"+strings.Repeat("ab-abc-", 2*n), strings.Repeat("<i>abc</i>", 400)+`<img src="/1.jpg">`),
		"forms":     strings.Repeat("<div><b>", 200) + link("/recipes/y", strings.Repeat("<i>recipe y </i>", 2*n)),
		"manyhits":  many.String(),
		"longtitle": link("/recipes/z", `<img src="/1.jpg"><h3>`+strings.Repeat("long ", 2*n)+`</h3>`),
	}
	db := storetest.SQLite(t)
	s := discover.New(cook(pages), nil, nil)
	st := added(t, s, db.ScopeFor(storetest.NewHousehold(t, db, "home").ID), "cook.example", "")
	for q := range pages {
		t.Run(q, func(t *testing.T) {
			start := time.Now()
			res := s.Search(t.Context(), q, []discover.Site{st}, 1)
			if took := time.Since(start); took > maxTime {
				t.Errorf("took %s", took)
			}
			if res.Err != nil || len(res.Hits) > 50 {
				t.Errorf("%d hits, %v", len(res.Hits), res.Err)
			}
			if (q == "manyhits" && len(res.Hits) != 50) || (q == "longtitle" && len(res.Hits) != 1) {
				t.Errorf("%d hits", len(res.Hits))
			}
			for _, h := range res.Hits {
				if len([]rune(h.Title)) > 201 || len(h.URL) > 2000 {
					t.Fatalf("title of %d, address of %d", len(h.Title), len(h.URL))
				}
			}
		})
	}

	// The same for WordPress.
	f := blog()
	var posts []string
	for i := range n {
		posts = append(posts, fmt.Sprintf(`{"link":"https://blog.example/p%d/","title":{"rendered":%q}}`, i, strings.Repeat("t", 300)))
	}
	f.pages[wpSearch("tofu")] = "[" + strings.Join(posts, ",") + "]"
	s = discover.New(f, nil, nil)
	st = added(t, s, db.ScopeFor(storetest.NewHousehold(t, db, "blog").ID), "blog.example", "")
	if res := s.Search(t.Context(), "tofu", []discover.Site{st}, 1); len(res.Hits) != 50 || len([]rune(res.Hits[0].Title)) > 201 {
		t.Errorf("wordpress: %d hits, first %.20s", len(res.Hits), res.Hits[0].Title)
	}
}

// TestHostileHomePage: a home page full of search forms is no slower.
func TestHostileHomePage(t *testing.T) {
	var b strings.Builder
	for i := range 40000 {
		fmt.Fprintf(&b, `<form action="/f%d"><input type="search" name="q"></form>`, i)
	}
	db := storetest.SQLite(t)
	s := discover.New(&fakeFetcher{pages: map[string]string{"https://forms.example/": b.String()}}, nil, nil)
	start := time.Now()
	_, err := s.Add(t.Context(), db.ScopeFor(storetest.NewHousehold(t, db, "home").ID), "forms.example", "")
	if fieldError(err, "search_url") != "sites.error.searchFailed" {
		t.Error(err)
	}
	if took := time.Since(start); took > maxTime {
		t.Errorf("took %s", took)
	}
}

// TestCachePhotoHosts: households that added one site while its photos
// were on different hosts do not get each other's photos from the cache.
func TestCachePhotoHosts(t *testing.T) {
	db := storetest.SQLite(t)
	card := func(host string) string {
		return `<a href="/recipes/tofu"><img src="https://` + host + `/1.jpg"><img src="https://both.example/2.jpg"><h3>Tofu</h3></a>`
	}
	f := cook(map[string]string{"tofu": card("new-cdn.example")})
	set := func(host string) {
		for _, w := range []string{"pasta", "chicken"} {
			f.pages["https://cook.example/find?q="+w] = strings.ReplaceAll(card(host), "tofu", w)
		}
	}
	s := discover.New(f, nil, nil)
	var photos []string
	for _, host := range []string{"old-cdn.example", "new-cdn.example"} {
		set(host)
		st := added(t, s, db.ScopeFor(storetest.NewHousehold(t, db, host).ID), "cook.example", "")
		photos = append(photos, s.Search(t.Context(), "tofu", []discover.Site{st}, 1).Hits[0].Photo)
	}
	if photos[0] == "https://new-cdn.example/1.jpg" || photos[1] != "https://new-cdn.example/1.jpg" {
		t.Errorf("photos %q", photos)
	}
}

// slowSearch answers a search only once n adds wait for it, so all of them
// have passed the first check of the list.
type slowSearch struct {
	*fakeFetcher
	wait *sync.WaitGroup
}

func (f slowSearch) Fetch(ctx context.Context, rawURL string, kind ai.Kind) (ai.Fetched, error) {
	if u, _ := url.Parse(rawURL); u != nil && u.Path == "/" {
		f.wait.Done()
		f.wait.Wait()
	}
	return f.fakeFetcher.Fetch(ctx, rawURL, kind)
}

// TestAddLimitConcurrent: adds at once do not get past the limit.
func TestAddLimitConcurrent(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		const n = discover.MaxAdded * 2
		f := &fakeFetcher{pages: map[string]string{}}
		for i := range n {
			host := fmt.Sprintf("https://s%d.example/", i)
			f.pages[host] = `<form action="/find"><input type="search" name="q"></form>`
			for _, w := range []string{"pasta", "chicken"} {
				f.pages[host+"find?q="+w] = resultPage(w)
			}
		}
		var wait, done sync.WaitGroup
		wait.Add(n)
		s := discover.New(slowSearch{f, &wait}, nil, nil)
		sc := db.ScopeFor(storetest.NewHousehold(t, db, "home").ID)
		errs := make([]error, n)
		for i := range n {
			done.Go(func() { _, errs[i] = s.Add(ctx, sc, fmt.Sprintf("s%d.example", i), "") })
		}
		done.Wait()
		refused := 0
		for _, err := range errs {
			if err != nil {
				refused++
				if fieldError(err, "site") != "sites.error.tooMany" {
					t.Error(err)
				}
			}
		}
		if l, err := s.List(ctx, sc); err != nil || len(l.Sites) != discover.MaxAdded || refused != n-discover.MaxAdded {
			t.Errorf("%d sites, %d refused, %v", len(l.Sites), refused, err)
		}
	})
}

// TestAddPublicSuffix: a name under which others register sites is not a
// site.
func TestAddPublicSuffix(t *testing.T) {
	db := storetest.SQLite(t)
	f := cook(nil)
	for u, body := range f.pages {
		f.pages[strings.ReplaceAll(u, "cook.example", "co.uk")] = body
		f.pages[strings.ReplaceAll(u, "cook.example", "cook.co.uk")] = body
	}
	s := discover.New(f, nil, nil)
	sc := db.ScopeFor(storetest.NewHousehold(t, db, "home").ID)
	for _, site := range []string{"co.uk", "https://www.co.uk/x", "blogspot.com", "github.io"} {
		if _, err := s.Add(t.Context(), sc, site, ""); fieldError(err, "site") != "sites.error.host" {
			t.Errorf("add %s: %v", site, err)
		}
	}
	if _, err := s.Add(t.Context(), sc, "cook.co.uk", ""); err != nil {
		t.Error(err)
	}
}

// TestAddNeedsBothSearches: when the second search fails there is no
// telling whether the first one searched.
func TestAddNeedsBothSearches(t *testing.T) {
	db := storetest.SQLite(t)
	f := cook(nil)
	delete(f.pages, "https://cook.example/find?q=chicken")
	_, err := discover.New(f, nil, nil).Add(t.Context(), db.ScopeFor(storetest.NewHousehold(t, db, "home").ID), "cook.example", "")
	if fieldError(err, "search_url") != "sites.error.searchFailed" {
		t.Error(err)
	}
}

// TestAddBesideBuiltin: only a built-in site's own hosts stand for it;
// others on its domain are sites of their own.
func TestAddBesideBuiltin(t *testing.T) {
	db := storetest.SQLite(t)
	f := cook(nil)
	for u, body := range f.pages {
		f.pages[strings.ReplaceAll(u, "cook.example", "blog.giallozafferano.it")] = body
	}
	s := discover.New(f, discover.Sites(), nil)
	sc := db.ScopeFor(storetest.NewHousehold(t, db, "home").ID)
	if name, err := s.Add(t.Context(), sc, "blog.giallozafferano.it", ""); err != nil || name != "blog.giallozafferano.it" {
		t.Errorf("blog: %q, %v", name, err)
	}
	for _, own := range []string{"giallozafferano.it", "www.giallozafferano.it", "ricette.giallozafferano.it", "www.ichkoche.at", "eat-this.org"} {
		if _, err := s.Add(t.Context(), sc, own, ""); fieldError(err, "site") != "sites.error.duplicate" {
			t.Errorf("%s: %v", own, err)
		}
	}
}

// TestScriptPages: where one script serves every page, the query tells the
// result page from recipes.
func TestScriptPages(t *testing.T) {
	db := storetest.SQLite(t)
	page := func(term string) string {
		return `<main><div><a href="/index.php?option=recipe&id=` + term + `"><img src="/1.jpg"><h3>` + term + `</h3></a></div>
			<div><a href="/index.php?option=search&term=other"><img src="/2.jpg"><h3>Next</h3></a></div>
			<div><a href="/index.php?option=search"><img src="/3.jpg"><h3>Search</h3></a></div>
			<div><a href="/index.php"><img src="/4.jpg"><h3>Home</h3></a></div></main>`
	}
	f := &fakeFetcher{pages: map[string]string{"https://old.example/": "<html></html>"}}
	for _, w := range []string{"pasta", "chicken", "tofu"} {
		f.pages["https://old.example/index.php?option=search&term="+w] = page(w)
	}
	s := discover.New(f, nil, nil)
	st := added(t, s, db.ScopeFor(storetest.NewHousehold(t, db, "home").ID), "old.example", "https://old.example/index.php?option=search&term={query}")
	var got []string
	for _, h := range s.Search(t.Context(), "tofu", []discover.Site{st}, 1).Hits {
		got = append(got, h.URL)
	}
	if !slices.Equal(got, []string{"https://old.example/index.php?option=recipe&id=tofu"}) {
		t.Errorf("hits %q", got)
	}
}

// TestCacheHoldsLargeSearch: "More results" on many sites fetches only the
// pages not shown yet.
func TestCacheHoldsLargeSearch(t *testing.T) {
	f := &fakeFetcher{pages: map[string]string{}}
	var sites []discover.Site
	const count, pages = 35, 10
	for i := range count {
		st := listSite{fmt.Sprintf("s%d.test", i), fmt.Sprintf("s%d.test", i)}
		sites = append(sites, st)
		for p := range pages + 1 {
			f.pages[st.search("tofu", p+1)] = results(true, "r"+strconv.Itoa(p))
		}
	}
	s := discover.New(f, nil, nil)
	s.Search(t.Context(), "tofu", sites, pages)
	f.reset()
	if s.Search(t.Context(), "tofu", sites, pages+1); len(f.took()) != count {
		t.Errorf("fetched %d pages, want %d", len(f.took()), count)
	}
}
