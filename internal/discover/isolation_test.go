package discover_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/raphi011/mise/internal/discover"
	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/store/storetest"
)

// TestHouseholdIsolation: one household's list of sites does not reach
// another's.
func TestHouseholdIsolation(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		a, b := db.ScopeFor(storetest.NewHousehold(t, db, "a").ID), db.ScopeFor(storetest.NewHousehold(t, db, "b").ID)
		s := discover.New(blog(), discover.Sites(), nil)
		before, err := enabled(ctx, s, b)
		if err != nil {
			t.Fatal(err)
		}

		// Choosing, removing and adding sites.
		if err := s.SaveEnabled(ctx, a, builtin(), []string{"marmiton.org"}); err != nil {
			t.Fatal(err)
		}
		if err := s.Remove(ctx, a, "chefkoch.de"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Add(ctx, a, "blog.example", ""); err != nil {
			t.Fatal(err)
		}
		if got, _ := enabled(ctx, s, a); !slices.Equal(got, []string{"marmiton.org", "blog.example"}) {
			t.Errorf("a: %q", got)
		}
		l, err := s.List(ctx, b)
		if got, _ := enabled(ctx, s, b); err != nil || !slices.Equal(got, before) || len(l.Sites) != len(discover.Sites()) || l.Removed != nil {
			t.Errorf("b changed by a: %+v, %v", l, err)
		}
		// a's site is a's: b cannot preview it, load its photos or remove it.
		if _, _, ok := l.RecipeURL("https://blog.example/pasta-bake/"); ok || l.IsPhoto("https://blog.example/p.jpg") {
			t.Error("b reaches a's site")
		}
		if err := s.Remove(ctx, b, "blog.example"); !errors.Is(err, discover.ErrNotListed) {
			t.Errorf("b removes a's site: %v", err)
		}

		// Both can have the same site; removing one's leaves the other's.
		if _, err := s.Add(ctx, b, "blog.example", ""); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveEnabled(ctx, b, append(builtin(), "blog.example"), nil); err != nil {
			t.Fatal(err)
		}
		if err := s.Remove(ctx, b, "blog.example"); err != nil {
			t.Fatal(err)
		}
		if err := s.Remove(ctx, b, "marmiton.org"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Add(ctx, b, "chefkoch.de", ""); err == nil {
			t.Error("b restored a site only a removed")
		}
		if got, _ := enabled(ctx, s, a); !slices.Equal(got, []string{"marmiton.org", "blog.example"}) {
			t.Errorf("a changed by b: %q", got)
		}
	})
}
