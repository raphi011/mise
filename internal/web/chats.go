package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/starfederation/datastar-go/datastar"

	"github.com/raphi011/mise/internal/assistant"
	"github.com/raphi011/mise/internal/auth"
	"github.com/raphi011/mise/internal/i18n"
	"github.com/raphi011/mise/internal/live"
	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/ui"
)

// The Chat pages: the list of a member's conversations and each one on an
// address of its own. The panel on other pages shows the same
// conversations; what they share is in assistant.go.

const (
	// chatsShown is how many chats the list starts with; "Show more" asks
	// for twice as many, up to maxChatsShown.
	chatsShown    = 30
	maxChatsShown = 30 << 10
)

// chat wraps the assistant's handlers: while it is off in the household
// they answer with a page that says so and lists the member's chats. Those
// and the member's instructions can still be deleted, so deleting is not
// wrapped.
func (s *Server) chat(h http.HandlerFunc) http.Handler {
	return s.user(func(w http.ResponseWriter, r *http.Request) {
		if s.assistantOn(r.Context()) {
			h(w, r)
			return
		}
		ctx := r.Context()
		if isDatastar(r) {
			s.sendPatches(w, r, patchTempl(ui.AssistantNote(i18n.T(ctx, "assistant.error.off"), "", "")))
			return
		}
		status := http.StatusOK
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			status = http.StatusForbidden
		}
		sc, err := s.db.Scope(ctx)
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		list, err := s.chatList(ctx, sc, identity(r), "", chatLimit(r.URL.Query().Get("chats")))
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		list.Closed = true
		kept, err := s.hasInstructions(ctx, sc)
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		s.render(w, r, status, ui.AssistantOffPage(s.page(r, i18n.T(ctx, "chat.title"), ui.NavNone), identity(r).IsAdmin(), list, kept))
	})
}

// chatTarget is the chat named by the path.
func (s *Server) chatTarget(w http.ResponseWriter, r *http.Request) (assistant.Conversation, store.Scoped, bool) {
	ctx := r.Context()
	sc, err := s.db.Scope(ctx)
	if err != nil {
		s.serverError(w, r, err)
		return assistant.Conversation{}, sc, false
	}
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		s.chatGone(w, r)
		return assistant.Conversation{}, sc, false
	}
	c, err := s.assistant.Conversation(ctx, sc, identity(r).UserID, id)
	if errors.Is(err, assistant.ErrNoConversation) {
		s.chatGone(w, r)
		return c, sc, false
	}
	if err != nil {
		s.serverError(w, r, err)
		return c, sc, false
	}
	return c, sc, true
}

func (s *Server) chatGone(w http.ResponseWriter, r *http.Request) {
	if isDatastar(r) {
		// The list on the page is out of date.
		s.redirect(w, r, ui.AssistantPath)
		return
	}
	p := s.page(r, i18n.T(r.Context(), "chat.notFound.title"), ui.NavChat)
	s.render(w, r, http.StatusNotFound, ui.ChatGonePage(p))
}

// ---- Pages ----

// chatsPage is the list; screens with room for it show a new chat beside
// it.
func (s *Server) chatsPage(w http.ResponseWriter, r *http.Request) {
	s.renderChat(w, r, http.StatusOK, chatPage{fresh: true, home: true, about: r.URL.Query().Get("ref")})
}

func (s *Server) newChatPage(w http.ResponseWriter, r *http.Request) {
	s.renderChat(w, r, http.StatusOK, chatPage{fresh: true, about: r.URL.Query().Get("ref")})
}

// currentChatPage leads to the member's latest chat, with the reference the
// link carries.
func (s *Server) currentChatPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sc, err := s.db.Scope(ctx)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	target := ui.ChatNewPath
	switch c, err := s.assistant.Latest(ctx, sc, identity(r).UserID); {
	case err == nil:
		target = ui.ChatHref(c.ID.String())
	case !errors.Is(err, assistant.ErrNoConversation):
		s.serverError(w, r, err)
		return
	}
	if ref, ok := parseRef(r.URL.Query().Get("ref")); ok {
		target += "?" + url.Values{"ref": {string(ref.Kind) + ":" + ref.ID}}.Encode()
	}
	http.Redirect(w, r, target, http.StatusFound)
}

func (s *Server) chatPage(w http.ResponseWriter, r *http.Request) {
	c, sc, ok := s.chatTarget(w, r)
	if !ok {
		return
	}
	before, err := uuid.Parse(r.URL.Query().Get("before"))
	if err != nil {
		s.renderChat(w, r, http.StatusOK, chatPage{chat: c, about: r.URL.Query().Get("ref")})
		return
	}
	if !isDatastar(r) {
		s.renderChat(w, r, http.StatusOK, chatPage{chat: c, before: before})
		return
	}
	ctx := r.Context()
	turns, older, err := s.assistant.Turns(ctx, sc, identity(r).UserID, c.ID, assistant.Page{Before: before, Limit: assistant.PageTurns})
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.sendPatches(w, r, patchTempl(ui.AssistantMore(moreView(c.ID, turns, older))), func(sse *datastar.ServerSentEventGenerator) error {
		if len(turns) == 0 {
			return nil
		}
		return sse.PatchElementTempl(ui.AssistantTurns(s.assistantLog(ctx, c.ID, turns).Turns),
			datastar.WithSelectorID("assistant-older"), datastar.WithModePrepend())
	})
}

// chatPage says what renderChat shows: a chat, or with fresh one that is
// not started yet.
type chatPage struct {
	chat  assistant.Conversation
	fresh bool
	home  bool
	// before shows the messages before this turn.
	before uuid.UUID
	form   ui.Form
	// about is what the page was opened about, as "kind:id"; refs are the
	// references of a message that was not taken, nil to offer just about.
	about string
	refs  []assistant.Ref
	// photos are those of a message that was not taken.
	photos []assistant.Attachment
}

func (s *Server) renderChat(w http.ResponseWriter, r *http.Request, status int, in chatPage) {
	ctx := r.Context()
	id := identity(r)
	sc, err := s.db.Scope(ctx)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	title := chatTitle(ctx, in.chat)
	switch {
	case in.home:
		title = i18n.T(ctx, "chat.title")
	case in.fresh:
		title = i18n.T(ctx, "assistant.new")
	}
	p := s.page(r, title, ui.NavChat)
	if p.Assistant != nil {
		p.Assistant.OnPage = true
	}
	if !in.home {
		p.BackHref, p.BackLabel = ui.AssistantPath, i18n.T(ctx, "chat.all")
	}
	v := ui.AssistantPageView{New: in.fresh, Home: in.home, Older: in.before != uuid.Nil, Form: in.form,
		Limit: chatLimit(r.URL.Query().Get("chats"))}
	var shown string
	if in.fresh {
		in.chat.ID = store.NewID()
	} else {
		shown = in.chat.ID.String()
	}
	v.Chat = in.chat.ID.String()
	v.Sites = p.Assistant != nil && p.Assistant.Sites
	p.Actions = ui.ChatActions(shown)
	if v.List, err = s.chatList(ctx, sc, id, shown, v.Limit); err != nil {
		s.serverError(w, r, err)
		return
	}
	turns, older, err := s.assistant.Turns(ctx, sc, id.UserID, in.chat.ID, assistant.Page{Before: in.before, Limit: assistant.PageTurns})
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	v.Log, v.More = s.assistantLog(ctx, in.chat.ID, turns), moreView(in.chat.ID, turns, older)
	if v.Elsewhere, err = s.chatElsewhere(ctx, sc, id.UserID, in.chat.ID); err != nil {
		s.serverError(w, r, err)
		return
	}
	if r.URL.Query().Get("waiting") != "" && slices.ContainsFunc(turns, assistant.Turn.Pending) {
		v.Form.Alert = i18n.T(ctx, "assistant.actions.waiting")
	}
	if about, ok := parseRef(in.about); ok {
		known, _, err := s.resolveRefs(ctx, []assistant.Ref{about})
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		if len(known) > 0 {
			v.Current = new(refView(known[0]))
		}
	}
	if in.refs == nil && v.Current != nil {
		v.Refs = []ui.RefView{*v.Current}
	}
	for _, ref := range in.refs {
		v.Refs = append(v.Refs, refView(ref))
	}
	v.Photos = photoViews(in.photos)
	if v.Log.Running != "" && r.Method == http.MethodGet && !v.Older {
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

// ---- Delete ----

func (s *Server) deleteChatPage(w http.ResponseWriter, r *http.Request) {
	c, sc, ok := s.chatTarget(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	v := ui.ChatDeleteView{ID: c.ID.String(), Title: chatTitle(ctx, c), From: chatFrom(r.URL.Query().Get("from"))}
	if t, ok := s.assistant.Running(identity(r).UserID, sc.HouseholdID()); ok && t.Conversation == c.ID {
		v.Running = true
	}
	if isDatastar(r) {
		s.sendPatches(w, r, patchTempl(ui.ChatDeleteDialog(v)))
		return
	}
	p := s.page(r, i18n.T(ctx, "chat.delete"), ui.NavChat)
	if p.Assistant != nil {
		p.Assistant.OnPage = true
	}
	p.BackHref, p.BackLabel = ui.AssistantPath, i18n.T(ctx, "chat.all")
	s.render(w, r, http.StatusOK, ui.ChatDeletePage(p, v))
}

func (s *Server) deleteChat(w http.ResponseWriter, r *http.Request) {
	c, sc, ok := s.chatTarget(w, r)
	if !ok {
		return
	}
	err := s.assistant.Delete(r.Context(), sc, identity(r).UserID, c.ID)
	// Deleted meanwhile is what was asked for.
	if err != nil && !errors.Is(err, assistant.ErrNoConversation) {
		s.serverError(w, r, err)
		return
	}
	target := ui.AssistantPath
	if from := chatFrom(r.PostFormValue("from")); from != "" && from != c.ID.String() {
		target = ui.ChatHref(from)
	}
	s.redirect(w, r, target)
}

// chatFrom reads the id of the chat a page showed, or returns "".
func chatFrom(raw string) string {
	id, err := uuid.Parse(raw)
	if err != nil {
		return ""
	}
	return id.String()
}

// ---- Views ----

func chatLimit(raw string) int {
	n, err := strconv.Atoi(raw)
	if err != nil {
		return chatsShown
	}
	return min(max(n, chatsShown), maxChatsShown)
}

func chatTitle(ctx context.Context, c assistant.Conversation) string {
	if c.Title == "" {
		return i18n.T(ctx, "chat.untitled")
	}
	return c.Title
}

// chatList is the list with the chat open marked, if it is not empty.
func (s *Server) chatList(ctx context.Context, sc store.Scoped, id *auth.Identity, open string, limit int) (ui.ChatListView, error) {
	list, more, err := s.assistant.Conversations(ctx, sc, id.UserID, limit)
	if err != nil {
		return ui.ChatListView{}, err
	}
	running, _ := s.assistant.Running(id.UserID, sc.HouseholdID())
	v := ui.ChatListView{Open: open}
	if more && limit < maxChatsShown {
		v.More = 2 * limit
	}
	loc, err := time.LoadLocation(id.Timezone)
	if err != nil {
		loc = time.UTC
	}
	now := s.now().In(loc)
	for _, c := range list {
		cid := c.ID.String()
		v.Chats = append(v.Chats, ui.ChatLink{ID: cid, Title: chatTitle(ctx, c), When: chatWhen(ctx, now, c.ActiveAt.In(loc)),
			Open: cid == open, Running: c.ID == running.Conversation})
	}
	return v, nil
}

// chatWhen is the time of day for today, else the date.
func chatWhen(ctx context.Context, now, at time.Time) string {
	if now.Year() == at.Year() && now.YearDay() == at.YearDay() {
		return at.Format("15:04")
	}
	day := i18n.T(ctx, "date.dayMonth", at.Day(), i18n.T(ctx, shortMonthKeys[at.Month()-1]))
	if now.Year() != at.Year() {
		day += " " + strconv.Itoa(at.Year())
	}
	return day
}

// chatElsewhere is the chat other than the given one that is being
// answered, or nil.
func (s *Server) chatElsewhere(ctx context.Context, sc store.Scoped, user, chat uuid.UUID) (*ui.ChatLink, error) {
	t, ok := s.assistant.Running(user, sc.HouseholdID())
	if !ok || t.Conversation == chat {
		return nil, nil
	}
	c, err := s.assistant.Conversation(ctx, sc, user, t.Conversation)
	if errors.Is(err, assistant.ErrNoConversation) {
		return nil, nil // about to be stored, or just deleted
	}
	if err != nil {
		return nil, err
	}
	return &ui.ChatLink{ID: c.ID.String(), Title: chatTitle(ctx, c)}, nil
}

// moreView leads to what comes before turns, the oldest of which is first.
func moreView(chat uuid.UUID, turns []assistant.Turn, older bool) ui.ChatMoreView {
	v := ui.ChatMoreView{Chat: chat.String()}
	if older && len(turns) > 0 {
		v.Before = turns[0].ID.String()
	}
	return v
}

// ---- Live ----

// assistantLive follows one of the viewer's chats: the one named by chat, or
// the latest. new says that it may not be started yet, from is the first
// turn the page has, and view=page adds the list beside the chat, with room
// for chats.
func (s *Server) assistantLive(w http.ResponseWriter, r *http.Request, sc store.Scoped, id *auth.Identity) {
	if !s.assistantOn(r.Context()) {
		s.notFound(w, r)
		return
	}
	q := r.URL.Query()
	c := &chatStream{s: s, sc: sc, id: id, fresh: q.Get("new") != "", page: q.Get("view") == "page", limit: chatLimit(q.Get("chats"))}
	c.chat, _ = uuid.Parse(q.Get("chat"))
	c.from, _ = uuid.Parse(q.Get("from"))
	s.serveLive(w, r, id, live.Stream{Refresh: c.refresh, Relevant: c.relevant})
}

// chatStream is what one stream has sent.
type chatStream struct {
	s     *Server
	sc    store.Scoped
	id    *auth.Identity
	chat  uuid.UUID
	fresh bool
	page  bool
	limit int
	from  uuid.UUID
	// shown is the running turn the page knows of: its own, or that of
	// another chat it points to.
	shown uuid.UUID
	// went is set when the running answer went on since the last refresh,
	// whole when anything else changed.
	went, whole bool
	// recipes are those the chat offers photos for: a grid says what its
	// recipe has.
	recipes map[uuid.UUID]bool
}

func (c *chatStream) relevant(e live.Event) bool {
	if e.Kind == live.RecipeChanged && c.recipes[e.RecipeID] {
		c.whole = true
		return true
	}
	if e.Kind != live.AssistantChanged || e.UserID != c.id.UserID {
		return false
	}
	c.went, c.whole = true, c.whole || e.Whole
	return true
}

// refresh sends what changed. While an answer comes in that is only its
// turn, or nothing when it is in another chat; otherwise it is everything.
func (c *chatStream) refresh(ctx context.Context, sse *datastar.ServerSentEventGenerator) error {
	s, user := c.s, c.id.UserID
	only := c.went && !c.whole
	c.went, c.whole = false, false
	t, running := s.assistant.Running(user, c.sc.HouseholdID())
	if running && only && t.ID == c.shown {
		if t.Conversation != c.chat {
			return nil
		}
		return sse.PatchElementTempl(ui.AssistantTurn(s.turnWithPhotos(ctx, t)))
	}
	c.shown = t.ID

	var conv assistant.Conversation
	var err error
	if c.chat == uuid.Nil {
		conv, err = s.assistant.Latest(ctx, c.sc, user)
	} else {
		conv, err = s.assistant.Conversation(ctx, c.sc, user, c.chat)
	}
	exists := err == nil
	if err != nil && !errors.Is(err, assistant.ErrNoConversation) {
		return err
	}
	var patches []patch
	if exists {
		c.chat = conv.ID
		if c.fresh && c.page {
			patches = append(patches, patchTempl(ui.PageTitle(chatTitle(ctx, conv))), patchTempl(ui.ChatActions(conv.ID.String())))
		}
		c.fresh = false
	}
	turns, older, err := s.assistant.Turns(ctx, c.sc, user, c.chat, assistant.Page{Since: c.from, Limit: assistant.PageTurns})
	if err != nil {
		return err
	}
	if len(turns) > 0 && turns[0].ID != c.from {
		// The page has none of these yet, so nothing older either.
		c.from = turns[0].ID
		patches = append(patches, patchTempl(ui.AssistantMore(moreView(c.chat, turns, older))), patchTempl(ui.AssistantOlder()))
	}
	elsewhere, err := s.chatElsewhere(ctx, c.sc, user, c.chat)
	if err != nil {
		return err
	}
	patches = append(patches, patchTempl(ui.AssistantElsewhere(elsewhere)))
	if c.page {
		var open string
		if exists {
			open = c.chat.String()
		}
		list, err := s.chatList(ctx, c.sc, c.id, open, c.limit)
		if err != nil {
			return err
		}
		patches = append(patches, patchTempl(ui.ChatList(list)))
	}
	c.recipes = map[uuid.UUID]bool{}
	for _, t := range turns {
		for _, st := range t.Steps {
			if len(st.Photos) > 0 && st.Ref != nil {
				if id, err := uuid.Parse(st.Ref.ID); err == nil {
					c.recipes[id] = true
				}
			}
		}
	}
	log := s.assistantLog(ctx, c.chat, turns)
	log.Gone = !exists && !c.fresh && c.chat != uuid.Nil
	// Last: assistant.js reads the rest of the page when the log changes.
	for _, p := range append(patches, patchTempl(ui.AssistantLog(log))) {
		if err := p(sse); err != nil {
			return err
		}
	}
	return nil
}
