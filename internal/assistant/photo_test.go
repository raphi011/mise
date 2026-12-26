package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/raphi011/mise/internal/photos"
	"github.com/raphi011/mise/internal/recipes"
	"github.com/raphi011/mise/internal/store"
)

func findsPhotos(_ context.Context, _ string, _ json.RawMessage) (ToolOutput, error) {
	photo := func(id string) photos.Photo {
		return photos.Photo{ID: id, Credit: recipes.PhotoCredit{Source: "Pixabay", Title: "Photo " + id}, Full: "https://pixabay.com/" + id}
	}
	return ToolOutput{Content: "found", Ref: &Ref{Kind: RefRecipe, ID: "r1", Label: "Dal"}, Photos: []photos.Photo{photo("p1"), photo("p2")}}, nil
}

func TestChoosePhoto(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		started := make(chan struct{})
		e := newEnv(t, db, uses(call("look", `{}`), call("look", `{}`)), says("Choose."), says("Fine."), uses(call("look", `{}`)), blocks(started, "x"))
		e.onCall = findsPhotos
		turn := e.ask(t, "a photo")
		if len(turn.Steps) != 2 || len(turn.Steps[1].Photos) != 2 {
			t.Fatalf("steps %+v", turn.Steps)
		}
		if out := outcomes(turn); !strings.Contains(out, "has not chosen") {
			t.Errorf("before: %s", out)
		}
		p, _, err := e.s.Photo(ctx, e.sc, e.hh.Admin, turn.ID, 1, "p2")
		if err != nil || p.Full != "https://pixabay.com/p2" {
			t.Fatalf("Photo: %+v, %v", p, err)
		}
		for _, bad := range []struct {
			step int
			id   string
		}{{-1, "p1"}, {2, "p1"}, {0, "p3"}, {0, ""}} {
			if _, _, err := e.s.Photo(ctx, e.sc, e.hh.Admin, turn.ID, bad.step, bad.id); !errors.Is(err, ErrNotFound) {
				t.Errorf("Photo %+v: %v", bad, err)
			}
			if _, err := e.s.ChoosePhoto(ctx, e.sc, e.hh.Admin, turn.ID, bad.step, bad.id, "h"); !errors.Is(err, ErrNotFound) {
				t.Errorf("ChoosePhoto %+v: %v", bad, err)
			}
		}
		// Another choice for the recipe takes the place of the first.
		for i, id := range []string{"p1", "p2"} {
			if turn, err = e.s.ChoosePhoto(ctx, e.sc, e.hh.Admin, turn.ID, i, id, "h"); err != nil {
				t.Fatal(err)
			}
		}
		if turn.Steps[0].Chosen != "" || turn.Steps[1].Chosen != "p2" {
			t.Errorf("chosen %q and %q", turn.Steps[0].Chosen, turn.Steps[1].Chosen)
		}
		e.ask(t, "thanks")
		reqs := e.model.requests()
		msgs := reqs[len(reqs)-1].Messages
		if last := msgs[len(msgs)-1].Text; !strings.Contains(last, `the member chose the photo "Photo p2"`) {
			t.Errorf("the model is not told: %s", last)
		}

		running := e.send(t, "more")
		<-started
		if _, err := e.s.ChoosePhoto(ctx, e.sc, e.hh.Admin, running.ID, 0, "p1", "h"); !errors.Is(err, ErrBusy) {
			t.Errorf("while it runs: %v", err)
		}
	})
}
