-- Must stay structurally identical to migrations/sqlite/00025_photo_search.sql;
-- TestSchemaParity compares the two.

-- +goose Up
ALTER TABLE recipes ADD COLUMN photo_credit text; -- JSON object, read only by Go
ALTER TABLE ai_settings ADD COLUMN pixabay_key_enc text;

-- +goose Down
ALTER TABLE ai_settings DROP COLUMN pixabay_key_enc;
ALTER TABLE recipes DROP COLUMN photo_credit;
