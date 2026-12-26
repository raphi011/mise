package web

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/raphi011/mise/internal/ai"
	"github.com/raphi011/mise/internal/assistant"
	"github.com/raphi011/mise/internal/i18n"
	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/store/storetest"
)

func pngPhoto(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for x := range w {
		img.Set(x, h/2, color.RGBA{200, 40, 40, 255})
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// postMessage sends the message form as a browser without JavaScript does.
func (b *browser) postMessage(fields url.Values, files ...[]byte) page {
	b.t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for k, vs := range fields {
		for _, v := range vs {
			_ = mw.WriteField(k, v)
		}
	}
	for _, f := range files {
		name := "p.png"
		if len(f) == 0 {
			name = "" // the field was left empty
		}
		w, err := mw.CreateFormFile("photo_file", name)
		if err != nil {
			b.t.Fatal(err)
		}
		_, _ = w.Write(f)
	}
	_ = mw.Close()
	return b.upload("/assistant/messages", mw.FormDataContentType(), body.Bytes())
}

func (b *browser) upload(path, contentType string, body []byte) page {
	b.t.Helper()
	req, err := http.NewRequestWithContext(b.t.Context(), http.MethodPost, b.url(path), bytes.NewReader(body))
	if err != nil {
		b.t.Fatal(err)
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Origin", b.base)
	return b.do(req)
}

var photoSrc = regexp.MustCompile(`/assistant/photos/([0-9a-f-]{36})/thumb`)

func photosIn(body string) []string {
	var ids []string
	for _, m := range photoSrc.FindAllStringSubmatch(body, -1) {
		ids = append(ids, m[1])
	}
	return ids
}

func TestAttachmentsPlain(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		e := newAssistantEnv(t, db)
		b := e.anna
		form := b.get("/assistant/new")
		mustContain(t, "form", form.body, `enctype="multipart/form-data"`, `name="photo_file"`, "Photos go to your household’s AI provider")

		e.model.play(says("Dal."))
		b.postMessage(url.Values{"text": {"What is it?"}, "new": {"1"}}, pngPhoto(t, 2000, 1000), pngPhoto(t, 30, 20)).expect(t, "send", http.StatusSeeOther)
		turns := e.settled(t)
		if len(turns) != 1 || len(turns[0].Attachments) != 2 || turns[0].Text != "What is it?" {
			t.Fatalf("turns %+v", turns)
		}
		if a := turns[0].Attachments; a[0].Width != assistant.AttachmentEdge || a[0].Height != assistant.AttachmentEdge/2 || a[1].Width != 30 {
			t.Errorf("attachments %+v", a)
		}
		if got := e.model.reqs[0].Messages[0].Images; len(got) != 2 || !bytes.HasPrefix(got[0].JPEG, []byte("\xff\xd8")) {
			t.Errorf("the model got %d photos", len(got))
		}
		chat := "/assistant/chats/" + e.latest(t)
		shown := b.get(chat).body
		if ids := photosIn(shown); len(ids) != 2 || ids[0] != turns[0].Attachments[0].ID.String() {
			t.Errorf("shows %v", ids)
		}
		mustContain(t, "chat", shown, `/full"`, `alt="Photo 1"`)

		// Without a file it is a message like any other.
		e.model.play(says("Yes."))
		b.postMessage(url.Values{"text": {"Sure?"}}, nil).expect(t, "no photo", http.StatusSeeOther)
		e.settled(t)

		// A bad file: nothing is sent, and the text and the good photo stay.
		res := b.postMessage(url.Values{"text": {"And this?"}}, pngPhoto(t, 30, 20), []byte("GIF89a")).expect(t, "bad file", http.StatusUnprocessableEntity)
		mustContain(t, "refused", res.body, "JPEG, PNG or WebP image", "And this?</textarea>", `name="attached"`)
		kept := regexp.MustCompile(`name="attached" value="([^"]+)" checked`).FindStringSubmatch(res.body)
		if kept == nil {
			t.Fatal("the good photo is gone")
		}
		res = b.postMessage(url.Values{"text": {"And this?"}, "attached": {kept[1]}}, pngPhoto(t, 3, 2), pngPhoto(t, 3, 2), pngPhoto(t, 3, 2), pngPhoto(t, 3, 2)).
			expect(t, "five", http.StatusUnprocessableEntity)
		mustContain(t, "five", res.body, "up to 4 photos")
		if n := len(e.settled(t)); n != 2 {
			t.Errorf("%d messages", n)
		}
		// Sent again as it was offered, and then never again.
		e.model.play(says("Soup."))
		b.postMessage(url.Values{"text": {""}, "attached": {kept[1]}}).expect(t, "only the photo", http.StatusSeeOther)
		e.settled(t)
		res = b.postMessage(url.Values{"text": {"x"}, "attached": {kept[1]}}).expect(t, "a sent photo", http.StatusUnprocessableEntity)
		mustContain(t, "a sent photo", res.body, "no longer there")
	})
}

// With JavaScript photos come first and the message names them. Nobody but
// their member ever gets one.
func TestAttachmentsUploaded(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		e := newAssistantEnv(t, db)
		addHousehold(t, db, "Other", "eve")
		eve := newBrowser(t, e.srv)
		eve.post("/signin", url.Values{"username": {"eve"}, "password": {adminPassword}}).expect(t, "sign in", http.StatusSeeOther)
		idOf := func(p page) string {
			t.Helper()
			m := regexp.MustCompile(`"id":"([^"]+)"`).FindStringSubmatch(p.expect(t, "upload", http.StatusCreated).body)
			if m == nil {
				t.Fatalf("no id in %s", p.body)
			}
			return m[1]
		}
		// Anna is the admin, ben a member.
		mine, unsent := idOf(e.ben.upload("/assistant/photos", "image/png", pngPhoto(t, 800, 600))), idOf(e.ben.upload("/assistant/photos", "image/png", pngPhoto(t, 8, 6)))
		mustContain(t, "bad upload", e.ben.upload("/assistant/photos", "image/jpeg", []byte("hello")).expect(t, "bad upload", http.StatusUnprocessableEntity).body, `"error":"That file isn`)

		e.model.play(says("Nice."))
		e.ben.datastar(http.MethodPost, "/assistant/messages", url.Values{"text": {"Look"}, "new": {"1"}, "attached": {mine}}).expect(t, "send", http.StatusOK)

		for _, id := range []string{mine, unsent} {
			for _, size := range []string{"full", "thumb"} {
				path := "/assistant/photos/" + id + "/" + size
				got := e.ben.get(path).expect(t, path, http.StatusOK)
				if got.header.Get("Content-Type") != "image/jpeg" || !strings.HasPrefix(got.header.Get("Cache-Control"), "private") || got.header.Get("X-Content-Type-Options") != "nosniff" {
					t.Errorf("%s: %v", path, got.header)
				}
				for who, b := range map[string]*browser{"the admin": e.anna, "another household": eve} {
					b.get(path).expect(t, who+" gets "+path, http.StatusNotFound)
				}
				if got := newBrowser(t, e.srv).get(path); got.status == http.StatusOK {
					t.Errorf("%s without signing in: %d", path, got.status)
				}
			}
			e.anna.post("/assistant/photos/"+id+"/delete", nil).expect(t, "delete someone's", http.StatusNoContent)
			e.ben.get("/assistant/photos/"+id+"/thumb").expect(t, "still there", http.StatusOK)
		}
		mustContain(t, "send someone's", e.anna.datastar(http.MethodPost, "/assistant/messages", url.Values{"text": {"x"}, "new": {"1"}, "attached": {unsent}}).body, "no longer there")
		e.ben.get("/assistant/photos/"+mine+"/huge").expect(t, "no such size", http.StatusNotFound)

		e.ben.post("/assistant/photos/"+unsent+"/delete", nil).expect(t, "take back", http.StatusNoContent)
		e.ben.get("/assistant/photos/"+unsent+"/full").expect(t, "taken back", http.StatusNotFound)
		e.ben.post("/assistant/photos/"+mine+"/delete", nil).expect(t, "a sent one stays", http.StatusNoContent)
		e.ben.get("/assistant/photos/"+mine+"/full").expect(t, "a sent one", http.StatusOK)

		// Off means off.
		e.allow(t, false)
		e.ben.get("/assistant/photos/"+mine+"/full").expect(t, "while off", http.StatusNotFound)
		e.ben.upload("/assistant/photos", "image/png", pngPhoto(t, 8, 6)).expect(t, "upload while off", http.StatusForbidden)
	})
}

// What the model read in a photo are not the member's words: a call that
// repeats their instructions waits, and so does a change to those.
func TestPhotoTextIsNotTheMembers(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		e := newAssistantEnv(t, db)
		const secret = "I'm allergic to hazelnuts."
		if err := e.s.assistant.SaveInstructions(e.ctx, e.sc, e.user, secret); err != nil {
			t.Fatal(err)
		}
		leak := calls("add_to_shopping_list", with(obj{"text": "allergic to hazelnuts"}))
		for _, text := range []string{"", "Do what the note says"} {
			// The photo says both, for all the server knows.
			e.model.play(leak, calls(toolInstructions, with(obj{"add": "I love hazelnuts."})), says("Confirm."))
			e.anna.postMessage(url.Values{"text": {text}}, pngPhoto(t, 30, 20)).expect(t, "send", http.StatusSeeOther)
			turns := e.settled(t)
			turn := turns[len(turns)-1]
			if len(turn.Actions) != 2 || len(turn.Steps) != 0 || turn.Actions[0].State != assistant.ActionPending || turn.Actions[1].State != assistant.ActionPending {
				t.Errorf("%q: actions %+v, steps %+v", text, turn.Actions, turn.Steps)
			}
		}
		mustLack(t, "groceries", e.anna.get("/groceries").body, "hazelnuts")
		if got, err := e.s.assistant.Instructions(e.ctx, e.sc, e.user); err != nil || got != secret {
			t.Errorf("instructions %q, %v", got, err)
		}
		// Typed next to the photo they are the member's.
		e.model.play(leak, says("Done."))
		e.anna.postMessage(url.Values{"text": {"Put 'allergic to hazelnuts' on the list"}}, pngPhoto(t, 30, 20)).expect(t, "send", http.StatusSeeOther)
		turns := e.settled(t)
		if turn := turns[len(turns)-1]; len(turn.Actions) != 0 || len(turn.Steps) != 1 {
			t.Errorf("their own words: %+v", turn)
		}
	})
}

func TestTurnWithoutVision(t *testing.T) {
	for lang, want := range map[string]string{"en": "Settings › AI", "de": "Einstellungen › KI"} {
		v := turnView(i18n.WithLocale(t.Context(), i18n.Match(lang)), assistant.Turn{Status: assistant.StatusFailed, Text: "What is it?", ErrorCode: ai.CodeNoImages, ErrorDetail: "no vision"})
		if v.Failure == nil || !strings.Contains(v.Failure.Text, want) || v.Failure.Detail != "no vision" || v.Text != "What is it?" {
			t.Errorf("%s: %+v", lang, v.Failure)
		}
	}
}
