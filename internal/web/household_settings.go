package web

import (
	"context"
	"errors"
	"net/http"

	"github.com/raphi011/mise/internal/auth"
	"github.com/raphi011/mise/internal/i18n"
	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/ui"
)

// ---- Household (Settings › Household, admins) ----

const householdSettingsPath = "/settings/household"

func (s *Server) householdSettingsPage(w http.ResponseWriter, r *http.Request) {
	s.renderHouseholdSettings(w, r, http.StatusOK, ui.Form{})
}

// renderHouseholdSettings renders the page with form, or with the stored
// settings when form is empty.
func (s *Server) renderHouseholdSettings(w http.ResponseWriter, r *http.Request, status int, form ui.Form) {
	ctx := r.Context()
	sc, err := s.db.Scope(ctx)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	v, err := s.householdSettingsView(ctx, sc, form)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if status == http.StatusOK {
		v.Notice = noticeFor(r)
	}
	p := s.page(r, i18n.T(ctx, "household.settings.title"), ui.NavSettings)
	p.BackHref, p.BackLabel, p.Settings = "/settings", i18n.T(ctx, "settings.back"), "household"
	s.render(w, r, status, ui.HouseholdSettings(p, v))
}

func (s *Server) householdSettingsView(ctx context.Context, sc store.Scoped, form ui.Form) (ui.HouseholdSettingsView, error) {
	if form.Values == nil {
		h, err := s.auth.Household(ctx, sc)
		if err != nil {
			return ui.HouseholdSettingsView{}, err
		}
		form = ui.Form{Values: map[string]string{
			"household": h.Name, "timezone": h.Timezone, "week_start": h.WeekStart, "language": h.Language,
		}}
	}
	v := ui.HouseholdSettingsView{Form: form}
	for _, tag := range i18n.Supported {
		v.Languages = append(v.Languages, ui.Option{Value: tag.String(), Label: i18n.T(i18n.WithLocale(ctx, tag), "language.self")})
	}
	return v, nil
}

func (s *Server) saveHouseholdSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sc, err := s.db.Scope(ctx)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	f := formOf(r, "household", "timezone", "week_start", "language")
	err = s.auth.UpdateHousehold(ctx, sc, identity(r).UserID, auth.HouseholdSettings{
		Name: f.Value("household"), Timezone: f.Value("timezone"), WeekStart: f.Value("week_start"), Language: f.Value("language"),
	})
	if f, ok := withErrors(ctx, f, err); ok {
		s.renderHouseholdSettings(w, r, http.StatusUnprocessableEntity, f)
		return
	}
	if errors.Is(err, auth.ErrForbidden) {
		s.adminError(w, r, err)
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	seeOther(w, r, householdSettingsPath+"?done=saved")
}
