-- +goose Up

-- The session epoch in whose Hello the agent said it matches a layer that
-- names its machine by keys; 0 when its last Hello did not. The hub gives
-- an intent with such a layer only while it is the epoch of the cluster's
-- session.
ALTER TABLE clusters ADD COLUMN agent_intent_match_epoch INTEGER NOT NULL DEFAULT 0 CHECK (agent_intent_match_epoch >= 0);

-- Which machine a layer that names its machine by keys matches, as the
-- agent last said it (IntentMatch). A cache, as cluster_observed is: the
-- agent says it again in every comparison. The keys stay in the layer's
-- target; nothing of a machine's keys is here.
--
--   keys_digest  the SHA-256 of the layer's target as it was when the
--                agent said it: an outcome is of those keys only
--   state        matched, none, several or unread
--   machine      only with matched: the address the agent's snapshots
--                name the machine by
--   count        only with several: how many machines have every key
--   heard_at     when the hub took it, in microseconds
CREATE TABLE cluster_intent_matches (
    layer_id    TEXT PRIMARY KEY REFERENCES cluster_intent_layers (id) ON DELETE CASCADE,
    cluster_id  TEXT NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
    keys_digest TEXT NOT NULL,
    state       TEXT NOT NULL CHECK (state IN ('matched', 'none', 'several', 'unread')),
    machine     TEXT,
    count       INTEGER,
    heard_at    INTEGER NOT NULL,
    CHECK ((state = 'matched') = (machine IS NOT NULL)),
    CHECK ((state = 'several') = (count IS NOT NULL))
);

CREATE INDEX cluster_intent_matches_cluster ON cluster_intent_matches (cluster_id);

INSERT INTO table_classes (name, class, note) VALUES
    ('cluster_intent_matches', 'cache', 'which machine a layer that names its machine by keys matches, as the agent last said it: a state and an address, never a key');
