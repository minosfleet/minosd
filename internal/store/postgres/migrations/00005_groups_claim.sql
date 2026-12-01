-- +goose Up

-- The PostgreSQL form of internal/store/sqlite/migrations/00005_groups_claim.sql;
-- how the dialects differ is said at the top of 00002_link_bindings.sql.

ALTER TABLE users ADD COLUMN groups_claim TEXT
    CHECK (groups_claim IN ('present', 'absent', 'distributed', 'malformed'));
ALTER TABLE users ADD COLUMN groups_dropped BIGINT NOT NULL DEFAULT 0
    CHECK (groups_dropped >= 0);
