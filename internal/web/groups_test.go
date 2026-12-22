package web

import (
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/store/storetest"
	"github.com/raphi011/mise/internal/ui"
)

// beanBowl is an editor submission with two groups after an ingredient
// without one.
func beanBowl() url.Values {
	return url.Values{
		"name": {"Bean bowl"}, "servings": {"2"},
		"ing_key":    {"n1", "g1", "n2", "n3", "g2", "n4", "n5"},
		"ing_amount": {"400 g", "", "2 tbsp", "1 tbsp", "", "200 g", "1 tbsp"},
		"ing_name":   {"Black beans", "Dressing", "Lime juice", "Olive oil", "Topping", "Feta", "Olive oil"},
		"step":       {"Toss the black beans with the lime juice."}, "step_timer": {""},
	}
}

var (
	editorNameRe = regexp.MustCompile(`name="ing_name"[^>]* value="([^"]*)"`)
	editorKeyRe  = regexp.MustCompile(`name="ing_key" value="([^"]*)"`)
	groupPartRe  = regexp.MustCompile(`<h3 class="ingredient-group"[^>]*>([^<]*)</h3>|class="ingredient__name">\s*([^<]*?)\s*<|class="cook-ings__row"><span>\s*([^<]*?)\s*<`)
)

// editorRows lists the editor's rows as "Name", headings as "# Name".
func editorRows(body string) []string {
	body, _, _ = strings.Cut(body, `<template id="group-template">`)
	names, keys := editorNameRe.FindAllStringSubmatch(body, -1), editorKeyRe.FindAllStringSubmatch(body, -1)
	var out []string
	for i, m := range names {
		if strings.HasPrefix(keys[i][1], "g") {
			out = append(out, "# "+m[1])
		} else {
			out = append(out, m[1])
		}
	}
	return out
}

// shownRows lists a page's ingredients the same way.
func shownRows(body string) []string {
	var out []string
	for _, m := range groupPartRe.FindAllStringSubmatch(body, -1) {
		if m[1] != "" {
			out = append(out, "# "+m[1])
		} else {
			out = append(out, m[2]+m[3])
		}
	}
	return out
}

func wantRows(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s: rows %q, want %q", what, got, want)
	}
}

func TestIngredientGroupPages(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		_, srv := startServer(t, db)
		anna, _ := household(t, srv)
		id := createRecipe(t, anna, beanBowl())
		want := []string{"Black beans", "# Dressing", "Lime juice", "Olive oil", "# Topping", "Feta", "Olive oil"}

		page := anna.open("/recipes/"+id+"?servings=4").expect(t, "recipe", http.StatusOK).body
		wantRows(t, "recipe page", shownRows(page), want...)
		if !strings.Contains(page, "800 g") || !strings.Contains(page, `aria-labelledby="ingredient-group-1"`) {
			t.Errorf("recipe page not scaled or labelled:\n%.4000s", page)
		}
		wantRows(t, "cook mode", shownRows(anna.open("/recipes/"+id+"/cook").expect(t, "cook", http.StatusOK).body), want...)
		wantRows(t, "editor", editorRows(anna.open("/recipes/"+id+"/edit").expect(t, "editor", http.StatusOK).body), want...)

		anna.post("/recipes/"+id+"/share", nil).expect(t, "share", http.StatusSeeOther)
		_, shared := newBrowser(t, srv.URL).rawGet(publicLink(t, anna.get("/recipes/"+id+"/menu").body))
		wantRows(t, "public page", shownRows(shared), want...)
		if !strings.Contains(shared, `data-ingredient-group="Dressing"`) || !strings.Contains(shared, `"400 g Black beans","2 tbsp Lime juice"`) {
			t.Errorf("public page has no groups for importers:\n%.4000s", shared)
		}

		// Toggling an ingredient in a group works as before.
		anna.post(toggleFor(t, page, "Feta"), url.Values{"on": {"true"}}).expect(t, "toggle", http.StatusSeeOther)
		if groc := anna.get("/groceries").body; !strings.Contains(groc, "Feta") {
			t.Error("toggled ingredient not on the list")
		}

		// A recipe without groups has no trace of them.
		flat := createRecipe(t, anna, stickyTofu())
		anna.post("/recipes/"+flat+"/share", nil).expect(t, "share", http.StatusSeeOther)
		_, shared = newBrowser(t, srv.URL).rawGet(publicLink(t, anna.get("/recipes/"+flat+"/menu").body))
		if strings.Contains(shared, "ingredient-group") || strings.Contains(anna.open("/recipes/"+flat).body, "ingredient-group") {
			t.Error("ungrouped recipe shows a group")
		}
	})
}

func TestIngredientGroupEditor(t *testing.T) {
	_, srv := startServer(t, storetest.SQLite(t))
	anna, _ := household(t, srv)
	do := func(action string, form url.Values) []string {
		t.Helper()
		form.Set("action", action)
		return editorRows(anna.post("/recipes", form).expect(t, action, http.StatusOK).body)
	}
	for _, tc := range []struct {
		action string
		want   []string
	}{
		{"add-group", []string{"Black beans", "# Dressing", "Lime juice", "Olive oil", "# Topping", "Feta", "Olive oil", "# "}},
		// Ingredients move by one row, past a heading into the next group.
		{"up:n2", []string{"Black beans", "Lime juice", "# Dressing", "Olive oil", "# Topping", "Feta", "Olive oil"}},
		{"down:n3", []string{"Black beans", "# Dressing", "Lime juice", "# Topping", "Olive oil", "Feta", "Olive oil"}},
		{"up:n1", []string{"Black beans", "# Dressing", "Lime juice", "Olive oil", "# Topping", "Feta", "Olive oil"}},
		{"down:n5", []string{"Black beans", "# Dressing", "Lime juice", "Olive oil", "# Topping", "Feta", "Olive oil"}},
		// Headings take their ingredients along.
		{"up:g2", []string{"Black beans", "# Topping", "Feta", "Olive oil", "# Dressing", "Lime juice", "Olive oil"}},
		{"down:g1", []string{"Black beans", "# Topping", "Feta", "Olive oil", "# Dressing", "Lime juice", "Olive oil"}},
		{"down:g2", []string{"Black beans", "# Dressing", "Lime juice", "Olive oil", "# Topping", "Feta", "Olive oil"}},
		{"up:g1", []string{"# Dressing", "Black beans", "Lime juice", "Olive oil", "# Topping", "Feta", "Olive oil"}},
		// Removing a heading keeps its ingredients.
		{"remove:g2", []string{"Black beans", "# Dressing", "Lime juice", "Olive oil", "Feta", "Olive oil"}},
		{"remove:g1", []string{"Black beans", "Lime juice", "Olive oil", "# Topping", "Feta", "Olive oil"}},
	} {
		wantRows(t, tc.action, do(tc.action, beanBowl()), tc.want...)
	}

	// Saving: a rename, a heading left blank, one without ingredients.
	id := createRecipe(t, anna, beanBowl())
	form := beanBowl()
	form["ing_name"][1], form["ing_name"][4] = "Lime dressing", ""
	form["ing_key"] = append(form["ing_key"], "g3")
	form["ing_amount"] = append(form["ing_amount"], "")
	form["ing_name"] = append(form["ing_name"], "Empty")
	anna.post("/recipes/"+id+"/edit", form).expect(t, "save", http.StatusSeeOther)
	page := anna.open("/recipes/" + id).body
	wantRows(t, "saved", shownRows(page), "Black beans", "# Lime dressing", "Lime juice", "Olive oil", "Feta", "Olive oil")
	if n := strings.Count(page, `class="list ingredients"`); n != 3 {
		t.Errorf("%d lists, want one per group", n)
	}
	wantRows(t, "reopened", editorRows(anna.open("/recipes/"+id+"/edit").body), "Black beans", "# Lime dressing", "Lime juice", "Olive oil", "# ", "Feta", "Olive oil")

	form = beanBowl()
	form["ing_name"][1] = strings.Repeat("x", 81)
	if res := anna.post("/recipes", form).expect(t, "long group", http.StatusUnprocessableEntity); !strings.Contains(res.body, `id="ing-error-g1"`) || strings.Contains(res.body, `id="ing-error-n2"`) {
		t.Errorf("group error not on its heading:\n%.6000s", res.body)
	}
}

func TestIngredientGroupsAPI(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		_, srv := startServer(t, db)
		anna, _ := household(t, srv)
		token := makeToken(t, anna, "agent", "write")
		api := apiClient{t: t, base: srv.URL, token: token}
		type m = map[string]any
		groups := func(v map[string]any) (ids, groups []string) {
			for _, i := range v["ingredients"].([]any) {
				ing := i.(m)
				ids, groups = append(ids, ing["id"].(string)), append(groups, ing["group"].(string))
			}
			return ids, groups
		}

		created := api.want(api.do("POST", "/api/v1/recipes", m{"name": "Bean bowl", "servings": 2, "ingredients": []any{
			"400 g beans", m{"name": "lime juice", "amount": "2 tbsp", "group": "Dressing"}, m{"name": "oil", "amount": "1 tbsp", "group": "Dressing"},
		}}), http.StatusCreated).json(t)
		path := "/api/v1/recipes/" + created["id"].(string)
		ids, got := groups(created)
		wantRows(t, "created", got, "", "Dressing", "Dressing")

		// A client that does not know groups sends ids back: they stay. An
		// empty group removes one; new ingredients start without.
		put := func(ings ...any) []string {
			t.Helper()
			_, got := groups(api.want(api.do("PUT", path, m{"name": "Bean bowl", "servings": 2, "ingredients": ings}), http.StatusOK).json(t))
			return got
		}
		wantRows(t, "ids only", put(m{"id": ids[0], "name": "beans"}, m{"id": ids[1], "name": "lime juice"}, m{"id": ids[2], "name": "oil"}, "1 onion"), "", "Dressing", "Dressing", "")
		wantRows(t, "regrouped", put(m{"id": ids[0], "name": "beans", "group": "Bowl"}, m{"id": ids[1], "name": "lime juice", "group": ""}, m{"id": ids[2], "name": "oil"}), "Bowl", "", "Dressing")

		long := api.want(api.do("PUT", path, m{"name": "Bean bowl", "servings": 2, "ingredients": []any{m{"name": "oil", "group": strings.Repeat("x", 81)}}}), http.StatusUnprocessableEntity).json(t)
		if long["error"].(m)["fields"].(m)["ingredients.0.group"] == nil {
			t.Errorf("long group: %v", long)
		}

		// The MCP tools do the same.
		cs := mcpSession(t, srv.URL, token)
		var rec recipeJSON
		callTool(t, cs, "update_recipe", m{"id": created["id"], "recipe": m{"name": "Bean bowl", "servings": 2, "ingredients": []m{
			{"id": ids[0], "text": "400 g beans"}, {"id": ids[2], "text": "1 tbsp oil", "group": ""}, {"text": "20 g feta", "group": "Topping"},
		}}}, &rec)
		var viaMCP []string
		for _, ing := range rec.Ingredients {
			viaMCP = append(viaMCP, ing.Group)
		}
		wantRows(t, "MCP update", viaMCP, "Bowl", "", "Topping")

		wantRows(t, "plain lines", put("400 g beans", "1 tbsp oil"), "", "")
	})
}

// TestImportKeepsGroups imports a grouped recipe from its public link, as
// another mise server does, through the review and the editor.
func TestImportKeepsGroups(t *testing.T) {
	_, srv := startImportServer(t, storetest.SQLite(t))
	anna, _ := household(t, srv)
	id := createRecipe(t, anna, beanBowl())
	anna.post("/recipes/"+id+"/share", nil).expect(t, "share", http.StatusSeeOther)
	link := srv.URL + strings.TrimPrefix(publicLink(t, anna.get("/recipes/"+id+"/menu").body), srv.URL)

	job := startImport(t, anna, link)
	review := waitForPage(t, anna, ui.ImportHref(job), "Review import")
	if strings.Count(review, "import-table__group") != 2 || !strings.Contains(review, "Dressing") {
		t.Errorf("review shows no groups:\n%.6000s", review)
	}
	want := []string{"Black beans", "# Dressing", "Lime juice", "Olive oil", "# Topping", "Feta", "Olive oil"}
	wantRows(t, "import in editor", editorRows(anna.get("/recipes/new?import="+job).expect(t, "editor", http.StatusOK).body), want...)
	res := anna.post(ui.ImportHref(job)+"/save", nil).expect(t, "save", http.StatusSeeOther)
	wantRows(t, "imported", shownRows(anna.get(res.location).body), want...)
}
