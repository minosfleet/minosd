-- +goose Up

INSERT INTO table_classes (name, class, note) VALUES
    ('apply_requests', 'minosd-owned', 'the owner''s requests that a cluster''s agent apply a version of its intent, and how each went: who asked, the intent version, states and reasons from closed lists per machine, never a configuration and never a text of Talos');

-- Whether the hub takes apply requests for a cluster (the owner's setting
-- through the API), and the agent's mode as its last Hello said it (what
-- the agent reported: observe for an agent that said none).
ALTER TABLE clusters ADD COLUMN apply_setting TEXT NOT NULL DEFAULT 'report' CHECK (apply_setting IN ('report', 'onRequest'));
ALTER TABLE clusters ADD COLUMN agent_mode TEXT NOT NULL DEFAULT 'observe' CHECK (agent_mode IN ('observe', 'manage'));

-- The apply requests of a cluster.
--
--   intent_version, intent_digest  the version of the intent to apply and its digest when asked
--   state                          pending, sent, running, done, failed, canceled
--   reason                         why it is failed or canceled: a word of a closed list
--   requested_by_*, canceled_by_*  actors of the API
--   heard_at                       when the agent last said something of it
--   sent_epoch                     the session the request was offered in: offered in one session only
--   agent_ended                    the agent reported the run's end: nothing of it changes after
--   machines                       JSON: [{machine, controlPlane, state, reason?, startedAt?, endedAt?}]
CREATE TABLE apply_requests (
    id                TEXT COLLATE "C" PRIMARY KEY,
    cluster_id        TEXT COLLATE "C" NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
    intent_version    BIGINT NOT NULL CHECK (intent_version >= 1),
    intent_digest     TEXT NOT NULL,
    state             TEXT NOT NULL CHECK (state IN ('pending', 'sent', 'running', 'done', 'failed', 'canceled')),
    reason            TEXT CHECK (reason IS NULL OR reason IN ('machineNotConfirmed', 'unreachable', 'membersUnknown', 'tooManyMachines', 'busy', 'unexpected', 'intentChanged', 'intentRefused', 'intentUnreadable', 'agentObserves', 'notTaken', 'agentLost', 'canceled')),
    cancel_requested  BOOLEAN NOT NULL DEFAULT FALSE,
    requested_by_kind TEXT NOT NULL CHECK (requested_by_kind IN ('user', 'token', 'system', 'anonymous')),
    requested_by_id   TEXT,
    canceled_by_kind  TEXT CHECK (canceled_by_kind IS NULL OR canceled_by_kind IN ('user', 'token', 'system', 'anonymous')),
    canceled_by_id    TEXT,
    created_at        BIGINT NOT NULL,
    updated_at        BIGINT NOT NULL,
    sent_at           BIGINT,
    started_at        BIGINT,
    ended_at          BIGINT,
    heard_at          BIGINT,
    sent_epoch        BIGINT,
    agent_ended       BOOLEAN NOT NULL DEFAULT FALSE,
    machines          TEXT NOT NULL
);

CREATE INDEX apply_requests_cluster ON apply_requests (cluster_id, created_at);
