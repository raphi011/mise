package web

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/text/language"

	"github.com/raphi011/mise/internal/auth"
	"github.com/raphi011/mise/internal/plan"
	"github.com/raphi011/mise/internal/store"
)

// How many times get_cooking_history lists.
const (
	historyLimit    = 30
	historyMaxLimit = 200
)

type mcpHistoryIn struct {
	From     string `json:"from,omitempty" jsonschema:"first day, YYYY-MM-DD"`
	To       string `json:"to,omitempty" jsonschema:"last day, YYYY-MM-DD, included"`
	RecipeID string `json:"recipe_id,omitempty" jsonschema:"only this recipe"`
	Member   string `json:"member,omitempty" jsonschema:"only what this member cooked: a name, an id, or \"me\" for the member you act for"`
	Limit    int    `json:"limit,omitempty" jsonschema:"list at most this many times, up to 200 (default 30); the totals count all"`
}

type cookJSON struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Former members left the household.
	Former bool `json:"former,omitempty"`
}

type cookedJSON struct {
	// Date is the day in the household's time zone.
	Date     string    `json:"date"`
	CookedAt time.Time `json:"cooked_at"`
	Recipe   linkJSON  `json:"recipe"`
	Member   cookJSON  `json:"member"`
}

type recipeTimesJSON struct {
	Recipe linkJSON `json:"recipe"`
	Times  int      `json:"times"`
}

type memberTimesJSON struct {
	Member cookJSON `json:"member"`
	Times  int      `json:"times"`
}

type historyJSON struct {
	// Total is how many times something was cooked, Recipes how many
	// different recipes; both count what the limit left out of Cooked.
	Total   int `json:"total"`
	Recipes int `json:"recipes"`
	// More is set when Cooked leaves older times out.
	More   bool         `json:"more"`
	Cooked []cookedJSON `json:"cooked"`
	// MostCooked are up to ten recipes.
	MostCooked []recipeTimesJSON `json:"most_cooked"`
	ByMember   []memberTimesJSON `json:"by_member"`
}

func toCook(c plan.Cook) cookJSON {
	return cookJSON{ID: c.ID.String(), Name: c.Name, Former: c.Former}
}

func (s *Server) doHistory(ctx context.Context, in mcpHistoryIn) (historyJSON, error) {
	sc, err := s.db.Scope(ctx)
	if err != nil {
		return historyJSON{}, err
	}
	f := plan.HistoryFilter{Limit: historyLimit}
	if in.Limit > 0 {
		f.Limit = min(in.Limit, historyMaxLimit)
	}
	wrong := map[string]string{}
	for _, d := range []struct {
		field, value string
		date         *store.Date
	}{{"from", in.From, &f.From}, {"to", in.To, &f.To}} {
		if d.value == "" {
			continue
		}
		if *d.date, err = store.ParseDate(d.value); err != nil {
			wrong[d.field] = "Not a date; use YYYY-MM-DD."
		}
	}
	if len(wrong) == 0 && !f.From.IsZero() && !f.To.IsZero() && f.To.Before(f.From) {
		wrong["to"] = "Before from."
	}
	if in.Member != "" {
		cooks, err := s.plan.Cooks(ctx, sc)
		if err != nil {
			return historyJSON{}, err
		}
		var problem string
		if f.Member, problem = findCook(cooks, in.Member, ctxIdentity(ctx).UserID); problem != "" {
			wrong["member"] = problem
		}
	}
	if len(wrong) > 0 {
		return historyJSON{}, &apiProblem{code: "invalid", message: "Some fields need another look.", fields: wrong}
	}
	if in.RecipeID != "" {
		if f.Recipe, err = mcpID("recipe_id", in.RecipeID); err != nil {
			return historyJSON{}, err
		}
		if _, err := s.recipes.Get(ctx, sc, f.Recipe, ctxIdentity(ctx).UserID); err != nil {
			return historyJSON{}, err
		}
	}

	h, err := s.plan.History(ctx, sc, f)
	if err != nil {
		return historyJSON{}, err
	}
	out := historyJSON{Total: h.Total, Recipes: h.Recipes, More: h.Total > len(h.Cooked),
		Cooked: []cookedJSON{}, MostCooked: []recipeTimesJSON{}, ByMember: []memberTimesJSON{}}
	link := func(r plan.Recipe) linkJSON { return linkJSON{ID: r.ID.String(), Name: r.Name} }
	for _, c := range h.Cooked {
		out.Cooked = append(out.Cooked, cookedJSON{Date: c.Date.String(), CookedAt: c.At, Recipe: link(c.Recipe), Member: toCook(c.Member)})
	}
	for _, r := range h.ByRecipe {
		out.MostCooked = append(out.MostCooked, recipeTimesJSON{Recipe: link(r.Recipe), Times: r.Times})
	}
	for _, m := range h.ByMember {
		out.ByMember = append(out.ByMember, memberTimesJSON{Member: toCook(m.Member), Times: m.Times})
	}
	return out, nil
}

// findCook finds who is meant by a name, an id or "me", or says what is
// wrong. A member called "Me" is found by id.
func findCook(cooks []plan.Cook, who string, me uuid.UUID) (id uuid.UUID, problem string) {
	who = strings.TrimSpace(who)
	if strings.EqualFold(who, "me") {
		return me, ""
	}
	var found, all []string
	for _, c := range cooks {
		all = append(all, fmt.Sprintf("%q (%s)", c.Name, c.ID))
		if c.ID.String() == strings.ToLower(who) {
			return c.ID, ""
		}
		if strings.EqualFold(c.Name, who) {
			id, found = c.ID, append(found, all[len(all)-1])
		}
	}
	switch len(found) {
	case 0:
		return uuid.Nil, "No such member. There are: " + strings.Join(all, ", ") + "."
	case 1:
		return id, ""
	}
	return uuid.Nil, "Several have this name, use an id: " + strings.Join(found, ", ") + "."
}

// historyTool registers get_cooking_history.
func (s *Server) historyTool(srv *mcp.Server, id *auth.Identity, lang language.Tag) {
	addTool(s, srv, id, lang, &mcp.Tool{Name: "get_cooking_history", Title: "Get cooking history",
		Description: "What the household cooked: which recipe, on which day and by whom, newest first, with totals per recipe and member. Days are the household's. Filter by days, recipe or member; for \"in November\" send the month's first and last day. It knows only what was marked as cooked, and not deleted recipes.",
		Annotations: readOnly}, s.doHistory)
}
