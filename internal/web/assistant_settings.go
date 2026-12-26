package web

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/raphi011/mise/internal/ai"
	"github.com/raphi011/mise/internal/assistant"
	"github.com/raphi011/mise/internal/i18n"
	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/ui"
)

// ---- How the assistant works in this household (Settings › AI, admins) ----

func (s *Server) assistantPromptPage(w http.ResponseWriter, r *http.Request) {
	if !s.assistantOn(r.Context()) {
		// Settings › AI leads here only while it is on.
		seeOther(w, r, "/settings/ai")
		return
	}
	s.renderAssistantPrompt(w, r, http.StatusOK, ui.Form{})
}

// renderAssistantPrompt renders the page with form, or with the stored
// text when form is empty.
func (s *Server) renderAssistantPrompt(w http.ResponseWriter, r *http.Request, status int, form ui.Form) {
	ctx := r.Context()
	sc, err := s.db.Scope(ctx)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	text, custom, err := s.assistant.Prompt(ctx, sc)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	if form.Values == nil {
		form = ui.Form{Values: map[string]string{"prompt": text}}
	}
	v := ui.AssistantPromptView{Form: form, Custom: custom, Fixed: assistant.FixedPrompt}
	if status == http.StatusOK {
		switch r.URL.Query().Get("done") {
		case "saved":
			v.Notice = i18n.T(ctx, "notice.saved")
		case "reset":
			v.Notice = i18n.T(ctx, "ai.prompt.resetDone")
		}
	}
	p := s.page(r, i18n.T(ctx, "ai.prompt.title"), ui.NavSettings)
	p.BackHref, p.BackLabel, p.Settings = "/settings/ai", i18n.T(ctx, "ai.settings.title"), "library"
	s.render(w, r, status, ui.AssistantPrompt(p, v))
}

func (s *Server) saveAssistantPrompt(w http.ResponseWriter, r *http.Request) {
	s.storeAssistantPrompt(w, r, formOf(r, "prompt"), "saved")
}

func (s *Server) resetAssistantPrompt(w http.ResponseWriter, r *http.Request) {
	s.storeAssistantPrompt(w, r, ui.Form{Values: map[string]string{"prompt": ""}}, "reset")
}

func (s *Server) storeAssistantPrompt(w http.ResponseWriter, r *http.Request, f ui.Form, done string) {
	ctx := r.Context()
	sc, err := s.db.Scope(ctx)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	err = s.assistant.SavePrompt(ctx, sc, identity(r).UserID, f.Value("prompt"))
	if f, ok := withErrors(ctx, f, err); ok {
		s.renderAssistantPrompt(w, r, http.StatusUnprocessableEntity, f)
		return
	}
	if errors.Is(err, ai.ErrDisabled) {
		seeOther(w, r, "/settings/ai")
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	seeOther(w, r, ui.AssistantPromptPath+"?done="+done)
}

// searchesSites reports whether the household has a recipe site turned on.
func (s *Server) searchesSites(ctx context.Context) bool {
	sc, err := s.db.Scope(ctx)
	if err != nil {
		return false
	}
	sites, err := s.discover.List(ctx, sc)
	if err != nil {
		s.log.ErrorContext(ctx, "recipe sites", slog.Any("err", err))
	}
	return len(sites.Enabled()) > 0
}

// ---- What the member wants it to keep in mind ----

func (s *Server) instructionsPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sc, err := s.db.Scope(ctx)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	text, err := s.assistant.Instructions(ctx, sc, identity(r).UserID)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	var msg string
	if r.URL.Query().Get("done") == "saved" {
		msg = i18n.T(ctx, "notice.saved")
	}
	s.renderInstructions(w, r, http.StatusOK, ui.Form{Values: map[string]string{"instructions": text}}, msg)
}

func (s *Server) renderInstructions(w http.ResponseWriter, r *http.Request, status int, form ui.Form, msg string) {
	ctx := r.Context()
	p := s.page(r, i18n.T(ctx, "instructions.title"), ui.NavSettings)
	p.BackHref, p.BackLabel, p.Settings = "/settings/account", i18n.T(ctx, "account.title"), "account"
	s.render(w, r, status, ui.AssistantInstructions(p, form, msg))
}

func (s *Server) saveInstructions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sc, err := s.db.Scope(ctx)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	f := formOf(r, "instructions")
	err = s.assistant.SaveInstructions(ctx, sc, identity(r).UserID, f.Value("instructions"))
	if f, ok := withErrors(ctx, f, err); ok {
		s.renderInstructions(w, r, http.StatusUnprocessableEntity, f, "")
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	seeOther(w, r, ui.InstructionsPath+"?done=saved")
}

// deleteInstructions also works while the assistant is off, when the form
// is hidden.
func (s *Server) deleteInstructions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sc, err := s.db.Scope(ctx)
	if err == nil {
		err = s.assistant.SaveInstructions(ctx, sc, identity(r).UserID, "")
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	seeOther(w, r, "/settings/account")
}

// hasInstructions reports whether instructions of the signed-in member are
// stored.
func (s *Server) hasInstructions(ctx context.Context, sc store.Scoped) (bool, error) {
	text, err := s.assistant.Instructions(ctx, sc, ctxIdentity(ctx).UserID)
	return text != "", err
}
