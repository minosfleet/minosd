-- +goose Up

-- Upgrade requests over the agent link.
--
-- One reason joins the closed list: notTaken (the agent did not take the
-- request: it stayed pending for thirty minutes, or the agent said in a
-- new session that it no longer runs upgrade requests).
--
-- resume_asked: a caller resumed the paused request and the agent has not
-- yet said that it went on; while it is true, the reply of the agent's poll
-- carries the resume.
--
-- agent_ended: the agent reported the end of the run. A request the hub
-- ended without the agent (agentLost, a cancel before the agent took it)
-- keeps what the agent says of its machines until then.
--
-- cancel_at: when a caller asked to cancel the request; a canceled request
-- the agent keeps running ends agentLost past the bound counted from it.
--
-- clusters.agent_upgrades_epoch: the session epoch in whose Hello the
-- cluster's agent said that it runs upgrade requests, as
-- agent_batches_epoch is for batches; 0 for none. The hub takes the word
-- only while it is the epoch of the cluster's session.
-- SQLite cannot change a CHECK in place, so the table is made again with
-- every row; nothing refers to it.
CREATE TABLE upgrade_requests_next (
    id                       TEXT PRIMARY KEY,
    cluster_id               TEXT NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
    kind                     TEXT NOT NULL CHECK (kind IN ('talos')),
    to_version               TEXT NOT NULL CHECK (length(to_version) BETWEEN 2 AND 64 AND to_version LIKE 'v%'),
    allow_pre_release        BOOLEAN NOT NULL DEFAULT FALSE,
    chosen_machines          TEXT,
    workers_at_once          TEXT CHECK (workers_at_once IS NULL OR workers_at_once IN ('1', '2', '3', '4', '5', '6', '7', '8', '9', '10', '11', '12', '13', '14', '15', '16', '17', '18', '19', '20', '21', '22', '23', '24', '25', '26', '27', '28', '29', '30', '31', '32', '33', '34', '35', '36', '37', '38', '39', '40', '41', '42', '43', '44', '45', '46', '47', '48', '49', '50', '1%', '2%', '3%', '4%', '5%', '6%', '7%', '8%', '9%', '10%', '11%', '12%', '13%', '14%', '15%', '16%', '17%', '18%', '19%', '20%', '21%', '22%', '23%', '24%', '25%', '26%', '27%', '28%', '29%', '30%', '31%', '32%', '33%', '34%', '35%', '36%', '37%', '38%', '39%', '40%', '41%', '42%', '43%', '44%', '45%', '46%', '47%', '48%', '49%', '50%')),
    drain                    BOOLEAN NOT NULL,
    drain_timeout_seconds    INTEGER NOT NULL CHECK (drain_timeout_seconds BETWEEN 60 AND 3600),
    pause_after_first_worker BOOLEAN NOT NULL,
    allow_two_control_planes BOOLEAN NOT NULL,
    state                    TEXT NOT NULL CHECK (state IN ('pending', 'sent', 'running', 'paused', 'done', 'failed', 'canceled')),
    reason                   TEXT CHECK (reason IN ('agentLost', 'agentObserves', 'canceled', 'machineFailed', 'rolledBackByTalos', 'drainBlocked', 'gateFailed', 'pathRefused', 'signatureRefused', 'refused', 'notTaken')),
    cancel_requested         BOOLEAN NOT NULL DEFAULT FALSE,
    requested_by_kind        TEXT NOT NULL CHECK (requested_by_kind IN ('user', 'token', 'system', 'anonymous')),
    requested_by_id          TEXT,
    canceled_by_kind         TEXT CHECK (canceled_by_kind IN ('user', 'token', 'system', 'anonymous')),
    canceled_by_id           TEXT,
    created_at               INTEGER NOT NULL,
    updated_at               INTEGER NOT NULL,
    sent_at                  INTEGER,
    sent_epoch               INTEGER,
    started_at               INTEGER,
    heard_at                 INTEGER,
    ended_at                 INTEGER,
    machines                 TEXT NOT NULL DEFAULT '[]',
    resume_asked             BOOLEAN NOT NULL DEFAULT FALSE,
    agent_ended              BOOLEAN NOT NULL DEFAULT FALSE,
    cancel_at                INTEGER
);

INSERT INTO upgrade_requests_next (id, cluster_id, kind, to_version, allow_pre_release, chosen_machines, workers_at_once, drain, drain_timeout_seconds, pause_after_first_worker, allow_two_control_planes, state, reason,
    cancel_requested, requested_by_kind, requested_by_id, canceled_by_kind, canceled_by_id, created_at, updated_at, sent_at, sent_epoch, started_at, heard_at, ended_at, machines)
SELECT id, cluster_id, kind, to_version, allow_pre_release, chosen_machines, workers_at_once, drain, drain_timeout_seconds, pause_after_first_worker, allow_two_control_planes, state, reason,
    cancel_requested, requested_by_kind, requested_by_id, canceled_by_kind, canceled_by_id, created_at, updated_at, sent_at, sent_epoch, started_at, heard_at, ended_at, machines
FROM upgrade_requests;

DROP TABLE upgrade_requests;
ALTER TABLE upgrade_requests_next RENAME TO upgrade_requests;
CREATE INDEX upgrade_requests_cluster ON upgrade_requests (cluster_id, created_at);

UPDATE table_classes SET note = 'the owner''s requests that a cluster''s agent upgrade Talos on its machines, and how each went: who asked, the version, the options, states and reasons from closed lists, and per machine its address, role, state, a reason word, the version it ran and the digest of the installer it installed; versions and digests are public' WHERE name = 'upgrade_requests';
ALTER TABLE clusters ADD COLUMN agent_upgrades_epoch INTEGER NOT NULL DEFAULT 0;
