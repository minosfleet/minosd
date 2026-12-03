-- +goose Up

INSERT INTO table_classes (name, class, note) VALUES
    ('upgrade_requests', 'minosd-owned', 'the owner''s requests that a cluster''s agent upgrade Talos on its machines, and how each went: who asked, the version, the options, states and reasons from closed lists, and per machine its address, role, state, a reason word and the version it ran; versions are public');

-- The upgrade requests of a cluster. No agent of this release runs them,
-- so the hub refuses them (clusters.agent_upgrades is false); nothing
-- writes sent_at, sent_epoch, started_at, heard_at or machines.
--
--   kind                       talos
--   to_version                 the version asked for, "v" and three numbers, an optional pre-release
--   chosen_machines            JSON: the addresses the request is limited to, in the order named; NULL for every machine
--   workers_at_once            as apply_requests.workers_at_once
--   state                      pending, sent, running, paused, done, failed, canceled
--   reason                     why it failed or was canceled: a word of a closed list (NULL passes the CHECK)
--   requested_by_*, canceled_by_*   actors of the API
--   sent_epoch                 the session the request was offered in
--   heard_at                   when the agent last said anything of it
--   machines                   JSON: [{machine, controlPlane, state, reason?, fromVersion?, startedAt?, endedAt?}]
CREATE TABLE upgrade_requests (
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
    reason                   TEXT CHECK (reason IN ('agentLost', 'agentObserves', 'canceled', 'machineFailed', 'rolledBackByTalos', 'drainBlocked', 'gateFailed', 'pathRefused', 'signatureRefused', 'refused')),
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
    machines                 TEXT NOT NULL DEFAULT '[]'
);

CREATE INDEX upgrade_requests_cluster ON upgrade_requests (cluster_id, created_at);

-- Whether the cluster's agent said in its Hello that it runs upgrade
-- requests. No agent says so yet and nothing writes it but tests: the
-- hub refuses every upgrade request while it is false.
ALTER TABLE clusters ADD COLUMN agent_upgrades BOOLEAN NOT NULL DEFAULT FALSE;
