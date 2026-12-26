package discover

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"golang.org/x/text/language"

	"github.com/raphi011/mise/internal/i18n"
	"github.com/raphi011/mise/internal/store"
)

// MaxAdded is how many sites a household can add to the built-in ones:
// every search asks each site that is on.
const MaxAdded = 20

// ErrNotListed: the site is not on the household's list.
var ErrNotListed = errors.New("discover: site not on the household's list")

// FieldErrors maps the add form's fields ("site", "search_url") to what is
// wrong with them.
type FieldErrors map[string]i18n.Key

func (e FieldErrors) Error() string {
	var parts []string
	for f, k := range e {
		parts = append(parts, f+": "+string(k))
	}
	slices.Sort(parts)
	return "discover: invalid input: " + strings.Join(parts, ", ")
}

// Fields returns the messages by field.
func (e FieldErrors) Fields() map[string]i18n.Key { return e }

// SiteSetting is a site on a household's list.
type SiteSetting struct {
	Site Site
	// Enabled reports whether the household searches the site.
	Enabled bool
	// Added marks a site the household added, rather than a built-in one.
	Added bool
}

// List is a household's list of recipe sites.
type List struct {
	// Sites are the sites on the list: the built-in ones in their order,
	// then the household's own, oldest first.
	Sites []SiteSetting
	// Removed names the built-in sites the household took off its list.
	Removed []string
}

// Enabled are the sites the household searches.
func (l List) Enabled() []Site {
	var out []Site
	for _, st := range l.Sites {
		if st.Enabled {
			out = append(out, st.Site)
		}
	}
	return out
}

// has reports whether the site called name is on the list.
func (l List) has(name string) bool {
	return slices.ContainsFunc(l.Sites, func(st SiteSetting) bool { return st.Site.Name() == name })
}

// canAdd returns FieldErrors when the site called name cannot be added to
// the list.
func (l List) canAdd(name string) error {
	if l.has(name) {
		return FieldErrors{"site": "sites.error.duplicate"}
	}
	added := 0
	for _, st := range l.Sites {
		if st.Added {
			added++
		}
	}
	if added >= MaxAdded {
		return FieldErrors{"site": "sites.error.tooMany"}
	}
	return nil
}

// RecipeURL reports whether rawURL is a recipe page of a site on the list,
// and returns it in the form search results use, with the site's name.
// Only such pages are previewed, so the preview cannot fetch arbitrary
// pages.
func (l List) RecipeURL(rawURL string) (link, site string, ok bool) {
	u, ok := httpURL(rawURL)
	if !ok {
		return "", "", false
	}
	for _, st := range l.Sites {
		if link, ok := st.Site.RecipeURL(u); ok {
			return link, st.Site.Name(), true
		}
	}
	return "", "", false
}

// IsPhoto reports whether rawURL is on the photo host of a site on the
// list, the only photos Service.Photo serves.
func (l List) IsPhoto(rawURL string) bool {
	u, ok := httpURL(rawURL)
	return ok && slices.ContainsFunc(l.Sites, func(st SiteSetting) bool { return st.Site.PhotoHost(u.Host) })
}

func httpURL(raw string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	return u, err == nil && (u.Scheme == "https" || u.Scheme == "http")
}

// siteRow is a stored deviation from the built-in list: a choice for a
// built-in site, or (with a kind) a site the household added.
type siteRow struct {
	Site       string
	Enabled    bool
	Removed    bool
	SearchKind string
	SearchURL  string
	Language   string
	PhotoHosts string
}

// List returns the household's sites. A built-in site is on the list
// unless it was removed, and searched by default when it is in the
// household's default language, until an admin saves a choice for it.
func (s *Service) List(ctx context.Context, sc store.Scoped) (List, error) {
	return s.list(ctx, sc.Read(), sc)
}

func (s *Service) list(ctx context.Context, q store.Reader, sc store.Scoped) (List, error) {
	lang, err := householdLanguage(ctx, q, sc)
	if err != nil {
		return List{}, err
	}
	var rows []siteRow
	if err := q.Select(ctx, &rows, `SELECT site, enabled, removed, search_kind, search_url, language, photo_hosts
		FROM household_recipe_sites WHERE household_id = ? ORDER BY created_at, site`, sc.HouseholdID()); err != nil {
		return List{}, fmt.Errorf("discover: site settings: %w", err)
	}
	var out List
	byName := map[string]siteRow{}
	for _, r := range rows {
		byName[r.Site] = r
	}
	for _, st := range s.builtin {
		r, chosen := byName[st.Name()]
		switch {
		case r.Removed:
			out.Removed = append(out.Removed, st.Name())
		case chosen:
			out.Sites = append(out.Sites, SiteSetting{Site: st, Enabled: r.Enabled})
		default:
			out.Sites = append(out.Sites, SiteSetting{Site: st, Enabled: byDefault(st, lang)})
		}
	}
	for _, r := range rows {
		// A site that has since become built in is read by its own reader.
		if r.SearchKind == "" || s.builtinNamed(r.Site) != nil {
			continue
		}
		st, err := newAddedSite(r)
		if err != nil {
			return List{}, err
		}
		out.Sites = append(out.Sites, SiteSetting{Site: st, Enabled: r.Enabled, Added: true})
	}
	return out, nil
}

func householdLanguage(ctx context.Context, q store.Reader, sc store.Scoped) (string, error) {
	var lang string
	if err := q.Get(ctx, &lang, `SELECT default_language FROM households WHERE id = ?`, sc.HouseholdID()); err != nil {
		return "", fmt.Errorf("discover: household language: %w", err)
	}
	return lang, nil
}

// builtinNamed is the built-in site called name, or nil.
func (s *Service) builtinNamed(name string) Site {
	for _, st := range s.builtin {
		if st.Name() == name {
			return st
		}
	}
	return nil
}

// isHostOf reports whether host, without "www.", is a built-in site's: its
// name or the host of its recipe pages. Others on its domain, such as
// blog.giallozafferano.it, are different sites.
func isHostOf(st Site, host string) bool {
	if host == st.Name() {
		return true
	}
	h, ok := st.(interface{ host() string })
	return ok && host == strings.TrimPrefix(h.host(), "www.")
}

func (s cardSite) host() string { return s.recipeHost }

func (s wordPress) host() string { return s.base.Host }

func (s ichkoche) host() string { return s.base.Host }

// SaveEnabled makes the household search those of the listed sites that are
// named in on, and not the other listed ones. listed are the sites the
// admin chose from; the rest of the list, such as a site added since, stays
// as it is. Every choice is kept, also one that matches the default, so the
// listed sites no longer follow the household's language.
func (s *Service) SaveEnabled(ctx context.Context, sc store.Scoped, listed, on []string) error {
	now := store.T(s.now())
	return sc.Tx(ctx, func(ctx context.Context, q store.Querier) error {
		if err := sc.LockHousehold(ctx, q); err != nil {
			return err
		}
		l, err := s.list(ctx, q.Reader, sc)
		if err != nil {
			return err
		}
		for _, st := range l.Sites {
			name := st.Site.Name()
			if !slices.Contains(listed, name) {
				continue
			}
			if _, err := q.Exec(ctx, `
				INSERT INTO household_recipe_sites (household_id, site, enabled, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?)
				ON CONFLICT (household_id, site) DO UPDATE SET enabled = excluded.enabled, updated_at = excluded.updated_at`,
				sc.HouseholdID(), name, slices.Contains(on, name), now, now); err != nil {
				return fmt.Errorf("discover: save site settings: %w", err)
			}
		}
		return nil
	})
}

// Add puts a site on the household's list, turned on, and returns its
// name. site is its address in any form; searchURL, usually empty, is its
// result page with {query} for the search term. A built-in site comes back
// with its own reader. Any other is asked for its search first and is only
// added when that finds recipes; otherwise FieldErrors tell why not.
func (s *Service) Add(ctx context.Context, sc store.Scoped, site, searchURL string) (string, error) {
	site, searchURL = strings.TrimSpace(site), strings.TrimSpace(searchURL)
	if searchURL == "" && strings.Contains(site, queryMark) {
		searchURL = site
	}
	host, err := siteHost(site)
	if err != nil {
		return "", FieldErrors{"site": "sites.error.host"}
	}
	for _, st := range s.builtin {
		if isHostOf(st, host) {
			return st.Name(), s.restore(ctx, sc, st)
		}
	}
	name := displayName(host)
	l, err := s.List(ctx, sc)
	if err != nil {
		return "", err
	}
	if err := l.canAdd(name); err != nil {
		return "", err
	}
	// Asking the site takes seconds, so it happens outside a transaction.
	r, err := s.probe(ctx, host, searchURL)
	if err != nil {
		return "", err
	}
	now := store.T(s.now())
	err = sc.Tx(ctx, func(ctx context.Context, q store.Querier) error {
		// Other requests may have added sites while this one asked its.
		if err := sc.LockHousehold(ctx, q); err != nil {
			return err
		}
		l, err := s.list(ctx, q.Reader, sc)
		if err != nil {
			return err
		}
		if err := l.canAdd(name); err != nil {
			return err
		}
		_, err = q.Exec(ctx, `INSERT INTO household_recipe_sites
				(household_id, site, enabled, removed, search_kind, search_url, language, photo_hosts, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			sc.HouseholdID(), name, true, false, r.SearchKind, r.SearchURL, r.Language, r.PhotoHosts, now, now)
		return err
	})
	if err != nil {
		return "", err
	}
	return name, nil
}

// restore puts a removed built-in site back on the list, turned on.
func (s *Service) restore(ctx context.Context, sc store.Scoped, st Site) error {
	now := store.T(s.now())
	return sc.Tx(ctx, func(ctx context.Context, q store.Querier) error {
		n, err := q.Exec(ctx, `UPDATE household_recipe_sites SET removed = ?, enabled = ?, updated_at = ?
			WHERE household_id = ? AND site = ? AND removed = ?`, false, true, now, sc.HouseholdID(), st.Name(), true)
		if err != nil {
			return fmt.Errorf("discover: restore site: %w", err)
		}
		if rows, err := n.RowsAffected(); err != nil {
			return err
		} else if rows == 0 {
			return FieldErrors{"site": "sites.error.duplicate"}
		}
		return nil
	})
}

// Remove takes the site called name off the household's list. A built-in
// site stays off until it is added again.
func (s *Service) Remove(ctx context.Context, sc store.Scoped, name string) error {
	now := store.T(s.now())
	return sc.Tx(ctx, func(ctx context.Context, q store.Querier) error {
		if err := sc.LockHousehold(ctx, q); err != nil {
			return err
		}
		l, err := s.list(ctx, q.Reader, sc)
		if err != nil {
			return err
		}
		if !l.has(name) {
			return ErrNotListed
		}
		if s.builtinNamed(name) == nil {
			_, err = q.Exec(ctx, `DELETE FROM household_recipe_sites WHERE household_id = ? AND site = ?`, sc.HouseholdID(), name)
		} else {
			_, err = q.Exec(ctx, `
				INSERT INTO household_recipe_sites (household_id, site, enabled, removed, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?)
				ON CONFLICT (household_id, site) DO UPDATE SET enabled = excluded.enabled, removed = excluded.removed, updated_at = excluded.updated_at`,
				sc.HouseholdID(), name, false, true, now, now)
		}
		if err != nil {
			return fmt.Errorf("discover: remove site: %w", err)
		}
		return nil
	})
}

// byDefault reports whether site is searched when no admin chose: when
// it is in the household's language.
func byDefault(site Site, householdLang string) bool {
	tag, err := language.Parse(householdLang)
	if err != nil {
		return false
	}
	hb, _ := tag.Base()
	sb, _ := site.Language().Base()
	return hb == sb
}
