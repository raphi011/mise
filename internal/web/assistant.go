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

	"github.com/raphi011/mise/internal/ai"
	"github.com/raphi011/mise/internal/assistant"
	"github.com/raphi011/mise/internal/groceries"
	"github.com/raphi011/mise/internal/i18n"
	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/ui"
)

// What the assistant's panel and the Chat pages (chats.go) share. A message
// starts a run in the background; panel and page show the conversation from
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

// ---- References ----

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
	badPhoto, photosOK, err := s.readMessage(w, r, sc)
	if err != nil {
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	f := formOf(r, "id", "text")
	in := assistant.SendInput{Text: f.Value("text"), New: r.PostFormValue("new") != "", Attachments: photoIDs(r)}
	if in.Conversation, err = s.postedChat(r, sc, in.New); err != nil {
		s.serverError(w, r, err)
		return
	}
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

	var t assistant.Turn
	if photosOK {
		t, err = s.assistant.Send(ctx, sc, identity(r).UserID, in)
	} else {
		err = assistant.FieldErrors{"photos": badPhoto}
	}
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
	elsewhere, eerr := s.chatElsewhere(ctx, sc, identity(r).UserID, in.Conversation)
	if eerr != nil {
		s.serverError(w, r, eerr)
		return
	}
	if errors.Is(err, assistant.ErrBusy) && elsewhere != nil {
		f.Alert = i18n.T(ctx, "assistant.error.busyElsewhere")
	}
	switch {
	case err == nil && isDatastar(r):
		// The stream shows the turn. Sent from here as well, an early
		// state could arrive after a later one.
		s.sendPatches(w, r, patchTempl(ui.AssistantNote("", t.ID.String(), t.Conversation.String())))
	case err == nil:
		s.toChat(w, r, t.Conversation, t.ID, false)
	case isDatastar(r):
		s.sendPatches(w, r, patchTempl(ui.AssistantNote(cmp.Or(f.Error("text"), f.Error("refs"), f.Error("photos"), f.Alert), "", "")), patchTempl(ui.AssistantElsewhere(elsewhere)))
	default:
		// The id may be what was wrong with it.
		delete(f.Values, "id")
		if posted == nil {
			posted = []assistant.Ref{}
		}
		page := chatPage{form: f, about: r.PostFormValue("current"), refs: posted}
		gone := errors.Is(err, assistant.ErrNoConversation)
		if page.photos, err = s.assistant.Unsent(ctx, sc, identity(r).UserID, in.Attachments); err != nil {
			s.serverError(w, r, err)
			return
		}
		page.chat, err = s.assistant.Conversation(ctx, sc, identity(r).UserID, in.Conversation)
		if page.fresh = errors.Is(err, assistant.ErrNoConversation); err != nil && !page.fresh {
			s.serverError(w, r, err)
			return
		}
		if gone {
			// The text is still there to start another one with.
			page.form.Alert = i18n.T(ctx, "assistant.error.chatGoneNew")
		}
		s.renderChat(w, r, status, page)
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
	case errors.Is(err, assistant.ErrNoConversation):
		return "assistant.error.chatGone", http.StatusNotFound
	case errors.Is(err, ai.ErrDisabled):
		return "assistant.error.off", http.StatusForbidden
	case errors.Is(err, ai.ErrUnreadable):
		return "assistant.error.provider", http.StatusServiceUnavailable
	}
	return msg, 0
}

// toChat goes back to a chat's page after a plain form post, at turn unless
// it is nil, with what the page was about. waiting has the page say that
// changes still wait for a decision.
func (s *Server) toChat(w http.ResponseWriter, r *http.Request, chat, turn uuid.UUID, waiting bool) {
	q := url.Values{}
	if ref, ok := parseRef(r.PostFormValue("current")); ok {
		q.Set("ref", string(ref.Kind)+":"+ref.ID)
	}
	if waiting {
		q.Set("waiting", "1")
	}
	target := ui.ChatHref(chat.String())
	if len(q) > 0 {
		target += "?" + q.Encode()
	}
	if turn != uuid.Nil {
		target += "#turn-" + turn.String()
	}
	seeOther(w, r, target)
}

// postedChat is the chat a form is about. Without one it is the latest, or
// uuid.Nil when there is none or fresh says that the form starts one.
func (s *Server) postedChat(r *http.Request, sc store.Scoped, fresh bool) (uuid.UUID, error) {
	if id, err := uuid.Parse(r.PostFormValue("chat")); err == nil || fresh {
		return id, nil
	}
	c, err := s.assistant.Latest(r.Context(), sc, identity(r).UserID)
	if errors.Is(err, assistant.ErrNoConversation) {
		err = nil
	}
	return c.ID, err
}

// assistantStop stops the answer in the chat it is posted from.
func (s *Server) assistantStop(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sc, err := s.db.Scope(ctx)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	user := identity(r).UserID
	chat, err := s.postedChat(r, sc, false)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if err := s.assistant.Stop(ctx, sc, user, chat); err != nil {
		s.serverError(w, r, err)
		return
	}
	if !isDatastar(r) {
		if chat == uuid.Nil {
			seeOther(w, r, ui.AssistantPath)
			return
		}
		s.toChat(w, r, chat, uuid.Nil, false)
		return
	}
	// The stream shows the stopped turn.
	s.sendPatches(w, r, patchTempl(ui.AssistantNote("", "", "")))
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
			s.sendPatches(w, r, patchTempl(ui.AssistantNote(i18n.T(ctx, msg), "", "")))
		case errors.Is(err, assistant.ErrBusy):
			// Only the running turn itself is.
			running, _ := s.assistant.Running(identity(r).UserID, sc.HouseholdID())
			c, err := s.assistant.Conversation(ctx, sc, identity(r).UserID, running.Conversation)
			if err != nil && !errors.Is(err, assistant.ErrNoConversation) {
				s.serverError(w, r, err)
				return
			}
			s.renderChat(w, r, status, chatPage{chat: c, fresh: err != nil, form: ui.Form{Alert: i18n.T(ctx, msg)}})
		default:
			s.renderChat(w, r, status, chatPage{fresh: true, home: true, form: ui.Form{Alert: i18n.T(ctx, msg)}})
		}
		return
	}
	// What was not on the card they decided still waits.
	waiting := t.Pending()
	if !isDatastar(r) {
		s.toChat(w, r, t.Conversation, t.ID, waiting)
		return
	}
	var note string
	if waiting {
		note = i18n.T(ctx, "assistant.actions.waiting")
	}
	s.sendPatches(w, r, patchTempl(ui.AssistantTurn(s.turnWithPhotos(ctx, t))), patchTempl(ui.AssistantNote(note, "", "")))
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

// ---- Views ----

func (s *Server) assistantLog(ctx context.Context, chat uuid.UUID, turns []assistant.Turn) ui.AssistantLogView {
	var v ui.AssistantLogView
	if chat != uuid.Nil {
		v.Chat = chat.String()
	}
	for _, t := range turns {
		tv := s.turnWithPhotos(ctx, t)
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
	v.SentPhotos = photoViews(t.Attachments)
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
		if st.Tool == toolSearchPhotos {
			step.Href = "" // the label is what was searched for, not the recipe
		}
		if tool.lookup && !running {
			v.Lookups = append(v.Lookups, step)
			continue
		}
		v.Steps = append(v.Steps, step)
	}
	for _, a := range t.Actions {
		tool := assistantTool(a.Tool)
		action := ui.AssistantAction{ID: a.ID, Title: i18n.T(ctx, tool.label), Label: showHidden(ctx, a.Target.Label), State: string(a.State)}
		if a.Target.Kind == assistant.RefInstructions {
			action.Label = i18n.T(ctx, "instructions.title") // not the one of back then
		}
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
	case ai.CodeNoImages:
		return "assistant.error.noImages"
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
	v := ui.AssistantChange{Before: textLines(showHidden(ctx, c.Before)), After: textLines(showHidden(ctx, c.After))}
	switch c.Field {
	case changeURL, changePhoto, changeSource:
		v.Address = true
	case changeInstructions, changePrivate:
		v.Whole = true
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

// showHidden puts a note in the place of characters that a member could not
// see in what they confirm (assistant.Hidden). It leaves those that writing
// needs: joiners inside emoji and in scripts other than Latin, Greek and
// Cyrillic, and one variation selector after a symbol or digit.
func showHidden(ctx context.Context, s string) string {
	if !strings.ContainsFunc(s, assistant.Hidden) {
		return s
	}
	var b strings.Builder
	hidden := 0
	flush := func() {
		if hidden > 0 {
			b.WriteString(plural(ctx, hidden, "assistant.change.hiddenOne", "assistant.change.hidden"))
		}
		hidden = 0
	}
	var base, last rune // the last visible character, and the last one kept
	for _, r := range s {
		keep := !assistant.Hidden(r) || r == '\n' || r == '\r' || r == '\t'
		switch {
		case keep:
			base = r
		case hidden > 0 || base == 0:
		case r == '\ufe0e' || r == '\ufe0f':
			keep = last == base && (unicode.IsSymbol(base) || unicode.IsPunct(base) || unicode.IsDigit(base))
		case r == '\u200c' || r == '\u200d':
			keep = (last == base || last == '\ufe0f') && (unicode.IsSymbol(base) || unicode.In(base, unicode.L, unicode.M)) &&
				!unicode.In(base, unicode.Latin, unicode.Greek, unicode.Cyrillic)
		}
		if !keep {
			hidden++
			continue
		}
		flush()
		b.WriteRune(r)
		last = r
	}
	flush()
	return b.String()
}

func textLines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// changeKeys names the fields of assistant.Change.
var changeKeys = map[string]i18n.Key{
	changeName:         "assistant.change.name",
	changeDescription:  "assistant.change.description",
	changePrep:         "assistant.change.prep",
	changeCook:         "assistant.change.cook",
	changeServings:     "assistant.change.servings",
	changeSource:       "assistant.change.source",
	changeNotes:        "assistant.change.notes",
	changeTags:         "assistant.change.tags",
	changeIngredients:  "assistant.change.ingredients",
	changeSteps:        "assistant.change.steps",
	changeLinks:        "assistant.change.links",
	changePhoto:        "assistant.change.photo",
	changeURL:          "assistant.change.url",
	changeDate:         "assistant.change.date",
	changePlanned:      "assistant.change.planned",
	changeList:         "assistant.change.list",
	changeEntries:      "assistant.change.entries",
	changeCategory:     "assistant.change.category",
	changeAmount:       "assistant.change.amount",
	changeNote:         "assistant.change.note",
	changeRecipes:      "assistant.change.recipes",
	changeInstructions: "assistant.change.instructions",
	changePrivate:      "assistant.change.private",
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
	"get_cooking_history":  {label: "assistant.tool.history", lookup: true},
	"search_web_recipes":   {label: "assistant.tool.searchWeb", lookup: true},
	toolInstructions:       {label: "assistant.tool.instructions"},
	toolSearchPhotos:       {label: "assistant.tool.searchPhotos", lookup: true},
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
