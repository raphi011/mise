package groceries

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/text/language"

	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/store/storetest"
)

func op(revision int) Op { return Op{ID: store.NewID(), Revision: revision} }

// addOnce sends an add the way a device does.
func (e env) addOnce(t *testing.T, o Op, list uuid.UUID, text string, state AddState) Outcome {
	t.Helper()
	a, name := ParseEntry(text, language.English)
	out, err := e.s.AddOnce(t.Context(), e.sc, o, AddInput{ListID: list, Name: name, Amount: a, AddedBy: e.hh.Admin, Lang: language.English}, state)
	if err != nil {
		t.Fatalf("add %q: %v", text, err)
	}
	return out
}

// open lists what is still to get, as one string.
func (e env) open(t *testing.T, list uuid.UUID) string {
	t.Helper()
	var out []string
	for _, g := range e.view(t, list).Groups {
		out = append(out, names(g.Entries)...)
	}
	return strings.Join(out, ", ")
}

func (e env) cart(t *testing.T, list uuid.UUID) string {
	t.Helper()
	return strings.Join(names(e.view(t, list).Cart), ", ")
}

func TestAddOnce(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		e := newEnv(t, db, "home")
		l, err := e.s.Start(ctx, e.sc, testDefaults)
		if err != nil {
			t.Fatal(err)
		}

		// Without an ID a retry after a lost answer adds the amount twice.
		e.addOnce(t, Op{}, l.ID, "2 limes", AddOpen)
		e.addOnce(t, Op{}, l.ID, "2 limes", AddOpen)
		if got := e.open(t, l.ID); got != "Limes 4" {
			t.Fatalf("adds without an ID: %q", got)
		}
		if _, err := e.s.RemoveItem(ctx, e.sc, l.ID, e.view(t, l.ID).Groups[0].Entries[0].ItemID); err != nil {
			t.Fatal(err)
		}

		// With one it counts once, also when the repeats come at once.
		o := op(1)
		parallel(t, 8, func() error {
			a, name := ParseEntry("2 lemons", language.English)
			_, err := e.s.AddOnce(ctx, e.sc, o, AddInput{ListID: l.ID, Name: name, Amount: a, AddedBy: e.hh.Admin, Lang: language.English}, AddOpen)
			return err
		})
		if out := e.addOnce(t, o, l.ID, "2 lemons", AddOpen); !out.Repeat || out.ListID != l.ID {
			t.Errorf("repeat: %+v", out)
		}
		if got := e.open(t, l.ID); got != "Lemons 2" {
			t.Errorf("after repeats: %q", got)
		}

		// A failed add leaves no record, so a corrected one goes through.
		bad := op(1)
		if _, err := e.s.AddOnce(ctx, e.sc, bad, AddInput{ListID: l.ID, AddedBy: e.hh.Admin}, AddOpen); !isField(err, "text") {
			t.Errorf("empty add: %v", err)
		}
		if out := e.addOnce(t, bad, l.ID, "eggs", AddOpen); out.Repeat {
			t.Error("corrected add taken for a repeat")
		}
	})
}

func TestAddOnceStates(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		e := newEnv(t, db, "home")
		l, err := e.s.Start(ctx, e.sc, testDefaults)
		if err != nil {
			t.Fatal(err)
		}
		want := func(what, open, cart string) {
			t.Helper()
			if o, c := e.open(t, l.ID), e.cart(t, l.ID); o != open || c != cart {
				t.Errorf("%s: open %q, cart %q; want %q and %q", what, o, c, open, cart)
			}
		}
		e.add(t, l.ID, "3 lemons")

		// Bought before it was sent: in the cart, and the others' lemons
		// are still to get.
		e.addOnce(t, op(1), l.ID, "2 lemons", AddChecked)
		want("checked add", "Lemons 3", "Lemons 2")

		// Checked off while the first send's answer was lost.
		o := op(1)
		e.addOnce(t, o, l.ID, "milk", AddOpen)
		o.Revision = 2
		e.addOnce(t, o, l.ID, "milk", AddChecked)
		want("newer revision", "Lemons 3", "Lemons 2, Milk ")
		// The first send arriving late changes nothing back.
		o.Revision = 1
		if out := e.addOnce(t, o, l.ID, "milk", AddOpen); !out.Repeat {
			t.Error("older revision applied")
		}
		want("older revision", "Lemons 3", "Lemons 2, Milk ")
		o.Revision = 3
		e.addOnce(t, o, l.ID, "milk", AddRemoved)
		want("removed", "Lemons 3", "Lemons 2")

		// Removed before the first send arrives: it never appears.
		late := op(2)
		e.addOnce(t, late, l.ID, "salt", AddRemoved)
		late.Revision = 1
		e.addOnce(t, late, l.ID, "salt", AddOpen)
		want("late add", "Lemons 3", "Lemons 2")

		// Merged into an entry that is not the add's alone: it stays.
		m := op(1)
		e.addOnce(t, m, l.ID, "1 lemons", AddOpen)
		m.Revision = 2
		e.addOnce(t, m, l.ID, "1 lemons", AddRemoved)
		want("merged add", "Lemons 4", "Lemons 2")
	})
}

// Others may add to the entry an add made, before that is taken back or
// bought. Their share stays on the list.
func TestAddOnceShared(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		e := newEnv(t, db, "home")
		l, err := e.s.Start(t.Context(), e.sc, testDefaults)
		if err != nil {
			t.Fatal(err)
		}
		tests := []struct {
			name, mine, theirs string
			state              AddState
			open, cart         string
		}{
			{"removed", "1 milk", "2 milk", AddRemoved, "Milk 2", ""},
			{"checked", "1 milk", "2 milk", AddChecked, "Milk 2", "Milk 1"},
			{"removed, no amounts", "milk", "milk", AddRemoved, "Milk ", ""},
			{"checked, no amounts", "milk", "milk", AddChecked, "", "Milk "},
			{"removed, theirs without amount", "1 milk", "milk", AddRemoved, "Milk 1", ""},
			{"removed, alone", "1 milk", "", AddRemoved, "", ""},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				o := op(1)
				e.addOnce(t, o, l.ID, tt.mine, AddOpen)
				e.clk.Add(time.Second)
				if tt.theirs != "" {
					e.add(t, l.ID, tt.theirs)
				}
				e.clk.Add(time.Second)
				o.Revision = 2
				e.addOnce(t, o, l.ID, tt.mine, tt.state)
				if tt.state == AddRemoved {
					// Taken out once, whatever else arrives.
					o.Revision = 3
					e.addOnce(t, o, l.ID, tt.mine, tt.state)
				}
				if open, cart := e.open(t, l.ID), e.cart(t, l.ID); open != tt.open || cart != tt.cart {
					t.Errorf("open %q, cart %q; want %q and %q", open, cart, tt.open, tt.cart)
				}
				for _, g := range e.view(t, l.ID).Groups {
					for _, en := range g.Entries {
						if _, err := e.s.Remove(t.Context(), e.sc, en.ID); err != nil {
							t.Fatal(err)
						}
					}
				}
				if _, err := e.s.ClearCart(t.Context(), e.sc, l.ID); err != nil {
					t.Fatal(err)
				}
			})
		}
	})
}

func TestEntryOnce(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		e := newEnv(t, db, "home")
		l, err := e.s.Start(ctx, e.sc, testDefaults)
		if err != nil {
			t.Fatal(err)
		}
		milk := e.add(t, l.ID, "milk").Entry

		check := op(1)
		if out, err := e.s.CheckOnce(ctx, e.sc, check, milk.ID); err != nil || out.Repeat || out.Entry.ID != milk.ID {
			t.Fatalf("check: %+v, %v", out, err)
		}
		// Someone puts it back; the repeat does not check it off again.
		if _, err := e.s.Uncheck(ctx, e.sc, milk.ID); err != nil {
			t.Fatal(err)
		}
		if out, err := e.s.CheckOnce(ctx, e.sc, check, milk.ID); err != nil || !out.Repeat || out.ListID != l.ID {
			t.Errorf("repeated check: %+v, %v", out, err)
		}
		if got := e.open(t, l.ID); got != "Milk " {
			t.Errorf("open after repeated check: %q", got)
		}

		remove := op(1)
		if _, err := e.s.RemoveOnce(ctx, e.sc, remove, milk.ID); err != nil {
			t.Fatal(err)
		}
		if out, err := e.s.RemoveOnce(ctx, e.sc, remove, milk.ID); err != nil || !out.Repeat {
			t.Errorf("repeated remove: %+v, %v", out, err)
		}
		if _, err := e.s.CheckOnce(ctx, e.sc, op(1), milk.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("check of a removed entry: %v", err)
		}
	})
}
