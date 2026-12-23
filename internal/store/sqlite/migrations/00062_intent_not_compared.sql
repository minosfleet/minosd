-- +goose Up

-- A machine the agent could not compare looked the same as one it had not
-- reached yet, for good: nothing said that waiting would not help. The
-- agent says why, and the hub keeps it with the version it was said of and
-- since when. The machine's next comparison removes it.
INSERT INTO table_classes (name, class, note) VALUES
    ('intent_not_compared', 'cache', 'why the agent could not compare a machine with a version of its cluster''s intent, and since when: a reason of a fixed list, never a path or a value; the next comparison removes it');

CREATE TABLE intent_not_compared (
    machine_id     TEXT PRIMARY KEY REFERENCES machines (id) ON DELETE CASCADE,
    cluster_id     TEXT NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
    intent_version INTEGER NOT NULL CHECK (intent_version >= 1),
    reason         TEXT NOT NULL CHECK (reason <> ''),
    since          INTEGER NOT NULL
);

CREATE INDEX intent_not_compared_cluster ON intent_not_compared (cluster_id);
