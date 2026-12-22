-- Writes a device queued and may send again: each carries an ID the device
-- made up, recorded in the transaction of the write, so a repeat changes
-- nothing. entry_id and list_id have no foreign keys on purpose: the
-- record must outlive the entry, or a late repeat would add it again.

-- +goose Up
CREATE TABLE applied_ops (
    household_id TEXT NOT NULL REFERENCES households (id) ON DELETE CASCADE,
    id           TEXT NOT NULL, -- made up by the device
    revision     INTEGER NOT NULL, -- the newest version of the write applied
    list_id      TEXT,
    entry_id     TEXT, -- the entry an add made; null when it merged into another
    entry_at     TEXT, -- the entry's updated_at as the add left it; it differs once others changed it
    created_at   TEXT NOT NULL,
    updated_at   TEXT NOT NULL,
    PRIMARY KEY (household_id, id)
) STRICT;

CREATE INDEX applied_ops_created ON applied_ops (created_at);

-- +goose Down
DROP TABLE applied_ops;
