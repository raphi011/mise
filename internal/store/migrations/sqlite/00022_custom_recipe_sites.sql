-- Makes household_recipe_sites a list the household edits. removed takes a
-- built-in site off its list; a row with a search_kind is a site it added:
-- search_url is the site's address (wordpress, searched through its REST
-- API) or its result page with {query} for the search term (page).
-- photo_hosts are the hosts of its result photos, separated by spaces.
-- Households without rows keep the built-in sites and their defaults.

-- +goose Up
ALTER TABLE household_recipe_sites ADD COLUMN removed INTEGER NOT NULL DEFAULT 0 CHECK (removed IN (0, 1));
ALTER TABLE household_recipe_sites ADD COLUMN search_kind TEXT NOT NULL DEFAULT '' CHECK (search_kind IN ('', 'wordpress', 'page'));
ALTER TABLE household_recipe_sites ADD COLUMN search_url TEXT NOT NULL DEFAULT '';
ALTER TABLE household_recipe_sites ADD COLUMN language TEXT NOT NULL DEFAULT '';
ALTER TABLE household_recipe_sites ADD COLUMN photo_hosts TEXT NOT NULL DEFAULT '';

-- +goose Down
DELETE FROM household_recipe_sites WHERE search_kind <> '';
ALTER TABLE household_recipe_sites DROP COLUMN photo_hosts;
ALTER TABLE household_recipe_sites DROP COLUMN language;
ALTER TABLE household_recipe_sites DROP COLUMN search_url;
ALTER TABLE household_recipe_sites DROP COLUMN search_kind;
ALTER TABLE household_recipe_sites DROP COLUMN removed;
