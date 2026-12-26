-- Must stay structurally identical to migrations/sqlite/00023_assistant.sql;
-- TestSchemaParity compares the two.

-- +goose Up
CREATE TABLE assistant_turns (
    id            uuid PRIMARY KEY,
    household_id  uuid NOT NULL REFERENCES households (id) ON DELETE RESTRICT,
    user_id       uuid NOT NULL,
    text          text NOT NULL,
    refs          text NOT NULL, -- JSON array, read only by Go
    status        text NOT NULL CHECK (status IN ('running', 'done', 'failed', 'canceled')),
    reply         text NOT NULL,
    steps         text NOT NULL, -- JSON array, read only by Go
    actions       text NOT NULL, -- JSON array; compared as a whole when claimed
    error_code    text,
    error_detail  text,
    input_tokens  integer NOT NULL,
    output_tokens integer NOT NULL,
    created_at    timestamptz NOT NULL,
    updated_at    timestamptz NOT NULL,
    finished_at   timestamptz,
    UNIQUE (household_id, id),
    FOREIGN KEY (household_id, user_id) REFERENCES memberships (household_id, user_id) ON DELETE RESTRICT
);

CREATE INDEX assistant_turns_user ON assistant_turns (household_id, user_id, created_at);
CREATE INDEX assistant_turns_created ON assistant_turns (created_at);

ALTER TABLE ai_settings ADD COLUMN allow_assistant boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE ai_settings DROP COLUMN allow_assistant;
DROP TABLE assistant_turns;
