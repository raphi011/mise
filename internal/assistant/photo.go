package assistant

import (
	"context"
	"slices"

	"github.com/google/uuid"

	"github.com/raphi011/mise/internal/photos"
	"github.com/raphi011/mise/internal/store"
)

// Photo returns a photo that a step of the member's turn found, with the
// turn; the step's Ref is the recipe it was found for. It fails with
// ErrNotFound for any other, so a member can only take what a search of
// their own showed them.
func (s *Service) Photo(ctx context.Context, sc store.Scoped, user, turn uuid.UUID, step int, id string) (photos.Photo, Turn, error) {
	t, _, err := s.get(ctx, sc, user, turn)
	if err != nil {
		return photos.Photo{}, Turn{}, err
	}
	i, ok := t.photo(step, id)
	if !ok {
		return photos.Photo{}, Turn{}, ErrNotFound
	}
	return t.Steps[step].Photos[i], t, nil
}

func (t Turn) photo(step int, id string) (int, bool) {
	if step < 0 || step >= len(t.Steps) || t.Steps[step].Ref == nil {
		return 0, false
	}
	i := slices.IndexFunc(t.Steps[step].Photos, func(p photos.Photo) bool { return p.ID == id })
	return i, i >= 0
}

// ChoosePhoto records that the member took a photo that Photo returned, in
// place of any other the turn found for the same recipe, and returns the
// turn. photo is the photo the recipe has from it. ErrBusy means the turn is still running.
func (s *Service) ChoosePhoto(ctx context.Context, sc store.Scoped, user, turn uuid.UUID, step int, id, photo string) (Turn, error) {
	if r, ok := s.Running(user, sc.HouseholdID()); ok && r.ID == turn {
		return Turn{}, ErrBusy
	}
	for range swapTries {
		t, row, err := s.getRow(ctx, sc, user, turn)
		if err != nil {
			return Turn{}, err
		}
		if _, ok := t.photo(step, id); !ok {
			return Turn{}, ErrNotFound
		}
		for i := range t.Steps {
			if st := &t.Steps[i]; st.Ref != nil && *st.Ref == *t.Steps[step].Ref {
				st.Chosen, st.ChosenPhoto = "", ""
			}
		}
		t.Steps[step].Chosen, t.Steps[step].ChosenPhoto = id, photo
		steps, err := encode(t.Steps)
		if err != nil {
			return Turn{}, err
		}
		var n int64
		err = sc.Tx(ctx, func(ctx context.Context, q store.Querier) error {
			res, err := q.Exec(ctx, `UPDATE assistant_turns SET steps = ?, updated_at = ?
				WHERE household_id = ? AND user_id = ? AND id = ? AND steps = ?`,
				steps, s.now(), sc.HouseholdID(), user, turn, row.Steps)
			if err != nil {
				return err
			}
			n, err = res.RowsAffected()
			return err
		})
		if err != nil {
			return Turn{}, err
		}
		if n > 0 {
			s.changed(user)
			return s.current(ctx, sc, user, t)
		}
	}
	return Turn{}, errContended
}
