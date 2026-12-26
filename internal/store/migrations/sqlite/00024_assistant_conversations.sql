-- A member can have several conversations with the assistant and keeps each
-- until they delete it. opening is the start of the first message, from
-- which titles are made; active_at is when the last message was sent.
-- The turns so far become one conversation per member, which takes the id
-- of its first turn.
-- assistant_turns gets a NOT NULL column with a foreign key, which SQLite
-- can only do by rebuilding the table (see README.md). It has no
-- referencing tables. The key covers user_id too, so a turn is never in
-- someone else's conversation.

-- +goose NO TRANSACTION
-- +goose Up
PRAGMA foreign_keys = OFF;
BEGIN;
CREATE TABLE assistant_conversations (
    id           TEXT PRIMARY KEY,
    household_id TEXT NOT NULL REFERENCES households (id) ON DELETE RESTRICT,
    user_id      TEXT NOT NULL,
    opening      TEXT NOT NULL,
    created_at   TEXT NOT NULL,
    active_at    TEXT NOT NULL,
    UNIQUE (household_id, user_id, id),
    FOREIGN KEY (household_id, user_id) REFERENCES memberships (household_id, user_id) ON DELETE RESTRICT
) STRICT;
CREATE INDEX assistant_conversations_active ON assistant_conversations (household_id, user_id, active_at, id);

INSERT INTO assistant_conversations (id, household_id, user_id, opening, created_at, active_at)
    SELECT id, household_id, user_id, substr(text, 1, 500), created_at, last_at
    FROM (SELECT id, household_id, user_id, text, created_at,
            row_number() OVER (PARTITION BY household_id, user_id ORDER BY created_at, id) AS n,
            max(created_at) OVER (PARTITION BY household_id, user_id) AS last_at
        FROM assistant_turns) AS t
    WHERE n = 1;

CREATE TABLE assistant_turns_new (
    id              TEXT PRIMARY KEY,
    household_id    TEXT NOT NULL REFERENCES households (id) ON DELETE RESTRICT,
    user_id         TEXT NOT NULL,
    text            TEXT NOT NULL,
    refs            TEXT NOT NULL, -- JSON array, read only by Go
    status          TEXT NOT NULL CHECK (status IN ('running', 'done', 'failed', 'canceled')),
    reply           TEXT NOT NULL,
    steps           TEXT NOT NULL, -- JSON array, read only by Go
    actions         TEXT NOT NULL, -- JSON array; compared as a whole when claimed
    error_code      TEXT,
    error_detail    TEXT,
    input_tokens    INTEGER NOT NULL,
    output_tokens   INTEGER NOT NULL,
    created_at      TEXT NOT NULL,
    updated_at      TEXT NOT NULL,
    finished_at     TEXT,
    conversation_id TEXT NOT NULL,
    UNIQUE (household_id, id),
    FOREIGN KEY (household_id, user_id) REFERENCES memberships (household_id, user_id) ON DELETE RESTRICT,
    FOREIGN KEY (household_id, user_id, conversation_id)
        REFERENCES assistant_conversations (household_id, user_id, id) ON DELETE CASCADE
) STRICT;
INSERT INTO assistant_turns_new (id, household_id, user_id, text, refs, status, reply, steps, actions, error_code, error_detail,
        input_tokens, output_tokens, created_at, updated_at, finished_at, conversation_id)
    SELECT t.id, t.household_id, t.user_id, t.text, t.refs, t.status, t.reply, t.steps, t.actions, t.error_code, t.error_detail,
        t.input_tokens, t.output_tokens, t.created_at, t.updated_at, t.finished_at, c.id
    FROM assistant_turns t
    LEFT JOIN assistant_conversations c ON c.household_id = t.household_id AND c.user_id = t.user_id;
DROP TABLE assistant_turns;
ALTER TABLE assistant_turns_new RENAME TO assistant_turns;
CREATE INDEX assistant_turns_conversation ON assistant_turns (household_id, user_id, conversation_id, created_at, id);
CREATE TEMP TABLE _fk_check (n INTEGER NOT NULL CHECK (n = 0));
INSERT INTO _fk_check SELECT count(*) FROM pragma_foreign_key_check;
DROP TABLE _fk_check;
COMMIT;
PRAGMA foreign_keys = ON;

-- +goose Down
PRAGMA foreign_keys = OFF;
BEGIN;
CREATE TABLE assistant_turns_old (
    id            TEXT PRIMARY KEY,
    household_id  TEXT NOT NULL REFERENCES households (id) ON DELETE RESTRICT,
    user_id       TEXT NOT NULL,
    text          TEXT NOT NULL,
    refs          TEXT NOT NULL,
    status        TEXT NOT NULL CHECK (status IN ('running', 'done', 'failed', 'canceled')),
    reply         TEXT NOT NULL,
    steps         TEXT NOT NULL,
    actions       TEXT NOT NULL,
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
INSERT INTO assistant_turns_old (id, household_id, user_id, text, refs, status, reply, steps, actions, error_code, error_detail,
        input_tokens, output_tokens, created_at, updated_at, finished_at)
    SELECT id, household_id, user_id, text, refs, status, reply, steps, actions, error_code, error_detail,
        input_tokens, output_tokens, created_at, updated_at, finished_at
    FROM assistant_turns;
DROP TABLE assistant_turns;
ALTER TABLE assistant_turns_old RENAME TO assistant_turns;
CREATE INDEX assistant_turns_user ON assistant_turns (household_id, user_id, created_at);
CREATE INDEX assistant_turns_created ON assistant_turns (created_at);
DROP TABLE assistant_conversations;
CREATE TEMP TABLE _fk_check (n INTEGER NOT NULL CHECK (n = 0));
INSERT INTO _fk_check SELECT count(*) FROM pragma_foreign_key_check;
DROP TABLE _fk_check;
COMMIT;
PRAGMA foreign_keys = ON;
