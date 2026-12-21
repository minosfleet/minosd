-- +goose Up

-- The members of an intent of the settings form: the machines it is of,
-- named by keys (a cluster description's machines), and how the machines
-- it covers are read. Kept with each version, as its form is:
--
--   members    a JSON array of {id, target} (target: the match target as
--              the layer API keeps one); '[]' for none
--   covers_by  'import': the machines in machine_ids (an import's save);
--              'match': the machines the members are matched to, read
--              when asked (a description's save)
ALTER TABLE cluster_intents ADD COLUMN members TEXT NOT NULL DEFAULT '[]';
ALTER TABLE cluster_intents ADD COLUMN covers_by TEXT NOT NULL DEFAULT 'import' CHECK (covers_by IN ('import', 'match'));
ALTER TABLE cluster_intent_history ADD COLUMN members TEXT NOT NULL DEFAULT '[]';
ALTER TABLE cluster_intent_history ADD COLUMN covers_by TEXT NOT NULL DEFAULT 'import' CHECK (covers_by IN ('import', 'match'));

-- The session epoch in whose Hello the agent said it matches members;
-- 0 when its last Hello did not.
ALTER TABLE clusters ADD COLUMN agent_intent_members_epoch BIGINT NOT NULL DEFAULT 0 CHECK (agent_intent_members_epoch >= 0);

-- Which machine a member matches, as the agent last said it: a cache, as
-- cluster_intent_matches is for layers; said again in every comparison.
-- A member's outcome is of its keys as they were (keys_digest), and of
-- the cluster's current intent: the hub drops what the agent said of
-- members the intent no longer has.
CREATE TABLE cluster_intent_member_matches (
    cluster_id  TEXT NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
    member_id   TEXT NOT NULL,
    keys_digest TEXT NOT NULL,
    state       TEXT NOT NULL CHECK (state IN ('matched', 'none', 'several', 'unread', 'otherRole', 'agentOutdated')),
    machines    TEXT NOT NULL,
    heard_at    BIGINT NOT NULL,
    PRIMARY KEY (cluster_id, member_id),
    CHECK (state NOT IN ('matched', 'otherRole') OR json_array_length(machines::json) = 1),
    CHECK (state <> 'several' OR json_array_length(machines::json) BETWEEN 2 AND 256),
    CHECK (state IN ('matched', 'several', 'otherRole') OR machines = '[]')
);

INSERT INTO table_classes (name, class, note) VALUES
    ('cluster_intent_member_matches', 'cache', 'which machine a member of an intent matches, as the agent last said it: a state and addresses, never a key');
