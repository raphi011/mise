package discover_test

import (
	"context"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/raphi011/mise/internal/discover"
	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/store/storetest"
)

// enabled names the sites the household searches.
func enabled(ctx context.Context, s *discover.Service, sc store.Scoped) ([]string, error) {
	l, err := s.List(ctx, sc)
	var names []string
	for _, st := range l.Enabled() {
		names = append(names, st.Name())
	}
	return names, err
}

// builtin names the built-in sites.
func builtin() []string {
	var names []string
	for _, st := range discover.Sites() {
		names = append(names, st.Name())
	}
	return names
}

// setLanguage changes a household's default language.
func setLanguage(t *testing.T, db *store.DB, id uuid.UUID, lang string) {
	t.Helper()
	if err := db.System().Tx(t.Context(), func(ctx context.Context, q store.Querier) error {
		_, err := q.Exec(ctx, `UPDATE households SET default_language = ? WHERE id = ?`, lang, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// TestSiteSettings: sites in the household's language are searched until an
// admin saves a choice, which then holds whatever the language. A save
// changes only the sites it lists.
func TestSiteSettings(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		hh := storetest.NewHousehold(t, db, "home") // default language "en"
		sc := db.ScopeFor(hh.ID)
		s := discover.New(&fakeFetcher{}, discover.Sites(), nil)

		english := []string{"bbcgoodfood.com", "recipetineats.com", "smittenkitchen.com", "minimalistbaker.com", "justonecookbook.com", "omnivorescookbook.com"}
		if got, err := enabled(ctx, s, sc); err != nil || !slices.Equal(got, english) {
			t.Fatalf("default: %q, %v", got, err)
		}
		l, err := s.List(ctx, sc)
		if err != nil || len(l.Sites) != len(discover.Sites()) || l.Removed != nil {
			t.Fatalf("list: %+v, %v", l, err)
		}

		// Without a saved choice the sites follow the household's language.
		german := []string{"chefkoch.de", "ichkoche.at", "gutekueche.de", "eatsmarter.de", "emmikochteinfach.de", "eat-this.org"}
		setLanguage(t, db, hh.ID, "de")
		if got, _ := enabled(ctx, s, sc); !slices.Equal(got, german) {
			t.Errorf("in German: %q, want %q", got, german)
		}
		setLanguage(t, db, hh.ID, "en")

		// Turn off a default site and turn on two others, on a page that did
		// not list one of the sites.
		on := []string{"chefkoch.de", "recipetineats.com", "smittenkitchen.com", "minimalistbaker.com", "justonecookbook.com", "marmiton.org", "unknown.example"}
		listed := slices.DeleteFunc(append(builtin(), "unknown.example"), func(n string) bool { return n == "omnivorescookbook.com" })
		if err := s.SaveEnabled(ctx, sc, listed, on); err != nil {
			t.Fatal(err)
		}
		want := []string{"chefkoch.de", "recipetineats.com", "smittenkitchen.com", "minimalistbaker.com", "justonecookbook.com", "omnivorescookbook.com", "marmiton.org"}
		if got, _ := enabled(ctx, s, sc); !slices.Equal(got, want) {
			t.Errorf("after save: %q, want %q", got, want)
		}

		// Every saved choice stays when the language changes, those equal to
		// the old default too; only the site not listed follows it.
		setLanguage(t, db, hh.ID, "de")
		want = slices.DeleteFunc(want, func(n string) bool { return n == "omnivorescookbook.com" })
		if got, _ := enabled(ctx, s, sc); !slices.Equal(got, want) {
			t.Errorf("in German after save: %q, want %q", got, want)
		}

		// Saving everything off is kept too.
		if err := s.SaveEnabled(ctx, sc, builtin(), nil); err != nil {
			t.Fatal(err)
		}
		if got, _ := enabled(ctx, s, sc); len(got) != 0 {
			t.Errorf("all off: %q", got)
		}
	})
}
