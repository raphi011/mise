package discover

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
	"golang.org/x/text/language"

	"github.com/raphi011/mise/internal/ai"
)

// Kinds of an added site's search, as stored in search_kind.
const (
	kindWordPress = "wordpress"
	kindPage      = "page"
)

// queryMark stands for the search term in a result page's address.
const queryMark = "{query}"

// maxAddress is the longest address accepted.
const maxAddress = 500

var errHost = errors.New("discover: not a website address")

// addedSite is a site a household added. Nothing is known about its
// markup: a WordPress site is searched through its REST API, any other
// through its result page, read by general rules (see readPage).
type addedSite struct {
	// name is the site's host without "www.", as people read it; host is
	// the same in ASCII. The site is that host and its subdomains.
	name, host string
	lang       language.Tag
	kind       string
	// search is the WordPress site's address, or the result page's with
	// queryMark for the search term.
	search *url.URL
	// photoHosts are hosts off the site its result photos come from.
	photoHosts []string
}

func newAddedSite(r siteRow) (addedSite, error) {
	host, err := idna.Lookup.ToASCII(r.Site)
	if err != nil {
		return addedSite{}, fmt.Errorf("discover: site %q: %w", r.Site, err)
	}
	u, err := url.Parse(hideMark(r.SearchURL))
	if err != nil {
		return addedSite{}, fmt.Errorf("discover: site %q: %w", r.Site, err)
	}
	st := addedSite{name: r.Site, host: host, kind: r.SearchKind, search: u, photoHosts: strings.Fields(r.PhotoHosts)}
	if r.Language != "" {
		st.lang, _ = language.Parse(r.Language)
	}
	return st, nil
}

func (s addedSite) Name() string { return s.name }

func (s addedSite) Language() language.Tag { return s.lang }

func (s addedSite) SearchURL(q string, page int) (string, ai.Kind) {
	if s.kind == kindWordPress {
		return wordPress{base: s.search}.SearchURL(q, page)
	}
	addr, query, hasQuery := strings.Cut(s.search.String(), "?")
	addr = strings.ReplaceAll(addr, hiddenMark, url.PathEscape(q))
	if !hasQuery {
		return addr, ai.KindPage
	}
	return addr + "?" + strings.ReplaceAll(query, hiddenMark, url.QueryEscape(q)), ai.KindPage
}

func (s addedSite) PhotoHost(host string) bool {
	return onDomain(host, s.host) || slices.ContainsFunc(s.photoHosts, func(h string) bool { return strings.EqualFold(h, host) })
}

// notRecipes are path segments of pages that are not recipes: archives,
// system and account pages, and the addresses of files.
var notRecipes = map[string]bool{
	"about": true, "account": true, "author": true, "authors": true, "autor": true, "autoren": true, "cart": true, //nolint:misspell // German
	"categories": true, "category": true, "categoria": true, "categorie": true, "collection": true, "collections": true,
	"contact": true, "datenschutz": true, "feed": true, "impressum": true, "kategorie": true, "kategorien": true,
	"kontakt": true, "login": true, "newsletter": true, "page": true, "print": true, "privacy": true, "recherche": true,
	"register": true, "ricerca": true, "search": true, "shop": true, "suche": true, "tag": true, "tags": true,
	"wprm_print": true, "wp-admin": true, "wp-content": true, "wp-includes": true, "wp-json": true, "wp-login.php": true,
}

var fileName = regexp.MustCompile(`(?i)\.(?:avif|css|gif|ico|jpe?g|js|json|mp4|pdf|png|svg|webp|xml|zip)$`)

// recipeList matches the last segment of a page that lists recipes
// ("lasagne-rezepte").
var recipeList = regexp.MustCompile(`(?i)(?:^|-)(?:rezepte|recipes|recettes|ricette|recetas|recepten)(?:-\d+)?$`)

// script matches the path of a page whose query says what it shows.
var script = regexp.MustCompile(`(?i)\.(?:php|aspx?|jsp|cfm|cgi)$`)

// RecipeURL accepts any page of the site that is not plainly something
// else. The query mostly holds campaign and session tags, so it only stays
// where it identifies the page.
func (s addedSite) RecipeURL(u *url.URL) (string, bool) {
	if (u.Scheme != "http" && u.Scheme != "https") || !onDomain(u.Host, s.host) || fileName.MatchString(u.Path) {
		return "", false
	}
	page := strings.Trim(u.Path, "/")
	if page == "" || s.isSearch(u) {
		return "", false
	}
	if recipeList.MatchString(page) {
		return "", false
	}
	for seg := range strings.SplitSeq(strings.ToLower(page), "/") {
		if notRecipes[seg] {
			return "", false
		}
	}
	c := url.URL{Scheme: s.search.Scheme, Host: strings.ToLower(u.Host), Path: u.Path, RawPath: u.RawPath}
	if script.MatchString(u.Path) {
		c.RawQuery = u.RawQuery
	}
	return c.String(), true
}

// isSearch reports whether u is the site's result page. A script may serve
// every page of a site, so there the query has to say so: it holds the
// search term, or nothing the search's own address does not.
func (s addedSite) isSearch(u *url.URL) bool {
	if s.kind != kindPage || u.Path != s.search.Path {
		return false
	}
	if !script.MatchString(u.Path) {
		return true
	}
	search, query := s.search.Query(), u.Query()
	for k, v := range search {
		if query.Has(k) && strings.Contains(strings.Join(v, ""), hiddenMark) {
			return true
		}
	}
	for k, v := range query {
		if !slices.Equal(search[k], v) {
			return false
		}
	}
	return true
}

func (s addedSite) ParseResults(f ai.Fetched, page int) (ResultPage, error) {
	return s.read(f, page, s.PhotoHost)
}

// read is ParseResults with photos from the hosts photoHost accepts.
func (s addedSite) read(f ai.Fetched, page int, photoHost func(string) bool) (ResultPage, error) {
	if s.kind == kindWordPress {
		return readWordPress(f, page, s.RecipeURL, photoHost)
	}
	return s.readPage(f, page, photoHost)
}

// recipeWord matches the path of a page that names itself a recipe, in
// the languages recipes are likely searched in.
var recipeWord = regexp.MustCompile(`(?i)recipe|rezept|recette|ricett|recept|receta|receita|oppskrift|opskrift|przepis`)

// readPage reads a result page of unknown markup. A JSON-LD ItemList
// decides what the hits are. Without one they are the links outside menus
// whose card has a photo, as result cards have and other links rarely do;
// links without photos count only when their address names a recipe. When
// most of the hits' addresses do, the others are left out as articles.
func (s addedSite) readPage(f ai.Fetched, page int, photoHost func(string) bool) (ResultPage, error) {
	cards := cardSite{recipe: s.RecipeURL, photoOn: photoHost, title: titleLike, itemList: true, maxHits: maxLinks}
	res, err := cards.ParseResults(f, page)
	if err != nil {
		return ResultPage{}, err
	}
	hits := withPhoto(res.Hits)
	if len(hits) > 0 {
		hits = res.Hits
	} else {
		cards.itemList, cards.skip = false, inMenu
		if res, err = cards.ParseResults(f, page); err != nil {
			return ResultPage{}, err
		}
		named := namedRecipe(res.Hits)
		if hits = withPhoto(res.Hits); len(hits) == 0 {
			hits = named
		} else if n := namedRecipe(hits); 2*len(n) >= len(hits) {
			hits = n
		}
	}
	// Only the first page's address is known, so there is never more.
	return ResultPage{Hits: hits}, nil
}

// maxLinks is how many recipes readPage reads before it picks the hits
// among them.
const maxLinks = 300

// maxTitle is the longest text taken for a title, in characters.
const maxTitle = 120

// Bounds on what is looked at for a title: a card's elements, and the words
// of the recipe's address.
const (
	maxCardElements = 300
	maxTitleWords   = 20
)

// titleLike is the text in a card that shares the most words with the
// recipe's address, or empty when none does. A card's first heading may be
// a label ("Recipe", "Popular today") rather than the title.
func titleLike(card *html.Node, recipe string) string {
	u, err := url.Parse(recipe)
	if card == nil || err != nil {
		return ""
	}
	var words []string
	for _, w := range strings.FieldsFunc(strings.ToLower(path.Base(strings.TrimSuffix(u.Path, "/"))), func(r rune) bool { return !unicode.IsLetter(r) }) {
		if len(w) >= 3 && !recipeWord.MatchString(w) && w != "html" {
			words = append(words, w)
		}
		if len(words) == maxTitleWords {
			break
		}
	}
	var best string
	bestScore := 0
	consider := func(t string) {
		if t == "" || utf8.RuneCountInString(t) > maxTitle {
			return
		}
		folded, score := umlauts.Replace(strings.ToLower(t)), 0
		for _, w := range words {
			if strings.Contains(folded, w) || strings.Contains(strings.ToLower(t), w) {
				score++
			}
		}
		if score > bestScore || (score == bestScore && score > 0 && len(t) < len(best)) {
			best, bestScore = t, score
		}
	}
	// Texts first: an image's description only wins when it matches better.
	for _, n := range firstElements(card, maxCardElements) {
		if n.DataAtom != atom.Script && n.DataAtom != atom.Style && n.DataAtom != atom.Noscript {
			consider(shortText(n, maxTitle))
		}
	}
	for _, img := range findAll(card, func(n *html.Node) bool { return n.DataAtom == atom.Img }) {
		if t := strings.TrimSpace(attr(img, "alt")); len(t) >= len(best) {
			consider(t)
		}
	}
	return best
}

// umlauts writes letters the way addresses do.
var umlauts = strings.NewReplacer("ä", "ae", "ö", "oe", "ü", "ue", "ß", "ss",
	"à", "a", "â", "a", "ç", "c", "é", "e", "è", "e", "ê", "e", "î", "i", "ñ", "n", "ô", "o", "ù", "u", "û", "u")

// firstElements returns the first max elements under n, n included.
func firstElements(n *html.Node, max int) []*html.Node {
	var out []*html.Node
	find(n, func(e *html.Node) bool { out = append(out, e); return len(out) == max })
	return out
}

func withPhoto(hits []Hit) []Hit {
	return keep(hits, func(h Hit) bool { return h.Photo != "" })
}

func namedRecipe(hits []Hit) []Hit {
	return keep(hits, func(h Hit) bool {
		u, err := url.Parse(h.URL)
		return err == nil && recipeWord.MatchString(u.Path)
	})
}

func keep(hits []Hit, ok func(Hit) bool) []Hit {
	var out []Hit
	for _, h := range hits {
		if ok(h) {
			out = append(out, h)
		}
	}
	return out
}

// inMenu reports whether n is in a menu, sidebar or form, or in the page's
// (not an article's) header or footer.
func inMenu(n *html.Node) bool {
	bar := false
	for p := n.Parent; p != nil; p = p.Parent {
		switch p.DataAtom {
		case atom.Nav, atom.Aside, atom.Form:
			return true
		case atom.Header, atom.Footer:
			bar = true
		case atom.Article, atom.Li, atom.Main, atom.Section:
			bar = false
		}
	}
	return bar
}

// ---- Addresses ----

// notPublic are top-level names that never are on the public internet.
var notPublic = []string{"arpa", "home", "internal", "intranet", "lan", "local", "localdomain", "localhost", "onion"}

// siteHost is the host of what people type or paste for a site: a host or
// any address on it. It is in lower-case ASCII, without "www.". Addresses
// that cannot be a public website (IP addresses, single names, other
// ports) are refused here for a clear message; the fetcher refuses hosts
// that resolve to private addresses.
func siteHost(raw string) (string, error) {
	if raw == "" || len(raw) > maxAddress {
		return "", errHost
	}
	raw = hideMark(raw)
	if !strings.Contains(raw, "://") {
		raw = "https://" + strings.TrimPrefix(raw, "//")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Port() != "" {
		return "", errHost
	}
	host, err := idna.Lookup.ToASCII(strings.TrimSuffix(u.Hostname(), "."))
	if err != nil {
		return "", errHost
	}
	host = strings.ToLower(host)
	if rest, ok := strings.CutPrefix(host, "www."); ok && strings.Contains(rest, ".") {
		host = rest
	}
	i := strings.LastIndexByte(host, '.')
	if i <= 0 || len(host) > 253 || strings.Contains(host, "..") || strings.Contains(host, strings.ToLower(hiddenMark)) {
		return "", errHost
	}
	// Others register their sites under a public suffix ("co.uk"), so it is
	// not one site.
	if _, err := publicsuffix.EffectiveTLDPlusOne(host); err != nil {
		return "", errHost
	}
	tld := host[i+1:]
	// A numeric last label makes an address like 127.1 an IP address.
	if _, err := netip.ParseAddr(host); err == nil || tld == "" || strings.Trim(tld, "0123456789") == "" || slices.Contains(notPublic, tld) {
		return "", errHost
	}
	return host, nil
}

// displayName is an ASCII host as people read it.
func displayName(host string) string {
	if name, err := idna.Lookup.ToUnicode(host); err == nil {
		return name
	}
	return host
}

// onDomain reports whether host (with a port, if any) is domain or a
// subdomain of it.
func onDomain(host, domain string) bool {
	host = strings.ToLower(host)
	return host == domain || strings.HasSuffix(host, "."+domain)
}

// hiddenMark replaces queryMark while an address is handled as a URL,
// which would escape the braces.
const hiddenMark = "MiseSearchTerm"

func hideMark(raw string) string { return strings.ReplaceAll(raw, queryMark, hiddenMark) }

// searchAddress checks the address of a result page of the site at host:
// http or https, on the site, with queryMark once in its path or query.
func searchAddress(raw, host string) (*url.URL, bool) {
	// Browsers' own site searches write the term as %s.
	if !strings.Contains(raw, queryMark) {
		raw = strings.ReplaceAll(raw, "%s", queryMark)
	}
	if len(raw) > maxAddress || strings.Count(raw, queryMark) != 1 {
		return nil, false
	}
	raw = hideMark(raw)
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Port() != "" {
		return nil, false
	}
	h, err := idna.Lookup.ToASCII(u.Hostname())
	if err != nil || !onDomain(h, host) || strings.Contains(h, strings.ToLower(hiddenMark)) {
		return nil, false
	}
	u.Host, u.Fragment, u.RawFragment = strings.ToLower(h), "", ""
	// The term may have been in the fragment, which the site never sees.
	return u, strings.Contains(u.String(), hiddenMark)
}

// ---- Finding a site's search ----

// searches are the ways to search the site whose home page is doc, at
// base, best first: WordPress' REST API, the search it describes for
// search engines, its search form, and WordPress' own result page; at most
// maxSearches.
func searches(doc *html.Node, base *url.URL, host string) []addedSite {
	var out []addedSite
	page := func(raw string) {
		if u, ok := searchAddress(raw, host); ok && len(out) < maxSearches {
			if !slices.ContainsFunc(out, func(s addedSite) bool { return s.search.String() == u.String() }) {
				out = append(out, addedSite{kind: kindPage, search: u})
			}
		}
	}
	api := find(doc, func(n *html.Node) bool { return n.DataAtom == atom.Link && attr(n, "rel") == "https://api.w.org/" })
	var blog *url.URL
	if api != nil {
		if u, ok := attrURL(api, "href", base); ok && onDomain(u.Host, host) && u.RawQuery == "" {
			if root, ok := strings.CutSuffix(strings.TrimSuffix(u.Path, "/"), "/wp-json"); ok {
				blog = &url.URL{Scheme: u.Scheme, Host: u.Host, Path: root + "/"}
				out = append(out, addedSite{kind: kindWordPress, search: blog})
			}
		}
	}
	page(searchAction(doc, base))
	for _, form := range findAll(doc, func(n *html.Node) bool { return n.DataAtom == atom.Form }) {
		if len(out) == maxSearches {
			break
		}
		page(searchForm(form, base))
	}
	if blog != nil {
		page(blog.String() + "?s=" + queryMark)
	}
	return out
}

var actionTerm = regexp.MustCompile(`\{[^{}]+\}`)

// searchAction is the result page's address from the schema.org
// SearchAction in the page's JSON-LD, or empty.
func searchAction(doc *html.Node, base *url.URL) string {
	for _, sc := range findAll(doc, func(n *html.Node) bool {
		return n.DataAtom == atom.Script && strings.EqualFold(strings.TrimSpace(attr(n, "type")), "application/ld+json")
	}) {
		var v any
		if sc.FirstChild == nil || json.Unmarshal([]byte(sc.FirstChild.Data), &v) != nil {
			continue
		}
		if t := findSearchAction(v); t != "" {
			u, err := base.Parse(hideMark(actionTerm.ReplaceAllString(t, queryMark)))
			if err != nil {
				continue
			}
			return strings.ReplaceAll(u.String(), hiddenMark, queryMark)
		}
	}
	return ""
}

func findSearchAction(v any) string {
	switch v := v.(type) {
	case []any:
		for _, e := range v {
			if t := findSearchAction(e); t != "" {
				return t
			}
		}
	case map[string]any:
		if hasType(v, "SearchAction") {
			for _, t := range asList(v["target"]) {
				s := str(t)
				if m, ok := t.(map[string]any); ok {
					s = str(m["urlTemplate"])
				}
				if s != "" {
					return s
				}
			}
		}
		for _, k := range []string{"@graph", "potentialAction"} {
			if t := findSearchAction(v[k]); t != "" {
				return t
			}
		}
	}
	return ""
}

// searchNames are the usual names of a search form's text field.
var searchNames = []string{"q", "s", "query", "search", "searchterm", "search_query", "keyword", "keywords", "term", "text", "suche", "suchbegriff", "zoek"}

// searchForm is the result page's address a search form leads to, or
// empty when form is something else or not a GET form.
func searchForm(form *html.Node, base *url.URL) string {
	if m := attr(form, "method"); m != "" && !strings.EqualFold(m, "get") {
		return ""
	}
	action, err := base.Parse(strings.TrimSpace(attr(form, "action")))
	if err != nil {
		return ""
	}
	v, term := url.Values{}, ""
	for _, in := range findAll(form, func(n *html.Node) bool { return n.DataAtom == atom.Input }) {
		name := attr(in, "name")
		switch typ := strings.ToLower(attr(in, "type")); {
		case name == "":
		case typ == "hidden":
			v.Add(name, attr(in, "value"))
		case term == "" && (typ == "search" || ((typ == "" || typ == "text") && slices.Contains(searchNames, strings.ToLower(name)))):
			term = name
		}
	}
	if term == "" {
		return ""
	}
	v.Set(term, hiddenMark)
	action.RawQuery, action.Fragment = v.Encode(), ""
	return strings.ReplaceAll(action.String(), hiddenMark, queryMark)
}

// pageLanguage is the base language a page declares, or empty.
func pageLanguage(doc *html.Node) string {
	n := find(doc, func(n *html.Node) bool { return n.DataAtom == atom.Html })
	if n == nil {
		return ""
	}
	tag, err := language.Parse(strings.TrimSpace(attr(n, "lang")))
	if err != nil {
		return ""
	}
	if b, c := tag.Base(); c == language.Exact {
		return b.String()
	}
	return ""
}
