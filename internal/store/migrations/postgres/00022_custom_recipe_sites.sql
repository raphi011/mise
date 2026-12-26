-- Must stay structurally identical to
-- migrations/sqlite/00022_custom_recipe_sites.sql; TestSchemaParity compares
-- the two.

-- +goose Up
ALTER TABLE household_recipe_sites ADD COLUMN removed boolean NOT NULL DEFAULT false;
ALTER TABLE household_recipe_sites ADD COLUMN search_kind text NOT NULL DEFAULT '' CHECK (search_kind IN ('', 'wordpress', 'page'));
ALTER TABLE household_recipe_sites ADD COLUMN search_url text NOT NULL DEFAULT '';
ALTER TABLE household_recipe_sites ADD COLUMN language text NOT NULL DEFAULT '';
ALTER TABLE household_recipe_sites ADD COLUMN photo_hosts text NOT NULL DEFAULT '';

-- +goose Down
DELETE FROM household_recipe_sites WHERE search_kind <> '';
ALTER TABLE household_recipe_sites DROP COLUMN photo_hosts;
ALTER TABLE household_recipe_sites DROP COLUMN language;
ALTER TABLE household_recipe_sites DROP COLUMN search_url;
ALTER TABLE household_recipe_sites DROP COLUMN search_kind;
ALTER TABLE household_recipe_sites DROP COLUMN removed;
