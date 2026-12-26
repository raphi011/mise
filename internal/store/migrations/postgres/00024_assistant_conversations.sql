-- Must stay structurally identical to
-- migrations/sqlite/00024_assistant_conversations.sql; TestSchemaParity
-- compares the two.

-- +goose Up
CREATE TABLE assistant_conversations (
    id           uuid PRIMARY KEY,
    household_id uuid NOT NULL REFERENCES households (id) ON DELETE RESTRICT,
    user_id      uuid NOT NULL,
    opening      text NOT NULL,
    created_at   timestamptz NOT NULL,
    active_at    timestamptz NOT NULL,
    UNIQUE (household_id, user_id, id),
    FOREIGN KEY (household_id, user_id) REFERENCES memberships (household_id, user_id) ON DELETE RESTRICT
);
CREATE INDEX assistant_conversations_active ON assistant_conversations (household_id, user_id, active_at, id);

INSERT INTO assistant_conversations (id, household_id, user_id, opening, created_at, active_at)
    SELECT id, household_id, user_id, substr(text, 1, 500), created_at, last_at
    FROM (SELECT id, household_id, user_id, text, created_at,
            row_number() OVER (PARTITION BY household_id, user_id ORDER BY created_at, id) AS n,
            max(created_at) OVER (PARTITION BY household_id, user_id) AS last_at
        FROM assistant_turns) AS t
    WHERE n = 1;

ALTER TABLE assistant_turns ADD COLUMN conversation_id uuid;
UPDATE assistant_turns t SET conversation_id = c.id
    FROM assistant_conversations c WHERE c.household_id = t.household_id AND c.user_id = t.user_id;
ALTER TABLE assistant_turns ALTER COLUMN conversation_id SET NOT NULL;
ALTER TABLE assistant_turns ADD FOREIGN KEY (household_id, user_id, conversation_id)
    REFERENCES assistant_conversations (household_id, user_id, id) ON DELETE CASCADE;

DROP INDEX assistant_turns_user;
DROP INDEX assistant_turns_created;
CREATE INDEX assistant_turns_conversation ON assistant_turns (household_id, user_id, conversation_id, created_at, id);

-- +goose Down
DROP INDEX assistant_turns_conversation;
ALTER TABLE assistant_turns DROP COLUMN conversation_id;
DROP TABLE assistant_conversations;
CREATE INDEX assistant_turns_user ON assistant_turns (household_id, user_id, created_at);
CREATE INDEX assistant_turns_created ON assistant_turns (created_at);
