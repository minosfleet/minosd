-- +goose Up

-- When the hub last read a user's groups from the identity provider: at a
-- sign-in, or later through the provider's refresh token. Whether the groups
-- still grant access is decided from this time, no longer from the last
-- sign-in. NULL means the hub holds no groups it believes for the user: they
-- have not signed in, or the provider refused to renew their sign-in.
-- Every user who signed in before has their groups read at that sign-in.
-- The users table keeps its class (minosd-owned): the column is a time.
ALTER TABLE users ADD COLUMN groups_read_at BIGINT
    CHECK (groups_read_at IS NULL OR (typeof(groups_read_at) = 'integer' AND groups_read_at >= 0));
UPDATE users SET groups_read_at = last_sign_in_at;
