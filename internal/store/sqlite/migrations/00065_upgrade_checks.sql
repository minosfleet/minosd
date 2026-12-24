-- +goose Up

INSERT INTO table_classes (name, class, note) VALUES
    ('upgrade_checks', 'cache', 'what a cluster''s agent answered to an operator''s check of an upgrade: words of closed lists, the flags, feature gates, admission plugins and API versions the version removes and the cluster uses, the machines'' addresses, and the group, kind, namespace and name of each object the sync of the bootstrap manifests would write, a Secret without its name and nothing of what an object holds; the answer is dropped after an hour, a cluster keeps its newest 20 rows; asked of the cluster again by a new check');

-- The checks of an upgrade before a request for it.
--
--   chosen_machines   the machines checked, as a JSON list of their addresses; NULL for every machine
--   state             pending, checking, ready, failed, expired
--   failure           why it has no answer: a word of a closed list
--   requested_by_*    the actor of the API
--   checked_at        when the hub received the answer
--   expires_at        when the answer is dropped
--   answer            the answer as JSON; NULL before it and after expires_at
--   sent_epoch        the agent session the check was last given to
CREATE TABLE upgrade_checks (
    id                TEXT PRIMARY KEY,
    cluster_id        TEXT NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
    kind              TEXT NOT NULL CHECK (kind IN ('talos', 'kubernetes')),
    to_version        TEXT NOT NULL,
    allow_pre_release BOOLEAN NOT NULL DEFAULT FALSE,
    chosen_machines   TEXT,
    state             TEXT NOT NULL CHECK (state IN ('pending', 'checking', 'ready', 'failed', 'expired')),
    failure           TEXT CHECK (failure IS NULL OR failure IN ('agentLost', 'timedOut', 'superseded')),
    requested_by_kind TEXT NOT NULL,
    requested_by_id   TEXT,
    created_at        INTEGER NOT NULL,
    checked_at        INTEGER,
    expires_at        INTEGER,
    answer            TEXT,
    sent_epoch        INTEGER NOT NULL DEFAULT 0 CHECK (sent_epoch >= 0),
    CHECK ((state = 'failed') = (failure IS NOT NULL)),
    CHECK ((state = 'ready') = (answer IS NOT NULL))
);
CREATE INDEX upgrade_checks_cluster ON upgrade_checks (cluster_id, created_at);

-- accepted_findings: a JSON list of the names of what the version removes and
-- the cluster uses that the caller accepted. leave_manifests: the request ends
-- without the sync of the bootstrap manifests. Both of kind kubernetes only.
ALTER TABLE upgrade_requests ADD COLUMN accepted_findings TEXT NOT NULL DEFAULT '[]';
ALTER TABLE upgrade_requests ADD COLUMN leave_manifests BOOLEAN NOT NULL DEFAULT FALSE;
UPDATE table_classes SET note = note || '; the names of what the version removes and the cluster uses that the caller accepted, and whether the request leaves the bootstrap manifests' WHERE name = 'upgrade_requests';

-- The session epoch in whose Hello the agent said, with upgrade_requests, that
-- it answers checks of upgrades and takes accepted findings; 0 for none.
ALTER TABLE clusters ADD COLUMN agent_upgrade_checks_epoch INTEGER NOT NULL DEFAULT 0;
