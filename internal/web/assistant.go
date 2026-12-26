package web

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/starfederation/datastar-go/datastar"

	"github.com/raphi011/mise/internal/ai"
	"github.com/raphi011/mise/internal/assistant"
	"github.com/raphi011/mise/internal/auth"
	"github.com/raphi011/mise/internal/groceries"
	"github.com/raphi011/mise/internal/i18n"
	"github.com/raphi011/mise/internal/live"
	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/ui"
)

// The chat assistant's pages. A message starts a run in the background;
// the panel (or the page, without JavaScript) shows the conversation from
// the live stream, so it goes on while the member moves around.

const (
	// refLimit caps the suggestions for an @.
	refLimit = 8
	// assistantRefresh is how often the assistant's page reloads itself
	// without JavaScript while an answer comes in.
	assistantRefresh = 3
)

// assistantAbout sets what the page is about: messages refer to it unless
// the member removes the reference.
func assistantAbout(p *ui.Page, kind assistant.RefKind, id, name string) {
	if p.Assistant != nil {
		p.Assistant.Current = &ui.RefView{Kind: string(kind), ID: id, Label: name}
	}
}

// ---- Page ----

func (s *Server) assistantPage(w http.ResponseWriter, r *http.Request) {
	s.renderAssistant(w, r, http.StatusOK, ui.Form{}, r.URL.Query().Get("ref"), nil)
}

// renderAssistant renders the assistant's page. current is what it was
// opened about, as "kind:id"; refs are the references of a message that was
// not taken, nil to offer just current.
func (s *Server) renderAssistant(w http.ResponseWriter, r *http.Request, status int, f ui.Form, current string, refs []assistant.Ref) {
	ctx := r.Context()
	p := s.page(r, i18n.T(ctx, "assistant.title"), ui.NavNone)
	if p.Assistant == nil {
		s.render(w, r, status, ui.AssistantPage(p, ui.AssistantPageView{Off: true, Admin: identity(r).IsAdmin()}))
		return
	}
	p.Assistant.OnPage = true
	sc, err := s.db.Scope(ctx)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	turns, err := s.assistant.Turns(ctx, sc, identity(r).UserID)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if r.URL.Query().Get("waiting") != "" && slices.ContainsFunc(turns, assistant.Turn.Pending) {
		f.Alert = i18n.T(ctx, "assistant.actions.waiting")
	}
	v := ui.AssistantPageView{Log: s.assistantLog(ctx, turns), Form: f}
	about, ok := parseRef(current)
	if ok {
		known, _, err := s.resolveRefs(ctx, []assistant.Ref{about})
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		if len(known) > 0 {
			v.Current = new(refView(known[0]))
		}
	}
	if refs == nil && v.Current != nil {
		v.Refs = []ui.RefView{*v.Current}
	}
	for _, ref := range refs {
		v.Refs = append(v.Refs, refView(ref))
	}
	if v.Log.Running != "" && r.Method == http.MethodGet {
		// Nothing can be sent meanwhile, so the field is off and the reload
		// takes no typed text with it.
		p.Refresh = assistantRefresh
		v.Waiting = true
	}
	// A refused message stays in the field: no reload, but a way on.
	v.Refused = r.Method != http.MethodGet
	if v.Form.Value("id") == "" {
		if v.Form.Values == nil {
			v.Form.Values = map[string]string{}
		}
		v.Form.Values["id"] = store.NewID().String()
	}
	s.render(w, r, status, ui.AssistantPage(p, v))
}

// parseRef reads a reference as forms and links send it: "kind:id", for
// forms followed by ":label".
func parseRef(raw string) (assistant.Ref, bool) {
	f := strings.SplitN(raw, ":", 3)
	if len(f) < 2 {
		return assistant.Ref{}, false
	}
	ref := assistant.Ref{Kind: assistant.RefKind(f[0]), ID: f[1]}
	if len(f) == 3 {
		ref.Label = f[2]
	}
	switch ref.Kind {
	case assistant.RefRecipe, assistant.RefList, assistant.RefPlan:
		return ref, true
	}
	return assistant.Ref{}, false
}

func refView(r assistant.Ref) ui.RefView {
	return ui.RefView{Kind: string(r.Kind), ID: r.ID, Label: r.Label, Href: refHref(&r)}
}

// refHref is the page of what r refers to, or empty.
func refHref(r *assistant.Ref) string {
	if r == nil || r.ID == "" {
		return ""
	}
	return ui.RefHref(string(r.Kind), r.ID)
}

// assistantRefs suggests what to refer to for the text after an @.
func (s *Server) assistantRefs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if !s.assistantOn(ctx) {
		s.notFound(w, r)
		return
	}
	found, err := s.findRefs(ctx, r.URL.Query().Get("q"), refLimit)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	// What starts with the text goes first, then what has a word that does.
	if key := groceries.NameKey(r.URL.Query().Get("q")); key != "" {
		rank := func(f assistant.Ref) int {
			name := groceries.NameKey(f.Label)
			switch {
			case strings.HasPrefix(name, key):
				return 0
			case strings.Contains(name, " "+key):
				return 1
			}
			return 2
		}
		slices.SortStableFunc(found, func(a, b assistant.Ref) int { return cmp.Compare(rank(a), rank(b)) })
	}
	type ref struct {
		Value  string `json:"value"`
		Detail string `json:"detail"`
	}
	out := make([]ref, len(found))
	for i, f := range found {
		out[i] = ref{Value: refView(f).Value(), Detail: i18n.T(ctx, refKindKeys[f.Kind])}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

var refKindKeys = map[assistant.RefKind]i18n.Key{
	assistant.RefRecipe: "assistant.refs.recipe",
	assistant.RefList:   "assistant.refs.list",
	assistant.RefPlan:   "assistant.refs.plan",
}

// ---- Writes ----

func (s *Server) assistantSend(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sc, err := s.db.Scope(ctx)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	f := formOf(r, "id", "text")
	in := assistant.SendInput{Text: f.Value("text")}
	// A bad or missing id only loses the protection against sending twice.
	in.ID, _ = uuid.Parse(f.Value("id"))
	for _, raw := range r.PostForm["ref"] {
		if ref, ok := parseRef(raw); ok {
			in.Refs = append(in.Refs, ref)
		}
	}
	posted := slices.Clone(in.Refs)
	// An @name typed in full counts too, unless its reference was removed.
	var removed []assistant.Ref
	for _, raw := range r.PostForm["removed"] {
		if ref, ok := parseRef(raw); ok {
			removed = append(removed, ref)
		}
	}
	found, err := s.mentioned(ctx, sc, in.Text)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	for _, m := range found {
		same := func(o assistant.Ref) bool { return o.Kind == m.Kind && o.ID == m.ID }
		if !slices.ContainsFunc(in.Refs, same) && !slices.ContainsFunc(removed, same) {
			in.Refs = append(in.Refs, m)
		}
	}

	t, err := s.assistant.Send(ctx, sc, identity(r).UserID, in)
	status := http.StatusUnprocessableEntity
	var bad bool
	if f, bad = withErrors(ctx, f, err); !bad && err != nil {
		var msg i18n.Key
		if msg, status = assistantProblem(err); status == 0 {
			s.serverError(w, r, err)
			return
		}
		f.Alert = i18n.T(ctx, msg)
	}
	switch {
	case err == nil && isDatastar(r):
		// The stream shows the turn. Sent from here as well, an early
		// state could arrive after a later one.
		s.sendPatches(w, r, patchTempl(ui.AssistantNote("", t.ID.String())))
	case err == nil:
		s.toAssistant(w, r, t.ID, false)
	case isDatastar(r):
		s.sendPatches(w, r, patchTempl(ui.AssistantNote(cmp.Or(f.Error("text"), f.Error("refs"), f.Alert), "")))
	default:
		// The id may be what was wrong with it.
		delete(f.Values, "id")
		if posted == nil {
			posted = []assistant.Ref{}
		}
		s.renderAssistant(w, r, status, f, r.PostFormValue("current"), posted)
	}
}

// assistantProblem words an error of the assistant that is not a failure of
// mise; status is 0 for others.
func assistantProblem(err error) (msg i18n.Key, status int) {
	switch {
	case errors.Is(err, assistant.ErrBusy):
		return "assistant.error.busy", http.StatusConflict
	case errors.Is(err, assistant.ErrTooMany):
		return "assistant.error.tooMany", http.StatusTooManyRequests
	case errors.Is(err, assistant.ErrNotFound):
		return "assistant.error.notFound", http.StatusNotFound
	case errors.Is(err, ai.ErrDisabled):
		return "assistant.error.off", http.StatusForbidden
	case errors.Is(err, ai.ErrUnreadable):
		return "assistant.error.provider", http.StatusServiceUnavailable
	}
	return msg, 0
}

// toAssistant goes back to the assistant's page after a plain form post, at
// turn unless it is nil, with what the page was about. waiting has the page
// say that changes still wait for a decision.
func (s *Server) toAssistant(w http.ResponseWriter, r *http.Request, turn uuid.UUID, waiting bool) {
	q := url.Values{}
	if ref, ok := parseRef(r.PostFormValue("current")); ok {
		q.Set("ref", string(ref.Kind)+":"+ref.ID)
	}
	if waiting {
		q.Set("waiting", "1")
	}
	target := ui.AssistantPath
	if len(q) > 0 {
		target += "?" + q.Encode()
	}
	if turn != uuid.Nil {
		target += "#turn-" + turn.String()
	}
	seeOther(w, r, target)
}

// assistantChat answers what changes the conversation as a whole.
func (s *Server) assistantChat(w http.ResponseWriter, r *http.Request, change func(context.Context, store.Scoped, uuid.UUID) error) {
	ctx := r.Context()
	sc, err := s.db.Scope(ctx)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	user := identity(r).UserID
	if err := change(ctx, sc, user); err != nil {
		s.serverError(w, r, err)
		return
	}
	if !isDatastar(r) {
		s.toAssistant(w, r, uuid.Nil, false)
		return
	}
	turns, err := s.assistant.Turns(ctx, sc, user)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.sendPatches(w, r, patchTempl(ui.AssistantLog(s.assistantLog(ctx, turns))), patchTempl(ui.AssistantNote("", "")))
}

func (s *Server) assistantStop(w http.ResponseWriter, r *http.Request) {
	s.assistantChat(w, r, s.assistant.Stop)
}

func (s *Server) assistantClear(w http.ResponseWriter, r *http.Request) {
	s.assistantChat(w, r, s.assistant.Clear)
}

// decision decides those of a turn's waiting actions that actions names.
type decision func(ctx context.Context, sc store.Scoped, user, turn uuid.UUID, actions []string) (assistant.Turn, error)

func (s *Server) assistantConfirm(w http.ResponseWriter, r *http.Request) {
	s.assistantDecide(w, r, s.assistant.Confirm)
}

func (s *Server) assistantDismiss(w http.ResponseWriter, r *http.Request) {
	s.assistantDecide(w, r, s.assistant.Dismiss)
}

// shownActions are the ids of the actions the member had in front of them
// when they decided.
func shownActions(r *http.Request) []string {
	_ = r.PostFormValue("action") // parses the form
	return r.PostForm["action"]
}

func (s *Server) assistantDecide(w http.ResponseWriter, r *http.Request, decide decision) {
	ctx := r.Context()
	id, sc, ok := s.groceriesTarget(w, r)
	if !ok {
		return
	}
	t, err := decide(ctx, sc, identity(r).UserID, id, shownActions(r))
	if err != nil {
		msg, status := assistantProblem(err)
		switch {
		case status == 0:
			s.serverError(w, r, err)
		case isDatastar(r):
			s.sendPatches(w, r, patchTempl(ui.AssistantNote(i18n.T(ctx, msg), "")))
		default:
			s.renderAssistant(w, r, status, ui.Form{Alert: i18n.T(ctx, msg)}, "", nil)
		}
		return
	}
	// What was not on the card they decided still waits.
	waiting := t.Pending()
	if !isDatastar(r) {
		s.toAssistant(w, r, t.ID, waiting)
		return
	}
	var note string
	if waiting {
		note = i18n.T(ctx, "assistant.actions.waiting")
	}
	s.sendPatches(w, r, patchTempl(ui.AssistantTurn(turnView(ctx, t))), patchTempl(ui.AssistantNote(note, "")))
}

// mentioned finds what the @names in text refer to: recipes, lists and
// parts of the plan, by their exact names in any case. Of names that start
// alike the longest counts; one that several things share counts for none.
func (s *Server) mentioned(ctx context.Context, sc store.Scoped, text string) ([]assistant.Ref, error) {
	if !strings.Contains(text, "@") {
		return nil, nil
	}
	var all []assistant.Ref
	for _, p := range planRefs {
		all = append(all, assistant.Ref{Kind: assistant.RefPlan, ID: p.id, Label: i18n.T(ctx, p.label)})
	}
	lists, err := s.groceries.Lists(ctx, sc)
	if err != nil {
		return nil, err
	}
	for _, l := range lists {
		all = append(all, assistant.Ref{Kind: assistant.RefList, ID: l.ID.String(), Label: l.Name})
	}
	names, err := s.recipes.Names(ctx, sc)
	if err != nil {
		return nil, err
	}
	for _, n := range names {
		all = append(all, assistant.Ref{Kind: assistant.RefRecipe, ID: n.ID.String(), Label: n.Name})
	}

	wordy := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
	var out []assistant.Ref
	parts := strings.Split(text, "@")
	for i, part := range parts[1:] {
		if before, _ := utf8.DecodeLastRuneInString(parts[i]); wordy(before) {
			continue // an email address
		}
		part = strings.ToLower(part)
		var best []assistant.Ref
		length := 0
		for _, ref := range all {
			label := strings.ToLower(ref.Label)
			rest, ok := strings.CutPrefix(part, label)
			next, _ := utf8.DecodeRuneInString(rest)
			switch {
			case !ok || rest != "" && wordy(next) || len(label) < length || label == "":
			case len(label) > length:
				best, length = []assistant.Ref{ref}, len(label)
			default:
				best = append(best, ref)
			}
		}
		if len(best) == 1 {
			out = append(out, best[0])
		}
	}
	return out, nil
}

// ---- Live ----

// assistantLive follows the viewer's conversation. While an answer comes
// in only its turn is sent; when it is over, or anything else changed, the
// whole conversation is.
func (s *Server) assistantLive(w http.ResponseWriter, r *http.Request, sc store.Scoped, id *auth.Identity) {
	if !s.assistantOn(r.Context()) {
		s.notFound(w, r)
		return
	}
	var shown uuid.UUID // the running turn the page has
	s.serveLive(w, r, id, live.Stream{
		Refresh: func(ctx context.Context, sse *datastar.ServerSentEventGenerator) error {
			if t, ok := s.assistant.Running(id.UserID, sc.HouseholdID()); ok && t.ID == shown {
				return sse.PatchElementTempl(ui.AssistantTurn(turnView(ctx, t)))
			}
			turns, err := s.assistant.Turns(ctx, sc, id.UserID)
			if err != nil {
				return err
			}
			v := s.assistantLog(ctx, turns)
			shown, _ = uuid.Parse(v.Running)
			return sse.PatchElementTempl(ui.AssistantLog(v))
		},
		Relevant: func(e live.Event) bool { return e.Kind == live.AssistantChanged && e.UserID == id.UserID },
	})
}

// ---- Views ----

func (s *Server) assistantLog(ctx context.Context, turns []assistant.Turn) ui.AssistantLogView {
	var v ui.AssistantLogView
	for _, t := range turns {
		tv := turnView(ctx, t)
		if tv.Running {
			v.Running = tv.ID
		}
		v.Turns = append(v.Turns, tv)
	}
	return v
}

func turnView(ctx context.Context, t assistant.Turn) ui.AssistantTurnView {
	running := t.Status == assistant.StatusRunning
	v := ui.AssistantTurnView{
		ID: t.ID.String(), Text: t.Text, Running: running, Reply: ui.ParseReply(t.Reply, running),
		Pending: t.Pending(), Stopped: t.Status == assistant.StatusCanceled,
	}
	for _, r := range t.Refs {
		v.Refs = append(v.Refs, refView(r))
	}
	for _, st := range t.Steps {
		step := ui.AssistantStep{Label: st.Label, Before: st.Before, Href: refHref(st.Ref), State: string(st.State)}
		if st.Tool == assistant.StepRef {
			step.Text = i18n.T(ctx, "assistant.step.refGone")
			step.State = ui.StepFailed
			v.Steps = append(v.Steps, step)
			continue
		}
		tool := assistantTool(st.Tool)
		step.Text = i18n.T(ctx, tool.label)
		if tool.lookup && !running {
			v.Lookups = append(v.Lookups, step)
			continue
		}
		v.Steps = append(v.Steps, step)
	}
	for _, a := range t.Actions {
		tool := assistantTool(a.Tool)
		action := ui.AssistantAction{ID: a.ID, Title: i18n.T(ctx, tool.label), Label: a.Target.Label, State: string(a.State)}
		if !tool.deletes || a.State != assistant.ActionDone {
			action.Href = refHref(&a.Target)
		}
		if a.State == assistant.ActionPending && tool.deletes {
			v.Danger = true
		}
		if a.State == assistant.ActionFailed {
			action.Error = actionError(ctx, a)
		}
		for _, c := range a.Changes {
			if c.Field == changeRecipes {
				if n, err := strconv.Atoi(c.After); err == nil {
					action.Recipes = n
					continue
				}
			}
			action.Changes = append(action.Changes, changeView(ctx, c))
		}
		if a.Tool == "set_recipe_photo" && !slices.ContainsFunc(a.Changes, func(c assistant.Change) bool { return c.Before+c.After != "" }) {
			// A photo the assistant was given as data has no address.
			action.Changes = nil
		}
		v.Actions = append(v.Actions, action)
	}
	if t.Status == assistant.StatusFailed {
		v.Failure = &ui.AssistantFailure{Text: i18n.T(ctx, turnErrorKey(t.ErrorCode)), Detail: t.ErrorDetail}
	}
	return v
}

func turnErrorKey(code ai.ErrorCode) i18n.Key {
	switch code {
	case ai.CodeProviderError:
		return "assistant.error.provider"
	case ai.CodeRefused:
		return "assistant.error.refused"
	case ai.CodeLimit:
		return "assistant.error.limit"
	}
	return "assistant.error.interrupted"
}

func actionError(ctx context.Context, a assistant.Action) string {
	switch a.ErrorCode {
	case assistant.CodeStale:
		return i18n.T(ctx, "assistant.action.stale")
	case assistant.CodeInterrupted:
		return i18n.T(ctx, "assistant.action.interrupted")
	}
	return cmp.Or(a.Error, i18n.T(ctx, "assistant.action.failed"))
}

func changeView(ctx context.Context, c assistant.Change) ui.AssistantChange {
	v := ui.AssistantChange{Before: textLines(c.Before), After: textLines(c.After)}
	switch c.Field {
	case changeURL, changePhoto, changeSource:
		v.Address = true
	}
	key, ok := changeKeys[c.Field]
	if !ok {
		key = "assistant.change.other"
	}
	if c.Field == changeList && c.After != "" {
		key = "assistant.change.move"
	}
	v.Label = i18n.T(ctx, key)
	return v
}

func textLines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// changeKeys names the fields of assistant.Change.
var changeKeys = map[string]i18n.Key{
	changeName:        "assistant.change.name",
	changeDescription: "assistant.change.description",
	changePrep:        "assistant.change.prep",
	changeCook:        "assistant.change.cook",
	changeServings:    "assistant.change.servings",
	changeSource:      "assistant.change.source",
	changeNotes:       "assistant.change.notes",
	changeTags:        "assistant.change.tags",
	changeIngredients: "assistant.change.ingredients",
	changeSteps:       "assistant.change.steps",
	changeLinks:       "assistant.change.links",
	changePhoto:       "assistant.change.photo",
	changeURL:         "assistant.change.url",
	changeDate:        "assistant.change.date",
	changePlanned:     "assistant.change.planned",
	changeList:        "assistant.change.list",
	changeEntries:     "assistant.change.entries",
	changeCategory:    "assistant.change.category",
	changeAmount:      "assistant.change.amount",
	changeNote:        "assistant.change.note",
	changeRecipes:     "assistant.change.recipes",
}

// toolView is how the conversation shows a tool.
type toolView struct {
	label i18n.Key
	// lookup tools only read; deletes marks those that take something away.
	lookup, deletes bool
}

var toolViews = map[string]toolView{
	"search_recipes":       {label: "assistant.tool.searchRecipes", lookup: true},
	"get_recipe":           {label: "assistant.tool.getRecipe", lookup: true},
	"get_plan":             {label: "assistant.tool.getPlan", lookup: true},
	"list_shopping_lists":  {label: "assistant.tool.lists", lookup: true},
	"get_shopping_list":    {label: "assistant.tool.getList", lookup: true},
	"suggest_recipes":      {label: "assistant.tool.suggest", lookup: true},
	"list_tags":            {label: "assistant.tool.tags", lookup: true},
	"get_recipe_nutrition": {label: "assistant.tool.nutrition", lookup: true},
	"search_web_recipes":   {label: "assistant.tool.searchWeb", lookup: true},
	"create_recipe":        {label: "assistant.tool.createRecipe"},
	"update_recipe":        {label: "assistant.tool.updateRecipe"},
	"delete_recipe":        {label: "assistant.tool.deleteRecipe", deletes: true},
	"set_recipe_photo":     {label: "assistant.tool.setPhoto"},
	"remove_recipe_photo":  {label: "assistant.tool.removePhoto", deletes: true},
	"set_favourite":        {label: "assistant.tool.favourite"},
	"mark_cooked":          {label: "assistant.tool.cooked"},
	"import_recipe":        {label: "assistant.tool.import"},
	"plan_meal":            {label: "assistant.tool.planMeal"},
	"update_meal":          {label: "assistant.tool.updateMeal"},
	"remove_meal":          {label: "assistant.tool.removeMeal", deletes: true},
	"add_recipe_to_list":   {label: "assistant.tool.addRecipe"},
	"add_to_shopping_list": {label: "assistant.tool.addEntry"},
	"update_entry":         {label: "assistant.tool.updateEntry"},
	"check_entry":          {label: "assistant.tool.checkEntry"},
	"uncheck_entry":        {label: "assistant.tool.uncheckEntry"},
	"remove_entry":         {label: "assistant.tool.removeEntry", deletes: true},
	"clear_cart":           {label: "assistant.tool.clearCart", deletes: true},
	"create_shopping_list": {label: "assistant.tool.createList"},
	"rename_shopping_list": {label: "assistant.tool.renameList"},
	"delete_shopping_list": {label: "assistant.tool.deleteList", deletes: true},
}

// assistantTool is how to show a tool; models also ask for ones that don't
// exist.
func assistantTool(name string) toolView {
	if v, ok := toolViews[name]; ok {
		return v
	}
	return toolView{label: "assistant.tool.unknown", lookup: true}
}
