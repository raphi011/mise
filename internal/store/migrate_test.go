package store_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/store/storetest"
)

// TestRecipesMigrationKeepsListEntries checks that 00004, which rebuilds
// list_entries on SQLite to add recipe_id, keeps existing entries on the way
// up and down.
func TestRecipesMigrationKeepsListEntries(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		if err := db.MigrateDownTo(ctx, 3); err != nil {
			t.Fatalf("down to 3: %v", err)
		}
		h := storetest.NewHousehold(t, db, "mig")
		entry := store.NewID()
		now := store.Now()
		err := db.System().Tx(ctx, func(ctx context.Context, q store.Querier) error {
			item, list := store.NewID(), store.NewID()
			if _, err := q.Exec(ctx, `INSERT INTO items (id, household_id, name, name_key, created_at, updated_at)
				VALUES (?, ?, 'Milk', 'milk', ?, ?)`, item, h.ID, now, now); err != nil {
				return err
			}
			if _, err := q.Exec(ctx, `INSERT INTO shopping_lists (id, household_id, name, position, created_at, updated_at)
				VALUES (?, ?, 'Weekly shop', 0, ?, ?)`, list, h.ID, now, now); err != nil {
				return err
			}
			_, err := q.Exec(ctx, `INSERT INTO list_entries (id, household_id, list_id, item_id, amount_text, added_by, created_at, updated_at)
				VALUES (?, ?, ?, ?, '1 l', ?, ?, ?)`, entry, h.ID, list, item, h.Admin, now, now)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}

		if _, err := db.Migrate(ctx); err != nil {
			t.Fatalf("up: %v", err)
		}
		var amount string
		var recipe *string
		if err := db.System().Read().QueryRow(ctx, `SELECT amount_text, recipe_id FROM list_entries WHERE id = ?`, entry).
			Scan(&amount, &recipe); err != nil {
			t.Fatalf("entry after up: %v", err)
		}
		if amount != "1 l" || recipe != nil {
			t.Errorf("entry after up = %q, %v; want \"1 l\", nil", amount, recipe)
		}

		if err := db.MigrateDownTo(ctx, 3); err != nil {
			t.Fatalf("down again: %v", err)
		}
		if err := db.System().Read().QueryRow(ctx, `SELECT amount_text FROM list_entries WHERE id = ?`, entry).
			Scan(&amount); err != nil {
			t.Fatalf("entry after down: %v", err)
		}
		if _, err := db.Migrate(ctx); err != nil {
			t.Fatalf("up again: %v", err)
		}
	})
}

// TestConversationsMigrationKeepsTurns checks that 00024 moves each member's
// turns into one conversation of theirs, with everything in them, and that
// going down keeps them too.
func TestConversationsMigrationKeepsTurns(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		if err := db.MigrateDownTo(ctx, 23); err != nil {
			t.Fatalf("down to 23: %v", err)
		}
		h, other := storetest.NewHousehold(t, db, "mig"), storetest.NewHousehold(t, db, "other")
		const pending = `[{"id":"a1","tool":"delete_recipe","input":{"id":"r"},"state":"pending"}]`
		start := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
		type turn struct {
			id, household, user uuid.UUID
			text, actions       string
			at                  time.Time
		}
		long := strings.Repeat("ä", 700)
		turns := []turn{
			{store.NewID(), h.ID, h.Admin, "Second", pending, start.Add(time.Hour)},
			{store.NewID(), h.ID, h.Admin, "First", "[]", start},
			{store.NewID(), h.ID, h.Member, long, "[]", start},
			{store.NewID(), other.ID, other.Admin, "Elsewhere", "[]", start},
		}
		err := db.System().Tx(ctx, func(ctx context.Context, q store.Querier) error {
			for _, tn := range turns {
				if _, err := q.Exec(ctx, `INSERT INTO assistant_turns (id, household_id, user_id, text, refs, status, reply, steps, actions,
						error_code, input_tokens, output_tokens, created_at, updated_at, finished_at)
					VALUES (?, ?, ?, ?, '[{"kind":"recipe"}]', 'failed', 'Reply', '[]', ?, 'limit', 7, 8, ?, ?, ?)`,
					tn.id, tn.household, tn.user, tn.text, tn.actions, store.T(tn.at), store.T(tn.at), store.T(tn.at)); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		check := func(when string) {
			t.Helper()
			for _, tn := range turns {
				var text, refs, reply, actions, code string
				var in, out int
				if err := db.System().Read().QueryRow(ctx, `SELECT text, refs, reply, actions, error_code, input_tokens, output_tokens FROM assistant_turns
					WHERE id = ? AND household_id = ? AND user_id = ? AND created_at = ? AND finished_at = ?`,
					tn.id, tn.household, tn.user, store.T(tn.at), store.T(tn.at)).Scan(&text, &refs, &reply, &actions, &code, &in, &out); err != nil {
					t.Fatalf("%s: turn %s: %v", when, tn.text, err)
				}
				if text != tn.text || refs != `[{"kind":"recipe"}]` || reply != "Reply" || actions != tn.actions || code != "limit" || in != 7 || out != 8 {
					t.Errorf("%s: turn changed: %q %q %q %q %q %d %d", when, text, refs, reply, actions, code, in, out)
				}
			}
		}

		if _, err := db.Migrate(ctx); err != nil {
			t.Fatalf("up: %v", err)
		}
		check("up")
		type row struct {
			ID, UserID          uuid.UUID
			Opening             string
			CreatedAt, ActiveAt store.Time
		}
		var got []row
		if err := db.System().Read().Select(ctx, &got, `SELECT id, user_id, opening, created_at, active_at FROM assistant_conversations`); err != nil {
			t.Fatal(err)
		}
		if len(got) != 3 {
			t.Fatalf("%d conversations, want one per member who wrote: %+v", len(got), got)
		}
		want := map[uuid.UUID]row{
			h.Admin:     {turns[1].id, h.Admin, "First", store.T(start), store.T(start.Add(time.Hour))},
			h.Member:    {turns[2].id, h.Member, long[:1000], store.T(start), store.T(start)},
			other.Admin: {turns[3].id, other.Admin, "Elsewhere", store.T(start), store.T(start)},
		}
		for _, r := range got {
			w := want[r.UserID]
			if r.ID != w.ID || r.Opening != w.Opening || !r.CreatedAt.Equal(w.CreatedAt.Time) || !r.ActiveAt.Equal(w.ActiveAt.Time) {
				t.Errorf("conversation %+v, want %+v", r, w)
			}
		}
		var astray int
		if err := db.System().Read().QueryRow(ctx, `SELECT count(*) FROM assistant_turns t LEFT JOIN assistant_conversations c
			ON c.id = t.conversation_id AND c.household_id = t.household_id AND c.user_id = t.user_id WHERE c.id IS NULL`).Scan(&astray); err != nil || astray != 0 {
			t.Errorf("%d turns outside their member's conversation, %v", astray, err)
		}

		if err := db.MigrateDownTo(ctx, 23); err != nil {
			t.Fatalf("down again: %v", err)
		}
		check("down")
		if _, err := db.Migrate(ctx); err != nil {
			t.Fatalf("up again: %v", err)
		}
		check("up again")
		// The database itself keeps a turn out of someone else's
		// conversation.
		err = db.System().Tx(ctx, func(ctx context.Context, q store.Querier) error {
			_, err := q.Exec(ctx, `UPDATE assistant_turns SET conversation_id = ? WHERE id = ?`, turns[2].id, turns[0].id)
			return err
		})
		if err == nil {
			t.Error("a turn was moved into another member's conversation")
		}
	})
}

// Photos and keys from before the photo search stay as they are, up and
// down.
func TestPhotoSearchMigrationKeepsPhotos(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		if err := db.MigrateDownTo(ctx, 24); err != nil {
			t.Fatal(err)
		}
		h := storetest.NewHousehold(t, db, "home")
		id, now, photo := store.NewID(), store.Now(), strings.Repeat("a", 64)
		if err := db.System().Tx(ctx, func(ctx context.Context, q store.Querier) error {
			if _, err := q.Exec(ctx, `INSERT INTO recipes (id, household_id, name, name_key, slug, description, photo, servings, notes, created_by, updated_by, created_at, updated_at)
				VALUES (?, ?, 'Dal', 'dal', 'dal', '', ?, 2, '', ?, ?, ?, ?)`, id, h.ID, photo, h.Admin, h.Admin, now, now); err != nil {
				return err
			}
			_, err := q.Exec(ctx, `INSERT INTO ai_settings (household_id, enabled, provider, endpoint, model, api_key_enc, allow_fetch_page, allow_search_items,
				allow_create_item, allow_assistant, updated_by, created_at, updated_at) VALUES (?, ?, 'openai', 'e', 'm', 'sealed', ?, ?, ?, ?, ?, ?, ?)`,
				h.ID, true, true, true, false, true, h.Admin, now, now)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		check := func(when string) {
			t.Helper()
			var gotPhoto, key string
			if err := db.System().Read().QueryRow(ctx, `SELECT r.photo, s.api_key_enc FROM recipes r JOIN ai_settings s ON s.household_id = r.household_id WHERE r.id = ?`, id).
				Scan(&gotPhoto, &key); err != nil || gotPhoto != photo || key != "sealed" {
				t.Errorf("%s: photo %q, key %q, %v", when, gotPhoto, key, err)
			}
		}
		if _, err := db.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		check("up")
		var n int
		if err := db.System().Read().QueryRow(ctx, `SELECT (SELECT count(*) FROM recipes WHERE photo_credit IS NOT NULL) + (SELECT count(*) FROM ai_settings WHERE pixabay_key_enc IS NOT NULL)`).Scan(&n); err != nil || n != 0 {
			t.Errorf("%d credits and keys from nowhere, %v", n, err)
		}
		if err := db.MigrateDownTo(ctx, 24); err != nil {
			t.Fatal(err)
		}
		check("down")
		if _, err := db.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		check("up again")
	})
}

// TestInstructionsMigration checks that 00026 keeps the AI settings, both
// ways, and starts without custom prompts.
func TestInstructionsMigration(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		if err := db.MigrateDownTo(ctx, 25); err != nil {
			t.Fatal(err)
		}
		h, now := storetest.NewHousehold(t, db, "home"), store.Now()
		if err := db.System().Tx(ctx, func(ctx context.Context, q store.Querier) error {
			_, err := q.Exec(ctx, `INSERT INTO ai_settings (household_id, enabled, provider, endpoint, model, api_key_enc, pixabay_key_enc, allow_fetch_page, allow_search_items,
				allow_create_item, allow_assistant, updated_by, created_at, updated_at) VALUES (?, ?, 'openai', 'e', 'm', 'sealed', 'sealed too', ?, ?, ?, ?, ?, ?, ?)`,
				h.ID, true, true, true, false, true, h.Admin, now, now)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		check := func(when string) {
			t.Helper()
			var key, pixabay string
			if err := db.System().Read().QueryRow(ctx, `SELECT api_key_enc, pixabay_key_enc FROM ai_settings WHERE household_id = ?`, h.ID).Scan(&key, &pixabay); err != nil || key != "sealed" || pixabay != "sealed too" {
				t.Errorf("%s: keys %q and %q, %v", when, key, pixabay, err)
			}
		}
		up := func(when string) {
			t.Helper()
			if _, err := db.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			check(when)
			var n int
			if err := db.System().Read().QueryRow(ctx, `SELECT count(*) FROM ai_settings WHERE assistant_prompt IS NULL`).Scan(&n); err != nil || n != 1 {
				t.Errorf("%s: %d households without a prompt of their own, %v", when, n, err)
			}
		}
		up("up")
		if err := db.MigrateDownTo(ctx, 25); err != nil {
			t.Fatal(err)
		}
		check("down")
		up("up again")
	})
}

// TestAssistantMigrationsKeepChats checks that 00026 and 00027 leave the
// chats of a database at 25 as they are, both ways, and that both new
// tables work with them.
func TestAssistantMigrationsKeepChats(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		if err := db.MigrateDownTo(ctx, 25); err != nil {
			t.Fatal(err)
		}
		h, now := storetest.NewHousehold(t, db, "home"), store.Now()
		chat, turn := store.NewID(), store.NewID()
		exec := func(query string, args ...any) error {
			return db.System().Tx(ctx, func(ctx context.Context, q store.Querier) error {
				_, err := q.Exec(ctx, query, args...)
				return err
			})
		}
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		must(exec(`INSERT INTO assistant_conversations (id, household_id, user_id, opening, created_at, active_at) VALUES (?, ?, ?, 'Soup?', ?, ?)`, chat, h.ID, h.Admin, now, now))
		must(exec(`INSERT INTO assistant_turns (id, household_id, user_id, conversation_id, text, refs, status, reply, steps, actions, input_tokens, output_tokens, created_at, updated_at, finished_at)
			VALUES (?, ?, ?, ?, 'Soup?', '[{"kind":"recipe"}]', 'done', 'Leek soup.', '[]', '[]', 7, 8, ?, ?, ?)`, turn, h.ID, h.Admin, chat, now, now, now))
		check := func(when string) {
			t.Helper()
			var opening, text, refs, status, reply string
			var in, out int
			if err := db.System().Read().QueryRow(ctx, `SELECT c.opening, t.text, t.refs, t.status, t.reply, t.input_tokens, t.output_tokens
				FROM assistant_turns t JOIN assistant_conversations c ON c.id = t.conversation_id AND c.household_id = t.household_id AND c.user_id = t.user_id
				WHERE t.id = ? AND c.id = ? AND t.user_id = ? AND t.created_at = ? AND c.active_at = ?`, turn, chat, h.Admin, now, now).
				Scan(&opening, &text, &refs, &status, &reply, &in, &out); err != nil {
				t.Fatalf("%s: %v", when, err)
			}
			if opening != "Soup?" || text != "Soup?" || refs != `[{"kind":"recipe"}]` || status != "done" || reply != "Leek soup." || in != 7 || out != 8 {
				t.Errorf("%s: chat changed: %q %q %q %q %q %d %d", when, opening, text, refs, status, reply, in, out)
			}
		}
		count := func(table string, want int) {
			t.Helper()
			var n int
			if err := db.System().Read().QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&n); err != nil || n != want {
				t.Errorf("%d rows in %s, %v; want %d", n, table, err, want)
			}
		}
		up := func(when string) {
			t.Helper()
			if _, err := db.Migrate(ctx); err != nil {
				t.Fatalf("%s: %v", when, err)
			}
			check(when)
			count("assistant_instructions", 0)
			count("assistant_attachments", 0)
		}
		attach := func(user uuid.UUID) error {
			return exec(`INSERT INTO assistant_attachments (id, household_id, user_id, turn_id, position, width, height, photo, thumb, created_at) VALUES (?, ?, ?, ?, 0, 1, 1, ?, ?, ?)`,
				store.NewID(), h.ID, user, turn, []byte("photo"), []byte("thumb"), now)
		}
		up("up")
		must(exec(`INSERT INTO assistant_instructions (household_id, user_id, text, updated_at) VALUES (?, ?, 'No nuts.', ?)`, h.ID, h.Admin, now))
		must(attach(h.Admin))
		if attach(h.Member) == nil {
			t.Error("a photo of another member went into the chat")
		}
		must(db.MigrateDownTo(ctx, 25))
		check("down")
		up("up again")
		// The photos of an old chat go with it.
		must(attach(h.Admin))
		must(exec(`DELETE FROM assistant_conversations WHERE id = ?`, chat))
		count("assistant_attachments", 0)
	})
}
