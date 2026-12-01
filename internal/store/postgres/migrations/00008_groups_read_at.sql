-- +goose Up

-- The PostgreSQL form of internal/store/sqlite/migrations/00008_groups_read_at.sql;
-- how the dialects differ is said at the top of 00002_link_bindings.sql.

ALTER TABLE users ADD COLUMN groups_read_at BIGINT
    CHECK (groups_read_at IS NULL OR groups_read_at >= 0);
UPDATE users SET groups_read_at = last_sign_in_at;
