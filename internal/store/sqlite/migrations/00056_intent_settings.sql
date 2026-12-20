-- +goose Up

-- The settings form of an intent: its text and layers are differences
-- from Talos's generated base of a version contract. The contract is kept
-- with each version, as its form is:
--
--   contract  the base's version contract, as "1.14" (a Talos minor line);
--             set for the settings form and for no other
--
-- SQLite cannot change a CHECK in place: both tables are made again with
-- their rows, as in 00054. Nothing refers to either table.
CREATE TABLE cluster_intents_new (
    cluster_id    TEXT PRIMARY KEY REFERENCES clusters (id) ON DELETE CASCADE,
    id            TEXT NOT NULL UNIQUE,
    patches       TEXT NOT NULL,
    version       INTEGER NOT NULL CHECK (version >= 1),
    digest        TEXT NOT NULL,
    saved_by_kind TEXT NOT NULL,
    saved_by_id   TEXT,
    saved_at      INTEGER NOT NULL,
    created_at    INTEGER NOT NULL,
    etag          TEXT NOT NULL,
    removals      TEXT NOT NULL DEFAULT '',
    form          TEXT NOT NULL DEFAULT 'patches' CHECK (form IN ('patches', 'whole', 'settings')),
    machine_ids   TEXT,
    contract      TEXT NOT NULL DEFAULT '',
    CHECK ((form = 'settings') = (contract <> ''))
);
INSERT INTO cluster_intents_new (cluster_id, id, patches, version, digest, saved_by_kind, saved_by_id, saved_at, created_at, etag, removals, form, machine_ids)
    SELECT cluster_id, id, patches, version, digest, saved_by_kind, saved_by_id, saved_at, created_at, etag, removals, form, machine_ids FROM cluster_intents;
DROP TABLE cluster_intents;
ALTER TABLE cluster_intents_new RENAME TO cluster_intents;

CREATE TABLE cluster_intent_history_new (
    cluster_id    TEXT NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
    version       INTEGER NOT NULL CHECK (version >= 1),
    patches       TEXT NOT NULL,
    digest        TEXT NOT NULL,
    saved_by_kind TEXT NOT NULL,
    saved_by_id   TEXT,
    saved_at      INTEGER NOT NULL,
    layers        TEXT NOT NULL DEFAULT '[]',
    removals      TEXT NOT NULL DEFAULT '',
    form          TEXT NOT NULL DEFAULT 'patches' CHECK (form IN ('patches', 'whole', 'settings')),
    machine_ids   TEXT,
    contract      TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (cluster_id, version),
    CHECK ((form = 'settings') = (contract <> ''))
);
INSERT INTO cluster_intent_history_new (cluster_id, version, patches, digest, saved_by_kind, saved_by_id, saved_at, layers, removals, form, machine_ids)
    SELECT cluster_id, version, patches, digest, saved_by_kind, saved_by_id, saved_at, layers, removals, form, machine_ids FROM cluster_intent_history;
DROP TABLE cluster_intent_history;
ALTER TABLE cluster_intent_history_new RENAME TO cluster_intent_history;

-- The session epoch in whose Hello the agent said it builds an intent of
-- the settings form; 0 when its last Hello did not. The hub gives such an
-- intent, and offers an apply request of it, only while it is the epoch
-- of the cluster's session.
ALTER TABLE clusters ADD COLUMN agent_intent_settings_epoch INTEGER NOT NULL DEFAULT 0 CHECK (agent_intent_settings_epoch >= 0);
