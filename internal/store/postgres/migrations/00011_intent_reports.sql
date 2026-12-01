-- +goose Up

INSERT INTO table_classes (name, class, note) VALUES
    ('intent_reports', 'cache', 'how each machine stood against a version of its cluster''s intent, as the agent last reported it: field paths of the intent and a state for each, never a value; rebuilt by the agent''s next comparison');

-- The newest report of each machine against its cluster's intent.
--
--   machine_id     the hub's id of the machine: the report goes with the machine
--   intent_version the version of the intent compared against
--   intent_digest  its digest
--   talos_version  the machine's Talos version when compared
--   reported_at    when the hub took the report
--   paths          JSON: [{document, path, state, message?}] in the order of the intent
CREATE TABLE intent_reports (
    machine_id     TEXT COLLATE "C" PRIMARY KEY REFERENCES machines (id) ON DELETE CASCADE,
    cluster_id     TEXT COLLATE "C" NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
    intent_version BIGINT NOT NULL CHECK (intent_version >= 1),
    intent_digest  TEXT NOT NULL,
    talos_version  TEXT NOT NULL,
    reported_at    BIGINT NOT NULL,
    paths          TEXT NOT NULL
);

CREATE INDEX intent_reports_cluster ON intent_reports (cluster_id);
