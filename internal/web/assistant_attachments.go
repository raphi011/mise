package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/google/uuid"

	"github.com/raphi011/mise/internal/assistant"
	"github.com/raphi011/mise/internal/i18n"
	"github.com/raphi011/mise/internal/images"
	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/ui"
)

// Photos in messages to the assistant. With JavaScript each is uploaded
// when it is picked, and the message names it; without, the message form
// carries the files. Only the member who uploaded one ever gets it.

// messageFieldBytes is room for the fields of the message form.
const messageFieldBytes = 1 << 20

// attach stores an uploaded photo for a message. photoErrorKey words errors
// about the photo itself.
func (s *Server) attach(ctx context.Context, sc store.Scoped, r io.Reader) (assistant.Attachment, error) {
	sizes, err := s.images.Shrink(ctx, r, assistant.AttachmentEdge, assistant.AttachmentThumbEdge)
	if err != nil {
		return assistant.Attachment{}, err
	}
	return s.assistant.Attach(ctx, sc, ctxIdentity(ctx).UserID, assistant.NewAttachment{
		Photo: sizes[0].Data, Thumb: sizes[1].Data, Width: sizes[0].Width, Height: sizes[0].Height})
}

// assistantAttach takes one photo as the request's body and answers with
// its id, or with what is wrong with it, as JSON.
func (s *Server) assistantAttach(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	type answer struct {
		ID    string `json:"id,omitempty"`
		Error string `json:"error,omitempty"`
	}
	reply := func(status int, a answer) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(a)
	}
	if !s.assistantOn(ctx) {
		reply(http.StatusForbidden, answer{Error: i18n.T(ctx, "assistant.error.off")})
		return
	}
	sc, err := s.db.Scope(ctx)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	a, err := s.attach(ctx, sc, http.MaxBytesReader(w, r.Body, images.MaxUploadBytes+1))
	if key, ok := attachErrorKey(err); ok {
		reply(http.StatusUnprocessableEntity, answer{Error: i18n.T(ctx, key)})
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	reply(http.StatusCreated, answer{ID: a.ID.String()})
}

func attachErrorKey(err error) (key i18n.Key, ok bool) {
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		return "recipes.photo.tooLarge", true
	}
	return photoErrorKey(err)
}

// assistantDetach deletes a photo that was picked and not sent.
func (s *Server) assistantDetach(w http.ResponseWriter, r *http.Request) {
	id, sc, ok := s.groceriesTarget(w, r)
	if !ok {
		return
	}
	// One that is gone or sent already is fine too: the form has let go of it.
	if err := s.assistant.Detach(r.Context(), sc, identity(r).UserID, id); err != nil && !errors.Is(err, assistant.ErrNotFound) {
		s.serverError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// assistantAttachment serves a photo to the member who sent it.
func (s *Server) assistantAttachment(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, err := uuid.Parse(r.PathValue("id"))
	size := r.PathValue("size")
	if err != nil || size != ui.PhotoFull && size != ui.PhotoThumb || !s.assistantOn(ctx) {
		http.NotFound(w, r)
		return
	}
	sc, err := s.db.Scope(ctx)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	data, err := s.assistant.AttachmentData(ctx, sc, identity(r).UserID, id, size == ui.PhotoThumb)
	if errors.Is(err, assistant.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "image/jpeg")
	// Kept by the browser, and asked for every time: whoever uses it next
	// may be someone else.
	h.Set("Cache-Control", "private, no-cache")
	h.Set("ETag", `"`+id.String()+"-"+size+`"`)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
}

// readMessage reads the message form. When it carries files, those are
// stored and named in the form's values like photos uploaded before. bad
// says what was wrong with one; ok is whether all is well with them.
func (s *Server) readMessage(w http.ResponseWriter, r *http.Request, sc store.Scoped) (bad i18n.Key, ok bool, err error) {
	r.Body = http.MaxBytesReader(w, r.Body, assistant.MaxAttachments*images.MaxUploadBytes+messageFieldBytes)
	mr, err := r.MultipartReader()
	if errors.Is(err, http.ErrNotMultipart) {
		return bad, true, r.ParseForm()
	}
	if err != nil {
		return bad, false, err
	}
	vals := url.Values{}
	r.PostForm = vals
	ok = true
	refuse := func(key i18n.Key) {
		if ok {
			bad, ok = key, false
		}
	}
	for {
		part, err := mr.NextPart()
		var tooBig *http.MaxBytesError
		switch {
		case errors.Is(err, io.EOF):
			return bad, ok, nil
		case errors.As(err, &tooBig):
			refuse("recipes.photo.tooLarge")
			return bad, ok, nil
		case err != nil:
			return bad, ok, err
		}
		if part.FormName() != "photo_file" {
			b, err := io.ReadAll(io.LimitReader(part, messageFieldBytes+1))
			if err != nil {
				return bad, ok, err
			}
			if len(b) > messageFieldBytes {
				return bad, ok, errBadForm
			}
			vals.Add(part.FormName(), string(b))
			continue
		}
		if part.FileName() == "" {
			continue // none was picked
		}
		if len(vals["attached"]) >= assistant.MaxAttachments {
			refuse("assistant.photo.tooMany")
			continue
		}
		a, err := s.attach(r.Context(), sc, part)
		if key, known := attachErrorKey(err); known {
			refuse(key)
			continue
		}
		if err != nil {
			return bad, ok, err
		}
		vals.Add("attached", a.ID.String())
	}
}

func photoIDs(r *http.Request) []uuid.UUID {
	var out []uuid.UUID
	for _, raw := range r.PostForm["attached"] {
		// One that is no id is one that is not there.
		id, _ := uuid.Parse(raw)
		out = append(out, id)
	}
	return out
}

func photoViews(in []assistant.Attachment) []ui.SentPhoto {
	out := make([]ui.SentPhoto, len(in))
	for i, a := range in {
		out[i] = ui.SentPhoto{ID: a.ID.String(), Width: a.Width, Height: a.Height}
	}
	return out
}
