-- Splits a recipe's ingredients into named groups ("Sauce"). Consecutive
-- ingredients with the same group_name form a group; '' has no heading.

-- +goose Up
ALTER TABLE recipe_ingredients ADD COLUMN group_name TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE recipe_ingredients DROP COLUMN group_name;
