package photos

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// Wikimedia Commons' API: https://commons.wikimedia.org/w/api.php. Its
// robot policy (https://wikitech.wikimedia.org/wiki/Robot_policy) allows
// one request at a time and fewer than five a second, asks for a break
// after a slow one, and for pictures in its standard sizes.
const (
	// thumbWidth and fullWidth are standard sizes.
	thumbWidth = 500
	fullWidth  = 1920

	slowRequest = time.Second
	slowPause   = 5 * time.Second
	// searchRetries is how often a busy search is asked again.
	searchRetries = 1
	searchBreak   = 2 * time.Minute
)

// wikimedia searches Commons. Its search engine is often too busy to
// answer; then the files are taken that are named or filed like the query.
func (s *Service) wikimedia(ctx context.Context, q Query) ([]Photo, time.Duration, error) {
	select {
	case s.wikiAPI <- struct{}{}:
		defer func() { <-s.wikiAPI }()
	case <-ctx.Done():
		return nil, 0, ErrUnavailable
	}
	s.mu.Lock()
	skip := s.cfg.Now().Before(s.searchBusy)
	s.mu.Unlock()
	if !skip {
		for try := range searchRetries + 1 {
			photos, err := s.commons(ctx, url.Values{"generator": {"search"}, "gsrnamespace": {"6"}, "gsrlimit": {"40"},
				"gsrsearch": {q.Text + " filetype:bitmap"}})
			if !errors.Is(err, errSearchBusy) {
				return photos[:min(len(photos), MaxPhotos)], cacheTTL, err
			}
			if try < searchRetries {
				if err := wait(ctx, 4*s.cfg.Pause); err != nil {
					return nil, 0, err
				}
			}
		}
		s.mu.Lock()
		s.searchBusy = s.cfg.Now().Add(searchBreak)
		s.mu.Unlock()
	}
	name := capital(q.Text)
	filed, err := s.commons(ctx, url.Values{"generator": {"categorymembers"}, "gcmtitle": {"Category:" + name},
		"gcmtype": {"file"}, "gcmlimit": {"50"}})
	if err != nil {
		return nil, 0, err
	}
	if len(filed) < MaxPhotos {
		named, err := s.commons(ctx, url.Values{"generator": {"allimages"}, "gaiprefix": {name}, "gailimit": {"50"}, "gaiminsize": {"100000"}})
		if err != nil && len(filed) == 0 {
			return nil, 0, err
		}
		for _, p := range named {
			if !slices.ContainsFunc(filed, func(o Photo) bool { return o.ID == p.ID }) {
				filed = append(filed, p)
			}
		}
		landscapeFirst(filed)
	}
	return filed[:min(len(filed), MaxPhotos)], makeshiftTTL, nil
}

// capital is the query as Commons' names begin: with a capital letter.
func capital(q string) string {
	r, n := utf8.DecodeRuneInString(q)
	return string(unicode.ToUpper(r)) + q[n:]
}

var errSearchBusy = errors.New("photos: Wikimedia's search is busy")

type commonsPage struct {
	PageID    int64
	Title     string
	Index     int
	ImageInfo []struct {
		URL            string
		ThumbURL       string
		DescriptionURL string
		Width, Height  int
		Mime           string
		ExtMetadata    map[string]struct{ Value any }
	}
}

// commons runs one query of the API that generates files and returns those
// that can be used.
func (s *Service) commons(ctx context.Context, params url.Values) ([]Photo, error) {
	params.Set("action", "query")
	params.Set("format", "json")
	params.Set("formatversion", "2")
	params.Set("prop", "imageinfo")
	params.Set("iiprop", "url|size|mime|extmetadata")
	params.Set("iiurlwidth", strconv.Itoa(thumbWidth))
	params.Set("iiextmetadatafilter", "License|LicenseShortName|LicenseUrl|Artist|Attribution|Restrictions|NonFree|Categories")

	now := s.cfg.Now()
	s.mu.Lock()
	busy, next := now.Before(s.wikiBusy), s.wikiNext
	s.mu.Unlock()
	if busy {
		return nil, ErrBusy
	}
	if err := wait(ctx, time.Until(next)); err != nil {
		return nil, ErrUnavailable
	}
	start := time.Now()
	body, retry, err := s.get(ctx, s.cfg.WikimediaAPI+"?"+params.Encode())
	pause := s.cfg.Pause
	if time.Since(start) > slowRequest {
		pause = slowPause
	}
	s.mu.Lock()
	s.wikiNext = time.Now().Add(pause)
	if errors.Is(err, ErrBusy) {
		s.wikiBusy = now.Add(retry)
	}
	s.mu.Unlock()
	if errors.Is(err, ErrKey) {
		return nil, ErrUnavailable // there is no key; it refused the request
	}
	if err != nil {
		return nil, err
	}
	var answer struct {
		Error struct{ Code string }
		Query struct{ Pages []commonsPage }
	}
	if json.Unmarshal(body, &answer) != nil {
		return nil, ErrUnavailable
	}
	switch code := answer.Error.Code; {
	case strings.HasPrefix(code, "cirrussearch"):
		return nil, errSearchBusy
	case code == "ratelimited" || code == "maxlag":
		s.mu.Lock()
		s.wikiBusy = now.Add(time.Minute)
		s.mu.Unlock()
		return nil, ErrBusy
	case code != "":
		return nil, ErrUnavailable
	}
	pages := answer.Query.Pages
	slices.SortStableFunc(pages, func(a, b commonsPage) int { return cmp.Compare(a.Index, b.Index) })
	photos := []Photo{}
	for _, p := range pages {
		if photo, ok := s.commonsPhoto(p); ok {
			photos = append(photos, photo)
		}
	}
	landscapeFirst(photos)
	return photos, nil
}

// freeLicense matches the codes of licences that allow use and changes with
// at most a credit: CC0, public domain, CC BY and CC BY-SA. Others, like
// the GFDL, ask for more than a line under the photo.
var freeLicense = regexp.MustCompile(`^(cc0|cc-zero|pd|pd-.+|cc-pd.*|cc-by(-sa)?-\d(\.\d)?(-[a-z]{2,4})?)$`)

// notPhoto matches names and categories of pictures that are not photos of
// food. They are the best there is to go by.
var notPhoto = regexp.MustCompile(`(?i)\b(maps?|karte|diagrams?|diagramm|logos?|icons?|charts?|coats? of arms|wappen|flags?|drawings?|zeichnung(en)?|paintings?|gemälde|` +
	`illustrations?|engravings?|sketch(es)?|posters?|plakate?|advertisements?|labels?|book covers?|cookbooks?|menus?|speisekarten?|recipe cards?|screenshots?|stamps?|manuscripts?|` +
	`scans?|clip ?art|cartoons?|portraits?|people|persons?|selfies?|signs|text|AI-generated|generated by)\b`)

func (s *Service) commonsPhoto(p commonsPage) (Photo, bool) {
	if p.PageID == 0 || len(p.ImageInfo) == 0 {
		return Photo{}, false
	}
	info := p.ImageInfo[0]
	meta := func(name string) string {
		v, _ := info.ExtMetadata[name].Value.(string)
		return v
	}
	name := strings.TrimPrefix(p.Title, "File:")
	title := strings.TrimSuffix(name, path.Ext(name))
	license := strings.ToLower(meta("License"))
	switch {
	case info.Mime != "image/jpeg" && info.Mime != "image/png" && info.Mime != "image/webp",
		!usable(info.Width, info.Height), !freeLicense.MatchString(license),
		meta("NonFree") != "" && meta("NonFree") != "false", meta("Restrictions") != "",
		notPhoto.MatchString(title), slices.ContainsFunc(strings.Split(meta("Categories"), "|"), notPhoto.MatchString):
		return Photo{}, false
	}
	out := Photo{ID: "wikimedia-" + strconv.FormatInt(p.PageID, 10), Width: info.Width, Height: info.Height,
		Thumb: withoutQuery(info.ThumbURL), Full: withoutQuery(info.URL)}
	if info.Width > fullWidth {
		// Large originals are left to those who need them.
		if full := strings.Replace(out.Thumb, "/"+strconv.Itoa(thumbWidth)+"px-", "/"+strconv.Itoa(fullWidth)+"px-", 1); full != out.Thumb {
			out.Full = full
		}
	}
	if !s.imageURL(out.Thumb) || !s.imageURL(out.Full) {
		return Photo{}, false
	}
	author, authorURL := commonsAuthor(meta("Attribution"), meta("Artist"))
	c := &out.Credit
	c.Source, c.Title, c.PageURL = Wikimedia.Name(), shorten(title, maxTitle), https(info.DescriptionURL)
	c.Author, c.AuthorURL = author, authorURL
	c.License, c.LicenseURL = shorten(meta("LicenseShortName"), maxTitle), https(meta("LicenseUrl"))
	if strings.HasPrefix(license, "cc-by") && (c.Author == "" || c.License == "" || c.LicenseURL == "" || c.PageURL == "") {
		return Photo{}, false // it can't be credited as the licence asks
	}
	return out, true
}

func withoutQuery(address string) string {
	before, _, _ := strings.Cut(address, "?")
	return before
}

// https is an address of a link, always with https, or "".
func https(address string) string {
	if strings.HasPrefix(address, "//") {
		address = "https:" + address
	}
	if rest, ok := strings.CutPrefix(address, "http://"); ok {
		address = "https://" + rest
	}
	if u, err := url.Parse(address); err != nil || u.Scheme != "https" || u.Host == "" {
		return ""
	}
	return address
}

// commonsAuthor is whom to credit: as the file asks for it (Attribution),
// else its Artist. That is wiki text, at times with whole boxes and licences
// in it: what doesn't look like a name is "".
func commonsAuthor(attribution, artist string) (name, link string) {
	a := readCredit(artist)
	if strings.TrimSpace(attribution) != "" {
		if want := readCredit(attribution); want.text != "" {
			if utf8.RuneCountInString(want.text) > maxAuthor {
				return "", "" // cut, it would not be what they ask for
			}
			return want.text, cmp.Or(want.link(want.text), a.link(want.text))
		}
	}
	if a.table || utf8.RuneCountInString(a.text) > maxAuthor {
		return "", ""
	}
	return a.text, a.link(a.text)
}

// credit is what a bit of HTML says.
type credit struct {
	text  string
	table bool
	links []struct{ text, href string }
}

// userPage matches the addresses of authors' pages on wikis and Flickr.
var userPage = regexp.MustCompile(`^https://([a-z0-9-]+\.)*(wiki[a-z]+\.org/wiki/([a-z-]+:)*(User|Benutzer|Benutzerin|Utilisateur|Utilisatrice|Usuario|Usuaria|Utente|Gebruiker):|flickr\.com/)`)

// link is the page of the author name: a link with just that text, else one
// to a user's page. Others lead to places, licences and the like.
func (c credit) link(name string) string {
	var user string
	for _, l := range c.links {
		if l.text == name {
			return l.href
		}
		if user == "" && userPage.MatchString(l.href) {
			user = l.href
		}
	}
	return user
}

// blocks are the elements that stand on lines of their own.
var blocks = map[atom.Atom]bool{atom.P: true, atom.Div: true, atom.Br: true, atom.Hr: true, atom.Ul: true, atom.Ol: true, atom.Li: true,
	atom.Dl: true, atom.Dt: true, atom.Dd: true, atom.Table: true, atom.Tr: true, atom.Td: true, atom.Th: true, atom.Caption: true, atom.Blockquote: true,
	atom.H1: true, atom.H2: true, atom.H3: true, atom.H4: true, atom.H5: true, atom.H6: true, atom.Figure: true, atom.Figcaption: true}

// readCredit reads the text of a bit of HTML and its links to pages that
// exist.
func readCredit(fragment string) credit {
	var c credit
	z := html.NewTokenizer(strings.NewReader(fragment))
	var b strings.Builder
	var skip bool // inside a style or script, whose content is one text
	href, from := "", 0
	clean := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	closeLink := func() {
		if href != "" {
			c.links = append(c.links, struct{ text, href string }{clean(b.String()[from:]), href})
		}
		href = ""
	}
	for {
		kind := z.Next()
		if kind == html.ErrorToken {
			closeLink()
			c.text = clean(b.String())
			return c
		}
		t := z.Token()
		if kind == html.TextToken {
			if !skip {
				b.WriteString(t.Data)
			}
			continue
		}
		skip = kind == html.StartTagToken && (t.DataAtom == atom.Style || t.DataAtom == atom.Script)
		if blocks[t.DataAtom] {
			b.WriteByte(' ')
		}
		if t.DataAtom == atom.Table {
			c.table = true
		}
		if t.DataAtom != atom.A {
			continue
		}
		closeLink()
		from = b.Len()
		for _, a := range t.Attr {
			if a.Key == "href" && !strings.Contains(a.Val, "redlink=1") {
				href = https(a.Val)
			}
		}
	}
}
