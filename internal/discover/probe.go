package discover

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/html"

	"github.com/raphi011/mise/internal/ai"
)

// Limits on what adding a site asks of it.
const (
	probeTimeout  = 25 * time.Second
	maxSearches   = 3
	maxPhotoHosts = 5
)

// tryWords are terms most recipe sites have results for: one in every
// language, then one in the site's.
func tryWords(lang string) [2]string {
	word, ok := map[string]string{"de": "kuchen", "fr": "poulet", "it": "pollo", "es": "pollo", "nl": "kip"}[lang]
	if !ok {
		word = "chicken"
	}
	return [2]string{"pasta", word}
}

// probe finds out how to search the site at host and tries it: the site
// is only usable when its search answers and recipes can be read from its
// results. searchURL is the result page's address when the admin gave it.
// Errors are FieldErrors unless ctx ended.
func (s *Service) probe(ctx context.Context, host, searchURL string) (siteRow, error) {
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	var found []addedSite
	if searchURL != "" {
		u, ok := searchAddress(searchURL, host)
		if !ok {
			return siteRow{}, FieldErrors{"search_url": "sites.error.searchURL"}
		}
		found = []addedSite{{kind: kindPage, search: u}}
	}

	// The home page tells the site's language and its search.
	doc, base := s.home(ctx, host)
	if err := parent.Err(); err != nil {
		return siteRow{}, err
	}
	var lang string
	switch {
	case doc != nil && onDomain(base.Host, host):
		lang = pageLanguage(doc)
		if searchURL == "" {
			found = searches(doc, base, host)
		}
	case searchURL != "":
	case doc != nil:
		return siteRow{}, FieldErrors{"site": "sites.error.moved"}
	default:
		return siteRow{}, FieldErrors{"site": "sites.error.unreachable"}
	}
	if len(found) == 0 {
		return siteRow{}, FieldErrors{"search_url": "sites.error.noSearch"}
	}

	answered := false
	for _, st := range found {
		st.host = host
		hits, ok := s.try(ctx, st, tryWords(lang))
		answered = answered || ok
		if len(hits) > 0 {
			return siteRow{
				SearchKind: st.kind,
				SearchURL:  strings.ReplaceAll(st.search.String(), hiddenMark, queryMark),
				Language:   lang,
				PhotoHosts: strings.Join(photoHosts(hits, host), " "),
			}, nil
		}
	}
	switch {
	case parent.Err() != nil:
		return siteRow{}, parent.Err()
	case answered:
		return siteRow{}, FieldErrors{"search_url": "sites.error.noResults"}
	}
	return siteRow{}, FieldErrors{"search_url": "sites.error.searchFailed"}
}

// try searches st for words and returns what it finds; answered reports
// whether the site answered every search. A page that lists the same for every
// word does not search: a form handled by a script often leads back to the
// home page.
func (s *Service) try(ctx context.Context, st addedSite, words [2]string) (hits []Hit, answered bool) {
	var pages [][]string
	for _, word := range words {
		u, kind := st.SearchURL(word, 1)
		f, err := s.fetcher.Fetch(ctx, u, kind)
		if err != nil {
			return nil, false
		}
		res, err := st.read(f, 1, func(string) bool { return true })
		if err != nil {
			return nil, false
		}
		hits = append(hits, res.Hits...)
		var links []string
		for _, h := range res.Hits {
			links = append(links, h.URL)
		}
		slices.Sort(links)
		pages = append(pages, links)
	}
	if slices.Equal(pages[0], pages[1]) {
		return nil, true
	}
	return hits, true
}

// home fetches and parses the home page of the site at host, with or
// without "www."; nil when neither can be fetched.
func (s *Service) home(ctx context.Context, host string) (*html.Node, *url.URL) {
	for _, h := range []string{host, "www." + host} {
		f, err := s.fetcher.Fetch(ctx, "https://"+h+"/", ai.KindPage)
		if err != nil {
			continue
		}
		if doc, err := parseHTML(f); err == nil {
			return doc, f.URL
		}
	}
	return nil, nil
}

// photoHosts are the hosts off the site its hits' photos come from. They
// are the only ones Photo then fetches for the site.
func photoHosts(hits []Hit, host string) []string {
	var out []string
	seen := map[string]bool{}
	for _, h := range hits {
		u, err := url.Parse(h.Photo)
		if err != nil || u.Host == "" || u.Port() != "" || onDomain(u.Host, host) || seen[u.Host] {
			continue
		}
		seen[u.Host] = true
		if out = append(out, strings.ToLower(u.Host)); len(out) == maxPhotoHosts {
			break
		}
	}
	return out
}
