-- assistant_turns holds the chat assistant's conversations: one row per
-- message with its answer. A user has one conversation per household; a new
-- chat deletes the rows, and the sweep deletes old ones. id comes from the
-- client, so a message sent twice is answered once.
-- allow_assistant turns the assistant on, next to ai_settings.enabled.

-- +goose Up
CREATE TABLE assistant_turns (
    id            TEXT PRIMARY KEY,
    household_id  TEXT NOT NULL REFERENCES households (id) ON DELETE RESTRICT,
    user_id       TEXT NOT NULL,
    text          TEXT NOT NULL,
    refs          TEXT NOT NULL, -- JSON array, read only by Go
    status        TEXT NOT NULL CHECK (status IN ('running', 'done', 'failed', 'canceled')),
    reply         TEXT NOT NULL,
    steps         TEXT NOT NULL, -- JSON array, read only by Go
    actions       TEXT NOT NULL, -- JSON array; compared as a whole when claimed
    error_code    TEXT,
    error_detail  TEXT,
    input_tokens  INTEGER NOT NULL,
    output_tokens INTEGER NOT NULL,
    created_at    TEXT NOT NULL,
    updated_at    TEXT NOT NULL,
    finished_at   TEXT,
    UNIQUE (household_id, id),
    FOREIGN KEY (household_id, user_id) REFERENCES memberships (household_id, user_id) ON DELETE RESTRICT
) STRICT;

CREATE INDEX assistant_turns_user ON assistant_turns (household_id, user_id, created_at);
CREATE INDEX assistant_turns_created ON assistant_turns (created_at);

ALTER TABLE ai_settings ADD COLUMN allow_assistant INTEGER NOT NULL DEFAULT 0 CHECK (allow_assistant IN (0, 1));

-- +goose Down
ALTER TABLE ai_settings DROP COLUMN allow_assistant;
DROP TABLE assistant_turns;
