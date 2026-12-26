package web

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/raphi011/mise/internal/discover"
	"github.com/raphi011/mise/internal/i18n"
	"github.com/raphi011/mise/internal/ui"
)

// ---- Recipe sites (Settings › Recipe sites, admins) ----

// siteNotices are the status messages after a change to the list.
var siteNotices = map[string]i18n.Key{
	"saved":   "notice.saved",
	"added":   "notice.siteAdded",
	"removed": "notice.siteRemoved",
}

func (s *Server) recipeSitesPage(w http.ResponseWriter, r *http.Request) {
	s.renderRecipeSites(w, r, http.StatusOK, ui.Form{})
}

// renderRecipeSites renders the page with the add form as submitted.
func (s *Server) renderRecipeSites(w http.ResponseWriter, r *http.Request, status int, add ui.Form) {
	ctx := r.Context()
	sc, err := s.db.Scope(ctx)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	l, err := s.discover.List(ctx, sc)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	v := ui.RecipeSitesView{New: add, Groups: siteGroups(ctx, l.Sites), Removed: l.Removed}
	if key, ok := siteNotices[r.URL.Query().Get("done")]; ok && status == http.StatusOK {
		v.Notice = i18n.T(ctx, key)
	}
	p := s.page(r, i18n.T(ctx, "sites.title"), ui.NavSettings)
	p.BackHref, p.BackLabel, p.Settings = "/settings", i18n.T(ctx, "settings.back"), "household"
	s.render(w, r, status, ui.RecipeSites(p, v))
}

// siteGroups groups the household's own sites, then the built-in ones by
// language.
func siteGroups(ctx context.Context, sites []discover.SiteSetting) []ui.SiteGroup {
	var own ui.SiteGroup
	var groups []ui.SiteGroup
	index := map[string]int{}
	for _, st := range sites {
		row := ui.SiteToggle{Name: st.Site.Name(), On: st.Enabled}
		code := siteLanguage(st.Site)
		if st.Added {
			if code != "" {
				row.Lang, row.LangName = code, languageName(ctx, st.Site.Language())
			}
			own.Sites = append(own.Sites, row)
			continue
		}
		i, ok := index[code]
		if !ok {
			i = len(groups)
			index[code] = i
			groups = append(groups, ui.SiteGroup{Lang: code, Name: languageName(ctx, st.Site.Language())})
		}
		groups[i].Sites = append(groups[i].Sites, row)
	}
	if len(own.Sites) > 0 {
		own.Name = i18n.T(ctx, "sites.own")
		groups = append([]ui.SiteGroup{own}, groups...)
	}
	return groups
}

// saveRecipeSites turns the sites the page listed on or off.
func (s *Server) saveRecipeSites(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := r.ParseForm(); err != nil {
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	sc, err := s.db.Scope(ctx)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if err := s.discover.SaveEnabled(ctx, sc, r.PostForm["listed"], r.PostForm["sites"]); err != nil {
		s.serverError(w, r, err)
		return
	}
	seeOther(w, r, ui.RecipeSitesPath+"?done=saved")
}

func (s *Server) addRecipeSite(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sc, err := s.db.Scope(ctx)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	f := formOf(r, "site", "search_url")
	name, err := s.discover.Add(ctx, sc, f.Value("site"), f.Value("search_url"))
	if f, ok := withErrors(ctx, f, err); ok {
		s.log.InfoContext(ctx, "recipe site not added", slog.String("site", f.Value("site")), slog.Any("err", err))
		s.renderRecipeSites(w, r, http.StatusUnprocessableEntity, f)
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.log.InfoContext(ctx, "recipe site added", slog.String("site", name))
	seeOther(w, r, ui.RecipeSitesPath+"?done=added")
}

func (s *Server) removeRecipeSite(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sc, err := s.db.Scope(ctx)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	err = s.discover.Remove(ctx, sc, r.PostFormValue("site"))
	switch {
	case errors.Is(err, discover.ErrNotListed):
		s.notFound(w, r)
	case err != nil:
		s.serverError(w, r, err)
	default:
		seeOther(w, r, ui.RecipeSitesPath+"?done=removed")
	}
}
