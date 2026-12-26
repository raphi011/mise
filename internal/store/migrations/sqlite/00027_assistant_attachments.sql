-- assistant_attachments holds the photos members send to the chat
-- assistant, as JPEG without metadata: the size the model gets and a
-- thumbnail. They live here and not among the recipe photos, so they are as
-- private as the chat and go with it (ON DELETE CASCADE). A photo is stored
-- when it is picked and has no turn_id until its message is sent; the sweep
-- deletes those that never are. The key covers user_id, so a photo is never
-- in someone else's chat.

-- +goose Up
CREATE UNIQUE INDEX assistant_turns_owner ON assistant_turns (household_id, user_id, id);
CREATE TABLE assistant_attachments (
    id           TEXT PRIMARY KEY,
    household_id TEXT NOT NULL REFERENCES households (id) ON DELETE RESTRICT,
    user_id      TEXT NOT NULL,
    turn_id      TEXT,
    position     INTEGER NOT NULL,
    width        INTEGER NOT NULL,
    height       INTEGER NOT NULL,
    photo        BLOB NOT NULL,
    thumb        BLOB NOT NULL,
    created_at   TEXT NOT NULL,
    FOREIGN KEY (household_id, user_id) REFERENCES memberships (household_id, user_id) ON DELETE RESTRICT,
    FOREIGN KEY (household_id, user_id, turn_id) REFERENCES assistant_turns (household_id, user_id, id) ON DELETE CASCADE
) STRICT;
CREATE INDEX assistant_attachments_turn ON assistant_attachments (household_id, user_id, turn_id, position);

-- +goose Down
DROP TABLE assistant_attachments;
DROP INDEX assistant_turns_owner;
