package web

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/store/storetest"
)

func TestMCPCookingHistory(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		_, srv := startServer(t, db)
		anna, _ := household(t, srv)
		addHousehold(t, db, "Other", "bea")
		bea := newBrowser(t, srv.URL)
		bea.post("/signin", url.Values{"username": {"bea"}, "password": {adminPassword}}).expect(t, "sign in", http.StatusSeeOther)
		writer := mcpSession(t, srv.URL, makeToken(t, anna, "writer", "write"))
		reader := mcpSession(t, srv.URL, makeToken(t, anna, "reader", "read"))
		other := mcpSession(t, srv.URL, makeToken(t, bea, "other", "write"))
		if !slices.Contains(toolNames(t, reader), "get_cooking_history") {
			t.Fatal("a read token lacks get_cooking_history")
		}

		var dal, stew recipeJSON
		callTool(t, writer, "create_recipe", obj{"name": "Dal", "servings": 2}, &dal)
		callTool(t, writer, "create_recipe", obj{"name": "Stew", "servings": 2}, &stew)
		var got historyJSON
		callTool(t, reader, "get_cooking_history", obj{}, &got)
		if got.Total != 0 || got.More || got.Cooked == nil {
			t.Errorf("before cooking: %+v", got)
		}
		for _, r := range []string{dal.ID, stew.ID, dal.ID} {
			callTool(t, writer, "mark_cooked", obj{"recipe_id": r}, nil)
		}
		var week weekJSON
		callTool(t, reader, "get_plan", obj{}, &week)
		today, _ := store.ParseDate(week.Today)

		callTool(t, reader, "get_cooking_history", obj{"limit": 2, "from": week.Today, "to": week.Today, "member": "me"}, &got)
		if got.Total != 3 || got.Recipes != 2 || !got.More || len(got.Cooked) != 2 || got.Cooked[0].Date != week.Today ||
			got.MostCooked[0].Recipe.Name != "Dal" || got.MostCooked[0].Times != 2 || len(got.ByMember) != 1 || got.ByMember[0].Times != 3 {
			t.Errorf("history %+v", got)
		}
		me := got.Cooked[0].Member
		for _, who := range []string{me.ID, strings.ToUpper(me.Name)} {
			callTool(t, reader, "get_cooking_history", obj{"member": who, "recipe_id": stew.ID}, &got)
			if got.Total != 1 || got.Cooked[0].Recipe.ID != stew.ID {
				t.Errorf("stew by %s: %+v", who, got)
			}
		}
		callTool(t, reader, "get_cooking_history", obj{"to": today.AddDays(-1).String()}, &got)
		if got.Total != 0 {
			t.Errorf("until yesterday: %+v", got)
		}

		for want, in := range map[string]obj{
			"- from:": {"from": "November"}, "- to:": {"from": "2026-11-30", "to": "2026-11-01"},
			"- member: No such member. There are: \"" + me.Name: {"member": "nobody"}, "- recipe_id:": {"recipe_id": "Dal"},
		} {
			if msg := callTool(t, reader, "get_cooking_history", in, nil); !strings.Contains(msg, want) {
				t.Errorf("%v: %q, want %q", in, msg, want)
			}
		}

		// Nothing of it reaches another household.
		if msg := callTool(t, other, "get_cooking_history", obj{"recipe_id": dal.ID}, nil); !strings.Contains(msg, "Not found") {
			t.Errorf("another household's recipe: %q", msg)
		}
		if msg := callTool(t, other, "get_cooking_history", obj{"member": me.ID}, nil); !strings.Contains(msg, "No such member") || strings.Contains(msg, me.ID) {
			t.Errorf("another household's member: %q", msg)
		}
		callTool(t, other, "get_cooking_history", obj{}, &got)
		if got.Total != 0 || len(got.Cooked)+len(got.MostCooked)+len(got.ByMember) != 0 {
			t.Errorf("another household sees %+v", got)
		}
	})
}
