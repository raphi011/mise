package web

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/text/language"

	"github.com/raphi011/mise/internal/ai"
	"github.com/raphi011/mise/internal/auth"
	"github.com/raphi011/mise/internal/discover"
	"github.com/raphi011/mise/internal/groceries"
	"github.com/raphi011/mise/internal/i18n"
	"github.com/raphi011/mise/internal/plan"
	"github.com/raphi011/mise/internal/recipes"
	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/ui"
)

// Tools without a REST endpoint. The chat assistant uses them too.

var (
	// searching asks sites on the web and changes nothing.
	searching = &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: boolPtr(true)}
	// importing adds something and reads it from the web.
	importing = &mcp.ToolAnnotations{DestructiveHint: boolPtr(false), OpenWorldHint: boolPtr(true)}
)

// suggestDays is how far ahead a planned recipe is not suggested.
const suggestDays = 14

type mcpSuggestIn struct {
	Limit int `json:"limit,omitempty" jsonschema:"return at most this many recipes, up to 50 (default 10)"`
}

type suggestionJSON struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	TotalMin     *int       `json:"total_min"`
	Servings     int        `json:"servings"`
	LastCookedAt *time.Time `json:"last_cooked_at"`
}

type suggestionsJSON struct {
	Recipes []suggestionJSON `json:"recipes"`
}

func (s *Server) doSuggest(ctx context.Context, limit int) (suggestionsJSON, error) {
	out := suggestionsJSON{Recipes: []suggestionJSON{}}
	sc, err := s.db.Scope(ctx)
	if err != nil {
		return out, err
	}
	today, err := s.plan.Today(ctx, sc)
	if err != nil {
		return out, err
	}
	if limit <= 0 {
		limit = 10
	}
	found, err := s.plan.Suggestions(ctx, sc, today, today.AddDays(suggestDays), min(limit, 50))
	for _, f := range found {
		out.Recipes = append(out.Recipes, suggestionJSON{ID: f.Recipe.ID.String(), Name: f.Recipe.Name, TotalMin: f.Recipe.TotalMin,
			Servings: f.Recipe.Servings, LastCookedAt: f.LastCookedAt})
	}
	return out, err
}

type tagJSON struct {
	Name string `json:"name"`
	// Recipes is how many recipes have the tag.
	Recipes int `json:"recipes"`
}

type tagsJSON struct {
	Tags []tagJSON `json:"tags"`
}

func (s *Server) doTags(ctx context.Context) (tagsJSON, error) {
	out := tagsJSON{Tags: []tagJSON{}}
	sc, err := s.db.Scope(ctx)
	if err != nil {
		return out, err
	}
	tags, err := s.recipes.Tags(ctx, sc)
	for _, t := range tags {
		out.Tags = append(out.Tags, tagJSON{Name: t.Name, Recipes: t.Count})
	}
	return out, err
}

// nutrientsJSON leaves out what some counted ingredient has no value for.
type nutrientsJSON struct {
	Kcal     float64  `json:"kcal"`
	ProteinG *float64 `json:"protein_g,omitempty"`
	FatG     *float64 `json:"fat_g,omitempty"`
	SatFatG  *float64 `json:"saturated_fat_g,omitempty"`
	CarbsG   *float64 `json:"carbs_g,omitempty"`
	SugarsG  *float64 `json:"sugars_g,omitempty"`
	FibreG   *float64 `json:"fibre_g,omitempty"`
	SaltG    *float64 `json:"salt_g,omitempty"`
}

type recipeNutritionJSON struct {
	Recipe   linkJSON `json:"recipe"`
	Servings int      `json:"servings"`
	// PerServing is left out when too few ingredients have data.
	PerServing *nutrientsJSON `json:"per_serving,omitempty"`
	// Counted of Of ingredients are in the estimate.
	Counted int      `json:"counted"`
	Of      int      `json:"of"`
	Missing []string `json:"missing"`
}

func (s *Server) doNutrition(ctx context.Context, recipeID uuid.UUID) (recipeNutritionJSON, error) {
	sc, err := s.db.Scope(ctx)
	if err != nil {
		return recipeNutritionJSON{}, err
	}
	rec, err := s.recipes.Get(ctx, sc, recipeID, ctxIdentity(ctx).UserID)
	if err != nil {
		return recipeNutritionJSON{}, err
	}
	res, err := s.nutritionOf(ctx, sc, rec)
	if err != nil {
		return recipeNutritionJSON{}, err
	}
	out := recipeNutritionJSON{Recipe: linkJSON{ID: rec.ID.String(), Name: rec.Name}, Servings: rec.Servings,
		Counted: res.Counted, Of: res.Of, Missing: []string{}}
	for _, m := range res.Missing {
		out.Missing = append(out.Missing, m.Name)
	}
	if res.Show() {
		known := func(ok bool, v float64) *float64 {
			if !ok {
				return nil
			}
			return &v
		}
		n, k := res.PerServing, res.Known
		out.PerServing = &nutrientsJSON{Kcal: n.Kcal, ProteinG: known(k.Protein, n.Protein), FatG: known(k.Fat, n.Fat),
			SatFatG: known(k.SatFat, n.SatFat), CarbsG: known(k.Carbs, n.Carbs), SugarsG: known(k.Sugars, n.Sugars),
			FibreG: known(k.Fibre, n.Fibre), SaltG: known(k.SodiumMg, n.Salt())}
	}
	return out, nil
}

type mcpWebSearchIn struct {
	Query string `json:"query" jsonschema:"what to look for, in the language of the sites, e.g. 'Linsensuppe'; at least 3 characters"`
}

type webHitJSON struct {
	Site  string `json:"site"`
	Title string `json:"title"`
	URL   string `json:"url"`
	Text  string `json:"text,omitempty"`
	// Stars is the rating from 1 to 5, or 0 for none.
	Stars   int    `json:"stars"`
	Ratings int    `json:"ratings"`
	Level   string `json:"level,omitempty"`
	// InLibrary is true for a recipe the household imported before.
	InLibrary bool `json:"in_library"`
}

type webHitsJSON struct {
	Recipes []webHitJSON `json:"recipes"`
	// Unavailable names sites that could not be searched just now.
	Unavailable []string `json:"unavailable"`
}

// doSearchWeb searches the household's recipe sites.
func (s *Server) doSearchWeb(ctx context.Context, query string) (webHitsJSON, error) {
	out := webHitsJSON{Recipes: []webHitJSON{}, Unavailable: []string{}}
	sc, err := s.db.Scope(ctx)
	if err != nil {
		return out, err
	}
	query = discover.Query(query)
	if !discover.Searchable(query) {
		return out, &apiProblem{status: http.StatusUnprocessableEntity, code: "invalid", message: i18n.T(ctx, "form.error.summary"),
			fields: map[string]string{"query": "Too short; use at least 3 characters."}}
	}
	list, err := s.discover.List(ctx, sc)
	if err != nil {
		return out, err
	}
	sites := list.Enabled()
	if len(sites) == 0 {
		return out, &apiProblem{status: http.StatusConflict, code: "no_sites",
			message: "The household searches no recipe sites. An admin can turn some on in Settings, Recipe sites."}
	}
	res := s.discover.Search(ctx, query, sites, 1)
	if err := ctx.Err(); err != nil {
		return out, err
	}
	if res.Err != nil {
		s.log.WarnContext(ctx, "site search", slog.Any("err", res.Err))
	}
	urls := make([]string, len(res.Hits))
	for i, h := range res.Hits {
		urls[i] = h.URL
	}
	saved, err := s.recipes.BySourceURL(ctx, sc, urls)
	if err != nil {
		return out, err
	}
	for _, h := range res.Hits {
		_, in := saved[h.URL]
		out.Recipes = append(out.Recipes, webHitJSON{Site: h.Site, Title: h.Title, URL: h.URL, Text: h.Snippet, Stars: h.Stars,
			Ratings: h.Ratings, Level: h.Level, InLibrary: in})
	}
	out.Unavailable = append(out.Unavailable, res.Unavailable...)
	return out, nil
}

type mcpImportIn struct {
	URL string `json:"url" jsonschema:"the recipe's web page"`
}

type importJSON struct {
	ID string `json:"id"`
	// URL is the page being imported.
	URL string `json:"url"`
	// ReviewURL is where the member checks and saves the draft.
	ReviewURL string `json:"review_url"`
}

// doImport starts importing a recipe page for the member to review. A page
// of one of the household's sites is imported by its plain address: what
// else the link carries never leaves mise.
func (s *Server) doImport(ctx context.Context, link string) (importJSON, error) {
	sc, err := s.db.Scope(ctx)
	if err != nil {
		return importJSON{}, err
	}
	sites, err := s.discover.List(ctx, sc)
	if err != nil {
		return importJSON{}, err
	}
	if plain, _, ok := sites.RecipeURL(link); ok {
		link = plain
	}
	id, err := s.ai.StartImport(ctx, sc, ctxIdentity(ctx).UserID, ai.ImportInput{URL: link})
	if errors.Is(err, ai.ErrTooManyJobs) {
		return importJSON{}, &apiProblem{status: http.StatusConflict, code: "too_many", message: i18n.T(ctx, "import.error.tooMany", ai.MaxActiveJobs)}
	}
	if err != nil {
		return importJSON{}, err
	}
	out := importJSON{ID: id.String(), URL: link, ReviewURL: ui.ImportHref(id.String())}
	if base := s.BaseURL(); base != nil {
		out.ReviewURL = strings.TrimSuffix(base.String(), "/") + out.ReviewURL
	}
	return out, nil
}

type mcpUpdateMealIn struct {
	MealID   string `json:"meal_id" jsonschema:"the planned meal's id (not the recipe's)"`
	Date     string `json:"date,omitempty" jsonschema:"move it to this day, YYYY-MM-DD"`
	Servings int    `json:"servings,omitempty" jsonschema:"plan it for this many servings; amounts already on a shopping list stay as they are"`
	RecipeID string `json:"recipe_id,omitempty" jsonschema:"plan this recipe instead"`
}

// doUpdateMeal checks everything before it changes anything.
func (s *Server) doUpdateMeal(ctx context.Context, in mcpUpdateMealIn) (mealJSON, error) {
	mealID, err := mcpID("meal_id", in.MealID)
	if err != nil {
		return mealJSON{}, err
	}
	sc, err := s.db.Scope(ctx)
	if err != nil {
		return mealJSON{}, err
	}
	if _, err := s.plan.Get(ctx, sc, mealID); err != nil {
		return mealJSON{}, err
	}
	var date store.Date
	if in.Date != "" {
		if date, err = store.ParseDate(in.Date); err != nil {
			return mealJSON{}, errInvalidDate
		}
	}
	if in.Servings < 0 || in.Servings > plan.MaxServings {
		return mealJSON{}, fieldProblem(ctx, "form.error.range", "servings")
	}
	var recipeID uuid.UUID
	if in.RecipeID != "" {
		if recipeID, err = mcpID("recipe_id", in.RecipeID); err != nil {
			return mealJSON{}, err
		}
		if _, err := s.plan.Replace(ctx, sc, mealID, recipeID); err != nil {
			return mealJSON{}, err
		}
	}
	if in.Servings > 0 {
		if _, err := s.plan.SetServings(ctx, sc, mealID, in.Servings); err != nil {
			return mealJSON{}, err
		}
	}
	if !date.IsZero() {
		if _, err := s.plan.Move(ctx, sc, mealID, date); err != nil {
			return mealJSON{}, err
		}
	}
	m, err := s.plan.Get(ctx, sc, mealID)
	return mealToJSON(m), err
}

type mcpCookedIn struct {
	RecipeID string `json:"recipe_id,omitempty" jsonschema:"a recipe that was cooked just now"`
	MealID   string `json:"meal_id,omitempty" jsonschema:"a planned meal that was cooked on its day, today or earlier"`
}

type recipeRefJSON struct {
	Recipe linkJSON `json:"recipe"`
}

// recipeRef names a recipe of the household.
func (s *Server) recipeRef(ctx context.Context, sc store.Scoped, id uuid.UUID) (recipeRefJSON, error) {
	names, err := s.recipes.NamesOf(ctx, sc, []uuid.UUID{id})
	if err != nil {
		return recipeRefJSON{}, err
	}
	if len(names) == 0 {
		return recipeRefJSON{}, recipes.ErrNotFound
	}
	return recipeRefJSON{Recipe: linkJSON{ID: id.String(), Name: names[0].Name}}, nil
}

func (s *Server) doMarkCooked(ctx context.Context, in mcpCookedIn) (recipeRefJSON, error) {
	if (in.RecipeID == "") == (in.MealID == "") {
		const msg = "Send either recipe_id or meal_id."
		return recipeRefJSON{}, &apiProblem{status: http.StatusUnprocessableEntity, code: "invalid", message: msg}
	}
	sc, err := s.db.Scope(ctx)
	if err != nil {
		return recipeRefJSON{}, err
	}
	by := ctxIdentity(ctx).UserID
	if in.MealID != "" {
		mealID, err := mcpID("meal_id", in.MealID)
		if err != nil {
			return recipeRefJSON{}, err
		}
		m, _, err := s.plan.MarkMealCooked(ctx, sc, mealID, by)
		return recipeRefJSON{Recipe: linkJSON{ID: m.Recipe.ID.String(), Name: m.Recipe.Name}}, err
	}
	recipeID, err := mcpID("recipe_id", in.RecipeID)
	if err != nil {
		return recipeRefJSON{}, err
	}
	if _, err := s.plan.MarkCooked(ctx, sc, recipeID, by); err != nil {
		return recipeRefJSON{}, err
	}
	return s.recipeRef(ctx, sc, recipeID)
}

type mcpFavouriteIn struct {
	ID        string `json:"id" jsonschema:"the recipe's id"`
	Favourite bool   `json:"favourite" jsonschema:"true to mark it, false to take the mark off"`
}

func (s *Server) doSetFavourite(ctx context.Context, in mcpFavouriteIn) (recipeRefJSON, error) {
	recipeID, err := mcpID("id", in.ID)
	if err != nil {
		return recipeRefJSON{}, err
	}
	sc, err := s.db.Scope(ctx)
	if err != nil {
		return recipeRefJSON{}, err
	}
	if err := s.recipes.SetFavourite(ctx, sc, ctxIdentity(ctx).UserID, recipeID, in.Favourite); err != nil {
		return recipeRefJSON{}, err
	}
	return s.recipeRef(ctx, sc, recipeID)
}

type mcpRecipeToListIn struct {
	RecipeID string `json:"recipe_id"`
	Servings int    `json:"servings,omitempty" jsonschema:"scale the amounts to this many servings (default: the recipe's)"`
}

type recipeOnListJSON struct {
	List  linkJSON    `json:"list"`
	Added []entryJSON `json:"added"`
	// AlreadyThere names items that were on the list and stay as they are.
	AlreadyThere []string `json:"already_there"`
}

func (s *Server) doRecipeToList(ctx context.Context, in mcpRecipeToListIn) (recipeOnListJSON, error) {
	out := recipeOnListJSON{Added: []entryJSON{}, AlreadyThere: []string{}}
	recipeID, err := mcpID("recipe_id", in.RecipeID)
	if err != nil {
		return out, err
	}
	if in.Servings < 0 || in.Servings > plan.MaxServings {
		return out, fieldProblem(ctx, "form.error.range", "servings")
	}
	sc, err := s.db.Scope(ctx)
	if err != nil {
		return out, err
	}
	id, lang := ctxIdentity(ctx), i18n.Locale(ctx)
	servings := in.Servings
	if servings == 0 {
		rec, err := s.recipes.Get(ctx, sc, recipeID, id.UserID)
		if err != nil {
			return out, err
		}
		servings = rec.Servings
	}
	put, err := s.recipes.PutAllOnList(ctx, sc, id.UserID, recipeID, float64(servings), lang)
	if err != nil {
		return out, err
	}
	out.List = linkJSON{ID: put.List.ID.String(), Name: put.List.Name}
	for _, e := range put.Added {
		out.Added = append(out.Added, entryToJSON(e, lang))
	}
	out.AlreadyThere = append(out.AlreadyThere, put.Present...)
	return out, nil
}

type mcpUpdateEntryIn struct {
	EntryID  string  `json:"entry_id" jsonschema:"the list entry's id"`
	Name     *string `json:"name,omitempty" jsonschema:"rename the item; this applies wherever the item is used, recipes included"`
	Amount   *string `json:"amount,omitempty" jsonschema:"the new amount, e.g. '2 l'; an empty string removes it"`
	Note     *string `json:"note,omitempty" jsonschema:"a note on this entry, e.g. 'the ripe ones'; an empty string removes it"`
	Category *string `json:"category,omitempty" jsonschema:"the item's category (aisle) by name; an unknown one is created, an empty string means none. Applies wherever the item is used"`
	ListID   string  `json:"list_id,omitempty" jsonschema:"move it to this list"`
}

// patch is the entry's id and the change to it.
func (in mcpUpdateEntryIn) patch(lang language.Tag) (uuid.UUID, groceries.EntryPatch, error) {
	p := groceries.EntryPatch{Name: in.Name, Note: in.Note, Category: in.Category}
	id, err := mcpID("entry_id", in.EntryID)
	if err != nil {
		return id, p, err
	}
	if in.Amount != nil {
		a := groceries.ParseAmount(*in.Amount, lang)
		p.Amount = &a
	}
	if in.ListID != "" {
		list, err := mcpID("list_id", in.ListID)
		if err != nil {
			return id, p, err
		}
		p.ListID = &list
	}
	return id, p, nil
}

// doUpdateEntry changes the given fields of an entry and keeps the rest.
func (s *Server) doUpdateEntry(ctx context.Context, in mcpUpdateEntryIn) (entryJSON, error) {
	entryID, p, err := in.patch(i18n.Locale(ctx))
	if err != nil {
		return entryJSON{}, err
	}
	sc, err := s.db.Scope(ctx)
	if err != nil {
		return entryJSON{}, err
	}
	if err := s.groceries.PatchEntry(ctx, sc, entryID, p); err != nil {
		return entryJSON{}, err
	}
	e, err := s.groceries.Entry(ctx, sc, entryID)
	if err != nil {
		return entryJSON{}, err
	}
	return entryToJSON(e, i18n.Locale(ctx)), nil
}

type mcpClearCartIn struct {
	ListID string `json:"list_id,omitempty" jsonschema:"the list's id (default: the household's first list)"`
}

type clearedJSON struct {
	List linkJSON `json:"list"`
	// Removed is how many entries were in the cart.
	Removed int `json:"removed"`
}

func (s *Server) doClearCart(ctx context.Context, listID uuid.UUID) (clearedJSON, error) {
	sc, err := s.db.Scope(ctx)
	if err != nil {
		return clearedJSON{}, err
	}
	l, err := s.groceries.List(ctx, sc, listID)
	if err != nil {
		return clearedJSON{}, err
	}
	c, err := s.groceries.ClearCart(ctx, sc, listID)
	return clearedJSON{List: linkJSON{ID: l.ID.String(), Name: l.Name}, Removed: c.Count}, err
}

type mcpListNameIn struct {
	Name string `json:"name"`
}

type mcpRenameListIn struct {
	ListID string `json:"list_id" jsonschema:"the list's id"`
	Name   string `json:"name" jsonschema:"the new name"`
}

type mcpListIDIn struct {
	ListID string `json:"list_id" jsonschema:"the list's id"`
}

type listRefJSON struct {
	List linkJSON `json:"list"`
}

func (s *Server) doCreateList(ctx context.Context, name string) (listRefJSON, error) {
	sc, err := s.db.Scope(ctx)
	if err != nil {
		return listRefJSON{}, err
	}
	l, err := s.groceries.CreateList(ctx, sc, name)
	return listRefJSON{List: linkJSON{ID: l.ID.String(), Name: l.Name}}, err
}

func (s *Server) doRenameList(ctx context.Context, in mcpRenameListIn) (listRefJSON, error) {
	listID, err := mcpID("list_id", in.ListID)
	if err != nil {
		return listRefJSON{}, err
	}
	sc, err := s.db.Scope(ctx)
	if err != nil {
		return listRefJSON{}, err
	}
	if err := s.groceries.RenameList(ctx, sc, listID, in.Name); err != nil {
		return listRefJSON{}, err
	}
	l, err := s.groceries.List(ctx, sc, listID)
	return listRefJSON{List: linkJSON{ID: l.ID.String(), Name: l.Name}}, err
}

// lastListProblem explains groceries.ErrLastList.
func lastListProblem(ctx context.Context) error {
	return &apiProblem{status: http.StatusConflict, code: "last_list", message: i18n.T(ctx, "groceries.error.lastList")}
}

func (s *Server) doDeleteList(ctx context.Context, listID uuid.UUID) error {
	sc, err := s.db.Scope(ctx)
	if err != nil {
		return err
	}
	err = s.groceries.DeleteList(ctx, sc, listID)
	if errors.Is(err, groceries.ErrLastList) {
		return lastListProblem(ctx)
	}
	return err
}

// moreReadTools registers the read tools of this file.
func (s *Server) moreReadTools(srv *mcp.Server, id *auth.Identity, lang language.Tag) {
	addTool(s, srv, id, lang, &mcp.Tool{Name: "suggest_recipes", Title: "Suggest recipes",
		Description: "Recipes from the library that were not cooked lately and are not planned for the next two weeks: those cooked longest ago first, then new ones.",
		Annotations: readOnly},
		func(ctx context.Context, in mcpSuggestIn) (suggestionsJSON, error) { return s.doSuggest(ctx, in.Limit) })
	addTool(s, srv, id, lang, &mcp.Tool{Name: "list_tags", Title: "List tags",
		Description: "The recipe tags in use and how many recipes have each.", Annotations: readOnly},
		func(ctx context.Context, _ mcpNoIn) (tagsJSON, error) { return s.doTags(ctx) })
	addTool(s, srv, id, lang, &mcp.Tool{Name: "get_recipe_nutrition", Title: "Get recipe nutrition",
		Description: "An estimate of a recipe's nutrition per serving, and which ingredients it has no data for.", Annotations: readOnly},
		func(ctx context.Context, in mcpRecipeIDIn) (recipeNutritionJSON, error) {
			recipeID, err := mcpID("id", in.ID)
			if err != nil {
				return recipeNutritionJSON{}, err
			}
			return s.doNutrition(ctx, recipeID)
		})
	addTool(s, srv, id, lang, &mcp.Tool{Name: "search_web_recipes", Title: "Search recipe sites",
		Description: "Find recipes on the recipe websites the household has chosen. import_recipe imports one.", Annotations: searching},
		func(ctx context.Context, in mcpWebSearchIn) (webHitsJSON, error) { return s.doSearchWeb(ctx, in.Query) })
	s.historyTool(srv, id, lang)
}

// moreWriteTools registers the write tools of this file.
func (s *Server) moreWriteTools(srv *mcp.Server, id *auth.Identity, lang language.Tag) {
	addTool(s, srv, id, lang, &mcp.Tool{Name: "import_recipe", Title: "Import recipe",
		Description: "Start importing a recipe from a web page. The import becomes a draft that the member reviews and saves at review_url; it is not in the library until then.",
		Annotations: importing},
		func(ctx context.Context, in mcpImportIn) (importJSON, error) { return s.doImport(ctx, in.URL) })
	addTool(s, srv, id, lang, &mcp.Tool{Name: "update_meal", Title: "Update meal",
		Description: "Move a planned meal to another day, change its servings, or plan another recipe in its place. Fields left out stay.",
		Annotations: idempotent}, s.doUpdateMeal)
	addTool(s, srv, id, lang, &mcp.Tool{Name: "mark_cooked", Title: "Mark as cooked",
		Description: "Record that the member cooked a recipe now, or a planned meal on its day. Send either recipe_id or meal_id.",
		Annotations: additive}, s.doMarkCooked)
	addTool(s, srv, id, lang, &mcp.Tool{Name: "set_favourite", Title: "Set favourite",
		Description: "Mark a recipe as one of the member's favourites, or take the mark off.", Annotations: idempotent}, s.doSetFavourite)
	addTool(s, srv, id, lang, &mcp.Tool{Name: "add_recipe_to_list", Title: "Add recipe to shopping list",
		Description: "Put a recipe's required ingredients on the default shopping list. Items already on the list stay as they are.",
		Annotations: additive}, s.doRecipeToList)
	addTool(s, srv, id, lang, &mcp.Tool{Name: "update_entry", Title: "Update entry",
		Description: "Change a list entry's amount, note or list. name and category are the item's and change it everywhere, in every recipe that uses it too. Fields left out stay.",
		Annotations: destructive}, s.doUpdateEntry)
	addTool(s, srv, id, lang, &mcp.Tool{Name: "clear_cart", Title: "Clear cart",
		Description: "Take every entry in the cart (checked) off a shopping list, after the shopping is done.", Annotations: destructive},
		func(ctx context.Context, in mcpClearCartIn) (clearedJSON, error) {
			listID, err := s.mcpListID(ctx, in.ListID)
			if err != nil {
				return clearedJSON{}, err
			}
			return s.doClearCart(ctx, listID)
		})
	addTool(s, srv, id, lang, &mcp.Tool{Name: "create_shopping_list", Title: "Create shopping list",
		Description: "Add another shopping list.", Annotations: additive},
		func(ctx context.Context, in mcpListNameIn) (listRefJSON, error) { return s.doCreateList(ctx, in.Name) })
	addTool(s, srv, id, lang, &mcp.Tool{Name: "rename_shopping_list", Title: "Rename shopping list",
		Description: "Give a shopping list another name.", Annotations: idempotent}, s.doRenameList)
	addTool(s, srv, id, lang, &mcp.Tool{Name: "delete_shopping_list", Title: "Delete shopping list",
		Description: "Delete a shopping list with its entries. The last list can't be deleted. Members can restore it in the app for a short while.",
		Annotations: destructive},
		func(ctx context.Context, in mcpListIDIn) (mcpDone, error) {
			listID, err := mcpID("list_id", in.ListID)
			if err != nil {
				return mcpDone{}, err
			}
			return mcpDone{OK: true}, s.doDeleteList(ctx, listID)
		})
}
