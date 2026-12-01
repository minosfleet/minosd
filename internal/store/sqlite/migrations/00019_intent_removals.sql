-- +goose Up

-- The removals of an intent: fields the intent says a machine does not
-- have, which only the revert of an apply writes (a client never sends
-- one). JSON, a list of {apiVersion, kind, name, names}; empty for none.
-- They belong to the text, or to the layer, of their row: a write of that
-- text or layer drops them. A layer may now have an empty text when it
-- holds removals. A kept version holds its layers' removals in its layers
-- JSON.
ALTER TABLE cluster_intents ADD COLUMN removals TEXT NOT NULL DEFAULT '';
ALTER TABLE cluster_intent_history ADD COLUMN removals TEXT NOT NULL DEFAULT '';
ALTER TABLE cluster_intent_layers ADD COLUMN removals TEXT NOT NULL DEFAULT '';

-- The session epoch in whose Hello the cluster's agent said that it compares
-- and applies removals, as agent_layers_epoch is for layers.
ALTER TABLE clusters ADD COLUMN agent_removals_epoch INTEGER NOT NULL DEFAULT 0;

-- What the machines had at the paths of the intent when an apply was asked
-- for, from the reports then current: JSON {"complete": bool, "paths":
-- [{"layerId", "document", "path", "present"}]}, paths and states only,
-- never a value. NULL for a request asked before this column. The revert of
-- the request reads it to tell an added field from a changed one.
--
-- One reason joins the closed list: agentCannotRemove (the intent has
-- removals and the cluster's agent does not take them).
-- SQLite cannot change a CHECK in place, so the table is made again with
-- every row; nothing refers to it.
CREATE TABLE apply_requests_next (
    id                TEXT PRIMARY KEY,
    cluster_id        TEXT NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
    intent_version    INTEGER NOT NULL CHECK (intent_version >= 1),
    intent_digest     TEXT NOT NULL,
    state             TEXT NOT NULL CHECK (state IN ('pending', 'sent', 'running', 'done', 'failed', 'canceled')),
    reason            TEXT CHECK (reason IS NULL OR reason IN ('machineNotConfirmed', 'unreachable', 'membersUnknown', 'tooManyMachines', 'busy', 'unexpected', 'intentChanged', 'intentRefused', 'intentUnreadable', 'agentObserves', 'notTaken', 'agentLost', 'canceled', 'chosenMachineGone', 'agentCannotChoose', 'agentCannotLayer', 'machineLayerUnresolved', 'agentCannotRemove')),
    cancel_requested  BOOLEAN NOT NULL DEFAULT FALSE,
    requested_by_kind TEXT NOT NULL CHECK (requested_by_kind IN ('user', 'token', 'system', 'anonymous')),
    requested_by_id   TEXT,
    canceled_by_kind  TEXT CHECK (canceled_by_kind IS NULL OR canceled_by_kind IN ('user', 'token', 'system', 'anonymous')),
    canceled_by_id    TEXT,
    created_at        INTEGER NOT NULL,
    updated_at        INTEGER NOT NULL,
    sent_at           INTEGER,
    started_at        INTEGER,
    ended_at          INTEGER,
    heard_at          INTEGER,
    sent_epoch        INTEGER,
    agent_ended       BOOLEAN NOT NULL DEFAULT FALSE,
    machines          TEXT NOT NULL,
    chosen_machines   TEXT,
    paths_before      TEXT
);

INSERT INTO apply_requests_next (id, cluster_id, intent_version, intent_digest, state, reason, cancel_requested,
    requested_by_kind, requested_by_id, canceled_by_kind, canceled_by_id, created_at, updated_at,
    sent_at, started_at, ended_at, heard_at, sent_epoch, agent_ended, machines, chosen_machines)
SELECT id, cluster_id, intent_version, intent_digest, state, reason, cancel_requested,
    requested_by_kind, requested_by_id, canceled_by_kind, canceled_by_id, created_at, updated_at,
    sent_at, started_at, ended_at, heard_at, sent_epoch, agent_ended, machines, chosen_machines
FROM apply_requests;

DROP TABLE apply_requests;
ALTER TABLE apply_requests_next RENAME TO apply_requests;
CREATE INDEX apply_requests_cluster ON apply_requests (cluster_id, created_at);
