-- +goose Up

-- An apply request of the whole form made after a config import: the
-- import it named (config_import_id), and JSON, an object from each
-- machine's address to the agent's keyed digest of that import's read of
-- it (bound_reads). The agent reads the machine again right before it
-- changes it and refuses it when the digest is another
-- (changedSinceShown). The key never leaves the cluster: the hub can
-- neither make nor check a digest. NULL for a request without an import.
--
-- One reason joins the closed list: agentCannotCheckReads (the request is
-- bound to a read and the cluster's agent does not check reads). SQLite
-- cannot change a CHECK in place, so the table is made again with every
-- row; nothing refers to it.
CREATE TABLE apply_requests_next (
    id                TEXT PRIMARY KEY,
    cluster_id        TEXT NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
    intent_version    INTEGER NOT NULL CHECK (intent_version >= 1),
    intent_digest     TEXT NOT NULL,
    state             TEXT NOT NULL CHECK (state IN ('pending', 'sent', 'running', 'done', 'failed', 'canceled')),
    reason            TEXT CHECK (reason IS NULL OR reason IN ('machineNotConfirmed', 'unreachable', 'membersUnknown', 'tooManyMachines', 'busy', 'unexpected', 'intentChanged', 'intentRefused', 'intentUnreadable', 'agentObserves', 'notTaken', 'agentLost', 'canceled', 'chosenMachineGone', 'agentCannotChoose', 'agentCannotLayer', 'machineLayerUnresolved', 'agentCannotRemove', 'agentCannotBatch', 'agentCannotCheckReads')),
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
    paths_before      TEXT,
    workers_at_once   TEXT CHECK (workers_at_once IS NULL OR workers_at_once IN ('1', '2', '3', '4', '5', '6', '7', '8', '9', '10', '11', '12', '13', '14', '15', '16', '17', '18', '19', '20', '21', '22', '23', '24', '25', '26', '27', '28', '29', '30', '31', '32', '33', '34', '35', '36', '37', '38', '39', '40', '41', '42', '43', '44', '45', '46', '47', '48', '49', '50', '1%', '2%', '3%', '4%', '5%', '6%', '7%', '8%', '9%', '10%', '11%', '12%', '13%', '14%', '15%', '16%', '17%', '18%', '19%', '20%', '21%', '22%', '23%', '24%', '25%', '26%', '27%', '28%', '29%', '30%', '31%', '32%', '33%', '34%', '35%', '36%', '37%', '38%', '39%', '40%', '41%', '42%', '43%', '44%', '45%', '46%', '47%', '48%', '49%', '50%')),
    acknowledged_warnings TEXT,
    shown             TEXT,
    config_import_id  TEXT,
    bound_reads       TEXT
);

INSERT INTO apply_requests_next (id, cluster_id, intent_version, intent_digest, state, reason, cancel_requested,
    requested_by_kind, requested_by_id, canceled_by_kind, canceled_by_id, created_at, updated_at,
    sent_at, started_at, ended_at, heard_at, sent_epoch, agent_ended, machines, chosen_machines, paths_before,
    workers_at_once, acknowledged_warnings, shown)
SELECT id, cluster_id, intent_version, intent_digest, state, reason, cancel_requested,
    requested_by_kind, requested_by_id, canceled_by_kind, canceled_by_id, created_at, updated_at,
    sent_at, started_at, ended_at, heard_at, sent_epoch, agent_ended, machines, chosen_machines, paths_before,
    workers_at_once, acknowledged_warnings, shown
FROM apply_requests;

DROP TABLE apply_requests;
ALTER TABLE apply_requests_next RENAME TO apply_requests;
CREATE INDEX apply_requests_cluster ON apply_requests (cluster_id, created_at);

-- The session epoch in whose Hello the agent said it checks a machine of
-- an apply request against its read before it changes it; 0 when its last
-- Hello did not. The hub offers a request bound to a read only while it is
-- the epoch of the cluster's session.
ALTER TABLE clusters ADD COLUMN agent_apply_reads_epoch INTEGER NOT NULL DEFAULT 0 CHECK (agent_apply_reads_epoch >= 0);
