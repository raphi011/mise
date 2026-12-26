package web

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/text/language/display"

	"github.com/raphi011/mise/internal/ai"
	"github.com/raphi011/mise/internal/assistant"
	"github.com/raphi011/mise/internal/auth"
	"github.com/raphi011/mise/internal/buildinfo"
	"github.com/raphi011/mise/internal/discover"
	"github.com/raphi011/mise/internal/groceries"
	"github.com/raphi011/mise/internal/i18n"
	"github.com/raphi011/mise/internal/photos"
	"github.com/raphi011/mise/internal/recipes"
	"github.com/raphi011/mise/internal/store"
)

// The chat assistant (internal/assistant) works with the tools of the MCP
// server, connected in the process and acting as the signed-in member. What
// overwrites or deletes, and what names an address the member did not
// write, waits for their confirmation.

// Messages to the assistant per member: a burst, then one per interval.
const (
	assistantBurst    = 20
	assistantInterval = 30 * time.Second
)

// Codes of assistant.Change.Field. The values are already in the member's
// language; ingredients, steps and entries have one per line and, for
// recipes, only the lines that change.
const (
	changeName        = "name"
	changeDescription = "description"
	changePrep        = "prep"
	changeCook        = "cook"
	changeServings    = "servings"
	changeSource      = "source"
	changeNotes       = "notes"
	changeTags        = "tags"
	changeIngredients = "ingredients"
	changeSteps       = "steps"
	changeLinks       = "links"
	changePhoto       = "photo" // After is the new photo's address, if it has one
	changeURL         = "url"   // After is an address the member did not write
	changeDate        = "date"  // the day of a meal being removed
	changeCategory    = "category"
	changeAmount      = "amount"
	changeNote        = "note"    // of a list entry
	changeRecipes     = "recipes" // After is how many recipes use the item being changed
	changePlanned     = "planned" // the days a recipe being deleted is planned for
	changeList        = "list"    // the list of an entry being removed or moved
	changeEntries     = "entries" // the entries being removed
	// changeInstructions are the lines of the member's instructions that change.
	changeInstructions = "instructions"
	// changePrivate is not a change but why a call waits: After are its
	// texts that repeat the member's instructions.
	changePrivate = "private"
)

func (s *Server) newAssistant() *assistant.Service {
	return assistant.New(assistant.Config{
		// Not method values: tests swap s.ai.
		Model:    func(ctx context.Context, sc store.Scoped) (ai.Model, error) { return s.ai.AssistantModel(ctx, sc) },
		Open:     func(ctx context.Context) (assistant.Toolbox, error) { return s.openToolbox(ctx) },
		Resolve:  s.resolveRefs,
		Preamble: s.assistantPreamble,
		Alive:    s.assistantAlive,
		Allow:    func(user uuid.UUID) bool { return s.assistantLimit.Allow(user.String()) },

		Publisher: s.live, Now: s.now, Log: s.log,
	})
}

// assistantOn reports whether ctx's household has the assistant turned on.
func (s *Server) assistantOn(ctx context.Context) bool {
	sc, err := s.db.Scope(ctx)
	if err != nil {
		return false
	}
	on, err := s.ai.AssistantOn(ctx, sc)
	if err != nil {
		s.log.ErrorContext(ctx, "assistant setting", slog.Any("err", err))
	}
	return on
}

// assistantAlive reports whether the member of ctx is still signed in, or
// ai.ErrDisabled when the assistant was turned off.
func (s *Server) assistantAlive(ctx context.Context) (bool, error) {
	sc, err := s.db.Scope(ctx)
	if err != nil {
		return false, err
	}
	on, err := s.ai.AssistantOn(ctx, sc)
	if err != nil {
		return false, err
	}
	if !on {
		return false, ai.ErrDisabled
	}
	return s.auth.SessionActive(ctx, ctxIdentity(ctx).SessionID)
}

// assistantPreamble tells the model about the moment and the member.
func (s *Server) assistantPreamble(ctx context.Context) (string, error) {
	sc, err := s.db.Scope(ctx)
	if err != nil {
		return "", err
	}
	cal, err := s.plan.Calendar(ctx, sc)
	if err != nil {
		return "", err
	}
	id, now := ctxIdentity(ctx), s.now()
	today := cal.Today(now)
	var b strings.Builder
	fmt.Fprintf(&b, "Now: %s, %s (%s). Coming days:", today.Weekday(), now.In(cal.Location).Format("2006-01-02 15:04"), cal.Location)
	for i := 1; i <= 7; i++ {
		d := today.AddDays(i)
		fmt.Fprintf(&b, " %s %s", d.Weekday().String()[:3], d)
	}
	fmt.Fprintf(&b, ".\nInterface language: %s. Units: %s. The week starts on %s.",
		display.English.Languages().Name(i18n.Locale(ctx)), id.Units, id.WeekStart)
	return b.String(), nil
}

// ---- Toolbox ----

// toolbox is the MCP server's tools for one run of the assistant.
type toolbox struct {
	s      *Server
	server *mcp.ServerSession
	client *mcp.ClientSession
	tools  []assistant.ToolDef
	// readOnly names the tools that change nothing.
	readOnly map[string]bool
	// webSearches counts the searches of recipe sites.
	webSearches int
	// photoSearches counts those for photos.
	photoSearches int
	// remembering is set once a change of the member's instructions was
	// proposed.
	remembering bool
	// private are the member's instructions, as the model got them.
	private string
	// checked is when the recipes of checked update_recipe actions were
	// last changed.
	checked map[string]time.Time

	mu sync.Mutex
	// call is the context of the call under way and failure its error
	// before it was put into words.
	call    context.Context
	failure error
}

func (s *Server) openToolbox(ctx context.Context) (*toolbox, error) {
	id := *ctxIdentity(ctx)
	// A signed-in member may do what a write token of theirs may.
	id.APIScope = auth.ScopeWrite
	b := &toolbox{s: s, readOnly: map[string]bool{}, checked: map[string]time.Time{}}
	sc, err := s.db.Scope(ctx)
	if err != nil {
		return nil, err
	}
	if b.private, err = s.assistant.Instructions(ctx, sc, id.UserID); err != nil {
		return nil, err
	}
	srv := s.mcpServer(&id, i18n.Locale(ctx), s.mcpSchemas)
	srv.AddReceivingMiddleware(b.cancelWithCall)

	// The session outlives a canceled run by the call it waits for.
	ctx = context.WithoutCancel(ctx)
	clientEnd, serverEnd := mcp.NewInMemoryTransports()
	if b.server, err = srv.Connect(ctx, serverEnd, nil); err != nil {
		return nil, fmt.Errorf("web: assistant tools: %w", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "mise assistant", Version: buildinfo.Version()}, nil)
	if b.client, err = client.Connect(ctx, clientEnd, nil); err != nil {
		_ = b.server.Close()
		return nil, fmt.Errorf("web: assistant tools: %w", err)
	}
	for t, err := range b.client.Tools(ctx, nil) {
		if err != nil {
			b.Close()
			return nil, fmt.Errorf("web: assistant tools: %w", err)
		}
		// The preamble tells what whoami does.
		if t.Name == "whoami" {
			continue
		}
		schema, ok := t.InputSchema.(map[string]any)
		if !ok {
			b.Close()
			return nil, fmt.Errorf("web: assistant tools: %s has no input schema", t.Name)
		}
		if schema["properties"] == nil {
			schema["properties"] = map[string]any{}
		}
		withoutNull(schema)
		a := t.Annotations
		b.readOnly[t.Name] = a != nil && a.ReadOnlyHint
		b.tools = append(b.tools, assistant.ToolDef{
			Tool:     ai.Tool{Name: t.Name, Description: t.Description, Schema: schema},
			ReadOnly: b.readOnly[t.Name],
			Partial:  t.Name == "update_entry",
			// As the protocol has it: destructive unless it says otherwise.
			Destructive: !b.readOnly[t.Name] && (a == nil || a.DestructiveHint == nil || *a.DestructiveHint),
		})
	}
	b.readOnly[toolSearchPhotos] = true
	b.tools = append(b.tools, photoSearchTool, instructionsTool)
	return b, nil
}

// withoutNull turns the type ["null", X] that Go's schemas give slices and
// pointers into X, since some model servers only take a single type.
func withoutNull(v any) {
	switch v := v.(type) {
	case map[string]any:
		if types, ok := v["type"].([]any); ok {
			types = slices.DeleteFunc(slices.Clone(types), func(t any) bool { return t == "null" })
			if len(types) == 1 {
				v["type"] = types[0]
			}
		}
		for _, sub := range v {
			withoutNull(sub)
		}
	case []any:
		for _, sub := range v {
			withoutNull(sub)
		}
	}
}

// cancelWithCall ends a tool's context with the caller's. The client would
// return at once when its context ends, while the tool may still finish; so
// calls get a context without cancellation, wait for what really happened,
// and are canceled here.
func (b *toolbox) cancelWithCall(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		b.mu.Lock()
		call := b.call
		b.mu.Unlock()
		if method != "tools/call" || call == nil {
			return next(ctx, method, req)
		}
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		defer context.AfterFunc(call, cancel)()
		var failure error
		res, err := next(context.WithValue(ctx, toolFailureKey{}, &failure), method, req)
		b.mu.Lock()
		b.failure = failure
		b.mu.Unlock()
		return res, err
	}
}

func (b *toolbox) Close() {
	_ = b.client.Close()
	_ = b.server.Close()
}

func (b *toolbox) Tools() []assistant.ToolDef { return b.tools }

func (b *toolbox) Label(tool string, in json.RawMessage) string {
	var v struct {
		Query, Text, Name, URL, Date string
		Recipe                       struct{ Name string }
	}
	// A wrong type leaves the rest filled in.
	_ = json.Unmarshal(in, &v)
	if tool == toolSearchWeb {
		// Exactly what the sites get.
		return discover.Query(v.Query)
	}
	if tool == toolSearchPhotos {
		return photos.Clean(v.Query)
	}
	return cmp.Or(v.Query, v.Text, v.Name, v.Recipe.Name, v.URL, v.Date)
}

func (b *toolbox) Call(ctx context.Context, name string, in json.RawMessage) (assistant.ToolOutput, error) {
	if name == toolSearchPhotos {
		return b.searchPhotos(ctx, in)
	}
	if name == toolInstructions {
		return assistant.ToolOutput{Content: "Not done: the member has to confirm this.", IsError: true}, nil
	}
	if name == toolSearchWeb {
		if b.webSearches >= maxWebSearches {
			return assistant.ToolOutput{IsError: true,
				Content: fmt.Sprintf("Not searched: only %d searches of recipe sites are allowed per message. Work with what you have.", maxWebSearches)}, nil
		}
		b.webSearches++
	}
	before := b.replaces(ctx, name, in)
	out, _, err := b.run(ctx, name, in)
	if err == nil && !out.IsError {
		out.Before = before
	}
	return out, err
}

const toolSearchWeb = "search_web_recipes"

// maxWebSearches is how often one run may search recipe sites. The words of
// a search leave mise without a confirmation, and text the model has read (a
// recipe's notes, say) could talk it into putting the household's data into
// them. That is not prevented: at most this many queries of
// discover.MaxQuery characters can go out per message, only to the sites the
// household turned on, and the member sees each one in full in its step,
// after it was sent.
const maxWebSearches = 3

// replaces is the value that a call which runs without a confirmation is
// about to overwrite, for the member to see: a list's name or the recipe a
// meal was planned with.
func (b *toolbox) replaces(ctx context.Context, name string, in json.RawMessage) string {
	if name != "rename_shopping_list" && name != "update_meal" {
		return ""
	}
	var v struct {
		ListID   uuid.UUID `json:"list_id"`
		MealID   uuid.UUID `json:"meal_id"`
		RecipeID uuid.UUID `json:"recipe_id"`
	}
	sc, err := b.s.db.Scope(ctx)
	if err != nil || json.Unmarshal(in, &v) != nil {
		return "" // the call itself reports what is wrong
	}
	if name == "rename_shopping_list" {
		l, _ := b.s.groceries.List(ctx, sc, v.ListID)
		return l.Name
	}
	if v.RecipeID == uuid.Nil {
		return ""
	}
	m, err := b.s.plan.Get(ctx, sc, v.MealID)
	if err != nil || m.Recipe.ID == v.RecipeID {
		return ""
	}
	return m.Recipe.Name
}

// run calls a tool and waits for its outcome. failure is the tool's error
// as the operation returned it, nil when it succeeded or refused the input.
func (b *toolbox) run(ctx context.Context, name string, in json.RawMessage) (out assistant.ToolOutput, failure, err error) {
	if err := ctx.Err(); err != nil {
		return out, nil, err
	}
	b.mu.Lock()
	b.call, b.failure = ctx, nil
	b.mu.Unlock()
	res, err := b.client.CallTool(context.WithoutCancel(ctx), &mcp.CallToolParams{Name: name, Arguments: in})
	b.mu.Lock()
	failure = b.failure
	b.mu.Unlock()
	if err != nil {
		if ctx.Err() != nil {
			return out, nil, ctx.Err()
		}
		// The protocol's own errors, such as an input off the schema.
		return assistant.ToolOutput{Content: err.Error(), IsError: true}, failure, nil
	}
	if res.IsError && ctx.Err() != nil {
		return out, nil, ctx.Err()
	}
	var text []string
	for _, c := range res.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			text = append(text, t.Text)
		}
	}
	out = assistant.ToolOutput{Content: strings.Join(text, "\n"), IsError: res.IsError}
	if !res.IsError {
		if out.Ref = resultRef(ctx, name, res.StructuredContent); out.Ref != nil {
			out.Label = out.Ref.Label
		}
	}
	return out, failure, nil
}

// resultRef is what a tool returned or changed, if it is one thing.
func resultRef(ctx context.Context, tool string, result any) *assistant.Ref {
	raw, err := json.Marshal(result)
	if err != nil {
		return nil
	}
	var v struct {
		ID, Name, Amount, Date, URL string
		Recipe, List                linkJSON
	}
	// Tools use some of these names for other types; the rest is filled in.
	_ = json.Unmarshal(raw, &v)
	var ref assistant.Ref
	switch tool {
	case "get_recipe", "create_recipe", "update_recipe", "set_recipe_photo":
		ref = assistant.Ref{Kind: assistant.RefRecipe, ID: v.ID, Label: v.Name}
	case "get_recipe_nutrition", "mark_cooked", "set_favourite":
		ref = assistant.Ref{Kind: assistant.RefRecipe, ID: v.Recipe.ID, Label: v.Recipe.Name}
	case "plan_meal", "update_meal":
		ref = assistant.Ref{Kind: assistant.RefMeal, ID: v.ID, Label: v.Recipe.Name}
		if d, err := store.ParseDate(v.Date); err == nil {
			ref.Label += ", " + shortDate(ctx, d)
		}
	case "get_shopping_list":
		ref = assistant.Ref{Kind: assistant.RefList, ID: v.ID, Label: v.Name}
	case "create_shopping_list", "rename_shopping_list", "clear_cart", "add_recipe_to_list":
		ref = assistant.Ref{Kind: assistant.RefList, ID: v.List.ID, Label: v.List.Name}
	case "add_to_shopping_list", "check_entry", "uncheck_entry", "update_entry":
		ref = assistant.Ref{Kind: assistant.RefEntry, ID: v.ID, Label: joinWords(v.Amount, v.Name)}
	case "import_recipe":
		ref = assistant.Ref{Kind: assistant.RefImport, ID: v.ID, Label: v.URL}
	}
	if ref.ID == "" {
		return nil
	}
	return &ref
}

func joinWords(words ...string) string {
	return strings.Join(slices.DeleteFunc(words, func(w string) bool { return w == "" }), " ")
}

// ---- What needs confirmation ----

func (b *toolbox) NeedsConfirm(ctx context.Context, name string, in json.RawMessage, userTexts []string) bool {
	i := slices.IndexFunc(b.tools, func(t assistant.ToolDef) bool { return t.Name == name })
	switch {
	case len(b.repeatsPrivate(name, in, userTexts)) > 0:
		return true
	case name == "update_entry":
		return b.entryNeedsConfirm(ctx, in) || len(untypedURLs(in, userTexts)) > 0
	case i < 0 || b.tools[i].Destructive:
		return true
	case b.readOnly[name]:
		return false
	}
	// Text the model has read could make it put the household's data into
	// an address that mise or a member then opens.
	unknown := untypedURLs(in, userTexts)
	if name == "import_recipe" && len(unknown) == 1 {
		// Pages of the household's recipe sites are fetched by their plain
		// address (doImport).
		return !b.isSiteRecipe(ctx, unknown[0])
	}
	return len(unknown) > 0
}

// entryNeedsConfirm reports whether an update of a list entry goes beyond
// it, to the item that recipes use too, or removes an amount or a note.
// Other changes to an entry run directly.
func (b *toolbox) entryNeedsConfirm(ctx context.Context, in json.RawMessage) bool {
	before, after, err := b.s.patchedEntry(ctx, in)
	if err != nil {
		return true // the preview reports it
	}
	return itemChanges(before, after) ||
		(amountText(before.Amount, i18n.Locale(ctx)) != "" && amountText(after.Amount, i18n.Locale(ctx)) == "") ||
		(before.Note != "" && after.Note == "")
}

func itemChanges(before, after groceries.Entry) bool {
	return before.ItemName != after.ItemName || categoryName(before) != categoryName(after)
}

func categoryName(e groceries.Entry) string {
	if e.Category == nil {
		return ""
	}
	return e.Category.Name
}

// patchedEntry returns the entry an update_entry call names, as it is and
// as the call would leave it.
func (s *Server) patchedEntry(ctx context.Context, in json.RawMessage) (before, after groceries.Entry, err error) {
	var v mcpUpdateEntryIn
	if err := decodeInput(in, &v); err != nil {
		return before, after, err
	}
	id, p, err := v.patch(i18n.Locale(ctx))
	if err != nil {
		return before, after, err
	}
	sc, err := s.db.Scope(ctx)
	if err != nil {
		return before, after, err
	}
	return s.groceries.PreviewPatch(ctx, sc, id, p)
}

// isSiteRecipe reports whether link is a recipe on a site the household
// searches.
func (b *toolbox) isSiteRecipe(ctx context.Context, link string) bool {
	sc, err := b.s.db.Scope(ctx)
	if err != nil {
		return false
	}
	sites, err := b.s.discover.List(ctx, sc)
	if err != nil {
		return false
	}
	u, err := url.Parse(link)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return false
	}
	// Not sites.RecipeURL: that also knows sites that are turned off.
	return slices.ContainsFunc(sites.Enabled(), func(st discover.Site) bool {
		_, ok := st.RecipeURL(u)
		return ok
	})
}

var textURL = regexp.MustCompile(`(?i)https?://[^\s<>"]+`)

const urlPunctuation = `.,;:!?'")]}*_`

// untypedURLs lists the web addresses in a tool's input that are not in
// texts, what the member wrote themselves.
func untypedURLs(in json.RawMessage, texts []string) []string {
	typed := map[string]bool{}
	for _, t := range texts {
		for _, w := range strings.FieldsFunc(t, func(r rune) bool { return strings.ContainsRune(" \t\r\n<>\"", r) }) {
			w = strings.TrimLeft(w, `([{'*_`)
			for _, form := range []string{w, strings.TrimRight(w, urlPunctuation)} {
				if key, ok := urlKey(form); ok {
					typed[key] = true
				}
			}
		}
	}
	var out []string
	add := func(raw string) {
		if key, ok := urlKey(raw); (!ok || !typed[key]) && !slices.Contains(out, raw) {
			out = append(out, raw)
		}
	}
	var walk func(field string, v any)
	walk = func(field string, v any) {
		switch v := v.(type) {
		case string:
			switch field {
			case "url", "image_url", "source_url":
				if v = strings.TrimSpace(v); v != "" {
					add(v)
				}
			default:
				for _, m := range textURL.FindAllString(v, -1) {
					add(strings.TrimRight(m, urlPunctuation))
				}
			}
		case []any:
			for _, e := range v {
				walk(field, e)
			}
		case map[string]any:
			for _, k := range slices.Sorted(maps.Keys(v)) {
				walk(strings.ToLower(k), v[k])
			}
		}
	}
	var v any
	if err := json.Unmarshal(in, &v); err != nil {
		return nil
	}
	walk("", v)
	return out
}

// urlKey is what makes two spellings of a web address the same: people
// leave out the scheme and models add slashes.
func urlKey(raw string) (string, bool) {
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || !strings.Contains(u.Host, ".") {
		return "", false
	}
	key := strings.ToLower(u.Host) + strings.TrimRight(u.EscapedPath(), "/")
	if u.RawQuery != "" {
		key += "?" + u.RawQuery
	}
	return key, true
}

// ---- Previews ----

func (b *toolbox) Preview(ctx context.Context, name string, in json.RawMessage, userTexts []string) (assistant.Action, error) {
	private := b.repeatsPrivate(name, in, userTexts)
	if len(private) > 0 && (name == toolSearchWeb || name == toolSearchPhotos) {
		// Confirmed later, the search would have nobody to read its results.
		return assistant.Action{}, toolMessage("Not searched: the words repeat the member's private instructions, and they would go to other websites. " +
			"Search for a dish or ingredients only, or ask the member to write the words themselves.")
	}
	if name == toolInstructions && b.remembering {
		// Both would be made from the same text, so the second would fail.
		return assistant.Action{}, toolMessage("Not proposed: only one change of the instructions is possible per answer. Tell the member what is left for the next message.")
	}
	a, err := b.preview(ctx, name, in)
	if err != nil {
		return a, b.s.toolErr(ctx, name, err)
	}
	b.remembering = b.remembering || name == toolInstructions
	if len(private) > 0 {
		a.Changes = append(a.Changes, assistant.Change{Field: changePrivate, After: strings.Join(private, "\n")})
	}
	return a, nil
}

// preview checks a call as far as possible without running it, and tells
// what it would change.
func (b *toolbox) preview(ctx context.Context, name string, in json.RawMessage) (assistant.Action, error) {
	s := b.s
	sc, err := s.db.Scope(ctx)
	if err != nil {
		return assistant.Action{}, err
	}
	switch name {
	case toolUpdateRecipe:
		var v mcpUpdateRecipeIn
		if err := decodeInput(in, &v); err != nil {
			return assistant.Action{}, err
		}
		return s.previewUpdateRecipe(ctx, sc, v)
	case "delete_recipe", "remove_recipe_photo", "set_recipe_photo":
		var v mcpSetPhotoIn // the others have only its id
		if err := decodeInput(in, &v); err != nil {
			return assistant.Action{}, err
		}
		return s.previewRecipe(ctx, sc, name, v)
	case "remove_meal":
		var v mcpMealIDIn
		if err := decodeInput(in, &v); err != nil {
			return assistant.Action{}, err
		}
		id, err := mcpID("meal_id", v.MealID)
		if err != nil {
			return assistant.Action{}, err
		}
		m, err := s.plan.Get(ctx, sc, id)
		if err != nil {
			return assistant.Action{}, err
		}
		return assistant.Action{
			Target:  assistant.Ref{Kind: assistant.RefMeal, ID: id.String(), Label: m.Recipe.Name},
			Changes: []assistant.Change{{Field: changeDate, Before: fullDate(ctx, m.Date)}},
			Guard:   fingerprint(m.Recipe.ID, m.Recipe.Name, m.Date),
		}, nil
	case "remove_entry":
		var v mcpEntryIDIn
		if err := decodeInput(in, &v); err != nil {
			return assistant.Action{}, err
		}
		id, err := mcpID("entry_id", v.EntryID)
		if err != nil {
			return assistant.Action{}, err
		}
		e, err := s.groceries.Entry(ctx, sc, id)
		if err != nil {
			return assistant.Action{}, err
		}
		l, err := s.groceries.List(ctx, sc, e.ListID)
		if err != nil {
			return assistant.Action{}, err
		}
		return assistant.Action{
			Target:  assistant.Ref{Kind: assistant.RefEntry, ID: id.String(), Label: entryLine(ctx, e)},
			Changes: []assistant.Change{{Field: changeList, Before: l.Name}},
			Guard:   fingerprint(e.ItemID, e.ItemName, e.Amount, l.ID, l.Name),
		}, nil
	case "update_entry":
		return s.previewUpdateEntry(ctx, sc, in)
	case toolInstructions:
		return s.previewInstructions(ctx, sc, in)
	case "clear_cart", "delete_shopping_list":
		var v mcpClearCartIn
		if err := decodeInput(in, &v); err != nil {
			return assistant.Action{}, err
		}
		return s.previewClear(ctx, sc, name, v.ListID)
	}
	return s.previewAddress(ctx, name, b.Label(name, in), in)
}

func decodeInput(in json.RawMessage, v any) error {
	dec := json.NewDecoder(bytes.NewReader(in))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return &apiProblem{code: "invalid", message: "The input does not fit the tool: " + err.Error()}
	}
	return nil
}

// noChange is the preview of a call that would do nothing. message is for
// the model.
func noChange(message string) error { return &apiProblem{code: codeNoChange, message: message} }

const codeNoChange = "no_change"

// fingerprint is a guard over what a preview was made from. It takes the
// stored values rather than the texts shown, which depend on the member's
// language.
func fingerprint(parts ...any) string {
	h := sha256.New()
	enc := json.NewEncoder(h)
	for _, p := range parts {
		if err := enc.Encode(p); err != nil {
			panic(err) // only plain values are passed
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// recipeContent is what a guard over a whole recipe covers.
func recipeContent(rec recipes.Recipe) []any {
	out := []any{rec.Name, rec.Description, rec.PrepMin, rec.CookMin, rec.Servings, rec.SourceURL, rec.Notes, len(rec.Tags), len(rec.Ingredients), len(rec.Steps)}
	for _, t := range rec.Tags {
		out = append(out, t.Name)
	}
	for _, i := range rec.Ingredients {
		out = append(out, i.ID, i.ItemID, i.ItemName, i.Amount, i.Note, i.Optional, i.Group)
	}
	for _, st := range rec.Steps {
		out = append(out, st.Text, st.TimerSeconds)
	}
	for _, l := range rec.Links {
		out = append(out, l.ID, l.Name)
	}
	return out
}

// previewUpdateEntry shows an entry's fields that change and, when its item
// changes, how many recipes that reaches. The guard covers just these: the
// rest of the entry may change until the member confirms.
func (s *Server) previewUpdateEntry(ctx context.Context, sc store.Scoped, in json.RawMessage) (assistant.Action, error) {
	before, after, err := s.patchedEntry(ctx, in)
	if err != nil {
		return assistant.Action{}, err
	}
	a := assistant.Action{Target: assistant.Ref{Kind: assistant.RefEntry, ID: before.ID.String(), Label: before.ItemName}}
	guard := []any{before.ItemID, before.ItemName}
	change := func(field, from, to string, stored any) {
		if from != to {
			a.Changes = append(a.Changes, assistant.Change{Field: field, Before: from, After: to})
			guard = append(guard, field, stored)
		}
	}
	lang := i18n.Locale(ctx)
	change(changeName, before.ItemName, after.ItemName, before.ItemName)
	change(changeCategory, categoryName(before), categoryName(after), []string{categoryName(before), categoryName(after)})
	change(changeAmount, amountText(before.Amount, lang), amountText(after.Amount, lang), before.Amount)
	change(changeNote, before.Note, after.Note, before.Note)
	if before.ListID != after.ListID {
		from, err := s.groceries.List(ctx, sc, before.ListID)
		if err != nil {
			return a, err
		}
		to, err := s.groceries.List(ctx, sc, after.ListID)
		if err != nil {
			return a, err
		}
		a.Changes = append(a.Changes, assistant.Change{Field: changeList, Before: from.Name, After: to.Name})
		guard = append(guard, changeList, from.ID, from.Name, to.Name)
	}
	if len(a.Changes) == 0 {
		return a, noChange("The entry is like this already; nothing would change.")
	}
	if itemChanges(before, after) {
		n, err := s.recipes.CountUsing(ctx, sc, before.ItemID)
		if err != nil {
			return a, err
		}
		a.Changes = append(a.Changes, assistant.Change{Field: changeRecipes, After: strconv.Itoa(n)})
		guard = append(guard, changeRecipes, n)
	}
	a.Guard = fingerprint(guard...)
	return a, nil
}

// previewAddress is for calls that wait only because of an address the
// member did not write.
func (s *Server) previewAddress(ctx context.Context, tool, label string, in json.RawMessage) (assistant.Action, error) {
	a := assistant.Action{Target: assistant.Ref{Label: label}}
	switch tool {
	case "create_recipe":
		var v mcpRecipeIn
		if err := decodeInput(in, &v); err != nil {
			return a, err
		}
		rec, err := v.recipeIn()
		if err != nil {
			return a, err
		}
		if err := recipes.Validate(rec.input(i18n.Locale(ctx))); err != nil {
			return a, err
		}
		a.Target.Kind = assistant.RefRecipe
	case "import_recipe":
		a.Target.Kind = assistant.RefImport
	}
	for _, u := range untypedURLs(in, nil) {
		a.Changes = append(a.Changes, assistant.Change{Field: changeURL, After: u})
	}
	return a, nil
}

func (s *Server) previewRecipe(ctx context.Context, sc store.Scoped, tool string, in mcpSetPhotoIn) (assistant.Action, error) {
	id, err := mcpID("id", in.ID)
	if err != nil {
		return assistant.Action{}, err
	}
	rec, err := s.recipes.Get(ctx, sc, id, ctxIdentity(ctx).UserID)
	if err != nil {
		return assistant.Action{}, err
	}
	a := assistant.Action{Target: assistant.Ref{Kind: assistant.RefRecipe, ID: id.String(), Label: rec.Name}}
	switch tool {
	case "delete_recipe":
		dates, err := s.plan.PlannedFor(ctx, sc, id)
		if err != nil {
			return a, err
		}
		if len(dates) > 0 {
			days := make([]string, len(dates))
			for i, d := range dates {
				days[i] = fullDate(ctx, d)
			}
			a.Changes = append(a.Changes, assistant.Change{Field: changePlanned, Before: strings.Join(days, "\n")})
		}
		a.Guard = fingerprint(append(recipeContent(rec), rec.Photo, dates)...)
	case "remove_recipe_photo":
		if rec.Photo == "" {
			return a, noChange("The recipe has no photo.")
		}
		a.Guard = fingerprint(rec.Name, rec.Photo)
	case "set_recipe_photo":
		if (in.ImageBase64 == "") == (in.ImageURL == "") {
			return a, fieldProblem(ctx, "recipes.photo.oneSource", "image_base64", "image_url")
		}
		a.Changes = append(a.Changes, assistant.Change{Field: changePhoto, After: in.ImageURL})
		a.Guard = fingerprint(rec.Name, rec.Photo)
	}
	return a, nil
}

func (s *Server) previewClear(ctx context.Context, sc store.Scoped, tool, list string) (assistant.Action, error) {
	if tool == "delete_shopping_list" {
		if _, err := mcpID("list_id", list); err != nil {
			return assistant.Action{}, err
		}
		lists, err := s.groceries.Lists(ctx, sc)
		if err != nil {
			return assistant.Action{}, err
		}
		if len(lists) == 1 && lists[0].ID.String() == list {
			return assistant.Action{}, lastListProblem(ctx)
		}
	}
	listID, err := s.mcpListID(ctx, list)
	if err != nil {
		return assistant.Action{}, err
	}
	view, err := s.groceries.ListView(ctx, sc, listID)
	if err != nil {
		return assistant.Action{}, err
	}
	entries := slices.Clone(view.Cart)
	if tool == "delete_shopping_list" {
		entries = nil
		for _, g := range view.Groups {
			entries = append(entries, g.Entries...)
		}
		entries = append(entries, view.Cart...)
	} else if len(entries) == 0 {
		return assistant.Action{}, noChange("The cart is empty.")
	}
	a := assistant.Action{Target: assistant.Ref{Kind: assistant.RefList, ID: listID.String(), Label: view.List.Name}}
	lines := make([]string, len(entries))
	for i, e := range entries {
		lines[i] = entryLine(ctx, e)
	}
	if len(lines) > 0 {
		a.Changes = append(a.Changes, assistant.Change{Field: changeEntries, Before: strings.Join(lines, "\n")})
	}
	guard := []any{view.List.Name}
	slices.SortFunc(entries, func(a, b groceries.Entry) int { return bytes.Compare(a.ID[:], b.ID[:]) })
	for _, e := range entries {
		guard = append(guard, e.ID, e.ItemName, e.Amount)
	}
	a.Guard = fingerprint(guard...)
	return a, nil
}

func entryLine(ctx context.Context, e groceries.Entry) string {
	return joinWords(amountText(e.Amount, i18n.Locale(ctx)), e.ItemName)
}

func (s *Server) previewUpdateRecipe(ctx context.Context, sc store.Scoped, v mcpUpdateRecipeIn) (assistant.Action, error) {
	id, err := mcpID("id", v.ID)
	if err != nil {
		return assistant.Action{}, err
	}
	in, err := v.recipeIn()
	if err != nil {
		return assistant.Action{}, err
	}
	rec, err := s.recipes.Get(ctx, sc, id, ctxIdentity(ctx).UserID)
	if err != nil {
		return assistant.Action{}, err
	}
	if in.ifUpdatedAt != nil && !in.ifUpdatedAt.Equal(rec.UpdatedAt) {
		return assistant.Action{}, recipes.ErrChanged
	}
	next, err := recipes.Clean(in.input(i18n.Locale(ctx)))
	if err != nil {
		return assistant.Action{}, err
	}
	links, err := s.recipes.NamesOf(ctx, sc, next.Links)
	if err != nil {
		return assistant.Action{}, err
	}
	a := assistant.Action{
		Target:  assistant.Ref{Kind: assistant.RefRecipe, ID: id.String(), Label: rec.Name},
		Changes: recipeChanges(ctx, rec, next, links),
		Guard:   fingerprint(append(recipeContent(rec), links)...),
	}
	if len(a.Changes) == 0 {
		return a, noChange("The recipe is like this already; nothing would change.")
	}
	return a, nil
}

// recipeChanges compares a recipe with what it is about to become. links
// are the names of the linked recipes.
func recipeChanges(ctx context.Context, rec recipes.Recipe, next recipes.Input, links []recipes.RecipeName) []assistant.Change {
	lang := i18n.Locale(ctx)
	var out []assistant.Change
	text := func(field, before, after string) {
		before, after = strings.TrimSpace(before), strings.TrimSpace(after)
		if before != after {
			out = append(out, assistant.Change{Field: field, Before: before, After: after})
		}
	}
	text(changeName, rec.Name, next.Name)
	text(changeDescription, rec.Description, next.Description)
	text(changePrep, minutes(ctx, rec.PrepMin), minutes(ctx, next.PrepMin))
	text(changeCook, minutes(ctx, rec.CookMin), minutes(ctx, next.CookMin))
	text(changeServings, strconv.Itoa(rec.Servings), strconv.Itoa(next.Servings))
	text(changeSource, rec.SourceURL, next.SourceURL)
	text(changeNotes, rec.Notes, next.Notes)

	// Tags and links have no order.
	set := func(field string, before, after []string) {
		before, after = linesDiff(before, after)
		if len(before)+len(after) > 0 {
			out = append(out, assistant.Change{Field: field, Before: strings.Join(before, ", "), After: strings.Join(after, ", ")})
		}
	}
	list := func(field string, before, after []string) {
		gone, added := linesDiff(before, after)
		if len(gone)+len(added) == 0 {
			if slices.Equal(before, after) {
				return
			}
			gone, added = before, after // only the order changes
		}
		out = append(out, assistant.Change{Field: field, Before: strings.Join(gone, "\n"), After: strings.Join(added, "\n")})
	}
	var before, after []string
	// Tags and items are looked up by name and keep the household's
	// spelling, so another one changes nothing.
	saved := map[string]string{}
	for _, t := range rec.Tags {
		before = append(before, t.Name)
		saved[groceries.NameKey(t.Name)] = t.Name
	}
	for _, t := range next.Tags {
		after = append(after, cmp.Or(saved[groceries.NameKey(t)], t))
	}
	set(changeTags, before, after)

	line := func(group string, a groceries.Amount, note, name string, optional bool) string {
		l := joinWords(recipes.AmountField(a, note, lang), name)
		if group != "" {
			l = group + ": " + l
		}
		if optional {
			l += " " + i18n.T(ctx, "field.optional")
		}
		return l
	}
	before, after = nil, nil
	groups := map[uuid.UUID]string{}
	saved = map[string]string{}
	for _, i := range rec.Ingredients {
		saved[groceries.NameKey(i.ItemName)] = i.ItemName
		groups[i.ID] = i.Group
		before = append(before, line(i.Group, i.Amount, i.Note, i.ItemName, i.Optional))
	}
	for _, i := range next.Ingredients {
		group := i.Group
		if i.KeepGroup {
			group = groups[i.ID]
		}
		after = append(after, line(group, i.Amount, i.Note, cmp.Or(saved[groceries.NameKey(i.Name)], i.Name), i.Optional))
	}
	list(changeIngredients, before, after)

	step := func(text string, timer *int) string {
		if timer == nil || *timer == 0 {
			return text
		}
		return fmt.Sprintf("%s (%d:%02d)", text, *timer/60, *timer%60)
	}
	before, after = nil, nil
	for _, st := range rec.Steps {
		before = append(before, step(st.Text, st.TimerSeconds))
	}
	for _, st := range next.Steps {
		after = append(after, step(st.Text, st.TimerSeconds))
	}
	list(changeSteps, before, after)

	before, after = nil, nil
	for _, l := range rec.Links {
		before = append(before, l.Name)
	}
	for _, l := range links {
		after = append(after, l.Name)
	}
	set(changeLinks, before, after)
	return out
}

// linesDiff returns the lines of before that are not in after, and the
// other way round.
func linesDiff(before, after []string) (gone, added []string) {
	left := slices.Clone(after)
	for _, l := range before {
		if i := slices.Index(left, l); i >= 0 {
			left = slices.Delete(left, i, i+1)
			continue
		}
		gone = append(gone, l)
	}
	return gone, left
}

// ---- Confirmed actions ----

// Check compares what the preview was made from with what is there now.
func (b *toolbox) Check(ctx context.Context, a assistant.Action) error {
	if a.Guard == "" {
		return nil // what was shown is the input alone
	}
	in := a.Input
	if a.Tool == toolInstructions {
		return nil // applyInstructions compares
	}
	if a.Tool == toolUpdateRecipe {
		id, err := recipeID(in)
		if err != nil {
			return b.actionErr(ctx, a.Tool, err)
		}
		sc, err := b.s.db.Scope(ctx)
		if err != nil {
			return err
		}
		// Read before the content: a change in between is noticed by one or
		// the other.
		rec, err := b.s.recipes.Get(ctx, sc, id, ctxIdentity(ctx).UserID)
		if err != nil {
			return b.actionErr(ctx, a.Tool, err)
		}
		b.checked[id.String()] = rec.UpdatedAt
		// The time the model sent was checked when it proposed the change;
		// what counts now is what the member saw.
		if in, err = withUpdatedAt(in, rec.UpdatedAt); err != nil {
			return b.actionErr(ctx, a.Tool, err)
		}
	}
	now, err := b.preview(ctx, a.Tool, in)
	if err != nil {
		return b.actionErr(ctx, a.Tool, err)
	}
	if now.Guard != a.Guard {
		return assistant.ErrStale
	}
	return nil
}

const toolUpdateRecipe = "update_recipe"

func recipeID(in json.RawMessage) (uuid.UUID, error) {
	var v mcpUpdateRecipeIn
	if err := decodeInput(in, &v); err != nil {
		return uuid.Nil, err
	}
	return mcpID("id", v.ID)
}

// withUpdatedAt is an update_recipe input that only applies to the recipe
// as it was at that time.
func withUpdatedAt(in json.RawMessage, at time.Time) (json.RawMessage, error) {
	var v map[string]json.RawMessage
	if err := json.Unmarshal(in, &v); err != nil {
		return nil, err
	}
	// The decoder takes any spelling of the name.
	maps.DeleteFunc(v, func(k string, _ json.RawMessage) bool { return strings.EqualFold(k, "if_updated_at") })
	raw, err := json.Marshal(at)
	if err != nil {
		return nil, err
	}
	v["if_updated_at"] = raw
	return json.Marshal(v)
}

func (b *toolbox) Apply(ctx context.Context, a assistant.Action) error {
	in := a.Input
	if a.Tool == toolInstructions {
		err := b.s.applyInstructions(ctx, a)
		if err != nil && !errors.Is(err, assistant.ErrStale) {
			err = b.actionErr(ctx, a.Tool, err)
		}
		return err
	}
	if a.Tool == toolUpdateRecipe {
		id, err := recipeID(in)
		if err != nil {
			return b.actionErr(ctx, a.Tool, err)
		}
		if _, ok := b.checked[id.String()]; !ok {
			// Not checked since an action before this one changed the recipe.
			if err := b.Check(ctx, a); err != nil {
				return err
			}
		}
		// Compared again with the write, so no change in between is lost.
		if in, err = withUpdatedAt(in, b.checked[id.String()]); err != nil {
			return b.actionErr(ctx, a.Tool, err)
		}
	}
	defer delete(b.checked, a.Target.ID)
	out, failure, err := b.run(ctx, a.Tool, in)
	switch {
	case err != nil:
		return err
	case !out.IsError:
		return nil
	case failure == nil:
		// The input is off the tool's schema; the text is for models.
		failure = errors.New(out.Content)
	}
	return b.actionErr(ctx, a.Tool, failure)
}

// actionErr is why a confirmed action failed, for the member to read.
func (b *toolbox) actionErr(ctx context.Context, tool string, err error) error {
	var p *apiProblem
	var fe fieldErrors
	switch {
	case errors.Is(err, recipes.ErrChanged), errors.As(err, &p) && p.code == codeNoChange:
		return assistant.ErrStale
	case errors.As(err, &p) && len(p.fields) == 0:
		return toolMessage(p.message)
	case errors.As(err, &p):
		return toolMessage(fieldText(ctx, p.fields))
	case errors.As(err, &fe):
		return toolMessage(fieldText(ctx, translateFields(ctx, fe)))
	case isNotFound(err):
		return toolMessage(i18n.T(ctx, "assistant.action.gone"))
	}
	b.s.log.WarnContext(ctx, "assistant action failed", slog.String("tool", tool), slog.Any("err", err))
	return toolMessage(i18n.T(ctx, "assistant.action.failed"))
}

// fieldText words the messages of fields for the member: "Servings: ...",
// or only the message where it says what it is about.
func fieldText(ctx context.Context, fields map[string]string) string {
	var out []string
	for _, f := range slices.Sorted(maps.Keys(fields)) {
		msg := fields[f]
		root, _, _ := strings.Cut(f, ".")
		if key, ok := fieldKeys[root]; ok {
			msg = i18n.T(ctx, key) + ": " + msg
		}
		if !slices.Contains(out, msg) {
			out = append(out, msg)
		}
	}
	return strings.Join(out, " ")
}

// fieldKeys names the tools' input fields.
var fieldKeys = map[string]i18n.Key{
	"name": "assistant.change.name", "description": "assistant.change.description",
	"prep_min": "assistant.change.prep", "cook_min": "assistant.change.cook", "servings": "assistant.change.servings",
	"source_url": "assistant.change.source", "notes": "assistant.change.notes", "tags": "assistant.change.tags",
	"ingredients": "assistant.change.ingredients", "steps": "assistant.change.steps", "links": "assistant.change.links",
	"category": "assistant.change.category", "amount": "assistant.change.amount", "note": "assistant.change.note",
	"date": "assistant.change.date",
}

// ---- References ----

type planRef struct {
	id    string
	label i18n.Key
}

// planRefs are the periods of the plan a message can refer to.
var planRefs = []planRef{
	{assistant.PlanToday, "assistant.ref.today"},
	{assistant.PlanWeek, "assistant.ref.week"},
	{assistant.PlanNextWeek, "assistant.ref.nextWeek"},
}

// findRefs suggests what a message can refer to for the text q typed after
// an @: periods of the plan, lists and recipes whose name contains it, at
// most limit. An empty q suggests the recipes cooked last.
func (s *Server) findRefs(ctx context.Context, q string, limit int) ([]assistant.Ref, error) {
	sc, err := s.db.Scope(ctx)
	if err != nil {
		return nil, err
	}
	key := groceries.NameKey(q)
	matches := func(name string) bool { return strings.Contains(groceries.NameKey(name), key) }

	var out []assistant.Ref
	for _, p := range planRefs {
		if label := i18n.T(ctx, p.label); matches(label) {
			out = append(out, assistant.Ref{Kind: assistant.RefPlan, ID: p.id, Label: label})
		}
	}
	lists, err := s.groceries.Lists(ctx, sc)
	if err != nil {
		return nil, err
	}
	for _, l := range lists {
		if matches(l.Name) {
			out = append(out, assistant.Ref{Kind: assistant.RefList, ID: l.ID.String(), Label: l.Name})
		}
	}
	// Leave room for recipes: most references are to them.
	out = out[:min(len(out), (limit+1)/2)]

	var found []recipes.RecipeName
	if key == "" {
		cards, _, err := s.recipes.LibraryPage(ctx, sc, ctxIdentity(ctx).UserID, recipes.Filter{}, limit)
		if err != nil {
			return nil, err
		}
		for _, c := range cards {
			found = append(found, recipes.RecipeName{ID: c.ID, Name: c.Name})
		}
	} else {
		names, err := s.recipes.Names(ctx, sc)
		if err != nil {
			return nil, err
		}
		found = slices.DeleteFunc(names, func(n recipes.RecipeName) bool { return !matches(n.Name) })
		// Names that start with it first; both parts stay in name order.
		slices.SortStableFunc(found, func(a, b recipes.RecipeName) int {
			return cmp.Compare(strings.Index(groceries.NameKey(a.Name), key), strings.Index(groceries.NameKey(b.Name), key))
		})
	}
	for _, r := range found[:min(len(found), limit-len(out))] {
		out = append(out, assistant.Ref{Kind: assistant.RefRecipe, ID: r.ID.String(), Label: r.Name})
	}
	return out, nil
}

// resolveRefs looks up what refs refer to: known are those the household
// has, once each and with their current names, and content is what they
// hold, for the model.
func (s *Server) resolveRefs(ctx context.Context, refs []assistant.Ref) (known []assistant.Ref, content string, err error) {
	var b strings.Builder
	for _, r := range refs {
		if slices.ContainsFunc(known, func(k assistant.Ref) bool { return k.Kind == r.Kind && k.ID == r.ID }) {
			continue
		}
		label, held, err := s.resolveRef(ctx, r)
		if isNotFound(err) {
			continue
		}
		if err != nil {
			return nil, "", err
		}
		raw, err := json.Marshal(held)
		if err != nil {
			return nil, "", err
		}
		known = append(known, assistant.Ref{Kind: r.Kind, ID: r.ID, Label: label})
		fmt.Fprintf(&b, "%s %s: %s\n", r.Kind, r.ID, raw)
	}
	return known, strings.TrimSpace(b.String()), nil
}

func (s *Server) resolveRef(ctx context.Context, r assistant.Ref) (label string, held any, err error) {
	switch r.Kind {
	case assistant.RefPlan:
		return s.resolvePlan(ctx, r.ID)
	case assistant.RefRecipe:
		id, err := uuid.Parse(r.ID)
		if err != nil || id.String() != r.ID {
			return "", nil, recipes.ErrNotFound
		}
		rec, err := s.doGetRecipe(ctx, id)
		return rec.Name, rec, err
	case assistant.RefList:
		id, err := uuid.Parse(r.ID)
		if err != nil || id.String() != r.ID {
			return "", nil, groceries.ErrNotFound
		}
		l, err := s.doList(ctx, id)
		return l.Name, l, err
	}
	return "", nil, recipes.ErrNotFound
}

func (s *Server) resolvePlan(ctx context.Context, period string) (string, any, error) {
	i := slices.IndexFunc(planRefs, func(p planRef) bool { return p.id == period })
	if i < 0 {
		return "", nil, recipes.ErrNotFound
	}
	label := i18n.T(ctx, planRefs[i].label)
	week, err := s.doGetPlan(ctx, "")
	if err != nil {
		return "", nil, err
	}
	switch period {
	case assistant.PlanToday:
		week.Days = slices.DeleteFunc(week.Days, func(d dayJSON) bool { return d.Date != week.Today })
	case assistant.PlanNextWeek:
		start, err := store.ParseDate(week.Start)
		if err != nil {
			return "", nil, err
		}
		if week, err = s.doGetPlan(ctx, start.AddDays(7).String()); err != nil {
			return "", nil, err
		}
	}
	return label, week, nil
}
