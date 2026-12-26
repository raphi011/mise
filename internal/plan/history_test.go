package plan

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/raphi011/mise/internal/recipes"
	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/store/storetest"
)

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

// told is a history on one line: "date recipe member" for each time.
func told(h History) string {
	var out []string
	for _, c := range h.Cooked {
		s := c.Date.String() + " " + c.Recipe.Name + " " + c.Member.Name
		if c.Member.Former {
			s += " (former)"
		}
		out = append(out, s)
	}
	return strings.Join(out, ", ")
}

func TestHistory(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		e := newEnv(t, db, "home")
		// An hour ahead of UTC in November.
		e.setHousehold(t, "Europe/Vienna", "mon")
		dal, soup := e.recipe(t, "Dal"), e.recipe(t, "Soup")
		admin, member := e.hh.Admin, e.hh.Member
		cook := func(r recipes.Recipe, by uuid.UUID, when string) {
			t.Helper()
			if _, err := e.s.recordCooked(ctx, e.sc, r.ID, by, at(when)); err != nil {
				t.Fatal(err)
			}
		}
		cook(dal, admin, "2026-10-31T22:59:59Z")   // 31 October, 23:59 in Vienna
		cook(soup, member, "2026-10-31T23:00:00Z") // midnight: November
		cook(dal, admin, "2026-11-05T18:00:00Z")
		cook(dal, member, "2026-11-30T22:59:59Z") // the last second of November
		cook(soup, admin, "2026-11-30T23:00:00Z") // December
		gone := e.recipe(t, "Gone")
		cook(gone, admin, "2026-11-06T18:00:00Z")
		if err := e.r.Delete(ctx, e.sc, gone.ID); err != nil {
			t.Fatal(err)
		}

		get := func(f HistoryFilter) History {
			t.Helper()
			if f.Limit == 0 {
				f.Limit = 50
			}
			h, err := e.s.History(ctx, e.sc, f)
			if err != nil {
				t.Fatal(err)
			}
			return h
		}
		names := map[uuid.UUID]string{}
		for _, c := range get(HistoryFilter{}).Cooked {
			names[c.Member.ID] = c.Member.Name
		}
		a, m := names[admin], names[member]
		if a == "" || m == "" {
			t.Fatalf("names %v", names)
		}

		from, to := date("2026-11-01"), date("2026-11-30")
		november := get(HistoryFilter{From: from, To: to})
		if got, want := told(november), "2026-11-30 Dal "+m+", 2026-11-05 Dal "+a+", 2026-11-01 Soup "+m; got != want {
			t.Errorf("November: %s\nwant %s", got, want)
		}
		if november.Total != 3 || len(november.ByRecipe) != 2 || november.ByRecipe[0].Recipe.Name != "Dal" || november.ByRecipe[0].Times != 2 ||
			len(november.ByMember) != 2 || november.ByMember[0].Member.ID != member || november.ByMember[0].Times != 2 {
			t.Errorf("November's totals: %+v", november)
		}
		if got, want := told(get(HistoryFilter{To: date("2026-10-31")})), "2026-10-31 Dal "+a; got != want {
			t.Errorf("until October: %s, want %s", got, want)
		}
		if got, want := told(get(HistoryFilter{From: date("2026-12-01")})), "2026-12-01 Soup "+a; got != want {
			t.Errorf("from December: %s, want %s", got, want)
		}
		if h := get(HistoryFilter{Recipe: dal.ID, Member: admin}); h.Total != 2 || len(h.Cooked) != 2 || len(h.ByMember) != 1 {
			t.Errorf("Dal by the admin: %+v", h)
		}
		// The totals count what the limit leaves out.
		if h := get(HistoryFilter{Limit: 2}); h.Total != 5 || told(h) != "2026-12-01 Soup "+a+", 2026-11-30 Dal "+m {
			t.Errorf("limited: %d, %s", h.Total, told(h))
		}
		if h := get(HistoryFilter{Recipe: gone.ID}); h.Total != 0 || len(h.Cooked) != 0 {
			t.Errorf("a deleted recipe: %+v", h)
		}

		// A member who left keeps their name, as on recipes and notes.
		if err := e.sc.Tx(ctx, func(ctx context.Context, q store.Querier) error {
			_, err := q.Exec(ctx, `UPDATE memberships SET removed_at = ? WHERE household_id = ? AND user_id = ?`, store.T(start), e.hh.ID, member)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if got, want := told(get(HistoryFilter{Member: member, From: from, To: to})), "2026-11-30 Dal "+m+" (former), 2026-11-01 Soup "+m+" (former)"; got != want {
			t.Errorf("a former member: %s, want %s", got, want)
		}
		cooks, err := e.s.Cooks(ctx, e.sc)
		if err != nil || len(cooks) != 2 || cooks[0].Former || !cooks[1].Former {
			t.Errorf("cooks %+v, %v", cooks, err)
		}
	})
}

// Days no database can compare are no limit, or leave nothing.
func TestHistoryFarDays(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		e := newEnv(t, db, "home")
		for _, zone := range []string{"Asia/Tokyo", "America/New_York"} {
			e.setHousehold(t, zone, "mon")
			if _, err := e.s.recordCooked(t.Context(), e.sc, e.recipe(t, "Dal in "+zone).ID, e.hh.Admin, at("2026-11-05T18:00:00Z")); err != nil {
				t.Fatal(err)
			}
		}
		day := func(s string) store.Date {
			if s == "" {
				return store.Date{}
			}
			d, err := store.ParseDate(s)
			if err != nil {
				t.Fatal(err)
			}
			return d
		}
		for _, zone := range []string{"Asia/Tokyo", "America/New_York"} {
			e.setHousehold(t, zone, "mon")
			for _, c := range []struct {
				from, to string
				want     int
			}{
				{"0001-01-01", "", 2}, {"0000-01-01", "", 2}, {"0001-01-01", "9999-12-31", 2}, {"", "9999-12-31", 2},
				{"", "0001-01-01", 0}, {"", "0000-01-01", 0}, {"0000-01-01", "0001-01-01", 0}, {"9999-12-31", "", 0}, {"9999-12-31", "9999-12-31", 0},
			} {
				h, err := e.s.History(t.Context(), e.sc, HistoryFilter{From: day(c.from), To: day(c.to), Limit: 10})
				if err != nil || h.Total != c.want || len(h.Cooked) != c.want {
					t.Errorf("%s, %q to %q: %d, %v; want %d", zone, c.from, c.to, h.Total, err, c.want)
				}
			}
		}
	})
}
