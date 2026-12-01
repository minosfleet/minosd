-- +goose Up

-- What the identity provider's groups claim was at a user's last sign-in,
-- so that a person can be told why they have the groups they have:
--
--   groups_claim    present, absent, distributed (named in _claim_names,
--                   never fetched) or malformed; NULL for a user who has
--                   not signed in since the hub began to record it
--   groups_dropped  how many values of a present claim were left out: not
--                   text, empty, too long, or past the hub's limit
--
-- The users table keeps its class (minosd-owned): neither column holds a
-- group's name or anything of the token.
ALTER TABLE users ADD COLUMN groups_claim TEXT
    CHECK (groups_claim IN ('present', 'absent', 'distributed', 'malformed'));
ALTER TABLE users ADD COLUMN groups_dropped BIGINT NOT NULL DEFAULT 0
    CHECK (typeof(groups_dropped) = 'integer' AND groups_dropped >= 0);
