package web

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/store/storetest"
)

var (
	moreReads  = []string{"suggest_recipes", "list_tags", "get_recipe_nutrition", "search_web_recipes"}
	moreWrites = []string{
		"import_recipe", "update_meal", "mark_cooked", "set_favourite", "add_recipe_to_list", "update_entry", "clear_cart",
		"create_shopping_list", "rename_shopping_list", "delete_shopping_list",
	}
)

type obj = map[string]any

func TestMCPMoreTools(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		s, srv := startServer(t, db)
		anna, _ := household(t, srv)
		withSites(t, s)

		reader := mcpSession(t, srv.URL, makeToken(t, anna, "reader", "read"))
		names := toolNames(t, reader)
		for _, n := range moreReads {
			if !slices.Contains(names, n) {
				t.Errorf("read token lacks %s", n)
			}
		}
		for _, n := range moreWrites {
			if slices.Contains(names, n) {
				t.Errorf("read token sees %s", n)
			}
			if _, err := reader.CallTool(t.Context(), &mcp.CallToolParams{Name: n, Arguments: obj{}}); err == nil {
				t.Errorf("read token called %s", n)
			}
		}

		cs := mcpSession(t, srv.URL, makeToken(t, anna, "writer", "write"))
		tools, err := cs.ListTools(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		var asks []string
		for _, tool := range tools.Tools {
			if a := tool.Annotations; !a.ReadOnlyHint && (a.DestructiveHint == nil || *a.DestructiveHint) {
				asks = append(asks, tool.Name)
			}
		}
		slices.Sort(asks)
		if got := strings.Join(asks, " "); got != "clear_cart delete_recipe delete_shopping_list remove_entry remove_meal remove_recipe_photo set_recipe_photo update_entry update_recipe" {
			t.Errorf("destructive tools: %s", got)
		}

		var dal, stew recipeJSON
		callTool(t, cs, "create_recipe", obj{"name": "Dal", "servings": 2, "tags": []string{"quick"},
			"ingredients": []obj{{"text": "200 g red lentils"}, {"text": "1 onion"}, {"text": "1 bunch parsley", "optional": true}}}, &dal)
		callTool(t, cs, "create_recipe", obj{"name": "Stew", "servings": 4}, &stew)

		var tags tagsJSON
		callTool(t, cs, "list_tags", obj{}, &tags)
		if len(tags.Tags) != 1 || tags.Tags[0] != (tagJSON{"Quick", 1}) {
			t.Errorf("tags %+v", tags)
		}
		var nut recipeNutritionJSON
		callTool(t, cs, "get_recipe_nutrition", obj{"id": dal.ID}, &nut)
		if nut.Recipe.Name != "Dal" || nut.Of != 2 || nut.Servings != 2 || (nut.PerServing == nil) == (nut.Counted == 2) {
			t.Errorf("nutrition %+v", nut)
		}
		var fav recipeRefJSON
		callTool(t, cs, "set_favourite", obj{"id": dal.ID, "favourite": true}, &fav)
		callTool(t, cs, "get_recipe", obj{"id": dal.ID}, &dal)
		if !dal.Favourite || fav.Recipe.Name != "Dal" {
			t.Errorf("favourite %+v", fav)
		}

		// A recipe changed since it was read is not overwritten.
		var upd recipeJSON
		edit := func(at string) obj {
			return obj{"id": stew.ID, "if_updated_at": at, "recipe": obj{"name": "Stew", "servings": 6}}
		}
		stamp := stew.UpdatedAt.Format("2006-01-02T15:04:05.999999999Z07:00")
		callTool(t, cs, "update_recipe", edit(stamp), &upd)
		if msg := callTool(t, cs, "update_recipe", edit(stamp), nil); !strings.Contains(msg, "changed since") {
			t.Errorf("stale update: %q", msg)
		}
		if msg := callTool(t, cs, "update_recipe", edit("today"), nil); !strings.Contains(msg, "- if_updated_at:") {
			t.Errorf("bad time: %q", msg)
		}

		// Plan.
		var week weekJSON
		callTool(t, cs, "get_plan", obj{}, &week)
		today, _ := store.ParseDate(week.Today)
		tomorrow := today.AddDays(1).String()
		var meal mealJSON
		callTool(t, cs, "plan_meal", obj{"recipe_id": dal.ID, "date": week.Today}, &meal)
		for _, bad := range []obj{
			{"date": "soon", "servings": 9}, {"date": tomorrow, "servings": 101}, {"date": tomorrow, "servings": 9, "recipe_id": "0197a3c0-0000-7000-8000-000000000000"},
		} {
			bad["meal_id"] = meal.ID
			if msg := callTool(t, cs, "update_meal", bad, nil); msg == "" {
				t.Errorf("accepted %v", bad)
			}
		}
		var sugg suggestionsJSON
		callTool(t, cs, "suggest_recipes", obj{}, &sugg)
		if len(sugg.Recipes) != 1 || sugg.Recipes[0].Name != "Stew" {
			t.Errorf("suggestions %+v", sugg)
		}
		var moved mealJSON
		callTool(t, cs, "update_meal", obj{"meal_id": meal.ID, "servings": 5}, &moved)
		if moved.Date != week.Today || moved.Servings != 5 || moved.Recipe.ID != dal.ID {
			t.Errorf("servings only: %+v (a refused update must change nothing)", moved)
		}
		callTool(t, cs, "update_meal", obj{"meal_id": meal.ID, "date": tomorrow, "recipe_id": stew.ID}, &moved)
		if moved.Date != tomorrow || moved.Servings != 5 || moved.Recipe.ID != stew.ID {
			t.Errorf("moved %+v", moved)
		}
		if msg := callTool(t, cs, "mark_cooked", obj{"meal_id": meal.ID}, nil); !strings.Contains(msg, "- date:") {
			t.Errorf("cooked in the future: %q", msg)
		}
		if msg := callTool(t, cs, "mark_cooked", obj{}, nil); msg == "" {
			t.Error("mark_cooked without a target")
		}
		var cooked recipeRefJSON
		callTool(t, cs, "mark_cooked", obj{"recipe_id": dal.ID}, &cooked)
		callTool(t, cs, "update_meal", obj{"meal_id": meal.ID, "date": week.Today}, &moved)
		callTool(t, cs, "mark_cooked", obj{"meal_id": meal.ID}, &cooked)
		if cooked.Recipe.Name != "Stew" {
			t.Errorf("cooked %+v", cooked)
		}

		// Lists.
		var put recipeOnListJSON
		callTool(t, cs, "add_recipe_to_list", obj{"recipe_id": dal.ID, "servings": 4}, &put)
		if len(put.Added) != 2 || put.Added[0].Amount != "400 g" {
			t.Fatalf("on the list %+v", put)
		}
		callTool(t, cs, "add_recipe_to_list", obj{"recipe_id": dal.ID}, &put)
		if len(put.Added) != 0 || len(put.AlreadyThere) != 2 {
			t.Errorf("again %+v", put)
		}
		var list listViewJSON
		callTool(t, cs, "get_shopping_list", obj{}, &list)
		onion := list.Entries[slices.IndexFunc(list.Entries, func(e entryJSON) bool { return strings.EqualFold(e.Name, "onion") })]
		var party listRefJSON
		callTool(t, cs, "create_shopping_list", obj{"name": "Partey"}, &party)
		callTool(t, cs, "rename_shopping_list", obj{"list_id": party.List.ID, "name": "Party"}, &party)
		if party.List.Name != "Party" {
			t.Errorf("renamed %+v", party)
		}
		var e entryJSON
		callTool(t, cs, "update_entry", obj{"entry_id": onion.ID, "note": "red ones"}, &e)
		if e.Note != "red ones" || e.Amount != onion.Amount || e.Category != onion.Category || e.ListID != onion.ListID || e.Name != onion.Name {
			t.Errorf("note only: %+v, was %+v", e, onion)
		}
		callTool(t, cs, "update_entry", obj{"entry_id": onion.ID, "amount": "3", "list_id": party.List.ID, "category": "Veg stand"}, &e)
		if e.Note != "red ones" || e.Amount != "3" || e.Category != "Veg stand" || e.ListID != party.List.ID {
			t.Errorf("updated entry %+v", e)
		}
		callTool(t, cs, "check_entry", obj{"entry_id": onion.ID}, &e)
		var cleared clearedJSON
		callTool(t, cs, "clear_cart", obj{"list_id": party.List.ID}, &cleared)
		if cleared.Removed != 1 || cleared.List.Name != "Party" {
			t.Errorf("cleared %+v", cleared)
		}
		var done mcpDone
		callTool(t, cs, "delete_shopping_list", obj{"list_id": party.List.ID}, &done)
		if msg := callTool(t, cs, "delete_shopping_list", obj{"list_id": list.ID}, nil); !strings.Contains(msg, "Keep at least one list") {
			t.Errorf("last list: %q", msg)
		}
	})
}

func TestMCPWebSearchAndImport(t *testing.T) {
	s, srv := startServer(t, storetest.SQLite(t))
	anna, _ := household(t, srv)
	ss := withSites(t, s)
	cs := mcpSession(t, srv.URL, makeToken(t, anna, "writer", "write"))

	enableSites(t, anna)
	if msg := callTool(t, cs, "search_web_recipes", obj{"query": "tofu"}, nil); !strings.Contains(msg, "no recipe sites") {
		t.Errorf("without sites: %q", msg)
	}
	enableSites(t, anna, "ichkoche.at", "kochbar.test")
	if msg := callTool(t, cs, "search_web_recipes", obj{"query": "to"}, nil); !strings.Contains(msg, "- query:") || ss.searches() != 0 {
		t.Errorf("short query: %q after %d searches", msg, ss.searches())
	}
	var hits webHitsJSON
	callTool(t, cs, "search_web_recipes", obj{"query": "tofu"}, &hits)
	if len(hits.Recipes) != 3 || hits.Recipes[0].Title != "Crispy tofu" || hits.Recipes[0].Stars == 0 || hits.Recipes[0].InLibrary {
		t.Fatalf("hits %+v", hits)
	}
	callTool(t, cs, "search_web_recipes", obj{"query": "boom"}, &hits)
	if len(hits.Unavailable) != 1 || len(hits.Recipes) != 1 {
		t.Errorf("one site down: %+v", hits)
	}

	// Only the plain address of a site's recipe leaves mise.
	link := ss.ich.URL + "/crispy-tofu-rezept-1"
	var imp importJSON
	callTool(t, cs, "import_recipe", obj{"url": link + "?leak=secret#x"}, &imp)
	if imp.URL != link || !strings.HasSuffix(imp.ReviewURL, "/imports/"+imp.ID) || !strings.HasPrefix(imp.ReviewURL, "http") {
		t.Errorf("import %+v", imp)
	}
	anna.get("/imports/"+imp.ID).expect(t, "import page", http.StatusOK)
	if msg := callTool(t, cs, "import_recipe", obj{"url": "ftp://x"}, nil); !strings.Contains(msg, "- url:") {
		t.Errorf("bad link: %q", msg)
	}
	callTool(t, cs, "import_recipe", obj{"url": link}, &imp)
	callTool(t, cs, "import_recipe", obj{"url": link}, &imp)
	if msg := callTool(t, cs, "import_recipe", obj{"url": link}, nil); !strings.Contains(msg, "3 imports") {
		t.Errorf("fourth import: %q", msg)
	}
}

// Every new tool sees and changes its own household only.
func TestMCPMoreToolsIsolation(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		s, srv := startServer(t, db)
		anna, _ := household(t, srv)
		withSites(t, s)
		home := mcpSession(t, srv.URL, makeToken(t, anna, "home", "write"))
		addHousehold(t, db, "Other", "bea")
		bea := newBrowser(t, srv.URL)
		bea.post("/signin", url.Values{"username": {"bea"}, "password": {adminPassword}}).expect(t, "sign in", http.StatusSeeOther)
		other := mcpSession(t, srv.URL, makeToken(t, bea, "other", "write"))

		var started listRefJSON
		callTool(t, other, "create_shopping_list", obj{"name": "List"}, &started)
		var rec, foreign recipeJSON
		callTool(t, home, "create_recipe", obj{"name": "Dal", "servings": 2, "tags": []string{"quick"}, "ingredients": []obj{{"text": "1 onion"}}}, &rec)
		callTool(t, other, "create_recipe", obj{"name": "Bread", "servings": 2, "ingredients": []obj{{"text": "1 kg flour"}}}, &foreign)
		var week weekJSON
		callTool(t, home, "get_plan", obj{}, &week)
		var meal, foreignMeal mealJSON
		callTool(t, home, "plan_meal", obj{"recipe_id": rec.ID, "date": week.Today, "add_to_list": true}, &meal)
		callTool(t, other, "plan_meal", obj{"recipe_id": foreign.ID, "date": week.Today, "add_to_list": true}, &foreignMeal)
		var list, foreignList, after listViewJSON
		callTool(t, home, "get_shopping_list", obj{}, &list)
		callTool(t, other, "get_shopping_list", obj{}, &foreignList)
		var party listRefJSON
		callTool(t, home, "create_shopping_list", obj{"name": "Party"}, &party)
		var e entryJSON
		callTool(t, home, "check_entry", obj{"entry_id": list.Entries[0].ID}, &e)

		for _, c := range []struct {
			tool string
			in   obj
		}{
			{"get_recipe_nutrition", obj{"id": rec.ID}},
			{"set_favourite", obj{"id": rec.ID, "favourite": true}},
			{"mark_cooked", obj{"recipe_id": rec.ID}},
			{"mark_cooked", obj{"meal_id": meal.ID}},
			{"add_recipe_to_list", obj{"recipe_id": rec.ID}},
			{"add_recipe_to_list", obj{"recipe_id": rec.ID, "servings": 3}},
			{"update_meal", obj{"meal_id": meal.ID, "servings": 9}},
			{"update_meal", obj{"meal_id": foreignMeal.ID, "recipe_id": rec.ID}},
			{"update_entry", obj{"entry_id": list.Entries[0].ID, "note": "x"}},
			{"update_entry", obj{"entry_id": foreignList.Entries[0].ID, "list_id": list.ID}},
			{"clear_cart", obj{"list_id": list.ID}},
			{"rename_shopping_list", obj{"list_id": party.List.ID, "name": "Mine"}},
			{"delete_shopping_list", obj{"list_id": party.List.ID}},
		} {
			if msg := callTool(t, other, c.tool, c.in, nil); !strings.Contains(msg, "Not found") {
				t.Errorf("%s %v: %q", c.tool, c.in, msg)
			}
		}
		var tags tagsJSON
		callTool(t, other, "list_tags", obj{}, &tags)
		var sugg suggestionsJSON
		callTool(t, other, "suggest_recipes", obj{}, &sugg)
		if len(tags.Tags) != 0 || len(sugg.Recipes) != 0 {
			t.Errorf("other household sees %+v %+v", tags, sugg)
		}
		// Sites and imports are per household too.
		enableSites(t, anna, "ichkoche.at")
		enableSites(t, bea)
		if msg := callTool(t, other, "search_web_recipes", obj{"query": "tofu"}, nil); !strings.Contains(msg, "no recipe sites") {
			t.Errorf("search with the other household's sites: %q", msg)
		}
		var imp importJSON
		callTool(t, home, "import_recipe", obj{"url": "https://example.com/r"}, &imp)
		bea.get("/imports/"+imp.ID).expect(t, "foreign import", http.StatusNotFound)

		callTool(t, home, "get_shopping_list", obj{}, &after)
		var got recipeJSON
		callTool(t, home, "get_recipe", obj{"id": rec.ID}, &got)
		if len(after.Entries) != 1 || after.Entries[0].Note != "" || got.Favourite {
			t.Errorf("home changed: %+v %+v", after, got)
		}
	})
}
