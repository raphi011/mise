-- Must stay structurally identical to migrations/sqlite/00020_applied_ops.sql;
-- TestSchemaParity compares the two.

-- +goose Up
CREATE TABLE applied_ops (
    household_id uuid NOT NULL REFERENCES households (id) ON DELETE CASCADE,
    id           uuid NOT NULL,
    revision     integer NOT NULL,
    list_id      uuid,
    entry_id     uuid,
    entry_at     timestamptz,
    created_at   timestamptz NOT NULL,
    updated_at   timestamptz NOT NULL,
    PRIMARY KEY (household_id, id)
);

CREATE INDEX applied_ops_created ON applied_ops (created_at);

-- +goose Down
DROP TABLE applied_ops;
