package recipes

import (
	"errors"
	"strings"
	"testing"

	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/store/storetest"
)

// A credit stays with its photo and goes with it.
func TestPhotoCredit(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		e := newEnv(t, db, "home")
		r := e.create(t, Input{Name: "Dal", Servings: 2})
		photo, other := strings.Repeat("a", 64), strings.Repeat("b", 64)
		credit := PhotoCredit{Source: "Wikimedia Commons", Title: "Dal\x00", Author: "Cook", AuthorURL: "javascript:alert(1)", PageURL: "https://commons.wikimedia.org/x", License: "CC BY 4.0"}
		set := func(photo string, c *PhotoCredit) {
			t.Helper()
			if err := e.s.SetPhoto(ctx, e.sc, r.ID, e.hh.Admin, photo, c, nil); err != nil {
				t.Fatal(err)
			}
		}
		update := func(in Input) {
			t.Helper()
			in.Name, in.Servings = "Dal", 2
			if err := e.s.Update(ctx, e.sc, r.ID, e.hh.Admin, in); err != nil {
				t.Fatal(err)
			}
		}
		want := func(when string, has bool) {
			t.Helper()
			got, err := e.s.Get(ctx, e.sc, r.ID, e.hh.Admin)
			if err != nil || (got.PhotoCredit != nil) != has {
				t.Errorf("%s: credit %+v, %v; want one: %v", when, got.PhotoCredit, err, has)
			}
		}
		set(photo, &credit)
		got, err := e.s.Get(ctx, e.sc, r.ID, e.hh.Admin)
		clean := credit
		clean.Title, clean.AuthorURL = "Dal", ""
		if err != nil || got.PhotoCredit == nil || *got.PhotoCredit != clean {
			t.Fatalf("credit %+v, %v", got.PhotoCredit, err)
		}
		if _, err := e.s.CreateShare(ctx, e.sc, e.hh.Admin, r.ID); err != nil {
			t.Fatal(err)
		}
		if pub, err := e.s.Public(ctx, e.sc, r.ID); err != nil || pub.PhotoCredit == nil || pub.PhotoCredit.Author != "Cook" {
			t.Errorf("public: %+v, %v", pub.PhotoCredit, err)
		}

		update(Input{KeepPhoto: true})
		want("kept", true)
		update(Input{Photo: photo}) // as the editor sends it
		want("the same photo", true)
		update(Input{Photo: other})
		want("replaced in the editor", false)
		set(photo, &credit)
		update(Input{})
		want("removed in the editor", false)
		set(photo, &credit)
		set(other, nil)
		want("replaced", false)
		set(photo, &credit)
		set("", &credit)
		want("removed", false)
	})
}

// SetPhoto replaces only the photo it is told to, also where there is none.
func TestSetPhotoExpected(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		e := newEnv(t, db, "home")
		r := e.create(t, Input{Name: "Dal", Servings: 2})
		none, a, b := "", strings.Repeat("a", 64), strings.Repeat("b", 64)
		for i, c := range []struct {
			was, photo string
			err        error
			now        string
		}{{a, b, ErrPhotoChanged, none}, {none, a, nil, a}, {none, b, ErrPhotoChanged, a}, {b, b, ErrPhotoChanged, a}, {a, b, nil, b}, {b, none, nil, none}} {
			if err := e.s.SetPhoto(ctx, e.sc, r.ID, e.hh.Admin, c.photo, nil, &c.was); !errors.Is(err, c.err) {
				t.Errorf("%d: %v, want %v", i, err, c.err)
			}
			if got, err := e.s.Get(ctx, e.sc, r.ID, e.hh.Admin); err != nil || got.Photo != c.now {
				t.Errorf("%d: photo %q, %v; want %q", i, got.Photo, err, c.now)
			}
		}
		if err := e.s.SetPhoto(ctx, e.sc, store.NewID(), e.hh.Admin, a, nil, &none); !errors.Is(err, ErrNotFound) {
			t.Errorf("unknown recipe: %v", err)
		}
	})
}
