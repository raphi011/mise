-- Must stay structurally identical to
-- migrations/sqlite/00026_assistant_instructions.sql; TestSchemaParity
-- compares the two.

-- +goose Up
ALTER TABLE ai_settings ADD COLUMN assistant_prompt text;
CREATE TABLE assistant_instructions (
    household_id uuid NOT NULL,
    user_id      uuid NOT NULL,
    text         text NOT NULL,
    updated_at   timestamptz NOT NULL,
    PRIMARY KEY (household_id, user_id),
    FOREIGN KEY (household_id, user_id) REFERENCES memberships (household_id, user_id) ON DELETE RESTRICT
);

-- +goose Down
DROP TABLE assistant_instructions;
ALTER TABLE ai_settings DROP COLUMN assistant_prompt;
