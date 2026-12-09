-- +goose Up

-- A pause on a held drain has no time bound: the request waits for a
-- caller. So that it is seen, the request says since when it is paused,
-- and the bell says that it paused.
--
-- upgrade_requests.paused_at: when the hub first took the agent's report
-- of the pause the request is in (microseconds); NULL while not paused.
--
-- notifications: the kind upgradeHeld, with upgrade_request_id, the
-- request; no foreign key, as apply_request_id. SQLite cannot change a
-- CHECK in place: the table is made again with its rows, its trigger, its
-- index and its sequence, so that no number is given twice.
ALTER TABLE upgrade_requests ADD COLUMN paused_at INTEGER;

CREATE TABLE notifications_new (
    seq                INTEGER PRIMARY KEY AUTOINCREMENT,
    natural_key        TEXT NOT NULL UNIQUE,
    at                 INTEGER NOT NULL,
    cluster_id         TEXT NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
    kind               TEXT NOT NULL CHECK (kind IN ('applyEnded', 'disconnected', 'reconnected', 'goodbye', 'upgradeHeld')),
    outcome            TEXT CHECK (outcome IS NULL OR outcome IN ('succeeded', 'failed', 'refused', 'stopped', 'canceled')),
    apply_request_id   TEXT,
    upgrade_request_id TEXT,
    CHECK ((kind = 'applyEnded') = (outcome IS NOT NULL)),
    CHECK ((kind = 'applyEnded') = (apply_request_id IS NOT NULL)),
    CHECK ((kind = 'upgradeHeld') = (upgrade_request_id IS NOT NULL))
);
INSERT INTO notifications_new (seq, natural_key, at, cluster_id, kind, outcome, apply_request_id)
    SELECT seq, natural_key, at, cluster_id, kind, outcome, apply_request_id FROM notifications;
-- The sequence goes on from the old table's, which may stand above every
-- row kept (the newest rows went with their cluster).
INSERT INTO sqlite_sequence (name, seq) SELECT 'notifications_new', 0
    WHERE NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name = 'notifications_new');
UPDATE sqlite_sequence SET seq = max(seq, coalesce((SELECT s.seq FROM sqlite_sequence AS s WHERE s.name = 'notifications'), 0))
    WHERE name = 'notifications_new';
DROP TABLE notifications;
ALTER TABLE notifications_new RENAME TO notifications;
CREATE INDEX notifications_cluster ON notifications (cluster_id);

-- +goose StatementBegin
CREATE TRIGGER notifications_no_update BEFORE UPDATE ON notifications
BEGIN
    SELECT RAISE(ABORT, 'a notification is not updated');
END;
-- +goose StatementEnd

UPDATE table_classes SET note = 'the bell: a closed list of events the hub saw (an apply request ended, a cluster went disconnected or came back, an agent said goodbye, an upgrade request paused on a held drain), by cluster id and kind, never a text or a value of a cluster; the newest 1,000 kept' WHERE name = 'notifications';
