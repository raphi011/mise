-- photo_credit is where a photo found by the assistant's photo search comes
-- from: author, licence and links, as the licences require. It belongs to
-- the photo and is NULL for every other one. pixabay_key_enc is a
-- household's key for that search, sealed like api_key_enc.

-- +goose Up
ALTER TABLE recipes ADD COLUMN photo_credit TEXT; -- JSON object, read only by Go
ALTER TABLE ai_settings ADD COLUMN pixabay_key_enc TEXT;

-- +goose Down
ALTER TABLE ai_settings DROP COLUMN pixabay_key_enc;
ALTER TABLE recipes DROP COLUMN photo_credit;
