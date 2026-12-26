package web

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/raphi011/mise/internal/auth"
	"github.com/raphi011/mise/internal/buildinfo"
	"github.com/raphi011/mise/internal/groceries"
	"github.com/raphi011/mise/internal/i18n"
	"github.com/raphi011/mise/internal/recipes"
	"github.com/raphi011/mise/internal/ui"
)

// Offline use has two halves. The service worker (internal/ui/sw.js) keeps
// copies of storable pages, which offlineIndex lists. The page script
// (static/js/offline.js) queues grocery writes and sends each with an ID,
// so the server can tell a repeat (groceries.Op).

const (
	// viewerHeader names whom a response is for. Devices keep copies and
	// queued writes per viewer and delete them when it changes. On a queued
	// write it says who made it.
	viewerHeader = "Mise-Viewer"
	// noViewer in viewerHeader says nobody is signed in here (any more).
	noViewer = "none"
	// storeHeader marks a page the service worker may keep.
	storeHeader = "Mise-Store"
	// backgroundHeader marks the service worker's own page loads, which
	// must not use up what is shown once.
	backgroundHeader = "Mise-Background"
	// opHeader identifies a queued write, see parseOp.
	opHeader = "Mise-Op"
	// opResultHeader tells the device what became of it.
	opResultHeader = "Mise-Op-Result"
)

// Values of opResultHeader. Any other answer than a server error means the
// write will never succeed as it is.
const (
	opApplied = "applied"
	opRepeat  = "repeat"
	// opGone: the entry or list no longer exists.
	opGone = "gone"
	// opInvalid: the input needs correcting; the answer patches the message.
	opInvalid = "invalid"
)

// viewerKey names a member of a household without giving away their IDs.
func viewerKey(id *auth.Identity) string {
	return digest(id.UserID.String(), id.HouseholdID.String())
}

func digest(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:8])
}

// storable marks a page the service worker may keep for offline use, at its
// plain address only: filters and scaled servings are not kept. The worker
// keeps successful pages only.
func storable(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery == "" {
			w.Header().Set(storeHeader, "1")
		}
		h(w, r)
	}
}

// notStorable takes the mark back, for a page that shows something once.
func notStorable(w http.ResponseWriter) { w.Header().Del(storeHeader) }

func isBackground(r *http.Request) bool { return r.Header.Get(backgroundHeader) != "" }

// queuedOp is a write as a device sent it.
type queuedOp struct {
	groceries.Op
	State groceries.AddState
}

// parseOp reads opHeader: "1:<id>:<revision>", for an add optionally
// followed by ":<state>". The first field is the version of the format.
// Devices can hold queued writes for months, so versions stay accepted.
// Without the header it returns the zero op.
func parseOp(r *http.Request) (queuedOp, error) {
	op := queuedOp{State: groceries.AddOpen}
	raw := r.Header.Get(opHeader)
	if raw == "" {
		return op, nil
	}
	f := strings.Split(raw, ":")
	if len(f) < 3 || len(f) > 4 || f[0] != "1" {
		return op, fmt.Errorf("web: unsupported %s %q", opHeader, raw)
	}
	id, err := uuid.Parse(f[1])
	if err != nil || id == uuid.Nil {
		return op, fmt.Errorf("web: bad ID in %s %q", opHeader, raw)
	}
	rev, err := strconv.ParseInt(f[2], 10, 32)
	if err != nil || rev < 1 {
		return op, fmt.Errorf("web: bad revision in %s %q", opHeader, raw)
	}
	op.Op = groceries.Op{ID: id, Revision: int(rev)}
	if len(f) == 4 {
		switch st := groceries.AddState(f[3]); st {
		case groceries.AddOpen, groceries.AddChecked, groceries.AddRemoved:
			op.State = st
		default:
			return op, fmt.Errorf("web: bad state in %s %q", opHeader, raw)
		}
	}
	return op, nil
}

// op returns the request's queued-write ID, if any. It answers requests
// with a bad one, and those made by someone other than the session's viewer
// (who switched household or account in another tab).
func (s *Server) op(w http.ResponseWriter, r *http.Request) (queuedOp, bool) {
	op, err := parseOp(r)
	if err != nil {
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return op, false
	}
	if v := r.Header.Get(viewerHeader); v != "" && v != viewerKey(identity(r)) {
		http.Error(w, http.StatusText(http.StatusConflict), http.StatusConflict)
		return op, false
	}
	return op, true
}

func opResult(w http.ResponseWriter, result string) { w.Header().Set(opResultHeader, result) }

func outcomeResult(o groceries.Outcome) string {
	if o.Repeat {
		return opRepeat
	}
	return opApplied
}

// offlinePage is what the service worker shows for a page it has no copy
// of. It is only useful as a stored copy.
func (s *Server) offlinePage(w http.ResponseWriter, r *http.Request) {
	p := s.page(r, i18n.T(r.Context(), "offline.page.title"), ui.NavNone)
	s.render(w, r, http.StatusOK, ui.OfflinePage(p))
}

// offlineIndexView lists what a device keeps for the viewer.
type offlineIndexView struct {
	Viewer string `json:"viewer"`
	// App changes with the release and its assets. It may change how pages
	// look, but not what they say, so copies from another App are renewed
	// a few at a time.
	App string `json:"app"`
	// Pages are the pages to keep; a page is loaded again when its version
	// changed.
	Pages []offlinePageRef `json:"pages"`
	// Photos are the image addresses to keep.
	Photos []string `json:"photos"`
	// Recipes is the whole library, for the search without a connection.
	Recipes []offlineRecipe `json:"recipes"`
}

type offlinePageRef struct {
	URL     string `json:"url"`
	Version string `json:"version"`
}

type offlineRecipe struct {
	Name  string   `json:"name"`
	URL   string   `json:"url"`
	Tags  []string `json:"tags,omitempty"`
	Meta  string   `json:"meta,omitempty"`
	Photo string   `json:"photo,omitempty"`
	Tint  string   `json:"tint"`
}

// offlineIndex answers what the device should keep. Versions of the list
// and library pages cover everything they show. A recipe's covers the
// recipe itself, not what others changed around it (renamed items, what is
// on the list); the worker loads old copies again after a while for those.
func (s *Server) offlineIndex(w http.ResponseWriter, r *http.Request) {
	if s.cfg.NoOffline {
		s.notFound(w, r)
		return
	}
	ctx := r.Context()
	sc, err := s.db.Scope(ctx)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	id := identity(r)
	// base changes with how this viewer sees any page.
	base, err := json.Marshal([]any{
		s.page(r, "", ui.NavNone), i18n.Locale(ctx).String(), id.Units, id.Timezone,
	})
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	app := digest(buildinfo.Version(), ui.Asset("css/app.css"), ui.Asset("js/app.js"), ui.Asset("js/offline.js"),
		ui.Asset("js/assistant.js"), ui.Asset("js/datastar.js"))
	v := offlineIndexView{Viewer: viewerKey(id), App: app, Photos: []string{}, Recipes: []offlineRecipe{}}
	add := func(url string, shows any) error {
		b, err := json.Marshal(shows)
		if err != nil {
			return err
		}
		v.Pages = append(v.Pages, offlinePageRef{URL: url, Version: digest(string(base), url, string(b))})
		return nil
	}

	lists, err := s.groceries.Lists(ctx, sc)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	for i, l := range lists {
		gv, err := s.groceriesView(ctx, sc, id, l.ID)
		if i == 0 {
			err = errors.Join(err, add("/groceries", gv))
		}
		if err := errors.Join(err, add(ui.ListTab{ID: l.ID.String()}.Href(), gv)); err != nil {
			s.serverError(w, r, err)
			return
		}
	}

	lib, err := s.libraryView(ctx, sc, id, recipes.Filter{}, 0)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	cards, err := s.recipes.Library(ctx, sc, id.UserID, recipes.Filter{Sort: recipes.SortName})
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if err := errors.Join(add(ui.OfflinePath, nil), add("/recipes", lib), add("/recipes/search", len(cards))); err != nil {
		s.serverError(w, r, err)
		return
	}
	for _, c := range cards {
		shows := []any{c.UpdatedAt.UTC().Format(time.RFC3339Nano), c.Favourite, c.TimesCooked, c.LastCookedAt, c.Tags}
		if err := errors.Join(add(ui.RecipeHref(c.Slug), shows), add(ui.CookHref(c.Slug), shows)); err != nil {
			s.serverError(w, r, err)
			return
		}
		rec := offlineRecipe{Name: c.Name, URL: ui.RecipeHref(c.Slug), Tags: c.Tags, Meta: cardMeta(ctx, c), Tint: ui.Tint(c.ID.String())}
		if c.Photo != "" {
			rec.Photo = ui.ImageURL(c.Photo, "thumb")
			v.Photos = append(v.Photos, rec.Photo)
		}
		v.Recipes = append(v.Recipes, rec)
	}
	body, err := json.Marshal(v)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	// Devices ask on every page they open; mostly nothing changed.
	w.Header().Set("ETag", `"`+digest(string(body))+`"`)
	w.Header().Set("Content-Type", "application/json")
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
}
