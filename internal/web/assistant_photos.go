package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/raphi011/mise/internal/ai"
	"github.com/raphi011/mise/internal/assistant"
	"github.com/raphi011/mise/internal/i18n"
	"github.com/raphi011/mise/internal/photos"
	"github.com/raphi011/mise/internal/recipes"
	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/ui"
)

// The assistant searches for photos (internal/photos), and the member picks
// one: the model can't see them. What was found is kept in the turn's step,
// and only that can be picked.

const toolSearchPhotos = "search_photos"

// maxPhotoSearches is how often one run may search for photos. Like those
// of recipe sites (maxWebSearches), its words leave mise unconfirmed.
const maxPhotoSearches = 3

// photoSearchTool is the assistant's alone and not one of the MCP server's:
// it needs a person who looks at the photos and picks, in mise's own page.
var photoSearchTool = assistant.ToolDef{
	Tool: ai.Tool{
		Name: toolSearchPhotos,
		Description: "Search Wikimedia Commons, and Pixabay if the household has a key for it, for free photos of a dish and offer them to the member for a recipe. " +
			"The member sees them under your answer and taps one to set it as the recipe's photo. At most three searches per message.",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"recipe_id": map[string]any{"type": "string", "description": "id of the saved recipe the photo is for"},
				"query": map[string]any{"type": "string", "description": "plain name of the finished dish, such as \"spinach lasagne\"; " +
					"it is sent to the photo sites, so nothing else"},
				"language": map[string]any{"type": "string", "description": "two-letter code of the query's language, such as en or de; the interface language if left out"},
			},
			"required":             []any{"recipe_id", "query"},
			"additionalProperties": false,
		},
	},
	ReadOnly: true,
}

type searchPhotosIn struct {
	RecipeID string `json:"recipe_id"`
	Query    string `json:"query"`
	Language string `json:"language"`
}

func (b *toolbox) searchPhotos(ctx context.Context, in json.RawMessage) (assistant.ToolOutput, error) {
	refuse := func(why string) (assistant.ToolOutput, error) {
		return assistant.ToolOutput{Content: why, IsError: true}, nil
	}
	var v searchPhotosIn
	if err := decodeInput(in, &v); err != nil {
		return refuse(err.Error())
	}
	query := photos.Clean(v.Query)
	if query == "" {
		return refuse("Not searched: query is empty.")
	}
	if b.photoSearches >= maxPhotoSearches {
		return refuse(fmt.Sprintf("Not searched: only %d photo searches are allowed per message. The member can choose from what was found.", maxPhotoSearches))
	}
	sc, err := b.s.db.Scope(ctx)
	if err != nil {
		return assistant.ToolOutput{}, err
	}
	id, err := uuid.Parse(v.RecipeID)
	if err != nil {
		return refuse("Not searched: recipe_id is not the id of a recipe. Save the recipe first and use the id create_recipe returns.")
	}
	rec, err := b.s.recipes.Get(ctx, sc, id, ctxIdentity(ctx).UserID)
	if errors.Is(err, recipes.ErrNotFound) {
		return refuse("Not searched: there is no recipe with this id. Save the recipe first and use the id create_recipe returns.")
	}
	if err != nil {
		return assistant.ToolOutput{}, err
	}
	key, err := b.s.ai.PixabayKey(ctx, sc)
	switch {
	case errors.Is(err, ai.ErrUnreadable):
		b.s.log.WarnContext(ctx, "Pixabay key can't be read", slog.String("household", sc.HouseholdID().String()))
	case err != nil:
		return assistant.ToolOutput{}, err
	}
	lang := strings.ToLower(strings.TrimSpace(v.Language))
	if lang == "" {
		base, _ := i18n.Locale(ctx).Base()
		lang = base.String()
	}
	b.photoSearches++
	res, err := b.s.photos.Search(ctx, photos.Query{Text: query, Lang: lang, PixabayKey: key})
	if err != nil {
		return assistant.ToolOutput{}, err
	}
	for src, err := range res.Failed {
		// These errors hold no address, which would have the key in it.
		b.s.log.InfoContext(ctx, "photo search failed", slog.String("source", string(src)), slog.Any("err", err))
	}
	return assistant.ToolOutput{
		Content: photosFound(query, rec, res, key != ""), IsError: len(res.Searched) == 0,
		Ref: &assistant.Ref{Kind: assistant.RefRecipe, ID: rec.ID.String(), Label: rec.Name}, Photos: res.Photos,
	}, nil
}

// fewPhotos is how many are so few that another search is worth it.
const fewPhotos = 3

// photosFound tells the model what a search found. The titles are other
// people's text, and there are no addresses: it has no use for them.
func photosFound(query string, rec recipes.Recipe, res photos.Result, hasKey bool) string {
	var b strings.Builder
	n := len(res.Photos)
	switch {
	case len(res.Searched) == 0:
		b.WriteString("The photo search did not work just now. Tell the member to try again later, or to upload a photo in the recipe's editor.\n")
	case n == 0:
		fmt.Fprintf(&b, "No photos found for %q.\n", query)
	default:
		fmt.Fprintf(&b, "%d photos found for %q. The member sees them below your answer:\n", n, query)
		for _, p := range res.Photos {
			fmt.Fprintf(&b, "- %q (%s)\n", p.Credit.Title, p.Credit.Source)
		}
		fmt.Fprintf(&b, "Nothing is set yet: the member now taps one to use it for %q", rec.Name)
		if rec.Photo != "" {
			b.WriteString(", which replaces the photo it has")
		}
		b.WriteString(". You can't see the photos, so ask them to choose and say nothing about how they look.\n")
	}
	if len(res.Searched) > 0 && n < fewPhotos {
		b.WriteString("If you have not yet, search once more in English or with a simpler name of the dish.\n")
	}
	for _, src := range []photos.Source{photos.Pixabay, photos.Wikimedia} {
		switch err := res.Failed[src]; {
		case errors.Is(err, photos.ErrKey):
			b.WriteString("Pixabay did not accept the household's key. An admin can enter it again under Settings > AI.\n")
		case err != nil && len(res.Searched) > 0:
			fmt.Fprintf(&b, "%s did not answer.\n", src.Name())
		}
	}
	if !hasKey {
		b.WriteString("Only Wikimedia Commons was searched. If the results are poor you may mention that a free Pixabay key, which an admin can add under Settings > AI, gives better ones.\n")
	}
	return b.String()
}

// ---- Views ----

func creditView(c *recipes.PhotoCredit) *ui.CreditView {
	if c == nil {
		return nil
	}
	return &ui.CreditView{Title: c.Title, Source: c.Source, SourceURL: c.PageURL, Author: c.Author, AuthorURL: c.AuthorURL, License: c.License, LicenseURL: c.LicenseURL}
}

// turnWithPhotos is turnView with the photos the member can choose from.
func (s *Server) turnWithPhotos(ctx context.Context, t assistant.Turn) ui.AssistantTurnView {
	v := turnView(ctx, t)
	if v.Running {
		return v
	}
	// A later search for the same recipe shows its photos first.
	for i, st := range slices.Backward(t.Steps) {
		if len(st.Photos) == 0 || st.Ref == nil {
			continue
		}
		id := t.ID.String() + "-" + st.Ref.ID
		at := slices.IndexFunc(v.Photos, func(p ui.AssistantPhotos) bool { return p.ID == id })
		if at < 0 {
			at = len(v.Photos)
			v.Photos = append(v.Photos, s.photosFor(ctx, id, *st.Ref))
		}
		s.addPhotos(&v.Photos[at], t.ID, i, st)
	}
	slices.Reverse(v.Photos)
	return v
}

func (s *Server) photosFor(ctx context.Context, id string, ref assistant.Ref) ui.AssistantPhotos {
	v := ui.AssistantPhotos{ID: id, Recipe: ref.Label, Gone: true}
	rec, err := s.photoRecipe(ctx, ref)
	switch {
	case err == nil:
		v.Gone, v.Recipe, v.RecipeHref, v.Current = false, rec.Name, refHref(&ref), rec.Photo
	case !errors.Is(err, recipes.ErrNotFound):
		s.log.ErrorContext(ctx, "recipe of a photo search", slog.Any("err", err))
	}
	return v
}

func (s *Server) photoRecipe(ctx context.Context, ref assistant.Ref) (recipes.Recipe, error) {
	id, err := uuid.Parse(ref.ID)
	if err != nil {
		return recipes.Recipe{}, recipes.ErrNotFound
	}
	sc, err := s.db.Scope(ctx)
	if err != nil {
		return recipes.Recipe{}, err
	}
	return s.recipes.Get(ctx, sc, id, ctxIdentity(ctx).UserID)
}

func (s *Server) addPhotos(v *ui.AssistantPhotos, turn uuid.UUID, step int, st assistant.Step) {
	is := func(p ui.AssistantPhoto, id string) bool { return strings.HasSuffix(p.Value, "/"+id) }
	for _, p := range st.Photos {
		chosen := p.ID == st.Chosen && st.ChosenPhoto != "" && st.ChosenPhoto == v.Current
		had := slices.ContainsFunc(v.Photos, func(o ui.AssistantPhoto) bool { return is(o, p.ID) }) || v.Chosen != nil && is(*v.Chosen, p.ID)
		if had && !chosen {
			continue
		}
		value := strconv.Itoa(step) + "/" + p.ID
		photo := ui.AssistantPhoto{Value: value, Title: p.Credit.Title, Credit: *creditView(&p.Credit)}
		expired := p.Expired(s.now())
		if !expired {
			photo.Src = ui.AssistantPath + "/turns/" + turn.String() + "/photos/" + value
		}
		switch {
		case chosen:
			v.Photos = slices.DeleteFunc(v.Photos, func(o ui.AssistantPhoto) bool { return is(o, p.ID) })
			v.Chosen = &photo
		case expired:
			v.Expired = true
		default:
			v.Photos = append(v.Photos, photo)
		}
	}
}

// ---- Handlers ----

// foundPhoto reads "step/id" and returns that photo of the member's turn.
func (s *Server) foundPhoto(ctx context.Context, sc store.Scoped, turn uuid.UUID, step, id string) (photos.Photo, assistant.Turn, int, error) {
	n, err := strconv.Atoi(step)
	if err != nil {
		return photos.Photo{}, assistant.Turn{}, 0, assistant.ErrNotFound
	}
	p, t, err := s.assistant.Photo(ctx, sc, ctxIdentity(ctx).UserID, turn, n, id)
	return p, t, n, err
}

// assistantPhoto serves the preview of a photo that was found, so that the
// browser asks mise and not the photo site.
func (s *Server) assistantPhoto(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	turn, err := uuid.Parse(r.PathValue("id"))
	if err != nil || !s.assistantOn(ctx) {
		http.NotFound(w, r)
		return
	}
	sc, err := s.db.Scope(ctx)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	p, _, _, err := s.foundPhoto(ctx, sc, turn, r.PathValue("step"), r.PathValue("photo"))
	if err != nil && !errors.Is(err, assistant.ErrNotFound) {
		s.serverError(w, r, err)
		return
	}
	if err != nil || p.Expired(s.now()) {
		http.NotFound(w, r)
		return
	}
	res, err := s.photos.Image(ctx, p.Thumb)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	servePreview(w, res)
}

// servePreview answers with a picture from another site.
func servePreview(w http.ResponseWriter, res ai.Fetched) {
	w.Header().Set("Content-Type", res.ContentType)
	w.Header().Set("Cache-Control", "private, max-age=86400")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	_, _ = w.Write(res.Body)
}

// errPhotoGone: the photo can't be fetched (any more).
var errPhotoGone = errors.New("web: photo not available")

// assistantChoosePhoto sets a photo that was found as its recipe's photo.
func (s *Server) assistantChoosePhoto(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	turn, sc, ok := s.groceriesTarget(w, r)
	if !ok {
		return
	}
	step, id, _ := strings.Cut(r.PostFormValue("photo"), "/")
	p, t, n, err := s.foundPhoto(ctx, sc, turn, step, id)
	var hash string
	if err == nil {
		hash, err = s.takePhoto(ctx, sc, p, *t.Steps[n].Ref, r.PostFormValue("current"))
	}
	if err == nil {
		// The recipe has it now, whether or not the page still waits.
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		var chosen assistant.Turn
		if chosen, err = s.assistant.ChoosePhoto(wctx, sc, identity(r).UserID, turn, n, id, hash); err == nil {
			t = chosen
		}
	}
	note, status := i18n.Key("assistant.photos.done"), http.StatusOK
	if err != nil {
		if note, status = photoFailure(err); status == 0 {
			s.serverError(w, r, err)
			return
		}
	}
	switch {
	case isDatastar(r) && err == nil:
		s.sendPatches(w, r, patchTempl(ui.AssistantTurn(s.turnWithPhotos(ctx, t))), patchTempl(ui.AssistantDone(i18n.T(ctx, note))))
	case isDatastar(r) && t.ID == uuid.Nil:
		s.sendPatches(w, r, patchTempl(ui.AssistantNote(i18n.T(ctx, note), "", "")))
	case isDatastar(r):
		s.sendPatches(w, r, patchTempl(ui.AssistantTurn(s.turnWithPhotos(ctx, t))), patchTempl(ui.AssistantNote(i18n.T(ctx, note), "", "")))
	case err == nil:
		s.toChat(w, r, t.Conversation, t.ID, false)
	default:
		page := chatPage{fresh: true, home: true, form: ui.Form{Alert: i18n.T(ctx, note)}}
		if t.ID != uuid.Nil {
			c, err := s.assistant.Conversation(ctx, sc, identity(r).UserID, t.Conversation)
			switch {
			case err == nil:
				page.chat, page.fresh, page.home = c, false, false
			case !errors.Is(err, assistant.ErrNoConversation):
				s.serverError(w, r, err)
				return
			}
		}
		s.renderChat(w, r, status, page)
	}
}

// takePhoto downloads p and makes it the photo of the recipe ref, in place
// of current, the photo the member saw it has. It returns the new photo's
// hash.
func (s *Server) takePhoto(ctx context.Context, sc store.Scoped, p photos.Photo, ref assistant.Ref, current string) (string, error) {
	rec, err := s.photoRecipe(ctx, ref)
	if err != nil {
		return "", err
	}
	if rec.Photo != current {
		return "", recipes.ErrPhotoChanged // before the download
	}
	if p.Expired(s.now()) {
		return "", errPhotoGone
	}
	return s.storeRecipePhoto(ctx, sc, rec.ID, "photo", &p.Credit, &current, func(ctx context.Context) (io.Reader, error) {
		res, err := s.photos.Image(ctx, p.Full)
		if err != nil {
			s.log.InfoContext(ctx, "found photo not fetched", slog.String("source", p.Credit.Source), slog.Any("err", err))
			return nil, errPhotoGone
		}
		return bytes.NewReader(res.Body), nil
	})
}

// photoFailure words why a photo was not set; status is 0 for a failure of
// mise.
func photoFailure(err error) (i18n.Key, int) {
	var p *apiProblem
	switch {
	case errors.Is(err, recipes.ErrNotFound):
		return "assistant.photos.gone", http.StatusNotFound
	case errors.Is(err, recipes.ErrPhotoChanged):
		return "assistant.photos.changed", http.StatusConflict
	case errors.Is(err, errPhotoGone), errors.As(err, &p):
		return "assistant.photos.failed", http.StatusUnprocessableEntity
	}
	return assistantProblem(err)
}
