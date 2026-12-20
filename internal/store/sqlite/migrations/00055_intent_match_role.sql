-- +goose Up

-- A layer that names its machine by keys may say the role the owner gives
-- the machine; the agent then says otherRole when the one machine its keys
-- give is of the other role, with that machine in machines. SQLite cannot
-- change a CHECK in place: the table is made again with its rows and its
-- index, as in 00054. Nothing else refers to it. The hub keeps
-- agentOutdated, never said by an agent, for such a layer when the agent
-- matches keys only.
--
--   state     matched, none, several, unread, otherRole or agentOutdated
--   machines  one with matched or otherRole, each with several, empty
--             otherwise
CREATE TABLE cluster_intent_matches_new (
    layer_id    TEXT PRIMARY KEY REFERENCES cluster_intent_layers (id) ON DELETE CASCADE,
    cluster_id  TEXT NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
    keys_digest TEXT NOT NULL,
    state       TEXT NOT NULL CHECK (state IN ('matched', 'none', 'several', 'unread', 'otherRole', 'agentOutdated')),
    machines    TEXT NOT NULL,
    heard_at    INTEGER NOT NULL,
    CHECK (state NOT IN ('matched', 'otherRole') OR json_array_length(machines) = 1),
    CHECK (state <> 'several' OR json_array_length(machines) BETWEEN 2 AND 256),
    CHECK (state IN ('matched', 'several', 'otherRole') OR machines = '[]')
);
INSERT INTO cluster_intent_matches_new (layer_id, cluster_id, keys_digest, state, machines, heard_at)
    SELECT layer_id, cluster_id, keys_digest, state, machines, heard_at FROM cluster_intent_matches;
DROP TABLE cluster_intent_matches;
ALTER TABLE cluster_intent_matches_new RENAME TO cluster_intent_matches;
CREATE INDEX cluster_intent_matches_cluster ON cluster_intent_matches (cluster_id);
