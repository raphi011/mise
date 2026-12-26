package assistant

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/store/storetest"
)

// Nobody but the member who wrote it sees or decides a turn: neither
// another member, nor another household, nor the same id elsewhere.
func TestIsolation(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		started := make(chan struct{})
		e := newEnv(t, db, uses(call("drop", `{"id":"a"}`)), says("Confirm."), blocks(started, "x"))
		other := storetest.NewHousehold(t, db, "other")
		turn := e.ask(t, "go")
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
				if turns, err := e.s.Turns(ctx, c.sc, c.user); err != nil || len(turns) != 0 {
					t.Errorf("Turns: %+v, %v", turns, err)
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
				if err := e.s.Clear(ctx, c.sc, c.user); err != nil {
					t.Errorf("Clear: %v", err)
				}
				if ok, err := e.s.swapActions(ctx, c.sc, c.user, turn, "[]"); err != nil || ok {
					t.Errorf("swapActions: %v, %v", ok, err)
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
		if err := e.s.Stop(ctx, e.sc, e.hh.Member); err != nil {
			t.Error(err)
		}
		if _, ok := e.s.Running(e.hh.Admin, e.hh.ID); !ok {
			t.Error("another member stopped the run")
		}
	})
}
