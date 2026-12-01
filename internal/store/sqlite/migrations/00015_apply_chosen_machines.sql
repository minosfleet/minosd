-- +goose Up

-- Whether the cluster's agent said in its last Hello that it takes an apply
-- request limited to chosen machines (an agent of an earlier version says
-- nothing, and is given no such request).
ALTER TABLE clusters ADD COLUMN agent_chooses BOOLEAN NOT NULL DEFAULT FALSE;

-- An apply request may be limited to chosen machines, and two reasons join
-- the closed list: chosenMachineGone (the agent refused the rollout: a
-- chosen machine is not a member now) and agentCannotChoose (the agent does
-- not take such a request). SQLite cannot change a CHECK in place, so the
-- table is made again with every row; nothing refers to it.
--
--   chosen_machines  JSON: the addresses the chosen machines are named by, in
--                    the order the caller sent their ids; NULL for every
--                    machine of the cluster
CREATE TABLE apply_requests_next (
    id                TEXT PRIMARY KEY,
    cluster_id        TEXT NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
    intent_version    INTEGER NOT NULL CHECK (intent_version >= 1),
    intent_digest     TEXT NOT NULL,
    state             TEXT NOT NULL CHECK (state IN ('pending', 'sent', 'running', 'done', 'failed', 'canceled')),
    reason            TEXT CHECK (reason IS NULL OR reason IN ('machineNotConfirmed', 'unreachable', 'membersUnknown', 'tooManyMachines', 'busy', 'unexpected', 'intentChanged', 'intentRefused', 'intentUnreadable', 'agentObserves', 'notTaken', 'agentLost', 'canceled', 'chosenMachineGone', 'agentCannotChoose')),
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
    sent_at, started_at, ended_at, heard_at, sent_epoch, agent_ended, machines)
SELECT id, cluster_id, intent_version, intent_digest, state, reason, cancel_requested,
    requested_by_kind, requested_by_id, canceled_by_kind, canceled_by_id, created_at, updated_at,
    sent_at, started_at, ended_at, heard_at, sent_epoch, agent_ended, machines
FROM apply_requests;

DROP TABLE apply_requests;
ALTER TABLE apply_requests_next RENAME TO apply_requests;
CREATE INDEX apply_requests_cluster ON apply_requests (cluster_id, created_at);
