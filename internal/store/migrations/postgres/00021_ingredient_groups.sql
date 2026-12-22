-- Must stay structurally identical to migrations/sqlite/00021_ingredient_groups.sql;
-- TestSchemaParity compares the two.

-- +goose Up
ALTER TABLE recipe_ingredients ADD COLUMN group_name text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE recipe_ingredients DROP COLUMN group_name;
