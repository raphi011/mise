package ai_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/raphi011/mise/internal/ai"
	"github.com/raphi011/mise/internal/groceries"
	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/store/storetest"
)

// These tests run whole imports against a simulated model server, to keep
// the number of round trips down: each one costs seconds with a real
// model, everything mise does itself milliseconds. TestImportRoundTrips
// -v prints tokens and time by phase.

// latency is how long the simulated model takes. The numbers are
// assumptions for comparing versions of mise, not measurements of a model.
type latency struct {
	name string
	// overhead is a round trip without its tokens.
	overhead time.Duration
	// prefill and output are tokens per second.
	prefill, output float64
	// prefixCache: only input that the last request did not have is read.
	prefixCache bool
	// thinking is the hidden output of each turn, in tokens.
	thinking int
	provider ai.Provider
}

var latencies = []latency{
	{"hosted", 1500 * time.Millisecond, 5000, 60, false, 150, ai.ProviderOpenAI},
	{"local", 200 * time.Millisecond, 400, 25, true, 0, ai.ProviderOllama},
}

// timeScale shortens the simulated latency.
const timeScale = 0.001

// fakeTurn is one round trip. sim is its simulated time, wall the real one.
type fakeTurn struct {
	in, out, calls int
	sim, wall      time.Duration
}

// fakeLLM is an OpenAI-compatible server whose model imports bakePage: it
// looks up what it was not given, then submits the recipe.
type fakeLLM struct {
	t        *testing.T
	newItems bool
	lat      latency
	mu       sync.Mutex
	turns    []fakeTurn
	lastIn   int
}

type wireMsg struct {
	Role, Content string
	ToolCallID    string `json:"tool_call_id"`
	ToolCalls     []struct {
		ID       string
		Function struct{ Name, Arguments string }
	} `json:"tool_calls"`
}

// bakeIngredients are the page's ingredients with the names a model would
// look for. The household calls the courgette a zucchini, which only the
// model can tell.
var bakeIngredients = []struct{ text, name string }{
	{"400 g penne", "penne"}, {"2 tbsp olive oil", "olive oil"}, {"1 onion, finely chopped", "onion"}, {"3 cloves garlic, crushed", "garlic"},
	{"2 tins chopped tomatoes", "chopped tomatoes"}, {"2 tbsp tomato puree", "tomato puree"}, {"1 tsp dried oregano", "dried oregano"},
	{"250 g mozzarella, torn", "mozzarella"}, {"50 g parmesan, grated", "parmesan"}, {"1 courgette, sliced", "zucchini"},
	{"2 red peppers, sliced", "red peppers"}, {"1 tsp chilli flakes", "chilli flakes"}, {"a handful of basil", "basil"},
}

var bakeSteps = []string{
	"Heat the oven to 200C. Boil the penne in plenty of salted water for 2 minutes less than the packet says, then drain, keeping a mug of the cooking water.",
	"Meanwhile, heat the oil in a wide pan over a medium heat. Fry the onion, courgette and peppers for 10 minutes until soft and starting to colour.",
	"Stir in the garlic, oregano, chilli flakes and tomato puree and cook for 2 minutes, then add the tomatoes and half a tin of water. Simmer for 15 minutes until thick.",
	"Season the sauce, tear in most of the basil, and fold through the pasta with a splash of the cooking water. Tip into a large baking dish.",
	"Scatter over the mozzarella and parmesan and bake for 20 minutes until bubbling and golden. Rest for 5 minutes, then finish with the rest of the basil.",
}

// tokens estimates the tokens in n bytes.
func tokens(n int) int { return n / 4 }

func (f *fakeLLM) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	begin := time.Now()
	body, _ := io.ReadAll(r.Body)
	var req struct {
		Messages []wireMsg
		Tools    []struct{ Function struct{ Name string } }
	}
	if err := json.Unmarshal(body, &req); err != nil {
		f.t.Error(err)
	}
	tools := map[string]bool{}
	for _, t := range req.Tools {
		tools[t.Function.Name] = true
	}
	calls := f.decide(req.Messages, tools)
	var out []map[string]any
	n := 0
	for i, c := range calls {
		args, _ := json.Marshal(c.args)
		n += tokens(len(args)+len(c.name)) + 10
		out = append(out, map[string]any{"id": fmt.Sprintf("c%d_%d", len(req.Messages), i), "type": "function",
			"function": map[string]any{"name": c.name, "arguments": string(args)}})
	}
	n += f.lat.thinking
	in := tokens(len(body))
	f.mu.Lock()
	read := in
	if f.lat.prefixCache {
		read -= f.lastIn
	}
	f.lastIn = in + n
	f.mu.Unlock()
	sim := f.lat.overhead + time.Duration((float64(max(read, 0))/f.lat.prefill+float64(n)/f.lat.output)*float64(time.Second))
	time.Sleep(time.Duration(float64(sim) * timeScale))
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"id": "x", "object": "chat.completion", "model": "m",
		"choices": []any{map[string]any{"index": 0, "finish_reason": "tool_calls", "message": map[string]any{"role": "assistant", "content": "", "tool_calls": out}}},
		"usage":   map[string]any{"prompt_tokens": in, "completion_tokens": n, "total_tokens": in + n}})
	f.mu.Lock()
	f.turns = append(f.turns, fakeTurn{in: in, out: n, calls: len(calls), sim: sim, wall: time.Since(begin)})
	f.mu.Unlock()
}

type fakeCall struct {
	name string
	args any
}

func (f *fakeLLM) decide(msgs []wireMsg, tools map[string]bool) []fakeCall {
	// known are the item names the model has seen, in lower case.
	known := map[string]string{}
	for _, m := range msgs {
		switch m.Role {
		case "user":
			if _, list, ok := strings.Cut(m.Content, "<<<ITEMS\n"); ok {
				list, _, _ = strings.Cut(list, "ITEMS>>>")
				for name := range strings.Lines(list) {
					name = strings.TrimSpace(name)
					known[strings.ToLower(name)] = name
				}
			}
		case "tool":
			var found []struct {
				Items []struct{ Name string } `json:"items"`
			}
			if err := json.Unmarshal([]byte(m.Content), &found); err != nil {
				f.t.Errorf("tool result %q: %v", m.Content, err)
			}
			for _, r := range found {
				for _, it := range r.Items {
					known[strings.ToLower(it.Name)] = it.Name
				}
			}
		}
	}
	if tools["search_items"] && msgs[len(msgs)-1].Role != "tool" {
		var names []string
		for _, in := range bakeIngredients {
			names = append(names, in.name)
		}
		return []fakeCall{{"search_items", map[string]any{"queries": names}}}
	}
	ings, steps, fresh := []map[string]any{}, []map[string]any{}, []map[string]any{}
	for _, in := range bakeIngredients {
		item := known[in.name]
		if item == "" && f.newItems {
			item = in.name
			fresh = append(fresh, map[string]any{"name": in.name, "category": "Pantry"})
		}
		ings = append(ings, map[string]any{"text": in.text, "item": item, "group": ""})
	}
	for _, s := range bakeSteps {
		steps = append(steps, map[string]any{"text": s, "timer_seconds": 600})
	}
	r := map[string]any{"name": "Vegetable pasta bake", "description": "A cheesy weeknight bake that hides plenty of vegetables.",
		"prep_min": 20, "cook_min": 45, "servings": 4, "tags": []string{"vegetarian", "dinner"}, "image_url": "",
		"ingredients": ings, "steps": steps}
	if f.newItems {
		r["new_items"] = fresh
	}
	return []fakeCall{{"create_recipe", r}}
}

func bakePage() string {
	var b strings.Builder
	b.WriteString(`<html lang="en"><head><title>Vegetable pasta bake</title></head><body><article><h1>Vegetable pasta bake</h1>`)
	for range 25 {
		b.WriteString("<p>This is the dish we make when the fridge is nearly empty and everyone is hungry. It keeps well, freezes better, and nobody has yet spotted the courgette. My aunt used to make a version of it every Thursday.</p>")
	}
	b.WriteString("<ul>")
	for _, in := range bakeIngredients {
		b.WriteString("<li>" + in.text + "</li>")
	}
	b.WriteString("</ul><ol>")
	for _, s := range bakeSteps {
		b.WriteString("<li>" + s + "</li>")
	}
	b.WriteString("</ol></article></body></html>")
	return b.String()
}

func TestImportRoundTrips(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		n := 0
		for _, tc := range []struct {
			name string
			// items the household has besides the recipe's.
			items    int
			maxTurns int
		}{{"typical", 200, 1}, {"many items", 700, 2}} {
			for _, lat := range latencies {
				for _, newItems := range []bool{false, true} {
					n++
					name := fmt.Sprintf("%s/%s/newItems=%v", tc.name, lat.name, newItems)
					llm := &fakeLLM{t: t, newItems: newItems, lat: lat}
					j := importBake(t, db, fmt.Sprintf("home%d", n), llm, tc.items)
					if j.Status != ai.JobReady {
						t.Errorf("%s: %s %s %s", name, j.Status, j.ErrorCode, j.ErrorDetail)
						continue
					}
					var sum fakeTurn
					for _, tn := range llm.turns {
						sum.in, sum.out, sum.calls = sum.in+tn.in, sum.out+tn.out, sum.calls+tn.calls
						sum.sim, sum.wall = sum.sim+tn.sim, sum.wall+tn.wall
					}
					t.Logf("%-50s turns %d, calls %d, tokens in %d out %d, simulated model %.1fs, mise %v (pickup %v)", name, len(llm.turns), sum.calls,
						sum.in, sum.out, sum.sim.Seconds(), j.FinishedAt.Sub(*j.StartedAt)-sum.wall, j.StartedAt.Sub(j.CreatedAt))
					if len(llm.turns) > tc.maxTurns {
						t.Errorf("%s: %d round trips, want at most %d", name, len(llm.turns), tc.maxTurns)
					}
					matches := map[ai.Match]int{}
					for _, in := range j.Draft.Ingredients {
						matches[in.Match]++
						if in.Text == "1 courgette, sliced" && (in.ItemName != "Zucchini" || in.Match != ai.MatchCheck) {
							t.Errorf("%s: the model's pick is lost: %+v", name, in)
						}
					}
					if len(j.Draft.Ingredients) != len(bakeIngredients) || matches[ai.MatchExact]+matches[ai.MatchCheck] != 11 {
						t.Errorf("%s: matches %v", name, matches)
					}
				}
			}
		}
	})
}

// importBake imports bakePage in a new household that has eleven of its
// ingredients and filler more items.
func importBake(t *testing.T, db *store.DB, household string, llm *fakeLLM, filler int) ai.Job {
	t.Helper()
	base, f := pages(t, map[string]string{"/bake": bakePage()})
	e := newImportEnv(t, db, household, f)
	names := []string{"Olive oil", "Onion", "Garlic", "Mozzarella", "Parmesan", "Basil", "Tomato puree", "Red peppers", "Penne", "Dried oregano", "Zucchini"}
	for i := range filler {
		names = append(names, fmt.Sprintf("Filler item %d", i))
	}
	e.item(t, names...)
	for i := range 8 {
		cat, err := e.g.CreateCategory(t.Context(), e.sc, groceries.NewCategory{Name: fmt.Sprintf("Category %d", i), Color: groceries.Colors[0]})
		if err != nil {
			t.Fatal(err)
		}
		exec(t, e, `UPDATE items SET category_id = ? WHERE household_id = ? AND name LIKE ?`, cat.ID, e.hh.ID, fmt.Sprintf("%%%d", i))
	}
	srv := httptest.NewServer(llm)
	t.Cleanup(srv.Close)
	m, err := ai.Clients{}.New(ai.Connection{Provider: llm.lat.provider, Endpoint: srv.URL, Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	e.setModel(m)
	perms := ai.DefaultPermissions
	perms.CreateItem = llm.newItems
	if err := e.s.SaveSettings(t.Context(), e.sc, e.hh.Admin, ai.SettingsInput{Enabled: true, Provider: llm.lat.provider, Endpoint: srv.URL, Model: "m",
		Permissions: perms}); err != nil {
		t.Fatal(err)
	}
	runImports(t, e)
	id, err := e.s.StartImport(t.Context(), e.sc, e.hh.Admin, ai.ImportInput{URL: base + "/bake"})
	if err != nil {
		t.Fatal(err)
	}
	return waitJob(t, e, id)
}

// TestLoopSchemasAreStrict checks the rules strict tools have on every
// provider: objects list all their properties as required and allow no
// others.
func TestLoopSchemasAreStrict(t *testing.T) {
	storetestEach(t, func(t *testing.T, e, _ *importEnv, base string) {
		var check func(path string, props map[string]any, required []string)
		check = func(path string, props map[string]any, required []string) {
			if len(props) != len(required) {
				t.Errorf("%s: %d properties, %d required", path, len(props), len(required))
			}
			for _, r := range required {
				if _, ok := props[r]; !ok {
					t.Errorf("%s: required %s is no property", path, r)
				}
			}
			for name, p := range props {
				items, ok := p.(map[string]any)["items"].(map[string]any)
				if !ok || items["type"] != "object" {
					continue
				}
				if items["additionalProperties"] != false {
					t.Errorf("%s.%s allows additional properties", path, name)
				}
				check(path+"."+name, items["properties"].(map[string]any), items["required"].([]string))
			}
		}
		for _, src := range []string{"", base + "/tofu"} {
			for _, perms := range []ai.Permissions{{}, ai.DefaultPermissions, {FetchPage: true, SearchItems: true, CreateItem: true}} {
				m := script(t, says("No recipe.", ai.StopEnd))
				if _, _, err := e.s.RunLoop(t.Context(), e.sc, m, ai.LoopInput{SourceURL: src, Text: "x", Perms: perms}); !errors.Is(err, ai.ErrNoRecipe) {
					t.Errorf("err %v", err)
				}
				for _, tool := range m.reqs[0].Tools {
					check(tool.Name, tool.Properties, tool.Required)
				}
			}
		}
	})
}
