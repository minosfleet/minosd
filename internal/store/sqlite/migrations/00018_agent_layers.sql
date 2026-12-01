-- +goose Up

-- The session epoch in whose Hello the cluster's agent said that it
-- compares and applies an intent's targeted layers; 0 when its last Hello
-- did not say so. The agent takes layers only while that epoch is the
-- cluster's active session: a Hello through a hub that does not write the
-- column opens another epoch and reads as "does not take them" (an agent
-- of an earlier version says nothing: it is given no intent that has
-- layers, and no apply request on one).
ALTER TABLE clusters ADD COLUMN agent_layers_epoch INTEGER NOT NULL DEFAULT 0;

-- Two reasons join the closed list: agentCannotLayer (the intent has
-- layers and the cluster's agent does not take them) and
-- machineLayerUnresolved (a layer of the intent is for a machine the hub
-- cannot resolve to an address now).
-- SQLite cannot change a CHECK in place, so the table is made again with
-- every row; nothing refers to it.
CREATE TABLE apply_requests_next (
    id                TEXT PRIMARY KEY,
    cluster_id        TEXT NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
    intent_version    INTEGER NOT NULL CHECK (intent_version >= 1),
    intent_digest     TEXT NOT NULL,
    state             TEXT NOT NULL CHECK (state IN ('pending', 'sent', 'running', 'done', 'failed', 'canceled')),
    reason            TEXT CHECK (reason IS NULL OR reason IN ('machineNotConfirmed', 'unreachable', 'membersUnknown', 'tooManyMachines', 'busy', 'unexpected', 'intentChanged', 'intentRefused', 'intentUnreadable', 'agentObserves', 'notTaken', 'agentLost', 'canceled', 'chosenMachineGone', 'agentCannotChoose', 'agentCannotLayer', 'machineLayerUnresolved')),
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
    chosen_machines   TEXT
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
