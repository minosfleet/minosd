-- +goose Up

-- A machine the agent could not compare (it restarts, it does not answer)
-- has no report, and with the report went the mark that a value was changed
-- on it by hand: the next comparison found nothing to tell the change by,
-- and an apply put the intent over it unasked. Its last report is set aside
-- instead, one per machine, until the next comparison takes it over. It is
-- not a report: nothing shows it as how the machine stands.
INSERT INTO table_classes (name, class, note) VALUES
    ('intent_reports_aside', 'cache', 'the last comparison of a machine that could not be compared since: paths, states and marks, as intent_reports; never a value; the next comparison takes it over');

CREATE TABLE intent_reports_aside (
    machine_id     TEXT COLLATE "C" PRIMARY KEY REFERENCES machines (id) ON DELETE CASCADE,
    cluster_id     TEXT COLLATE "C" NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
    intent_version BIGINT NOT NULL CHECK (intent_version >= 1),
    intent_digest  TEXT NOT NULL,
    talos_version  TEXT NOT NULL,
    reported_at    BIGINT NOT NULL,
    paths          TEXT NOT NULL,
    unnamed_extra  BIGINT NOT NULL DEFAULT 0,
    reached        TEXT NOT NULL DEFAULT '',
    values_digest  TEXT NOT NULL DEFAULT ''
);

CREATE INDEX intent_reports_aside_cluster ON intent_reports_aside (cluster_id);
