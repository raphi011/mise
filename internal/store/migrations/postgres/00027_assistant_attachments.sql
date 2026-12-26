-- Must stay structurally identical to migrations/sqlite/00027_assistant_attachments.sql;
-- TestSchemaParity compares the two.

-- +goose Up
CREATE UNIQUE INDEX assistant_turns_owner ON assistant_turns (household_id, user_id, id);
CREATE TABLE assistant_attachments (
    id           uuid PRIMARY KEY,
    household_id uuid NOT NULL REFERENCES households (id) ON DELETE RESTRICT,
    user_id      uuid NOT NULL,
    turn_id      uuid,
    position     integer NOT NULL,
    width        integer NOT NULL,
    height       integer NOT NULL,
    photo        bytea NOT NULL,
    thumb        bytea NOT NULL,
    created_at   timestamptz NOT NULL,
    FOREIGN KEY (household_id, user_id) REFERENCES memberships (household_id, user_id) ON DELETE RESTRICT,
    FOREIGN KEY (household_id, user_id, turn_id) REFERENCES assistant_turns (household_id, user_id, id) ON DELETE CASCADE
);
CREATE INDEX assistant_attachments_turn ON assistant_attachments (household_id, user_id, turn_id, position);

-- +goose Down
DROP TABLE assistant_attachments;
DROP INDEX assistant_turns_owner;
