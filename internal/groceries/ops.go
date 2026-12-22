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
	_, err := q.Exec(ctx, `UPDATE applied_ops SET list_id = ?, entry_id = ? WHERE household_id = ? AND id = ?`,
		listID, entryID, sc.HouseholdID(), op.ID)
	return err
}

// AddOnce is Add for a write that may be sent again: a repeat adds nothing.
// A newer revision brings the entry the first one made to state. An amount
// that merged into an entry already on the list stays there: that entry is
// not the add's alone to check off or remove.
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
			write := s.uncheckTx
			switch state {
			case AddChecked:
				write = s.checkTx
			case AddRemoved:
				write = s.removeTx
			}
			// Someone else may have dealt with the entry since.
			if out.Entry, err = write(ctx, q, sc, *prev.EntryID); errors.Is(err, ErrNotFound) {
				return nil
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
