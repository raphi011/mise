package groceries

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/raphi011/mise/internal/store"
)

// OpRetention is how long the server remembers the writes devices sent, and
// so how long a device may stay offline and still send one again safely.
const OpRetention = 90 * 24 * time.Hour

// Op identifies a write a device made up and may send more than once. The
// zero Op is a write without an ID, which is applied every time.
type Op struct {
	ID uuid.UUID
	// Revision grows when the device changes a queued write it may have
	// sent already (an add checked off before it was confirmed). Only a
	// newer revision than the one applied has an effect.
	Revision int
}

// IsZero reports whether the write has no ID.
func (o Op) IsZero() bool { return o.ID == uuid.Nil }

// Outcome is what is left to show of a write that may be a repeat.
type Outcome struct {
	// Entry is the entry written; zero for a repeat.
	Entry Entry
	// ListID is the list the write was for.
	ListID uuid.UUID
	// Repeat is set when the write had been applied before and nothing
	// changed now.
	Repeat bool
}

// AddState is what a queued add should have come to.
type AddState string

// Add states.
const (
	// AddOpen puts the item on the list.
	AddOpen AddState = "open"
	// AddChecked puts it in the cart: it was bought before the add got
	// through.
	AddChecked AddState = "checked"
	// AddRemoved takes it off again, or makes sure it never appears.
	AddRemoved AddState = "removed"
)

// appliedOp is the record of a write.
type appliedOp struct {
	Revision int
	ListID   *uuid.UUID
	EntryID  *uuid.UUID
}

// claimOp records op in the write's transaction. It returns the earlier
// record when there is one, and whether op is news: new, or a newer revision
// than the one applied. A concurrent repeat waits for the first to commit.
func (s *Service) claimOp(ctx context.Context, q store.Querier, sc store.Scoped, op Op) (prev *appliedOp, news bool, err error) {
	now, hh := s.clock(), sc.HouseholdID()
	res, err := q.Exec(ctx, `INSERT INTO applied_ops (household_id, id, revision, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?) ON CONFLICT (household_id, id) DO NOTHING`, hh, op.ID, op.Revision, now, now)
	if err != nil {
		return nil, false, err
	}
	if inserted, err := affected(res); err != nil || inserted {
		return nil, true, err
	}
	res, err = q.Exec(ctx, `UPDATE applied_ops SET revision = ?, updated_at = ?
		WHERE household_id = ? AND id = ? AND revision < ?`, op.Revision, now, hh, op.ID, op.Revision)
	if err != nil {
		return nil, false, err
	}
	if news, err = affected(res); err != nil {
		return nil, false, err
	}
	prev = new(appliedOp)
	err = q.Get(ctx, prev, `SELECT revision, list_id, entry_id FROM applied_ops WHERE household_id = ? AND id = ?`, hh, op.ID)
	return prev, news, err
}

func (s *Service) noteOp(ctx context.Context, q store.Querier, sc store.Scoped, op Op, listID uuid.UUID, entryID *uuid.UUID) error {
	hh := sc.HouseholdID()
	_, err := q.Exec(ctx, `UPDATE applied_ops SET list_id = ?, entry_id = ?,
			entry_at = (SELECT updated_at FROM list_entries WHERE household_id = ? AND id = ?)
		WHERE household_id = ? AND id = ?`, listID, entryID, hh, entryID, hh, op.ID)
	return err
}

// AddOnce is Add for a write that may be sent again: a repeat adds nothing.
// A newer revision brings the entry the first one made to state. An amount
// that merged into an entry already on the list stays there: that entry is
// not the add's alone to check off or remove. For the same reason amounts
// others added to the add's own entry since stay on the list.
func (s *Service) AddOnce(ctx context.Context, sc store.Scoped, op Op, in AddInput, state AddState) (Outcome, error) {
	if op.IsZero() {
		added, err := s.Add(ctx, sc, in)
		return Outcome{Entry: added.Entry, ListID: in.ListID}, err
	}
	in.Checked = state == AddChecked
	out := Outcome{ListID: in.ListID}
	err := sc.Tx(ctx, func(ctx context.Context, q store.Querier) error {
		prev, news, err := s.claimOp(ctx, q, sc, op)
		if err != nil {
			return err
		}
		switch {
		case !news:
			out.Repeat = true
			return nil
		case prev != nil:
			if prev.EntryID == nil {
				return nil
			}
			out.Entry, err = s.reviseAdd(ctx, q, sc, op, in, state, *prev.EntryID)
			if errors.Is(err, ErrNotFound) {
				return nil // someone else dealt with the entry since
			}
			return err
		case state == AddRemoved:
			return s.noteOp(ctx, q, sc, op, in.ListID, nil)
		}
		added, err := s.AddTx(ctx, q, sc, in)
		if err != nil {
			return err
		}
		out.Entry = added.Entry
		var made *uuid.UUID
		if !added.Merged {
			made = &added.Entry.ID
		}
		return s.noteOp(ctx, q, sc, op, in.ListID, made)
	})
	if err != nil {
		return Outcome{}, err
	}
	if !out.Repeat {
		s.publish(sc, listChanged(out.ListID))
	}
	return out, nil
}

// reviseAdd brings the entry an earlier revision of an add made to state.
func (s *Service) reviseAdd(ctx context.Context, q store.Querier, sc store.Scoped, op Op, in AddInput, state AddState, entry uuid.UUID) (Entry, error) {
	// Adds that merge hold this lock too, so none comes in between.
	if err := lockList(ctx, q, sc, in.ListID); err != nil {
		return Entry{}, err
	}
	hh := sc.HouseholdID()
	var alone int
	if err := q.Get(ctx, &alone, `SELECT count(*) FROM applied_ops o
		JOIN list_entries e ON e.household_id = o.household_id AND e.id = o.entry_id AND e.updated_at = o.entry_at
		WHERE o.household_id = ? AND o.id = ?`, hh, op.ID); err != nil {
		return Entry{}, err
	}
	if alone == 0 && state != AddOpen {
		e, taken, err := s.takeBack(ctx, q, sc, entry, in)
		switch {
		case err != nil:
			return Entry{}, err
		case state == AddRemoved:
			// What cannot be told from the others' share stays.
			return e, s.noteOp(ctx, q, sc, op, in.ListID, nil)
		case taken:
			// Bought, but not what the others added: an entry of its own.
			added, err := s.AddTx(ctx, q, sc, in)
			if err != nil {
				return Entry{}, err
			}
			return added.Entry, s.noteOp(ctx, q, sc, op, in.ListID, &added.Entry.ID)
		}
	}
	write := s.uncheckTx
	switch state {
	case AddChecked:
		write = s.checkTx
	case AddRemoved:
		write = s.removeTx
	}
	e, err := write(ctx, q, sc, entry)
	if err != nil || alone == 0 {
		return e, err
	}
	return e, s.noteOp(ctx, q, sc, op, in.ListID, &entry)
}

// takeBack takes an add's amount out of an open entry others changed since.
// It reports false, and changes nothing, unless more than that is left.
func (s *Service) takeBack(ctx context.Context, q store.Querier, sc store.Scoped, entry uuid.UUID, in AddInput) (Entry, bool, error) {
	e, err := getEntry(ctx, q.Reader, sc, entry)
	if err != nil {
		return Entry{}, false, err
	}
	a, b := e.Amount, in.Amount
	if e.Checked() || !a.Structured() || !b.Structured() || a.Unit != b.Unit || *a.Quantity-*b.Quantity < 1e-9 {
		return e, false, nil
	}
	left := *a.Quantity - *b.Quantity
	e.Amount = Amount{Quantity: &left, Unit: a.Unit, Text: FormatAmount(left, a.Unit, in.Lang)}
	_, err = q.Exec(ctx, `UPDATE list_entries SET quantity = ?, amount_text = ?, updated_at = ? WHERE household_id = ? AND id = ?`,
		left, e.Amount.Text, s.clock(), sc.HouseholdID(), entry)
	return e, true, err
}

// CheckOnce is Check for a write that may be sent again. A repeat leaves
// the entry as it is, which someone may have put back since.
func (s *Service) CheckOnce(ctx context.Context, sc store.Scoped, op Op, id uuid.UUID) (Outcome, error) {
	return s.entryOnce(ctx, sc, op, id, s.checkTx)
}

// UncheckOnce is Uncheck for a write that may be sent again.
func (s *Service) UncheckOnce(ctx context.Context, sc store.Scoped, op Op, id uuid.UUID) (Outcome, error) {
	return s.entryOnce(ctx, sc, op, id, s.uncheckTx)
}

// RemoveOnce is Remove for a write that may be sent again.
func (s *Service) RemoveOnce(ctx context.Context, sc store.Scoped, op Op, id uuid.UUID) (Outcome, error) {
	return s.entryOnce(ctx, sc, op, id, s.removeTx)
}

func (s *Service) entryOnce(ctx context.Context, sc store.Scoped, op Op, id uuid.UUID, write entryTx) (Outcome, error) {
	if op.IsZero() {
		e, err := s.entryWrite(ctx, sc, id, write)
		return Outcome{Entry: e, ListID: e.ListID}, err
	}
	var out Outcome
	err := sc.Tx(ctx, func(ctx context.Context, q store.Querier) error {
		prev, news, err := s.claimOp(ctx, q, sc, op)
		if err != nil {
			return err
		}
		if !news || prev != nil {
			out.Repeat = true
			if prev.ListID != nil {
				out.ListID = *prev.ListID
			}
			return nil
		}
		if out.Entry, err = write(ctx, q, sc, id); err != nil {
			return err
		}
		out.ListID = out.Entry.ListID
		return s.noteOp(ctx, q, sc, op, out.ListID, nil)
	})
	if err != nil {
		return Outcome{}, err
	}
	if !out.Repeat {
		s.publish(sc, listChanged(out.ListID))
	}
	return out, nil
}
