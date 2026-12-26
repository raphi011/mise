package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/store/storetest"
	"github.com/raphi011/mise/internal/ui"
)

// TestHouseholdSettings: admins edit the household, and members see its
// language.
func TestHouseholdSettings(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		s, srv := startImportServer(t, db)
		withSites(t, s)
		anna, ben := household(t, srv)
		const path = "/settings/household"

		// Admins only.
		ben.get(path).expect(t, "member page", http.StatusForbidden)
		ben.post(path, url.Values{"household": {"Mine"}}).expect(t, "member save", http.StatusForbidden)
		if body := ben.get("/settings").body; strings.Contains(body, `href="/settings/household"`) {
			t.Error("member sees the household settings")
		}
		if body := anna.get("/settings").body; !strings.Contains(body, `href="/settings/household"`) {
			t.Errorf("settings overview:\n%.6000s", body)
		}
		body := anna.get(path).expect(t, "page", http.StatusOK).body
		for _, want := range []string{
			`name="household" type="text" value="Home"`, `value="Europe/Vienna"`, `<option value="en" selected>English</option>`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("page lacks %q", want)
			}
		}
		if t.Failed() {
			t.Fatalf("page:\n%.8000s", body)
		}

		// Invalid input keeps what was submitted and saves nothing.
		res := anna.post(path, url.Values{"household": {" "}, "timezone": {"Mars/Base"}, "week_start": {"mon"}, "language": {"en"}})
		res.expect(t, "invalid", http.StatusUnprocessableEntity)
		for _, want := range []string{"Use a time zone name like Europe/Vienna.", "Fill this in."} {
			if !strings.Contains(res.body, want) {
				t.Errorf("invalid save lacks %q:\n%.6000s", want, res.body)
			}
		}
		if body := anna.get(path).body; !strings.Contains(body, `name="household" type="text" value="Home"`) {
			t.Error("invalid save changed the household")
		}

		// A German household: members without a language of their own now
		// see German, and sites left at the default follow it.
		anna.post(path, url.Values{"household": {"Casa"}, "timezone": {"Europe/Berlin"}, "week_start": {"sun"}, "language": {"de"}}).
			expect(t, "save", http.StatusSeeOther, path+"?done=saved")
		body = anna.get(path + "?done=saved").body
		for _, want := range []string{"Gespeichert", `name="household" type="text" value="Casa"`, `value="Europe/Berlin"`, `<option value="sun" selected>`,
			`<option value="de" selected>Deutsch</option>`} {
			if !strings.Contains(body, want) {
				t.Errorf("saved page lacks %q", want)
			}
		}
		if body := ben.get("/recipes").body; !strings.Contains(body, `lang="de"`) {
			t.Error("member does not see the household language")
		}

		body = anna.get(ui.RecipeSitesPath).body
		if !strings.Contains(body, `name="sites" value="ichkoche.at" checked>`) || !strings.Contains(body, `name="sites" value="kochbar.test">`) {
			t.Errorf("sites do not follow the language:\n%.6000s", body)
		}
	})
}
