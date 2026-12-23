-- +goose Up

-- A machine the agent could not compare looked the same as one it had not
-- reached yet, for good: nothing said that waiting would not help. The
-- agent says why, and the hub keeps it with the version it was said of and
-- since when. The machine's next comparison removes it.
INSERT INTO table_classes (name, class, note) VALUES
    ('intent_not_compared', 'cache', 'why the agent could not compare a machine with a version of its cluster''s intent, and since when: a reason of a fixed list, never a path or a value; the next comparison removes it');

CREATE TABLE intent_not_compared (
    machine_id     TEXT COLLATE "C" PRIMARY KEY REFERENCES machines (id) ON DELETE CASCADE,
    cluster_id     TEXT COLLATE "C" NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
    intent_version BIGINT NOT NULL CHECK (intent_version >= 1),
    reason         TEXT NOT NULL CHECK (reason <> ''),
    since          BIGINT NOT NULL
);

CREATE INDEX intent_not_compared_cluster ON intent_not_compared (cluster_id);
