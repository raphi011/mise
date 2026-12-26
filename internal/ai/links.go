package ai

import (
	"bytes"
	"net/url"
	"regexp"
	"strings"

	"golang.org/x/net/html"

	"github.com/raphi011/mise/internal/recipes"
)

// links are the web addresses an import's sources contain. The server
// fetches a draft's photo, so an address the model gives counts only if a
// source has it: a page can't have the model write data into a new one.
type links struct {
	bases []*url.URL
	seen  map[string]bool
	// credits are those of the photos that need one, by address.
	credits map[string]*recipes.PhotoCredit
}

var (
	webAddress = regexp.MustCompile(`https?://[^\s"'<>\\]+`)
	// jsonEscapes undoes the escapes JSON in scripts uses in addresses.
	jsonEscapes = strings.NewReplacer(`\/`, `/`, `\u002F`, `/`, `\u002f`, `/`, `\u0026`, `&`)
)

// add records the addresses in content, HTML or plain text, found at base
// (nil for pasted text).
func (l *links) add(base *url.URL, content []byte) {
	if base != nil {
		l.bases = append(l.bases, base)
	}
	z := html.NewTokenizer(bytes.NewReader(content))
	for {
		switch z.Next() {
		case html.ErrorToken:
			return
		case html.TextToken:
			l.addText(string(z.Text()))
		case html.StartTagToken, html.SelfClosingTagToken:
			for more := true; more; {
				var val []byte
				_, val, more = z.TagAttr()
				v := string(val)
				l.addText(v)
				l.addURL(v, base)
				// srcset: addresses and sizes, separated by commas.
				for f := range strings.FieldsSeq(v) {
					l.addURL(strings.TrimRight(f, ","), base)
				}
			}
		}
	}
}

func (l *links) addText(s string) {
	for _, u := range webAddress.FindAllString(jsonEscapes.Replace(s), -1) {
		l.addURL(u, nil)
		l.addURL(strings.TrimRight(u, ".,;:!?)]}"), nil)
	}
}

func (l *links) addURL(raw string, base *url.URL) {
	if u := absoluteURL(html.UnescapeString(raw), base); u != "" {
		if l.seen == nil {
			l.seen = map[string]bool{}
		}
		l.seen[u] = true
	}
}

// credit records who to credit for the photo at address.
func (l *links) credit(address string, c *recipes.PhotoCredit) {
	if c == nil {
		return
	}
	if l.credits == nil {
		l.credits = map[string]*recipes.PhotoCredit{}
	}
	l.credits[address] = c
}

// find returns the source address raw stands for, as absolute URL, or "".
func (l *links) find(raw string) string {
	raw = html.UnescapeString(raw)
	for _, base := range append([]*url.URL{nil}, l.bases...) {
		if u := absoluteURL(raw, base); l.seen[u] {
			return u
		}
	}
	return ""
}
