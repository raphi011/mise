package web

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/starfederation/datastar-go/datastar"

	"github.com/raphi011/mise/internal/assistant"
	"github.com/raphi011/mise/internal/auth"
	"github.com/raphi011/mise/internal/groceries"
	"github.com/raphi011/mise/internal/i18n"
	"github.com/raphi011/mise/internal/live"
	"github.com/raphi011/mise/internal/recipes"
	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/ui"
)

var monthKeys = [12]i18n.Key{
	"date.month.1", "date.month.2", "date.month.3", "date.month.4", "date.month.5", "date.month.6",
	"date.month.7", "date.month.8", "date.month.9", "date.month.10", "date.month.11", "date.month.12",
}

var shortMonthKeys = [12]i18n.Key{
	"date.monthShort.1", "date.monthShort.2", "date.monthShort.3", "date.monthShort.4", "date.monthShort.5", "date.monthShort.6",
	"date.monthShort.7", "date.monthShort.8", "date.monthShort.9", "date.monthShort.10", "date.monthShort.11", "date.monthShort.12",
}

// monthYear formats t as "March 2026" in the household's zone.
func monthYear(ctx context.Context, t time.Time, loc *time.Location) string {
	t = t.In(loc)
	return monthName(ctx, t.Year(), t.Month())
}

// monthName is "March 2026". The year is passed as text: the locale's
// number format would group its digits ("2,026").
func monthName(ctx context.Context, year int, month time.Month) string {
	return i18n.T(ctx, "date.monthYear", i18n.T(ctx, monthKeys[month-1]), strconv.Itoa(year))
}

// dayMonth formats t as "24 Oct" in the household's zone.
func dayMonth(ctx context.Context, t time.Time, loc *time.Location) string {
	t = t.In(loc)
	return i18n.T(ctx, "date.dayMonth", t.Day(), i18n.T(ctx, shortMonthKeys[t.Month()-1]))
}

// lastCookedOn is "Last 3 Nov", with the year when it is not this year's.
func lastCookedOn(ctx context.Context, at, now time.Time, loc *time.Location) string {
	at = at.In(loc)
	d := dayMonth(ctx, at, loc)
	if at.Year() != now.In(loc).Year() {
		d += " " + strconv.Itoa(at.Year())
	}
	return i18n.T(ctx, "recipes.cookedLast", d)
}

// joinNames lists names as "Ben", "Ben and Chris", "Ben, Chris and Dana".
func joinNames(ctx context.Context, names []string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0]
	}
	return i18n.T(ctx, "list.and", strings.Join(names[:len(names)-1], ", "), names[len(names)-1])
}

// sourceLink returns a source URL safe to link to and its host, or "" for
// anything that is not http(s).
func sourceLink(raw string) (string, string) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", ""
	}
	return u.String(), strings.TrimPrefix(u.Hostname(), "www.")
}

// clampServings returns servings when it is a valid stepper value, else
// the recipe's own.
func clampServings(servings, base int) int {
	if servings < 1 || servings > ui.MaxServings {
		return base
	}
	return servings
}

// scaledServings is clampServings for the recipe page, whose servings need
// not be whole: they keep two decimals.
func scaledServings(servings float64, base int) float64 {
	servings = math.Round(servings*100) / 100
	if !(servings > 0 && servings <= ui.MaxServings) {
		return float64(base)
	}
	return servings
}

// recipeView loads a recipe's detail region for the viewer at servings. A
// recipe that is gone renders as such.
func (s *Server) recipeView(ctx context.Context, sc store.Scoped, id *auth.Identity, recipeID uuid.UUID, servings float64) (ui.RecipeView, error) {
	rec, err := s.recipes.Get(ctx, sc, recipeID, id.UserID)
	if errors.Is(err, recipes.ErrNotFound) {
		return ui.RecipeView{ID: recipeID.String(), Gone: true}, nil
	}
	if err != nil {
		return ui.RecipeView{}, err
	}
	st, err := s.recipes.ListStatus(ctx, sc, rec.Ingredients)
	if err != nil {
		return ui.RecipeView{}, err
	}
	loc := location(id)
	servings = scaledServings(servings, rec.Servings)
	v := ui.RecipeView{
		ID: rec.ID.String(), Slug: rec.Slug, Name: rec.Name, Description: rec.Description, Photo: rec.Photo, Credit: creditView(rec.PhotoCredit),
		Prep: minutes(ctx, rec.PrepMin), Cook: minutes(ctx, rec.CookMin),
		Servings: servings, ServingsText: groceries.FormatQuantity(servings, i18n.Locale(ctx)), Base: rec.Servings,
		By:     ui.Viewer{Name: rec.CreatedBy.Name, Color: rec.CreatedBy.Color},
		ListID: st.List.ID.String(), ListName: st.List.Name,
		Notes: rec.Notes, Favourite: rec.Favourite, Shared: rec.Shared,
	}
	v.SourceURL, v.SourceHost = sourceLink(rec.SourceURL)
	for _, l := range rec.Links {
		v.Links = append(v.Links, ui.LinkView{ID: l.ID.String(), Slug: l.Slug, Name: l.Name, Photo: l.Photo, Meta: minutes(ctx, l.TotalMin)})
	}
	for _, t := range rec.Tags {
		v.Tags = append(v.Tags, t.Name)
	}
	switch rec.TimesCooked {
	case 0:
		v.Cooked = i18n.T(ctx, "recipes.cookedNever")
	case 1:
		v.Cooked = i18n.T(ctx, "recipes.cookedOnce")
	default:
		v.Cooked = i18n.T(ctx, "recipes.cookedTimes", rec.TimesCooked)
	}
	if rec.LastCookedAt != nil {
		v.LastCooked = lastCookedOn(ctx, *rec.LastCookedAt, s.now(), loc)
	}
	v.Attribution = i18n.T(ctx, "recipes.attribution", personLabel(ctx, rec.CreatedBy, id.UserID), monthYear(ctx, rec.CreatedAt, loc))
	if rec.UpdatedBy.ID != rec.CreatedBy.ID {
		v.Attribution += " · " + i18n.T(ctx, "recipes.lastEdited", personLabel(ctx, rec.UpdatedBy, id.UserID))
	}
	if rec.NotesBy != nil && rec.NotesAt != nil {
		v.NotesBy = &ui.Viewer{Name: personLabel(ctx, *rec.NotesBy, id.UserID), Color: rec.NotesBy.Color}
		v.NotesWhen = dayMonth(ctx, *rec.NotesAt, loc)
	}

	est, err := s.nutritionOf(ctx, sc, rec)
	if err != nil {
		return ui.RecipeView{}, err
	}
	sys := unitSystem(id)
	v.Nutrition = nutritionBlock(ctx, rec.Slug, est, scaledAmounts(ctx, rec, float64(rec.Servings), sys), false)

	amounts := scaledAmounts(ctx, rec, servings, sys)
	for i, ing := range rec.Ingredients {
		v.Ingredients = append(v.Ingredients, ui.IngredientView{
			ID: ing.ID.String(), Name: ing.ItemName, Amount: amounts[i], Note: ing.Note, Optional: ing.Optional, On: st.On[ing.ItemID],
			Group: ing.Group, Uncounted: est.Lines[i].Uncounted,
		})
	}
	on, total := st.Count(rec.Ingredients)
	v.ListStatus = i18n.T(ctx, "recipes.onList", on, total, st.List.Name)
	v.CanAddAll = on < total

	v.Steps = stepParts(rec, amounts, stepLinks(rec.Links), sys, firstInMethod)
	return v, nil
}

// scaledAmounts returns the display amount of each ingredient at servings
// in the unit system sys. Amounts scale in the unit they were written in and
// convert afterwards, so the converted unit fits the scaled quantity.
func scaledAmounts(ctx context.Context, rec recipes.Recipe, servings float64, sys groceries.System) []string {
	lang := i18n.Locale(ctx)
	amounts := make([]string, len(rec.Ingredients))
	for i, ing := range rec.Ingredients {
		scaled := recipes.Scale(ing.Amount, rec.Servings, servings, lang)
		amounts[i] = recipes.DisplayAmount(groceries.Convert(scaled, sys, lang), lang)
	}
	return amounts
}

// mentionScope says which mention of an ingredient stepParts highlights.
type mentionScope int

const (
	// firstInMethod highlights only the first mention in the whole method,
	// which the detail page shows as one text.
	firstInMethod mentionScope = iota
	// firstInStep highlights the first mention in each step, for cook mode,
	// which shows one step per screen.
	firstInStep
)

// stepLink is a linked recipe as steps link to it.
type stepLink struct {
	name, href string
	// id is empty on public pages.
	id string
}

// stepLinks are the links to a recipe's linked recipes for members.
func stepLinks(links []recipes.Link) []stepLink {
	out := make([]stepLink, len(links))
	for i, l := range links {
		out[i] = stepLink{name: l.Name, href: ui.RecipeHref(l.Slug), id: l.ID.String()}
	}
	return out
}

// stepParts splits each step into text, ingredient mentions carrying their
// amounts, and the names of linked recipes with their address. Temperatures
// in the text are shown in the scale of sys.
func stepParts(rec recipes.Recipe, amounts []string, links []stepLink, sys groceries.System, scope mentionScope) []ui.Step {
	names := make([]string, len(links))
	for i, l := range links {
		names[i] = l.name
	}
	terms := recipes.LinkTerms(rec, names)
	seen := recipes.NewSeen()
	out := make([]ui.Step, 0, len(rec.Steps))
	for _, step := range rec.Steps {
		if scope == firstInStep {
			seen.Clear()
		}
		var parts []ui.StepPart
		for _, p := range recipes.Highlight(step.Text, rec.Ingredients, terms, seen) {
			part := ui.StepPart{Text: p.Text}
			if p.Ingredient >= 0 {
				part.Mention, part.Amount, part.Icon = true, amounts[p.Ingredient], rec.Ingredients[p.Ingredient].Icon
			}
			if p.Link >= 0 {
				part.Href, part.LinkID = links[p.Link].href, links[p.Link].id
			}
			if p.Ingredient < 0 && p.Link < 0 {
				part.Text = recipes.ConvertTemperatures(p.Text, sys)
			}
			parts = append(parts, part)
		}
		st := ui.Step{Parts: parts}
		if step.TimerSeconds != nil {
			st.TimerSeconds = *step.TimerSeconds
		}
		out = append(out, st)
	}
	return out
}

// recipeTarget resolves the {id} path value (a recipe's slug, a slug it had
// before, or its ID; see recipes.Resolve) to the recipe's ID and current
// slug, and returns the scope.
func (s *Server) recipeTarget(w http.ResponseWriter, r *http.Request) (uuid.UUID, string, store.Scoped, bool) {
	sc, err := s.db.Scope(r.Context())
	if err != nil {
		s.serverError(w, r, err)
		return uuid.Nil, "", store.Scoped{}, false
	}
	id, slug, err := s.recipes.Resolve(r.Context(), sc, r.PathValue("id"))
	if errors.Is(err, recipes.ErrNotFound) {
		s.recipeGone(w, r)
		return uuid.Nil, "", store.Scoped{}, false
	}
	if err != nil {
		s.serverError(w, r, err)
		return uuid.Nil, "", store.Scoped{}, false
	}
	return id, slug, sc, true
}

// recipeHref is the detail page of a recipe known by ID, for redirects
// after a write. It falls back to the ID address, which redirects again.
func (s *Server) recipeHref(ctx context.Context, sc store.Scoped, id uuid.UUID) string {
	if _, slug, err := s.recipes.Resolve(ctx, sc, id.String()); err == nil {
		return ui.RecipeHref(slug)
	}
	return ui.RecipeHref(id.String())
}

// recipePageTarget is recipeTarget for a recipe's pages: one opened by an
// old slug or by ID is redirected to the same page at the current slug.
func (s *Server) recipePageTarget(w http.ResponseWriter, r *http.Request) (uuid.UUID, store.Scoped, bool) {
	id, slug, sc, ok := s.recipeTarget(w, r)
	if !ok {
		return uuid.Nil, store.Scoped{}, false
	}
	handle := r.PathValue("id")
	if handle == slug {
		return id, sc, true
	}
	target := ui.RecipeHref(slug) + strings.TrimPrefix(r.URL.Path, ui.RecipeHref(handle))
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	// Not permanent: the old slug can pass to another recipe later.
	http.Redirect(w, r, target, http.StatusFound)
	return uuid.Nil, store.Scoped{}, false
}

// servingsParam reads servings, written with a decimal point or comma; 0
// when missing or not a number.
func servingsParam(r *http.Request, name string) float64 {
	v := r.FormValue(name)
	if r.Method != http.MethodGet {
		v = r.PostFormValue(name)
	}
	n, err := strconv.ParseFloat(strings.Replace(strings.TrimSpace(v), ",", ".", 1), 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
		return 0
	}
	return n
}

func (s *Server) recipePage(w http.ResponseWriter, r *http.Request) {
	recipeID, sc, ok := s.recipePageTarget(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	v, err := s.recipeView(ctx, sc, identity(r), recipeID, servingsParam(r, "servings"))
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if v.Gone {
		s.notFound(w, r)
		return
	}
	if isBackground(r) {
		// The one-time toasts are for the page the member opens.
	} else if event, ok := s.takeCookedFlash(w, r, recipeID); ok {
		t := cookedToast(ctx, recipeID, event, r.URL.RequestURI())
		v.Toast = &t
		notStorable(w)
	} else if s.takeImportedFlash(w, r, recipeID) {
		notStorable(w)
		v.Toast = &ui.Toast{Key: strconv.FormatInt(time.Now().UnixNano(), 36), Message: i18n.T(ctx, "import.toast.noPhoto")}
	}
	p := s.page(r, v.Name, ui.NavRecipes)
	p.BackHref, p.BackLabel = "/recipes", i18n.T(ctx, "recipes.back")
	p.Actions = ui.RecipeActions(v)
	assistantAbout(&p, assistant.RefRecipe, v.ID, v.Name)
	s.render(w, r, http.StatusOK, ui.RecipePage(p, v))
}

// respondRecipe answers a successful action on a recipe: Datastar gets the
// viewer's region at servings and the extra patches; a plain form post is
// redirected to the recipe.
func (s *Server) respondRecipe(w http.ResponseWriter, r *http.Request, sc store.Scoped, recipeID uuid.UUID, servings float64, extra ...patch) {
	ctx := r.Context()
	v, err := s.recipeView(ctx, sc, identity(r), recipeID, servings)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if !isDatastar(r) {
		if v.Gone {
			seeOther(w, r, "/recipes")
			return
		}
		seeOther(w, r, v.ServingsHref(v.Servings))
		return
	}
	patches := []patch{patchTempl(ui.RecipeRegion(v))}
	if !v.Gone {
		patches = append(patches, patchTempl(ui.RecipeFavourite(v)))
	}
	s.sendPatches(w, r, append(patches, extra...)...)
}

// recipeGone answers an action on a recipe or ingredient that no longer
// exists.
func (s *Server) recipeGone(w http.ResponseWriter, r *http.Request) {
	if !isDatastar(r) {
		s.notFound(w, r)
		return
	}
	s.sendPatches(w, r, patchTempl(ui.EmptySheet()), toast(i18n.T(r.Context(), "recipes.toast.gone"), "", nil))
}

func (s *Server) toggleIngredient(w http.ResponseWriter, r *http.Request) {
	recipeID, _, sc, ok := s.recipeTarget(w, r)
	if !ok {
		return
	}
	ingID, err := uuid.Parse(r.PathValue("ing"))
	if err != nil {
		s.notFound(w, r)
		return
	}
	on, err := strconv.ParseBool(r.PostFormValue("on"))
	if err != nil {
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	servings := servingsParam(r, "servings")
	t, err := s.recipes.ToggleIngredient(ctx, sc, identity(r).UserID, recipeID, ingID, servings, on, i18n.Locale(ctx))
	if errors.Is(err, recipes.ErrNotFound) || errors.Is(err, groceries.ErrNotFound) {
		s.recipeGone(w, r)
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	var msg patch
	switch {
	case on:
		msg = toast(i18n.T(ctx, "recipes.toast.added", t.ItemName, t.List.Name), "", nil)
	case len(t.Removed) > 0:
		ids := make([]string, len(t.Removed))
		for i, id := range t.Removed {
			ids[i] = id.String()
		}
		msg = toast(i18n.T(ctx, "recipes.toast.removed", t.ItemName, t.List.Name),
			"/recipes/"+recipeID.String()+"/ingredients/restore",
			map[string]string{"entries": strings.Join(ids, ","), "servings": ui.FormatServings(servings)})
	default:
		msg = clearToast
	}
	s.respondRecipe(w, r, sc, recipeID, servings, msg)
}

// restoreIngredients is the Undo of taking an ingredient off the list.
func (s *Server) restoreIngredients(w http.ResponseWriter, r *http.Request) {
	recipeID, _, sc, ok := s.recipeTarget(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	for _, raw := range strings.Split(r.PostFormValue("entries"), ",") {
		id, err := uuid.Parse(raw)
		if err != nil {
			http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
			return
		}
		// An entry restored elsewhere, or past the Undo window, stays as
		// it is.
		if _, err := s.groceries.Restore(ctx, sc, id); err != nil && !errors.Is(err, groceries.ErrNotFound) {
			s.serverError(w, r, err)
			return
		}
	}
	s.respondRecipe(w, r, sc, recipeID, servingsParam(r, "servings"), clearToast)
}

// putAllOnList is the ingredients' "Add all": every ingredient that is not
// optional goes on the default list at the viewer's servings.
func (s *Server) putAllOnList(w http.ResponseWriter, r *http.Request) {
	recipeID, _, sc, ok := s.recipeTarget(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	servings := servingsParam(r, "servings")
	out, err := s.recipes.PutAllOnList(ctx, sc, identity(r).UserID, recipeID, servings, i18n.Locale(ctx))
	if errors.Is(err, recipes.ErrNotFound) || errors.Is(err, groceries.ErrNotFound) {
		s.recipeGone(w, r)
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	msg := clearToast
	if n := len(out.Added); n > 0 {
		ids := make([]string, n)
		for i, e := range out.Added {
			ids[i] = e.ID.String()
		}
		text := i18n.T(ctx, "recipes.toast.addedAll", n, out.List.Name)
		if n == 1 {
			text = i18n.T(ctx, "recipes.toast.addedAllOne", out.List.Name)
		}
		msg = toast(text,
			"/recipes/"+recipeID.String()+"/ingredients/all/undo",
			map[string]string{"entries": strings.Join(ids, ","), "servings": ui.FormatServings(servings)})
	}
	s.respondRecipe(w, r, sc, recipeID, servings, msg)
}

// undoPutAll is the Undo of "Add all": it takes off the entries it added
// that have not changed since.
func (s *Server) undoPutAll(w http.ResponseWriter, r *http.Request) {
	recipeID, _, sc, ok := s.recipeTarget(w, r)
	if !ok {
		return
	}
	var ids []uuid.UUID
	for _, raw := range strings.Split(r.PostFormValue("entries"), ",") {
		id, err := uuid.Parse(raw)
		if err != nil {
			http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
			return
		}
		ids = append(ids, id)
	}
	if err := s.recipes.TakeOffList(r.Context(), sc, recipeID, ids); err != nil && !errors.Is(err, groceries.ErrNotFound) {
		s.serverError(w, r, err)
		return
	}
	s.respondRecipe(w, r, sc, recipeID, servingsParam(r, "servings"), clearToast)
}

func (s *Server) setFavourite(w http.ResponseWriter, r *http.Request) {
	recipeID, slug, sc, ok := s.recipeTarget(w, r)
	if !ok {
		return
	}
	on, err := strconv.ParseBool(r.PostFormValue("on"))
	if err != nil {
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	err = s.recipes.SetFavourite(r.Context(), sc, identity(r).UserID, recipeID, on)
	if errors.Is(err, recipes.ErrNotFound) {
		s.recipeGone(w, r)
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if !isDatastar(r) {
		seeOther(w, r, ui.RecipeHref(slug))
		return
	}
	s.sendPatches(w, r, patchTempl(ui.RecipeFavourite(ui.RecipeView{ID: recipeID.String(), Slug: slug, Favourite: on})))
}

// shareURL is the recipe's address for people signed in to this server.
func (s *Server) shareURL(r *http.Request, slug string) string {
	base := s.BaseURL()
	if base == nil {
		u, err := url.Parse(requestOrigin(r, s.cfg.TrustedProxies))
		if err != nil {
			return ui.RecipeHref(slug)
		}
		base = u
	}
	return base.JoinPath("recipes", slug).String()
}

func (s *Server) recipeMenu(w http.ResponseWriter, r *http.Request) {
	recipeID, _, sc, ok := s.recipeTarget(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	id := identity(r)
	rec, err := s.recipes.Get(ctx, sc, recipeID, id.UserID)
	if errors.Is(err, recipes.ErrNotFound) {
		s.recipeGone(w, r)
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	v, err := s.menuView(r, sc, rec)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if isDatastar(r) {
		s.sendPatches(w, r, patchTempl(ui.RecipeMenuSheet(v)))
		return
	}
	p := s.page(r, rec.Name, ui.NavRecipes)
	p.BackHref, p.BackLabel = ui.RecipeHref(v.Slug), i18n.T(ctx, "recipes.backToRecipe")
	s.render(w, r, http.StatusOK, ui.RecipeMenuPage(p, v))
}

// nutritionSheetView loads a recipe's nutrition popup, or nil when the
// recipe has none to show (no ingredients with an amount).
func (s *Server) nutritionSheetView(ctx context.Context, sc store.Scoped, id *auth.Identity, recipeID uuid.UUID) (*ui.NutritionSheetView, error) {
	rec, err := s.recipes.Get(ctx, sc, recipeID, id.UserID)
	if err != nil {
		return nil, err
	}
	est, err := s.nutritionOf(ctx, sc, rec)
	if err != nil {
		return nil, err
	}
	n := nutritionBlock(ctx, rec.Slug, est, scaledAmounts(ctx, rec, float64(rec.Servings), unitSystem(id)), false)
	if n == nil {
		return nil, nil
	}
	return &ui.NutritionSheetView{ID: rec.ID.String(), Slug: rec.Slug, Nutrition: *n}, nil
}

// recipeNutrition is the nutrition popup: a dialog for Datastar, a page
// without JavaScript.
func (s *Server) recipeNutrition(w http.ResponseWriter, r *http.Request) {
	recipeID, slug, sc, ok := s.recipeTarget(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	v, err := s.nutritionSheetView(ctx, sc, identity(r), recipeID)
	if errors.Is(err, recipes.ErrNotFound) {
		s.recipeGone(w, r)
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if v == nil {
		if isDatastar(r) {
			s.sendPatches(w, r, patchTempl(ui.EmptySheet()))
			return
		}
		seeOther(w, r, ui.RecipeHref(slug))
		return
	}
	if isDatastar(r) {
		s.sendPatches(w, r, patchTempl(ui.NutritionSheet(*v)))
		return
	}
	p := s.page(r, i18n.T(ctx, "nutrition.title"), ui.NavRecipes)
	p.BackHref, p.BackLabel = ui.RecipeHref(v.Slug), i18n.T(ctx, "recipes.backToRecipe")
	s.render(w, r, http.StatusOK, ui.NutritionPage(p, *v))
}

func (s *Server) deleteRecipePage(w http.ResponseWriter, r *http.Request) {
	recipeID, slug, sc, ok := s.recipeTarget(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	info, err := s.recipes.DeleteInfo(ctx, sc, recipeID, identity(r).UserID)
	if errors.Is(err, recipes.ErrNotFound) {
		s.recipeGone(w, r)
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	var body []string
	switch info.TimesCooked {
	case 0:
	case 1:
		body = append(body, i18n.T(ctx, "recipes.delete.cookedOnce"))
	default:
		body = append(body, i18n.T(ctx, "recipes.delete.cooked", info.TimesCooked))
	}
	planned, err := s.plan.PlannedFor(ctx, sc, recipeID)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if line := plannedLine(ctx, planned); line != "" {
		body = append([]string{line}, body...)
	}
	if len(info.Others) > 0 {
		names := make([]string, len(info.Others))
		for i, p := range info.Others {
			names[i] = p.Name
		}
		body = append(body, i18n.T(ctx, "recipes.delete.others", joinNames(ctx, names)))
	}
	body = append(body, i18n.T(ctx, "recipes.delete.listStays"))
	v := ui.DeleteRecipeView{ID: recipeID.String(), Slug: slug, Name: info.Name, Body: strings.Join(body, " ")}
	if isDatastar(r) {
		s.sendPatches(w, r, patchTempl(ui.DeleteRecipeDialog(v)))
		return
	}
	p := s.page(r, i18n.T(ctx, "recipes.delete.pageTitle"), ui.NavRecipes)
	p.BackHref, p.BackLabel = ui.RecipeHref(v.Slug), i18n.T(ctx, "recipes.backToRecipe")
	s.render(w, r, http.StatusOK, ui.DeleteRecipePage(p, v))
}

// plannedLine is the delete confirmation's "It's on the plan for …", or
// "" when the recipe is not planned from today on.
func plannedLine(ctx context.Context, dates []store.Date) string {
	const shown = 3
	if len(dates) == 0 {
		return ""
	}
	var days []string
	for i, d := range dates {
		if i == shown {
			days = append(days, plural(ctx, len(dates)-shown, "recipes.delete.plannedMoreOne", "recipes.delete.plannedMore"))
			break
		}
		days = append(days, shortDate(ctx, d))
	}
	return i18n.T(ctx, "recipes.delete.planned", joinNames(ctx, days))
}

// navigate sends a Datastar page to target, a path on this server.
func navigate(sse *datastar.ServerSentEventGenerator, target string) error {
	return sse.PatchElementTempl(ui.Navigate(target), datastar.WithSelector("body"), datastar.WithModeAppend())
}

// redirect sends the browser to target: Datastar by a patch, a form post by
// 303.
func (s *Server) redirect(w http.ResponseWriter, r *http.Request, target string) {
	if !isDatastar(r) {
		seeOther(w, r, target)
		return
	}
	s.sendPatches(w, r, func(sse *datastar.ServerSentEventGenerator) error { return navigate(sse, target) })
}

func (s *Server) deleteRecipe(w http.ResponseWriter, r *http.Request) {
	recipeID, _, sc, ok := s.recipeTarget(w, r)
	if !ok {
		return
	}
	err := s.recipes.Delete(r.Context(), sc, recipeID)
	if errors.Is(err, recipes.ErrNotFound) {
		s.recipeGone(w, r)
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.redirect(w, r, "/recipes?deleted="+recipeID.String())
}

func (s *Server) restoreRecipe(w http.ResponseWriter, r *http.Request) {
	recipeID, slug, sc, ok := s.recipeTarget(w, r)
	if !ok {
		return
	}
	err := s.recipes.Restore(r.Context(), sc, recipeID)
	if errors.Is(err, recipes.ErrNotFound) {
		s.recipeGone(w, r)
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.redirect(w, r, ui.RecipeHref(slug))
}

// nutritionPatch keeps an open nutrition popup current: its body is
// re-rendered, or the popup closed when the recipe no longer has numbers to
// show.
func nutritionPatch(sse *datastar.ServerSentEventGenerator, v ui.RecipeView, open bool) error {
	if !open {
		return nil
	}
	if v.Gone || v.Nutrition == nil {
		// Morphing the dialog away fires no close event, so reset the signal here.
		if err := sse.MarshalAndPatchSignals(map[string]any{"nutOpen": false}); err != nil {
			return err
		}
		return sse.PatchElementTempl(ui.EmptySheet())
	}
	return sse.PatchElementTempl(ui.NutritionSheetBody(ui.NutritionSheetView{ID: v.ID, Slug: v.Slug, Nutrition: *v.Nutrition}, true))
}

// recipeLive re-renders a recipe page at the viewer's servings (a signal
// sent when the stream opens) when the recipe, the default list or the
// catalogue change.
func (s *Server) recipeLive(w http.ResponseWriter, r *http.Request, sc store.Scoped, id *auth.Identity) {
	recipeID, err := uuid.Parse(r.URL.Query().Get("id"))
	if err != nil {
		s.notFound(w, r)
		return
	}
	var sig struct {
		Servings float64 `json:"servings"`
		Base     int     `json:"base"`
		Own      bool    `json:"own"`
		NutOpen  bool    `json:"nutOpen"`
	}
	if isDatastar(r) {
		if err := datastar.ReadSignals(r, &sig); err != nil {
			http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
			return
		}
	}
	// list is the default list as of the last render; Refresh and Relevant
	// run on the stream's goroutine.
	var list string
	s.serveLive(w, r, id, live.Stream{
		Refresh: func(ctx context.Context, sse *datastar.ServerSentEventGenerator) error {
			v, err := s.recipeView(ctx, sc, id, recipeID, sig.Servings)
			if err != nil {
				return err
			}
			// When the recipe's own servings change, the page follows unless
			// the viewer had chosen others.
			rebased := !v.Gone && sig.Base > 0 && v.Base != sig.Base
			if rebased {
				if !sig.Own && sig.Servings == float64(sig.Base) {
					sig.Servings = float64(v.Base)
					if v, err = s.recipeView(ctx, sc, id, recipeID, sig.Servings); err != nil {
						return err
					}
				}
				sig.Base = v.Base
			}
			list = v.ListID
			if err := sse.PatchElementTempl(ui.RecipeRegion(v)); err != nil {
				return err
			}
			if rebased {
				// New servings reopen the stream, which renders the same again.
				if err := sse.MarshalAndPatchSignals(map[string]any{"servings": sig.Servings, "base": sig.Base}); err != nil {
					return err
				}
			}
			if v.Gone {
				return nutritionPatch(sse, v, sig.NutOpen)
			}
			if err := sse.PatchElementTempl(ui.PageTitle(v.Name)); err != nil {
				return err
			}
			if err := sse.PatchElementTempl(ui.RecipeFavourite(v)); err != nil {
				return err
			}
			return nutritionPatch(sse, v, sig.NutOpen)
		},
		Relevant: func(e live.Event) bool {
			switch e.Kind {
			case live.RecipeChanged:
				return e.RecipeID == recipeID
			case live.ListChanged:
				return e.ListID.String() == list
			case live.ListsChanged, live.CatalogChanged, live.TagsChanged:
				return true
			}
			return false
		},
	})
}
