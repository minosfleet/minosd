-- +goose Up

-- A Kubernetes upgrade request ends with the sync of the cluster's
-- bootstrap manifests, run by the agent once every machine is done.
--
-- manifests: JSON {state, reason?, machine?, startedAt?, endedAt?}: the
-- sync step of a request of kind kubernetes as its agent last reported it
-- (state and reason words of closed lists, the address of the control
-- plane it read the manifests from, times in microseconds); NULL for a
-- request of kind talos, or before the agent reported the step. Nothing of
-- a manifest is kept.
--
-- reason gains manifestsSyncFailed: every machine was done and the sync
-- did not end done. next_part gains manifests: a pause in steps before the
-- sync.
--
-- SQLite cannot change a CHECK in place, so the table is made again with
-- every row and its columns in the same order; nothing refers to it.
CREATE TABLE upgrade_requests_next (
    id                       TEXT PRIMARY KEY,
    cluster_id               TEXT NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
    kind                     TEXT NOT NULL CHECK (kind IN ('talos', 'kubernetes')),
    to_version               TEXT NOT NULL CHECK (length(to_version) BETWEEN 2 AND 64 AND to_version LIKE 'v%'),
    allow_pre_release        BOOLEAN NOT NULL DEFAULT FALSE,
    chosen_machines          TEXT,
    workers_at_once          TEXT CHECK (workers_at_once IS NULL OR workers_at_once IN ('1', '2', '3', '4', '5', '6', '7', '8', '9', '10', '11', '12', '13', '14', '15', '16', '17', '18', '19', '20', '21', '22', '23', '24', '25', '26', '27', '28', '29', '30', '31', '32', '33', '34', '35', '36', '37', '38', '39', '40', '41', '42', '43', '44', '45', '46', '47', '48', '49', '50', '1%', '2%', '3%', '4%', '5%', '6%', '7%', '8%', '9%', '10%', '11%', '12%', '13%', '14%', '15%', '16%', '17%', '18%', '19%', '20%', '21%', '22%', '23%', '24%', '25%', '26%', '27%', '28%', '29%', '30%', '31%', '32%', '33%', '34%', '35%', '36%', '37%', '38%', '39%', '40%', '41%', '42%', '43%', '44%', '45%', '46%', '47%', '48%', '49%', '50%')),
    drain                    BOOLEAN NOT NULL,
    drain_timeout_seconds    INTEGER NOT NULL CHECK (drain_timeout_seconds BETWEEN 60 AND 3600),
    pause_after_first_worker BOOLEAN NOT NULL,
    allow_two_control_planes BOOLEAN NOT NULL,
    state                    TEXT NOT NULL CHECK (state IN ('pending', 'sent', 'running', 'paused', 'done', 'failed', 'canceled')),
    reason                   TEXT CHECK (reason IN ('agentLost', 'agentObserves', 'canceled', 'machineFailed', 'rolledBackByTalos', 'drainBlocked', 'gateFailed', 'pathRefused', 'signatureRefused', 'refused', 'notTaken', 'manifestsSyncFailed')),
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
    cancel_at                INTEGER,
    frozen_machines          TEXT,
    resumed                  BOOLEAN NOT NULL DEFAULT FALSE,
    takeover_sent            BOOLEAN NOT NULL DEFAULT FALSE,
    pause_held               BOOLEAN NOT NULL DEFAULT FALSE,
    schematic                TEXT CHECK (schematic IS NULL OR (typeof(schematic) = 'text' AND length(CAST(schematic AS BLOB)) = 64
        AND instr(CAST(schematic AS BLOB), x'00') = 0 AND schematic NOT GLOB '*[^0-9a-f]*')),
    schematic_override       BOOLEAN NOT NULL DEFAULT FALSE,
    revision                 INTEGER NOT NULL DEFAULT 0 CHECK (revision >= 0),
    refused_because          TEXT CHECK (refused_because IS NULL OR (typeof(refused_because) = 'text' AND length(CAST(refused_because AS BLOB)) BETWEEN 1 AND 64 AND refused_because NOT GLOB '*[^a-zA-Z]*')),
    pause_after_each_step    BOOLEAN NOT NULL DEFAULT FALSE,
    without_pauses           BOOLEAN NOT NULL DEFAULT FALSE,
    next_machine             TEXT CHECK (next_machine IS NULL OR (typeof(next_machine) = 'text' AND length(CAST(next_machine AS BLOB)) BETWEEN 1 AND 64)),
    next_part                TEXT CHECK (next_part IS NULL OR next_part IN ('machine', 'controlPlaneImages', 'kubelet', 'manifests')),
    manifests                TEXT,
    CONSTRAINT upgrade_requests_kind_options CHECK (kind = 'talos' OR (schematic IS NULL AND NOT schematic_override AND NOT allow_two_control_planes))
);

INSERT INTO upgrade_requests_next (id, cluster_id, kind, to_version, allow_pre_release, chosen_machines, workers_at_once, drain, drain_timeout_seconds, pause_after_first_worker, allow_two_control_planes, state, reason,
    cancel_requested, requested_by_kind, requested_by_id, canceled_by_kind, canceled_by_id, created_at, updated_at, sent_at, sent_epoch, started_at, heard_at, ended_at, machines, resume_asked, agent_ended, cancel_at,
    frozen_machines, resumed, takeover_sent, pause_held, schematic, schematic_override, revision, refused_because,
    pause_after_each_step, without_pauses, next_machine, next_part)
SELECT id, cluster_id, kind, to_version, allow_pre_release, chosen_machines, workers_at_once, drain, drain_timeout_seconds, pause_after_first_worker, allow_two_control_planes, state, reason,
    cancel_requested, requested_by_kind, requested_by_id, canceled_by_kind, canceled_by_id, created_at, updated_at, sent_at, sent_epoch, started_at, heard_at, ended_at, machines, resume_asked, agent_ended, cancel_at,
    frozen_machines, resumed, takeover_sent, pause_held, schematic, schematic_override, revision, refused_because,
    pause_after_each_step, without_pauses, next_machine, next_part
FROM upgrade_requests;

DROP TABLE upgrade_requests;
ALTER TABLE upgrade_requests_next RENAME TO upgrade_requests;
CREATE INDEX upgrade_requests_cluster ON upgrade_requests (cluster_id, created_at);

UPDATE table_classes SET note = 'the owner''s requests that a cluster''s agent upgrade Talos or Kubernetes on its machines, and how each went: who asked, the kind and the version, the options, the image factory schematic the owner named and the acknowledgement of its override, whether it runs in steps or without pauses and the step a pause waits before, the addresses of the machines a request of every machine was given for, states and reasons from closed lists, the number of the last report taken and the word of a refusal, per machine its address, role, state, a reason word, the version it ran, the digest of the installer it installed and the UID of the Kubernetes Node it cordoned, and for a Kubernetes request the step that syncs the bootstrap manifests: its state, a reason word, the address of the control plane it read them from and its times; versions, schematics, digests and Node UIDs are public' WHERE name = 'upgrade_requests';
