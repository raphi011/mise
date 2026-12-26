package plan

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/raphi011/mise/internal/store"
)

// historyTop is how many recipes History counts one by one.
const historyTop = 10

// HistoryFilter picks from what was cooked. Zero fields don't filter.
type HistoryFilter struct {
	// From and To are days in the household's time zone, both included.
	From, To store.Date
	Recipe   uuid.UUID
	Member   uuid.UUID
	// Limit is how many times to list; the totals count all of them.
	Limit int
}

// Cook is someone who cooks or cooked in the household.
type Cook struct {
	ID   uuid.UUID
	Name string
	// Former is set when they are no longer a member. What they cooked stays
	// under their name.
	Former bool
}

// Cooked is one time a recipe was cooked.
type Cooked struct {
	Recipe Recipe
	Member Cook
	At     time.Time
	// Date is its day in the household's time zone.
	Date store.Date
}

// History is what the household cooked.
type History struct {
	// Cooked are the latest times, newest first.
	Cooked []Cooked
	// Total is how many times there are, whatever the limit.
	Total int
	// ByRecipe are the recipes cooked most, at most historyTop, and Recipes
	// how many there are; ByMember is everyone who cooked.
	ByRecipe []RecipeTimes
	Recipes  int
	ByMember []MemberTimes
}

// RecipeTimes is how often a recipe was cooked.
type RecipeTimes struct {
	Recipe Recipe
	Times  int
}

// MemberTimes is how often a member cooked.
type MemberTimes struct {
	Member Cook
	Times  int
}

// History returns what was cooked. Deleted recipes are left out.
func (s *Service) History(ctx context.Context, sc store.Scoped, f HistoryFilter) (History, error) {
	c, err := s.Calendar(ctx, sc)
	if err != nil {
		return History{}, err
	}
	from := ` FROM cook_events ce
		JOIN recipes r ON r.household_id = ce.household_id AND r.id = ce.recipe_id AND r.deleted_at IS NULL
		JOIN memberships m ON m.household_id = ce.household_id AND m.user_id = ce.user_id
		JOIN users u ON u.id = ce.user_id
		WHERE ce.household_id = ?`
	args := []any{sc.HouseholdID()}
	f.From, f.To = withinReach(f.From), withinReach(f.To)
	if !f.From.IsZero() {
		from, args = from+` AND ce.cooked_at >= ?`, append(args, store.T(f.From.In(c.Location)))
	}
	if !f.To.IsZero() {
		from, args = from+` AND ce.cooked_at < ?`, append(args, store.T(f.To.AddDays(1).In(c.Location)))
	}
	if f.Recipe != uuid.Nil {
		from, args = from+` AND ce.recipe_id = ?`, append(args, f.Recipe)
	}
	if f.Member != uuid.Nil {
		from, args = from+` AND ce.user_id = ?`, append(args, f.Member)
	}

	var rows []struct {
		RecipeID uuid.UUID
		Recipe   string
		UserID   uuid.UUID
		Member   string
		Former   bool
		CookedAt store.Time
	}
	if err := sc.Read().Select(ctx, &rows, `SELECT ce.recipe_id, r.name AS recipe, ce.user_id, u.name AS member, m.removed_at IS NOT NULL AS former, ce.cooked_at`+
		from+` ORDER BY ce.cooked_at DESC, ce.id DESC LIMIT ?`, append(args[:len(args):len(args)], f.Limit)...); err != nil {
		return History{}, fmt.Errorf("plan: history: %w", err)
	}
	var out History
	for _, r := range rows {
		out.Cooked = append(out.Cooked, Cooked{Recipe: Recipe{ID: r.RecipeID, Name: r.Recipe}, Member: Cook{ID: r.UserID, Name: r.Member, Former: r.Former},
			At: r.CookedAt.In(c.Location), Date: store.DateOf(r.CookedAt.In(c.Location))})
	}

	var recipes []struct {
		RecipeID uuid.UUID
		Recipe   string
		Times    int
	}
	if err := sc.Read().Select(ctx, &recipes, `SELECT ce.recipe_id, r.name AS recipe, count(*) AS times`+from+
		` GROUP BY ce.recipe_id, r.name ORDER BY count(*) DESC, max(ce.cooked_at) DESC, ce.recipe_id`, args...); err != nil {
		return History{}, fmt.Errorf("plan: history: %w", err)
	}
	out.Recipes = len(recipes)
	for i, r := range recipes {
		out.Total += r.Times
		if i < historyTop {
			out.ByRecipe = append(out.ByRecipe, RecipeTimes{Recipe: Recipe{ID: r.RecipeID, Name: r.Recipe}, Times: r.Times})
		}
	}
	var members []struct {
		UserID uuid.UUID
		Member string
		Former bool
		Times  int
	}
	if err := sc.Read().Select(ctx, &members, `SELECT ce.user_id, u.name AS member, m.removed_at IS NOT NULL AS former, count(*) AS times`+from+
		` GROUP BY ce.user_id, u.name, m.removed_at ORDER BY count(*) DESC, u.name, ce.user_id`, args...); err != nil {
		return History{}, fmt.Errorf("plan: history: %w", err)
	}
	for _, m := range members {
		out.ByMember = append(out.ByMember, MemberTimes{Member: Cook{ID: m.UserID, Name: m.Member, Former: m.Former}, Times: m.Times})
	}
	return out, nil
}

// withinReach moves days far from any that something was cooked on closer: neither
// database can compare every time that a date can name. The zero Date stays.
func withinReach(d store.Date) store.Date {
	first, last := store.Date{Year: 1900, Month: time.January, Day: 1}, store.Date{Year: 9000, Month: time.January, Day: 1}
	switch {
	case d.IsZero():
		return d
	case d.Before(first):
		return first
	case last.Before(d):
		return last
	}
	return d
}

// Cooks returns the household's members, then those who left and cooked
// something.
func (s *Service) Cooks(ctx context.Context, sc store.Scoped) ([]Cook, error) {
	var rows []struct {
		UserID uuid.UUID
		Name   string
		Former bool
	}
	if err := sc.Read().Select(ctx, &rows, `SELECT m.user_id, u.name, m.removed_at IS NOT NULL AS former
		FROM memberships m JOIN users u ON u.id = m.user_id
		WHERE m.household_id = ? AND (m.removed_at IS NULL OR EXISTS (
			SELECT 1 FROM cook_events ce WHERE ce.household_id = m.household_id AND ce.user_id = m.user_id))
		ORDER BY CASE WHEN m.removed_at IS NULL THEN 0 ELSE 1 END, m.created_at, u.name`, sc.HouseholdID()); err != nil {
		return nil, fmt.Errorf("plan: cooks: %w", err)
	}
	out := make([]Cook, len(rows))
	for i, r := range rows {
		out[i] = Cook{ID: r.UserID, Name: r.Name, Former: r.Former}
	}
	return out, nil
}
