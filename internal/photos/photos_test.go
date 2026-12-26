package photos_test

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/raphi011/mise/internal/photos"
	"github.com/raphi011/mise/internal/photos/photostest"
)

func ids(res photos.Result) string {
	var out []string
	for _, p := range res.Photos {
		out = append(out, strings.NewReplacer("wikimedia-", "w", "pixabay-", "p").Replace(p.ID))
	}
	return strings.Join(out, " ")
}

func search(t *testing.T, s *photos.Service, q photos.Query) photos.Result {
	t.Helper()
	res, err := s.Search(t.Context(), q)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestClean(t *testing.T) {
	for in, want := range map[string]string{
		"  Käse-Spätzle,  mit\nZwiebeln ": "Käse-Spätzle mit Zwiebeln",
		`insource:/x/ -lasagne "a|b"`:     "insource x lasagne a b",
		"coq d'or":                        "coq d'or",
		"--- !!":                          "",
		strings.Repeat("ä", 150):          strings.Repeat("ä", 100),
	} {
		if got := photos.Clean(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestSearchBoth(t *testing.T) {
	sites := photostest.New(t)
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	s := sites.Service(func() time.Time { return now })
	res := search(t, s, photos.Query{Text: "Spinat-Lasagne!", Lang: "de", PixabayKey: photostest.Key})
	if got := ids(res); got != "p1 w1 p2 w2 p3 w3 p4 w4" || len(res.Failed) != 0 {
		t.Fatalf("found %q, failed %v", got, res.Failed)
	}
	pix, wiki := res.Photos[0], res.Photos[1]
	if pix.Credit.Author != "Pix Cook" || pix.Credit.AuthorURL != "https://pixabay.com/users/Pix%20Cook-77/" || pix.Credit.Source != "Pixabay" ||
		pix.Credit.PageURL != "https://pixabay.com/photos/lasagna-1/" || !strings.HasSuffix(pix.Thumb, "/p1_340.jpg") || !strings.HasSuffix(pix.Full, "/p1_1280.jpg") {
		t.Errorf("Pixabay: %+v", pix)
	}
	if wiki.Credit.Author != "Cook & Co 1" || wiki.Credit.AuthorURL != "https://commons.wikimedia.org/wiki/User:Cook1" || wiki.Credit.License != "CC BY-SA 4.0" ||
		wiki.Credit.LicenseURL != "https://creativecommons.org/licenses/by-sa/4.0" || wiki.Credit.Title != "Lasagne 1" ||
		!strings.HasSuffix(wiki.Thumb, "/500px-Lasagne_1.jpg") || !strings.HasSuffix(wiki.Full, "/1920px-Lasagne_1.jpg") {
		t.Errorf("Wikimedia: %+v", wiki)
	}
	if pix.Expired(now.Add(23*time.Hour)) || !pix.Expired(now.Add(24*time.Hour)) || wiki.Expired(now.Add(1000*time.Hour)) {
		t.Error("only Pixabay's addresses expire, after a day")
	}

	p := sites.Requests("/api/")[0]
	q := p.URL.Query()
	for k, want := range map[string]string{"q": "Spinat-Lasagne", "lang": "de", "category": "food", "safesearch": "true", "image_type": "photo"} {
		if q.Get(k) != want {
			t.Errorf("Pixabay %s = %q, want %q", k, q.Get(k), want)
		}
	}
	for _, r := range sites.Requests("/") {
		if ua := r.UserAgent(); !strings.HasPrefix(ua, "mise/") || !strings.HasSuffix(ua, " (https://github.com/raphi011/mise)") {
			t.Errorf("%s: User-Agent %q", r.URL.Path, ua)
		}
	}
	if strings.Contains(sites.Requests("/w/")[0].URL.String(), photostest.Key) {
		t.Error("Wikimedia got the key")
	}

	// Asked again within a day, nothing leaves; after it, both are asked.
	now = now.Add(23 * time.Hour)
	if got := search(t, s, photos.Query{Text: "spinat-lasagne", Lang: "de", PixabayKey: photostest.Key}); ids(got) != ids(res) || got.Photos[0].Expired(now.Add(time.Minute)) {
		t.Errorf("cached: %s", ids(got))
	}
	if n := len(sites.Requests("/")); n != 2 {
		t.Errorf("%d requests, want 2", n)
	}
	now = now.Add(2 * time.Hour)
	search(t, s, photos.Query{Text: "Spinat-Lasagne", Lang: "de", PixabayKey: photostest.Key})
	if n := len(sites.Requests("/")); n != 4 {
		t.Errorf("%d requests a day later, want 4", n)
	}

	// Without a key Pixabay is not asked, even for what it was asked before.
	if got := search(t, s, photos.Query{Text: "Spinat-Lasagne", Lang: "de"}); ids(got) != "w1 w2 w3 w4 w5 w6" {
		t.Errorf("without a key: %s", ids(got))
	}
}

// While Commons' search is busy, files are found by name and category, and
// the search is left alone for a while.
func TestWikimediaBusy(t *testing.T) {
	sites := photostest.New(t)
	now := time.Now()
	s := sites.Service(func() time.Time { return now })
	busy := true
	asked := map[string]int{}
	sites.OnWikimedia(func(q url.Values) (int, any) {
		asked[q.Get("generator")]++
		switch q.Get("generator") {
		case "search":
			if busy {
				return 200, photostest.Busy()
			}
			return 200, photostest.Pages(sites.File(9, nil))
		case "categorymembers":
			if q.Get("gcmtitle") != "Category:Käsespätzle" {
				t.Errorf("category %q", q.Get("gcmtitle"))
			}
			return 200, photostest.Pages(sites.File(1, nil), sites.File(2, func(info, _ map[string]any) { info["width"], info["height"] = 3000, 4000 }))
		}
		if q.Get("gaiprefix") != "Käsespätzle" {
			t.Errorf("prefix %q", q.Get("gaiprefix"))
		}
		return 200, photostest.Pages(sites.File(1, nil), sites.File(3, nil))
	})
	if got := ids(search(t, s, photos.Query{Text: "käsespätzle"})); got != "w1 w3 w2" {
		t.Errorf("found %q, want those of the category and the name, upright ones last", got)
	}
	if asked["search"] != 2 {
		t.Errorf("search asked %d times, want one retry", asked["search"])
	}
	now = now.Add(time.Minute)
	busy = false
	search(t, s, photos.Query{Text: "Käsespätzle "})
	if asked["search"] != 2 || asked["allimages"] != 1 {
		t.Errorf("asked again at once: %v", asked)
	}
	// What was found without the search is not kept for a day.
	now = now.Add(time.Hour)
	if got := ids(search(t, s, photos.Query{Text: "käsespätzle"})); got != "w9" {
		t.Errorf("an hour later: %q", got)
	}
}

func TestWikimediaFilters(t *testing.T) {
	sites := photostest.New(t)
	set := func(key, value string) func(_, meta map[string]any) {
		return func(_, meta map[string]any) { meta[key] = map[string]any{"value": value} }
	}
	info := func(key string, value any) func(info, _ map[string]any) {
		return func(info, _ map[string]any) { info[key] = value }
	}
	for name, c := range map[string]struct {
		change func(info, meta map[string]any)
		ok     bool
	}{
		"cc by":          {set("License", "cc-by-2.0"), true},
		"cc by, ported":  {set("License", "cc-by-sa-3.0-de"), true},
		"cc0":            {set("License", "cc0"), true},
		"public domain":  {set("License", "pd"), true},
		"nc":             {set("License", "cc-by-nc-sa-4.0"), false},
		"nd":             {set("License", "cc-by-nd-4.0"), false},
		"gfdl":           {set("License", "gfdl"), false},
		"none":           {set("License", ""), false},
		"non-free":       {set("NonFree", "true"), false},
		"no author":      {set("Artist", ""), false},
		"no licence url": {set("LicenseUrl", ""), false},
		"trademark":      {set("Restrictions", "trademarked"), false},
		"diagram":        {set("Categories", "Lasagne|Diagrams of food"), false},
		"menu":           {set("Categories", "Menus"), false},
		"svg":            {info("mime", "image/svg+xml"), false},
		"pdf":            {info("mime", "application/pdf"), false},
		"small":          {info("width", 800), false},
		"banner":         {info("height", 700), false},
		"foreign host":   {info("thumburl", "https://evil.example/x.jpg"), false},
		"plain http":     {info("url", "http://127.0.0.1/x.jpg"), true}, // the scaled one is taken
	} {
		t.Run(name, func(t *testing.T) {
			sites.OnWikimedia(func(url.Values) (int, any) { return 200, photostest.Pages(sites.File(1, c.change)) })
			res := search(t, sites.Service(nil), photos.Query{Text: name})
			if got := len(res.Photos) == 1; got != c.ok || len(res.Failed) != 0 {
				t.Errorf("taken %v, want %v; failed %v", got, c.ok, res.Failed)
			}
		})
	}
}

// One source failing leaves the other's photos, and no error has the key.
func TestFailures(t *testing.T) {
	sites := photostest.New(t)
	now := time.Now()
	for name, c := range map[string]struct {
		status int
		body   any
		want   error
	}{
		"key":       {400, "[ERROR 400]", photos.ErrKey},
		"too many":  {429, map[string]any{}, photos.ErrBusy},
		"down":      {500, "oops", photos.ErrUnavailable},
		"not json":  {200, "<html>", photos.ErrUnavailable},
		"elsewhere": {302, photostest.Redirect(sites.Elsewhere() + "?key=" + photostest.Key), photos.ErrUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			s := sites.Service(func() time.Time { return now })
			before := len(sites.Requests("/api/"))
			sites.OnPixabay(func(url.Values) (int, any) { return c.status, c.body })
			for range 2 {
				res := search(t, s, photos.Query{Text: "lasagne", PixabayKey: photostest.Key})
				if !errors.Is(res.Failed[photos.Pixabay], c.want) || len(res.Photos) != 6 {
					t.Errorf("%d photos, failed %v, want %v", len(res.Photos), res.Failed, c.want)
				}
				if s := fmt.Sprintf("%+v", res); strings.Contains(s, photostest.Key) {
					t.Errorf("the key is in %s", s)
				}
			}
			if n := len(sites.Requests("/api/")) - before; name == "too many" && n != 1 {
				t.Errorf("asked %d times after being told to wait", n)
			}
		})
	}
	if n := sites.ElsewhereConns(); n != 0 {
		t.Errorf("followed a redirect to another host %d times", n)
	}
	sites.OnWikimedia(func(url.Values) (int, any) { return 429, map[string]any{} })
	if res := search(t, sites.Service(nil), photos.Query{Text: "lasagne"}); !errors.Is(res.Failed[photos.Wikimedia], photos.ErrBusy) || len(res.Searched) != 0 {
		t.Errorf("%+v", res)
	}
}

func TestPixabayRate(t *testing.T) {
	sites := photostest.New(t)
	now := time.Now()
	s := sites.Service(func() time.Time { return now })
	count := func(from, to int) {
		for i := from; i < to; i++ {
			search(t, s, photos.Query{Text: fmt.Sprintf("dish %d", i), PixabayKey: photostest.Key})
		}
	}
	count(0, 95)
	if n := len(sites.Requests("/api/")); n != 90 {
		t.Errorf("%d requests in a minute, want 90", n)
	}
	now = now.Add(time.Minute)
	count(95, 97)
	if n := len(sites.Requests("/api/")); n != 92 {
		t.Errorf("%d requests a minute later, want 92", n)
	}
}

func TestImage(t *testing.T) {
	sites := photostest.New(t)
	s := sites.Service(nil)
	res, err := s.Image(t.Context(), sites.URL+"/pics/x.jpg")
	if err != nil || res.ContentType != "image/jpeg" || len(res.Body) == 0 {
		t.Fatalf("%+v, %v", res, err)
	}
	for _, address := range []string{"https://example.com/x.jpg", "https://localhost/x.jpg", "ftp://127.0.0.1/x.jpg", "x", ""} {
		if _, err := s.Image(t.Context(), address); !errors.Is(err, photos.ErrHost) {
			t.Errorf("%q: %v", address, err)
		}
	}
	if _, err := s.Image(t.Context(), strings.Replace(sites.URL, "https", "http", 1)+"/pics/x.jpg"); err == nil {
		t.Error("fetched without https")
	}
}

// Credits as Commons really words them.
func TestWikimediaCredit(t *testing.T) {
	sites := photostest.New(t)
	const user = "https://commons.wikimedia.org/wiki/User:"
	table := `<table><tbody><tr><td><p><b>Kolforn</b> <small>(<a href="//commons.wikimedia.org/wiki/User:Kolforn">Kolforn</a>)</small><br>
<i>I'd appreciate if you could mail me</i></p></td></tr></tbody></table>`
	for name, c := range map[string]struct {
		license, artist, attribution string
		author, link                 string
		dropped                      bool
	}{
		"attribution": {artist: `<p>© <a href="https://de.wikipedia.org/wiki/Benutzer:Raboe001">Ra Boe / Wikipedia</a></p><div><a href="https://lizenzhinweisgenerator.de/?x">Create the proper attribution</a></div><table><tr><td>x</td></tr></table>`,
			attribution: "Ra Boe / Wikipedia", author: "Ra Boe / Wikipedia", link: "https://de.wikipedia.org/wiki/Benutzer:Raboe001"},
		"attribution of a table":    {artist: table, attribution: "Kolforn", author: "Kolforn", link: user + "Kolforn"},
		"table":                     {artist: table, dropped: true},
		"table, public domain":      {license: "pd", artist: table},
		"very long":                 {artist: strings.Repeat("please write to me ", 20), dropped: true},
		"very long attribution":     {artist: "Cook", attribution: strings.Repeat("please write to me ", 20), dropped: true},
		"style and script":          {artist: `<style data-x>.mw-parser-output .messagebox{margin:4px}</style><script>var x = "y"</script><bdi>Cook</bdi>`, author: "Cook"},
		"letters in elements":       {artist: `<a href="//commons.wikimedia.org/wiki/User:FASTILY"><b>F</b><small>ASTILY</small></a>`, author: "FASTILY", link: user + "FASTILY"},
		"blocks":                    {artist: `<p>Anna</p><p>Ben<br>Cook</p>`, author: "Anna Ben Cook"},
		"the author's own site":     {artist: `<a href="http://cook.example/">Cook</a>`, author: "Cook", link: "https://cook.example/"},
		"another link":              {artist: `Cook from <a href="https://en.wikipedia.org/wiki/Italy">Italy</a>`, author: "Cook from Italy"},
		"another link and a user's": {artist: `Cook from <a href="https://en.wikipedia.org/wiki/Italy">Italy</a> (<a href="//commons.wikimedia.org/wiki/User:Cook">talk</a>)`, author: "Cook from Italy (talk)", link: user + "Cook"},
		"flickr":                    {artist: `<a href="https://www.flickr.com/people/29949792@N00">Father.Jack</a> from Coventry, UK`, author: "Father.Jack from Coventry, UK", link: "https://www.flickr.com/people/29949792@N00"},
		"not flickr":                {artist: `<a href="https://notflickr.com/people/1">Jack</a> from Coventry`, author: "Jack from Coventry"},
	} {
		t.Run(name, func(t *testing.T) {
			sites.OnWikimedia(func(q url.Values) (int, any) {
				if !strings.Contains(q.Get("iiextmetadatafilter"), "Attribution") {
					t.Error("Attribution is not asked for")
				}
				return 200, photostest.Pages(sites.File(1, func(_, meta map[string]any) {
					meta["Artist"], meta["Attribution"] = map[string]any{"value": c.artist}, map[string]any{"value": c.attribution}
					if c.license != "" {
						meta["License"] = map[string]any{"value": c.license}
					}
				}))
			})
			res := search(t, sites.Service(nil), photos.Query{Text: "x"})
			if c.dropped || len(res.Photos) == 0 {
				if len(res.Photos) != 0 || !c.dropped {
					t.Errorf("found %+v", res.Photos)
				}
				return
			}
			if got := res.Photos[0].Credit; got.Author != c.author || got.AuthorURL != c.link {
				t.Errorf("credited %q %q, want %q %q", got.Author, got.AuthorURL, c.author, c.link)
			}
		})
	}
}
