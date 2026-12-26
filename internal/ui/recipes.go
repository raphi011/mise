package ui

import (
	"context"
	"encoding/json"
	"hash/fnv"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/a-h/templ"

	"github.com/raphi011/mise/internal/i18n"
	"github.com/raphi011/mise/internal/images"
)

// tints are the palette colours recipe tiles without a photo take.
var tints = []string{"amber", "sky", "sand", "herb", "coral", "plum"}

// Tint picks a stable palette colour for a recipe without a photo.
func Tint(id string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(id))
	return tints[h.Sum32()%uint32(len(tints))]
}

// ImageURL is the URL of a stored recipe photo in a size ("thumb" or
// "full").
func ImageURL(hash, size string) string { return "/images/" + hash + "/" + size }

// RecipeHref is a recipe's detail page, addressed by its slug. Actions on
// a recipe (form posts, Datastar requests) address it by ID instead, so they
// keep working in a page opened before a rename.
func RecipeHref(slug string) string { return "/recipes/" + slug }

// RecipeEditHref is a recipe's editor.
func RecipeEditHref(slug string) string { return RecipeHref(slug) + "/edit" }

// ---- Library ----

// LibraryView is the Recipes page.
type LibraryView struct {
	// Query is the encoded filter of the page ("" for none), for links and
	// the live stream.
	Query string
	// Total counts every recipe in the library.
	Total int
	// Matched counts the recipes the filter keeps; Cards holds the first
	// Shown of them.
	Matched int
	Shown   int
	Cards   []RecipeCard
	// Chips are the quick filters: Mine, Favourites, Under 30 min and the
	// pinned tags.
	Chips []FilterChip
	// People is the desktop "Added by" row.
	People []FilterChip
	// Tags is the desktop sidebar's tag list.
	Tags []FilterChip
	// Sort is the translated current sort.
	Sort string
	// Filtered is set when any filter applies.
	Filtered bool
	// Tonight is "Suggested for tonight", or nil.
	Tonight *TonightCard
	// Imports are the viewer's import jobs, newest first.
	Imports []ImportJobRow
}

// ImportJobRow is one of the viewer's imports above the library: running,
// ready to review or failed.
type ImportJobRow struct {
	Href  string
	Title string
	// State is "running", "ready" or "failed".
	State string
}

// RecipeCard is one recipe in the library grid.
type RecipeCard struct {
	ID        string
	Slug      string
	Name      string
	Photo     string
	Meta      string
	Favourite bool
	// By is who added it; ByLabel is "you" or their name, translated.
	By      Viewer
	ByLabel string
}

// FilterChip is a filter that is a link toggling itself.
type FilterChip struct {
	Label string
	Href  string
	On    bool
	// Count, when not negative, is shown after the label.
	Count int
	// Color and Initial render an avatar (people only).
	Color   string
	Initial string
}

// FilterSheetView is the full filter sheet.
type FilterSheetView struct {
	Query  string
	People []FilterOption
	Tags   []FilterOption
	// Max is the total-time choice: "", "30" or "60".
	Max        string
	Favourites bool
	Stale      bool
	Never      bool
	Sorts      []Option
	Sort       string
	// Count is how many recipes the filter shows.
	Count int
}

// FilterOption is one checkbox of the filter sheet.
type FilterOption struct {
	Value string
	Label string
	// Initial is a person's avatar letter; Label may read "You".
	Initial string
	Color   string
	Checked bool
}

// ---- Search ----

// SearchView is the recipe search page and its results.
type SearchView struct {
	Query string
	// Total counts the library, for the empty state.
	Total       int
	Names       []SearchHit
	Tags        []SearchHit
	Ingredients []SearchHit
	// Status announces the result counts.
	Status string
	// Web is the recipe sites' hits, below the library's.
	Web WebView
}

// SearchHit is one result, with the matched part of Pre+Hit+Post marked.
type SearchHit struct {
	ID    string
	Slug  string
	Name  string
	Photo string
	Pre   string
	Hit   string
	Post  string
	// Meta is the second line of a name match; Amount the amount of the
	// matched ingredient.
	Meta   string
	Amount string
}

// ---- Detail ----

// RecipeView is a recipe's detail page region.
type RecipeView struct {
	ID string
	// Slug is the recipe's address, for links to its pages (see
	// recipes.Slugify); actions keep the ID.
	Slug        string
	Name        string
	Description string
	Photo       string
	// Credit is what the photo's licence asks to show, or nil.
	Credit *CreditView
	Tags   []string
	// Prep, Cook and Cooked are translated values, or "" when unknown.
	Prep   string
	Cook   string
	Cooked string
	// LastCooked is the translated "Last 3 Nov", or "" when never cooked.
	LastCooked string
	// Servings is what the viewer scaled to, which need not be whole; Base
	// what the recipe makes. ServingsText is Servings as the viewer's
	// language writes it.
	Servings     float64
	ServingsText string
	Base         int
	// Attribution is the translated "Added by … · … · last edited by …".
	Attribution string
	By          Viewer
	ListID      string
	ListName    string
	// ListStatus is the translated "N of M on <list>" line.
	ListStatus string
	// CanAddAll is true while ingredients that are not optional are missing
	// from the list.
	CanAddAll   bool
	Ingredients []IngredientView
	Steps       []Step
	Notes       string
	// NotesBy and NotesWhen describe the last edit of the notes.
	NotesBy    *Viewer
	NotesWhen  string
	SourceURL  string
	SourceHost string
	Favourite  bool
	// Links are the recipes that go well with this one.
	Links []LinkView
	// Shared is true while the recipe has a public link.
	Shared bool
	// Gone is set when the recipe was deleted while the page was open.
	Gone bool
	// Toast, when set, shows on the page as it loads.
	Toast *Toast
	// Nutrition is the estimate per serving, nil when the recipe has no
	// ingredients with an amount.
	Nutrition *NutritionView
}

// LinkView is a linked recipe under "Goes well with".
type LinkView struct {
	ID    string
	Slug  string
	Name  string
	Photo string
	// Meta is the translated total time, or "".
	Meta string
}

// CookHref is cook mode at the viewer's servings.
func (v RecipeView) CookHref() string {
	if v.Servings == float64(v.Base) {
		return CookHref(v.Slug)
	}
	return CookHref(v.Slug) + "?servings=" + FormatServings(v.Servings)
}

// ServingsHref is the page at n servings, for the stepper without
// JavaScript.
func (v RecipeView) ServingsHref(n float64) string {
	if n == float64(v.Base) {
		return RecipeHref(v.Slug) + "#ingredients"
	}
	return RecipeHref(v.Slug) + "?servings=" + FormatServings(n) + "#ingredients"
}

// FormatServings writes servings for a URL, a form value or a signal.
func FormatServings(n float64) string {
	return strconv.FormatFloat(n, 'f', -1, 64)
}

// setServings is the Datastar expression that sets the servings signal to
// the JavaScript number expression n when it is in range.
func setServings(n string) string {
	return "(n => n > 0 && n <= " + itoa(MaxServings) + " && (n = Math.round(n * 100) / 100, $own = n !== $base, $servings = n))(" + n + ")"
}

// IngredientView is one ingredient row with its +/✓ toggle.
type IngredientView struct {
	ID       string
	Name     string
	Amount   string
	Note     string
	Optional bool
	// Group is the heading the ingredient is listed under, if any.
	Group string
	On    bool
	// Uncounted marks an ingredient that is not in the nutrition estimate.
	Uncounted bool
}

// ingredientGroup is a run of ingredients under one heading; Name is empty
// for ingredients without one.
type ingredientGroup struct {
	Name  string
	Items []IngredientView
}

// ingredientGroups splits ings where the group changes. A recipe without
// groups is one group without a name.
func ingredientGroups(ings []IngredientView) []ingredientGroup {
	var out []ingredientGroup
	for i, ing := range ings {
		if i == 0 || ing.Group != ings[i-1].Group {
			out = append(out, ingredientGroup{Name: ing.Group})
		}
		g := &out[len(out)-1]
		g.Items = append(g.Items, ing)
	}
	return out
}

// groupLabelledBy names a group's list by its heading, when it has one.
func groupLabelledBy(id string, g ingredientGroup) templ.Attributes {
	if g.Name == "" {
		return nil
	}
	return templ.Attributes{"aria-labelledby": id}
}

// groupSource marks a group's list with its name on pages other servers
// import from (see groupIngredients in internal/ai).
func groupSource(id string, g ingredientGroup, groups int) templ.Attributes {
	if groups == 1 && g.Name == "" {
		return nil
	}
	attrs := templ.Attributes{"data-ingredient-group": g.Name}
	if g.Name != "" {
		attrs["aria-labelledby"] = id
	}
	return attrs
}

// Step is one step of a method: its text with mentions of ingredients and
// linked recipes, and its timer.
type Step struct {
	Parts []StepPart
	// TimerSeconds is the step's timer, or 0 for none.
	TimerSeconds int
}

// StepPart is plain text, an ingredient mention with its amount, or a link
// to a linked recipe the step mentions.
type StepPart struct {
	Text string
	// Mention is set for an ingredient.
	Mention bool
	// Amount is the ingredient's; a link has one when the recipe is also an
	// ingredient.
	Amount string
	// Icon is the catalogue icon of the mentioned item, "" for none.
	Icon string
	// Href is the address of the linked recipe, "" when this is no link.
	// LinkID is its ID, for cook mode's way back; "" on public pages.
	Href   string
	LinkID string
}

// maxLead is how long a first word may be to stay on one line with the icon
// in front of it: the widest phone text fits about 25 letters.
const maxLead = 20

// lead splits a mention's text after its first word, which stays on the
// icon's line. A word too long for that is all tail.
func (p StepPart) lead() (head, tail string) {
	i := strings.IndexAny(p.Text, " -\n\t")
	if i < 0 {
		i = len(p.Text)
	} else if p.Text[i] == '-' {
		i++
	}
	if utf8.RuneCountInString(p.Text[:i]) > maxLead {
		i = 0
	}
	return p.Text[:i], p.Text[i:]
}

// RecipeMenuView is the ⋯ menu of a recipe.
type RecipeMenuView struct {
	ID string
	// Slug is the recipe's address, for links to its pages (see
	// recipes.Slugify); actions keep the ID.
	Slug    string
	Name    string
	ByLabel string
	// ShareURL is the recipe's address for signed-in members.
	ShareURL string
	// PublicURL is the recipe's public link, or "" when it has none;
	// PublicBy is the translated "Turned on by … on …".
	PublicURL string
	PublicBy  string
}

// ShareHref is the route that creates a recipe's public link;
// "/revoke" under it removes the link.
func ShareHref(id string) string { return "/recipes/" + id + "/share" }

// ---- Read-only recipe ----

// ReadOnlyRecipeView is a recipe shown read-only, with only what the
// recipe itself says: its public link (nothing about the household), or
// the preview of a recipe on another site before it is imported.
type ReadOnlyRecipeView struct {
	// PhotoURL is the photo through a route that serves only it, or "".
	PhotoURL string
	// Credit is what the photo's licence asks to show, or nil.
	Credit      *CreditView
	Tint        string
	Name        string
	Description string
	// Prep and Cook are translated values, or "" when unknown.
	Prep        string
	Cook        string
	Servings    int
	SourceURL   string
	SourceHost  string
	Ingredients []IngredientView
	Steps       []Step
	// Nutrition is the estimate per serving, nil when it is not shown.
	Nutrition *NutritionView
}

// DeleteRecipeView is the delete confirmation.
type DeleteRecipeView struct {
	ID string
	// Slug is the recipe's address, for links to its pages (see
	// recipes.Slugify); actions keep the ID.
	Slug string
	Name string
	// Body is the translated consequences.
	Body string
}

// ---- Editor ----

// RecipeEditView is the recipe editor.
type RecipeEditView struct {
	// ID and Slug are empty for a new recipe.
	ID    string
	Slug  string
	Form  Form
	Photo string
	Rows  []IngredientRow
	Steps []StepRow
	Tags  []TagChoice
	// Links are the recipes this one goes well with, as checkboxes;
	// LinkOptions the names the add field suggests.
	Links       []LinkChoice
	LinkOptions []string
	// Import is the import job a new recipe was opened from. ImportPhoto
	// shows the draft's photo, which saving downloads unless it is
	// removed or replaced.
	Import      string
	ImportPhoto bool
	// ImportCard offers import on a new recipe: "ai" when AI import is on,
	// "link" when only links import, empty for none.
	ImportCard string
	// Changed is the recipe's version when someone changed it after the
	// editor was opened, so the save was refused.
	Changed string
}

// StepRow is one step of the editor: its text and its timer in minutes,
// as typed.
type StepRow struct {
	Text  string
	Timer string
}

// Action is where the editor posts.
func (v RecipeEditView) Action() string {
	if v.ID == "" {
		return "/recipes"
	}
	return "/recipes/" + v.ID + "/edit"
}

// Cancel is where Cancel leads.
func (v RecipeEditView) Cancel() string {
	if v.Import != "" {
		return ImportHref(v.Import)
	}
	if v.ID == "" {
		return "/recipes"
	}
	return RecipeHref(v.Slug)
}

// IngredientRow is one row of the editor's ingredients: an ingredient, or
// with Heading the heading of a group, whose name is Name. Key identifies
// the row across reorders; Error is its translated message.
type IngredientRow struct {
	Key      string
	Amount   string
	Name     string
	Optional bool
	Heading  bool
	Error    string
}

// TagChoice is a tag the recipe can have.
// LinkChoice is a linked recipe in the editor.
type LinkChoice struct {
	ID   string
	Name string
}

type TagChoice struct {
	Name    string
	Checked bool
}

// StepError returns the message for step i ("steps.i").
func (v RecipeEditView) StepError(i int) string { return v.Form.Error("steps." + strconv.Itoa(i)) }

// TimerError returns the message for step i's timer ("steps.i.timer").
func (v RecipeEditView) TimerError(i int) string {
	return v.Form.Error("steps." + strconv.Itoa(i) + ".timer")
}

// withQuery appends an encoded query to path.
func withQuery(path, query string) string {
	if query == "" {
		return path
	}
	return path + "?" + query
}

// LibraryPageSize is how many cards the library shows at first and adds
// per "Show more". It fills whole rows at 2, 3, 4 and 6 columns. The plan's
// recipe pickers page their lists by it too.
const LibraryPageSize = 48

// libraryLive opens the Recipes page's live stream for a filter. It reads
// $shown, so Datastar reopens the stream when "Show more" raises it, and
// the first render has the longer page.
func libraryLive(query string) string {
	url := "/live?page=recipes"
	if query != "" {
		url += "&" + query
	}
	return "$shown && @get('" + url + "', {filterSignals: {include: /^shown$/}, retryMaxCount: 1000})"
}

// libraryMoreHref is "Show more" without JavaScript: the page with the
// next page of cards.
func libraryMoreHref(v LibraryView) string {
	q := "shown=" + itoa(v.Shown+LibraryPageSize)
	if v.Query != "" {
		q = v.Query + "&" + q
	}
	return "/recipes?" + q
}

// recipeLive opens a recipe page's live stream with the viewer's servings.
// It reads $servings, so Datastar reopens the stream (cancelling the old
// request) when the stepper changes it, and the first render is at the new
// servings. It reads $nutOpen for the same reason: opening or closing the
// nutrition popup reopens the stream, which keeps an open popup current.
// $base is the recipe's own servings as the page knows them, and $own whether
// the viewer chose others.
func recipeLive(id string) string {
	return "$servings, $nutOpen, @get('/live?page=recipe&id=" + id +
		"', {filterSignals: {include: /^(servings|base|own|nutOpen)$/}, retryMaxCount: 1000})"
}

// jsString quotes s as a JavaScript string literal for a Datastar
// expression.
func jsString(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		return `""`
	}
	return string(b)
}

// MaxServings bounds the servings stepper (the editor's limit too).
const MaxServings = 100

func boolValue(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func addAllURL(recipeID string) string { return "/recipes/" + recipeID + "/ingredients/all" }

func toggleURL(recipeID, ingredientID string) string {
	return "/recipes/" + recipeID + "/ingredients/" + ingredientID + "/toggle"
}

// MaxUploadBytes is the largest photo the editor accepts.
const MaxUploadBytes = images.MaxUploadBytes

// addRowAction asks the server to parse the typed ingredient line into a
// row appended to the editor.
const addRowAction = "$newing.trim() && @get('/recipes/editor/ingredient', {filterSignals: {include: /^newing$/}})"

// rowLabel names an editor row in button labels.
func rowLabel(ctx context.Context, r IngredientRow) string {
	switch {
	case r.Heading && r.Name == "":
		return i18n.T(ctx, "recipes.edit.groupUnnamed")
	case r.Heading:
		return i18n.T(ctx, "recipes.edit.groupNamed", r.Name)
	case r.Name != "":
		return r.Name
	}
	return r.Amount
}

// rowActionLabel labels a button of an editor row. app.js renames it as the
// row's name is typed: data-label is the label with %s for the name, and
// data-label-unnamed the one of a heading without a name.
func rowActionLabel(ctx context.Context, action i18n.Key, r IngredientRow) templ.Attributes {
	attrs := templ.Attributes{"aria-label": i18n.T(ctx, action, rowLabel(ctx, r))}
	r.Name = "%s"
	attrs["data-label"] = i18n.T(ctx, action, rowLabel(ctx, r))
	if r.Heading {
		r.Name = ""
		attrs["data-label-unnamed"] = i18n.T(ctx, action, rowLabel(ctx, r))
	}
	return attrs
}

// removeRowLabel is the label of a row's remove button. Removing a heading
// keeps the ingredients below it.
func removeRowLabel(r IngredientRow) i18n.Key {
	if r.Heading {
		return "recipes.edit.removeGroup"
	}
	return "recipes.edit.remove"
}

// GroupKeyPrefix starts the row keys of group headings, which post in the
// same fields as ingredients.
const GroupKeyPrefix = "g"

// PhotoSrc is the photo the editor shows: the recipe's, else an import's.
func (v RecipeEditView) PhotoSrc() string {
	if v.Photo != "" {
		return ImageURL(v.Photo, "thumb")
	}
	if v.ImportPhoto {
		return ImportHref(v.Import) + "/photo"
	}
	return ""
}

// CreditView says where a photo is from. Every part but Source may be "".
type CreditView struct {
	Title               string
	Source, SourceURL   string
	Author, AuthorURL   string
	License, LicenseURL string
}
