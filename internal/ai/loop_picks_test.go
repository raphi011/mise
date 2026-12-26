package ai_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"golang.org/x/text/language"

	"github.com/raphi011/mise/internal/ai"
	"github.com/raphi011/mise/internal/groceries"
	"github.com/raphi011/mise/internal/store"
)

var allTools = ai.Permissions{FetchPage: true, SearchItems: true, CreateItem: true}

// draftOf runs a loop whose model submits r right away.
func draftOf(t *testing.T, e *importEnv, in ai.LoopInput, r map[string]any) ai.Draft {
	t.Helper()
	if in.Text == "" {
		in.Text = "x"
	}
	in.Lang = language.English
	d, _, err := e.s.RunLoop(t.Context(), e.sc, script(t, calls("create_recipe", r)), in)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// TestLoopPicksBeatPartialMatches: the server's exact match may rest on
// part of a line only, so the model's pick wins there, for the user to
// check.
func TestLoopPicksBeatPartialMatches(t *testing.T) {
	storetestEach(t, func(t *testing.T, e, _ *importEnv, _ string) {
		e.item(t, "Tomatoes", "Canned tomatoes", "Pepper", "Bell pepper", "Milk", "Coconut milk", "Chicken", "Chicken breast", "Sunflower oil", "Vegetable oil")
		for _, tc := range []struct {
			line, pick, item string
			match            ai.Match
		}{
			{"400 g tomatoes, canned", "Canned tomatoes", "Canned tomatoes", ai.MatchCheck},
			{"1 pepper, red, sliced", "Bell pepper", "Bell pepper", ai.MatchCheck},
			{"200 ml milk (coconut)", "Coconut milk", "Coconut milk", ai.MatchCheck},
			{"2 chicken, breast only", "Chicken breast", "Chicken breast", ai.MatchCheck},
			{"2 tbsp sunflower or vegetable oil", "Vegetable oil", "Vegetable oil", ai.MatchCheck},
			{"400 g tomatoes (1 can)", "Canned tomatoes", "Canned tomatoes", ai.MatchCheck},
			{"400 g tomatoes, canned", "Tomatoes", "Tomatoes", ai.MatchExact},
			// Nothing was dropped: the line is the item's name.
			{"400 g tomatoes", "Canned tomatoes", "Tomatoes", ai.MatchExact},
			// A new item never replaces an exact match.
			{"400 g tomatoes, canned", "Tinned tomatoes", "Tomatoes", ai.MatchExact},
		} {
			r := recipe("R", ingredient{tc.line, tc.pick, ""})
			r["new_items"] = []map[string]any{{"name": "Tinned tomatoes", "category": ""}}
			d := draftOf(t, e, ai.LoopInput{Perms: allTools}, r)
			if ing := d.Ingredients[0]; ing.ItemName != tc.item || ing.Match != tc.match || ing.ItemID == nil || *ing.ItemID != e.items[tc.item] {
				t.Errorf("%q picking %q: %+v, want %s %s", tc.line, tc.pick, ing, tc.item, tc.match)
			}
		}
	})
}

// TestLoopImageURL: the server fetches the photo, so its address must be
// one the source had, not one the model wrote.
func TestLoopImageURL(t *testing.T) {
	storetestEach(t, func(t *testing.T, e, _ *importEnv, base string) {
		page := `<a href="https://site.example/x">x</a><img src="/img/tofu.jpg"><img srcset="https://cdn.example/w_300,h_200/a.jpg 300w, https://cdn.example/b.jpg?w=6&amp;h=4 600w">
			<div style="background:url('https://cdn.example/bg.jpg')"></div>
			<script type="application/json">{"image":"https:\/\/cdn.example\/json.jpg?a=1\u0026b=2"}</script>`
		for _, tc := range []struct{ html, text, give, want string }{
			{page, "", "/img/tofu.jpg", base + "/img/tofu.jpg"},
			{page, "", base + "/img/tofu.jpg", base + "/img/tofu.jpg"},
			{page, "", "https://cdn.example/w_300,h_200/a.jpg", "https://cdn.example/w_300,h_200/a.jpg"},
			{page, "", "https://cdn.example/b.jpg?w=6&amp;h=4", "https://cdn.example/b.jpg?w=6&h=4"},
			{page, "", "https://cdn.example/b.jpg?w=6&h=4", "https://cdn.example/b.jpg?w=6&h=4"},
			{page, "", "https://cdn.example/bg.jpg", "https://cdn.example/bg.jpg"},
			{page, "", "https://cdn.example/json.jpg?a=1&b=2", "https://cdn.example/json.jpg?a=1&b=2"},
			{page, "", "/img/tofu.jpg?items=Onion,Soy+sauce", ""},
			{page, "", "https://cdn.example/b.jpg?w=6&h=4&items=Onion", ""},
			{page, "", "https://cdn.example/b.jpg", ""},
			{page, "", "https://evil.example/Onion.jpg", ""},
			{"", "Photo: https://cdn.example/p.jpg.", "https://cdn.example/p.jpg", "https://cdn.example/p.jpg"},
			{"", "Photo: https://cdn.example/p.jpg.", "https://cdn.example/p.jpg?Onion", ""},
		} {
			in := ai.LoopInput{HTML: tc.html, Text: tc.text, Perms: allTools}
			if tc.html != "" {
				in.SourceURL = base + "/tofu"
			}
			r := recipe("R", ingredient{"1 onion", "", ""})
			r["image_url"] = tc.give
			if d := draftOf(t, e, in, r); d.ImageURL != tc.want {
				t.Errorf("image %q: %q, want %q", tc.give, d.ImageURL, tc.want)
			}
		}

		// A page fetched on the way counts, relative to its own address.
		r := recipe("R", ingredient{"1 onion", "", ""})
		r["image_url"] = "http://cdn.example/print.jpg"
		m := script(t, calls("fetch_page", map[string]any{"url": "/photo"}), calls("create_recipe", r))
		d, _, err := e.s.RunLoop(t.Context(), e.sc, m, ai.LoopInput{SourceURL: base + "/tofu", Text: "x", Lang: language.English, Perms: allTools})
		if err != nil || d.ImageURL != "http://cdn.example/print.jpg" {
			t.Errorf("fetched page's image %q, %v", d.ImageURL, err)
		}
	})
}

func TestLoopShowsCategories(t *testing.T) {
	storetestEach(t, func(t *testing.T, e, _ *importEnv, _ string) {
		cat, err := e.g.CreateCategory(t.Context(), e.sc, groceries.NewCategory{Name: "Sauces", Color: groceries.Colors[0]})
		if err != nil {
			t.Fatal(err)
		}
		exec(t, e, `UPDATE items SET category_id = ? WHERE household_id = ? AND id = ?`, cat.ID, e.hh.ID, e.items["Soy sauce"])
		m := script(t, says("No recipe.", ai.StopEnd))
		_, _, _ = e.s.RunLoop(t.Context(), e.sc, m, ai.LoopInput{Text: "x", Perms: ai.DefaultPermissions})
		if want := "<<<ITEMS\n## Sauces\nSoy sauce\n## No category\nFirm tofu\nOnion\nITEMS>>>"; !strings.Contains(m.reqs[0].Messages[0].Text, want) {
			t.Errorf("first turn %q, want %q", m.reqs[0].Messages[0].Text, want)
		}

		e.item(t, manyNames(200, 40)...)
		m = script(t, calls("search_items", map[string]any{"queries": []string{"soy"}}), says("No recipe.", ai.StopEnd))
		_, _, _ = e.s.RunLoop(t.Context(), e.sc, m, ai.LoopInput{Text: "x", Perms: ai.DefaultPermissions})
		if got := lastResults(m.reqs[1])[0].Content; got != `[{"query":"soy","items":[{"name":"Soy sauce","category":"Sauces"}]}]` {
			t.Errorf("search result %s", got)
		}
	})
}

// TestLoopLenientInput covers servers that don't enforce the schemas.
func TestLoopLenientInput(t *testing.T) {
	storetestEach(t, func(t *testing.T, e, _ *importEnv, _ string) {
		noNew := allTools
		noNew.CreateItem = false
		for _, tc := range []struct {
			perms    ai.Permissions
			newItems any
			item     string
		}{
			{allTools, []any{"Citrus"}, "Citrus"},
			{allTools, "Citrus", "Citrus"},
			{allTools, map[string]any{"name": "Citrus"}, "Citrus"},
			{allTools, []any{7, nil, []any{}, map[string]any{"name": 3}, map[string]any{"name": "Citrus", "category": 5}}, "Citrus"},
			{allTools, 7, "Kumquat"},
			{allTools, nil, "Kumquat"},
			{noNew, []any{"Citrus"}, "Kumquat"},
			{noNew, 7, "Kumquat"},
		} {
			r := recipe("R", ingredient{"1 kumquat", "Citrus", ""})
			r["new_items"] = tc.newItems
			if d := draftOf(t, e, ai.LoopInput{Perms: tc.perms}, r); d.Ingredients[0].ItemName != tc.item || d.Ingredients[0].Match != ai.MatchNew {
				t.Errorf("new_items %v: %+v", tc.newItems, d.Ingredients[0])
			}
		}

		e.item(t, manyNames(200, 40)...)
		for _, queries := range []any{"tofu", []any{"tofu", 7}} {
			m := script(t, calls("search_items", map[string]any{"queries": queries}), says("No recipe.", ai.StopEnd))
			_, _, _ = e.s.RunLoop(t.Context(), e.sc, m, ai.LoopInput{Text: "x", Perms: allTools})
			if r := lastResults(m.reqs[1])[0]; r.IsError || !strings.Contains(r.Content, "Firm tofu") {
				t.Errorf("queries %v: %+v", queries, r)
			}
		}
	})
}

// TestLoopListLimit: Ollama's context window is often small, so it gets a
// shorter list.
func TestLoopListLimit(t *testing.T) {
	storetestEach(t, func(t *testing.T, e, _ *importEnv, _ string) {
		e.item(t, manyNames(200, 20)...) // some 6 KB
		for provider, search := range map[ai.Provider]bool{ai.ProviderOllama: true, ai.ProviderOpenAI: false} {
			if err := e.s.SaveSettings(t.Context(), e.sc, e.hh.Admin, ai.SettingsInput{Enabled: true, Provider: provider,
				Endpoint: "http://localhost:1/v1", Model: "m", Permissions: ai.DefaultPermissions}); err != nil {
				t.Fatal(err)
			}
			m := script(t, says("No recipe.", ai.StopEnd))
			_, _, _ = e.s.RunLoop(t.Context(), e.sc, m, ai.LoopInput{Text: "x", Perms: ai.DefaultPermissions})
			if slices.Contains(toolNames(m.reqs[0]), "search_items") != search || strings.Contains(m.reqs[0].Messages[0].Text, "<<<ITEMS") == search {
				t.Errorf("%s: tools %v", provider, toolNames(m.reqs[0]))
			}
		}
	})
}

// TestLoopItemDeletedMeanwhile: a pick deleted while the model was
// thinking is matched by name instead.
func TestLoopItemDeletedMeanwhile(t *testing.T) {
	storetestEach(t, func(t *testing.T, e, _ *importEnv, _ string) {
		m := script(t, func(req ai.Request) ai.Response {
			exec(t, e, `DELETE FROM items WHERE household_id = ? AND id = ?`, e.hh.ID, e.items["Soy sauce"])
			return calls("create_recipe", recipe("R", ingredient{"2 tbsp shoyu", "Soy sauce", ""}, ingredient{"2 scallions", "Onion", ""}))(req)
		})
		d, _, err := e.s.RunLoop(t.Context(), e.sc, m, ai.LoopInput{Text: "x", Lang: language.English, Perms: allTools})
		if err != nil {
			t.Fatal(err)
		}
		if ing := d.Ingredients[0]; ing.ItemID != nil || ing.ItemName != "Shoyu" {
			t.Errorf("deleted item still picked: %+v", ing)
		}
		if ing := d.Ingredients[1]; ing.ItemName != "Onion" || ing.Match != ai.MatchCheck {
			t.Errorf("other pick %+v", ing)
		}
	})
}

func TestLoopCapsSearchResults(t *testing.T) {
	storetestEach(t, func(t *testing.T, e, _ *importEnv, _ string) {
		e.item(t, manyNames(200, 60)...)
		queries := []string{"tofu"}
		for range 79 {
			queries = append(queries, "filler")
		}
		m := script(t, calls("search_items", map[string]any{"queries": queries}), says("No recipe.", ai.StopEnd))
		_, _, _ = e.s.RunLoop(t.Context(), e.sc, m, ai.LoopInput{Text: "x", Perms: allTools})
		r := lastResults(m.reqs[1])[0]
		if r.IsError || len(r.Content) > ai.MaxToolResult || len(r.Content) < ai.MaxToolResult/2 || !json.Valid([]byte(r.Content)) {
			t.Errorf("%d bytes, error %v", len(r.Content), r.IsError)
		}
		if !strings.Contains(r.Content, "Firm tofu") || !strings.HasSuffix(r.Content, `{"query":"filler","items":[],"skipped":true}]`) {
			t.Errorf("results %.100s … %s", r.Content, r.Content[max(0, len(r.Content)-100):])
		}
	})
}

func manyNames(n, pad int) []string {
	var out []string
	for i := range n {
		out = append(out, fmt.Sprintf("Filler %03d %s", i, strings.Repeat("x", pad)))
	}
	return out
}

func exec(t *testing.T, e *importEnv, query string, args ...any) {
	t.Helper()
	if err := e.sc.Tx(t.Context(), func(ctx context.Context, q store.Querier) error {
		_, err := q.Exec(ctx, query, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
