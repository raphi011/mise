-- assistant_prompt is how the household's admins want the assistant to
-- work, NULL for the app's default. assistant_instructions is what a member
-- wants it to keep in mind (allergies, tastes), visible to that member only;
-- without any there is no row.

-- +goose Up
ALTER TABLE ai_settings ADD COLUMN assistant_prompt TEXT;
CREATE TABLE assistant_instructions (
    household_id TEXT NOT NULL,
    user_id      TEXT NOT NULL,
    text         TEXT NOT NULL,
    updated_at   TEXT NOT NULL,
    PRIMARY KEY (household_id, user_id),
    FOREIGN KEY (household_id, user_id) REFERENCES memberships (household_id, user_id) ON DELETE RESTRICT
) STRICT;

-- +goose Down
DROP TABLE assistant_instructions;
ALTER TABLE ai_settings DROP COLUMN assistant_prompt;
