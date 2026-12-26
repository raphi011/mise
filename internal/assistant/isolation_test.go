package assistant

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/store/storetest"
)

// Nobody but the member who wrote it sees, continues, stops, deletes or
// decides anything in a conversation: neither
// another member, nor another household, nor the same id elsewhere.
func TestIsolation(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		started := make(chan struct{})
		e := newEnv(t, db, uses(call("drop", `{"id":"a"}`)), says("Confirm."), uses(call("look", `{}`)), says("Choose."), blocks(started, "x"))
		other := storetest.NewHousehold(t, db, "other")
		turn := e.ask(t, "go")
		e.onCall = findsPhotos
		found := e.sendTo(t, turn.Conversation, false, "a photo")
		found = e.wait(t, found.ID)
		for _, c := range []struct {
			name string
			sc   store.Scoped
			user uuid.UUID
		}{
			{"member", e.sc, e.hh.Member},
			{"household", db.ScopeFor(other.ID), other.Admin},
			{"user in another household", db.ScopeFor(other.ID), e.hh.Admin},
		} {
			t.Run(c.name, func(t *testing.T) {
				for _, p := range []Page{{Limit: 10}, {Since: turn.ID, Limit: 10}, {Before: store.NewID(), Limit: 10}} {
					if turns, older, err := e.s.Turns(ctx, c.sc, c.user, turn.Conversation, p); err != nil || older || len(turns) != 0 {
						t.Errorf("Turns %+v: %+v, %v", p, turns, err)
					}
				}
				if list, _, err := e.s.Conversations(ctx, c.sc, c.user, 10); err != nil || len(list) != 0 {
					t.Errorf("Conversations: %+v, %v", list, err)
				}
				if _, err := e.s.Latest(ctx, c.sc, c.user); !errors.Is(err, ErrNoConversation) {
					t.Errorf("Latest: %v", err)
				}
				if _, err := e.s.Conversation(ctx, c.sc, c.user, turn.Conversation); !errors.Is(err, ErrNoConversation) {
					t.Errorf("Conversation: %v", err)
				}
				for _, fresh := range []bool{false, true} {
					in := SendInput{ID: store.NewID(), Conversation: turn.Conversation, New: fresh, Text: "mine"}
					if _, err := e.s.Send(ctx, c.sc, c.user, in); err == nil || c.name != "user in another household" && !errors.Is(err, ErrNoConversation) {
						t.Errorf("Send to a foreign conversation (new %v): %v", fresh, err)
					}
				}
				if _, err := e.s.Confirm(ctx, c.sc, c.user, turn.ID, ids(turn)); !errors.Is(err, ErrNotFound) {
					t.Errorf("Confirm: %v", err)
				}
				if _, err := e.s.Dismiss(ctx, c.sc, c.user, turn.ID, ids(turn)); !errors.Is(err, ErrNotFound) {
					t.Errorf("Dismiss: %v", err)
				}
				if c.name != "user in another household" { // no membership, so no row
					if got, err := e.s.Send(ctx, c.sc, c.user, SendInput{ID: turn.ID, Text: "mine"}); !errors.Is(err, ErrNotFound) {
						t.Errorf("Send with a foreign id: %+v, %v", got, err)
					}
				}
				if err := e.s.Delete(ctx, c.sc, c.user, turn.Conversation); !errors.Is(err, ErrNoConversation) {
					t.Errorf("Delete: %v", err)
				}
				if ok, err := e.s.swapActions(ctx, c.sc, c.user, turn, "[]"); err != nil || ok {
					t.Errorf("swapActions: %v, %v", ok, err)
				}
				if p, _, err := e.s.Photo(ctx, c.sc, c.user, found.ID, 0, "p1"); !errors.Is(err, ErrNotFound) {
					t.Errorf("Photo: %+v, %v", p, err)
				}
				if _, err := e.s.ChoosePhoto(ctx, c.sc, c.user, found.ID, 0, "p1", "h"); !errors.Is(err, ErrNotFound) {
					t.Errorf("ChoosePhoto: %v", err)
				}
				if got, err := e.s.saveOutcomes(ctx, c.sc, c.user, Turn{ID: turn.ID}, []Action{{ID: turn.Actions[0].ID, State: ActionDone}}); err != nil || len(got.Actions) != 0 {
					t.Errorf("saveOutcomes: %+v, %v", got, err)
				}
				if err := e.s.save(ctx, c.sc, c.user, Turn{ID: turn.ID, Status: StatusDone}); err != nil {
					t.Error(err)
				}
			})
		}
		got, err := e.s.turn(ctx, e.sc, e.hh.Admin, turn.ID)
		if err != nil || got.Reply != "Confirm." || !got.Pending() {
			t.Errorf("turn changed: %+v, %v", got, err)
		}
		e.send(t, "more")
		<-started
		if _, ok := e.s.Running(e.hh.Member, e.hh.ID); ok {
			t.Error("another member sees the run")
		}
		if err := e.s.Stop(ctx, e.sc, e.hh.Member, turn.Conversation); err != nil {
			t.Error(err)
		}
		if _, ok := e.s.Running(e.hh.Admin, e.hh.ID); !ok {
			t.Error("another member stopped the run")
		}
	})
}
