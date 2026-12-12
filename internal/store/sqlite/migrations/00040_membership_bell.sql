-- +goose Up

-- The bell says when a control plane joins or leaves a cluster, and when a
-- machine joins on a Talos older than every other machine of it: three
-- kinds, with no column of their own. SQLite cannot change a CHECK in
-- place: the table is made again with its rows, its trigger, its index and
-- its sequence, as in 00038.
CREATE TABLE notifications_new (
    seq                INTEGER PRIMARY KEY AUTOINCREMENT,
    natural_key        TEXT NOT NULL UNIQUE,
    at                 INTEGER NOT NULL,
    cluster_id         TEXT NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
    kind               TEXT NOT NULL CHECK (kind IN ('applyEnded', 'disconnected', 'reconnected', 'goodbye', 'upgradeHeld', 'controlPlaneJoined', 'controlPlaneLeft', 'joinedOnOlderTalos')),
    outcome            TEXT CHECK (outcome IS NULL OR outcome IN ('succeeded', 'failed', 'refused', 'stopped', 'canceled')),
    apply_request_id   TEXT,
    upgrade_request_id TEXT,
    CHECK ((kind = 'applyEnded') = (outcome IS NOT NULL)),
    CHECK ((kind = 'applyEnded') = (apply_request_id IS NOT NULL)),
    CHECK ((kind = 'upgradeHeld') = (upgrade_request_id IS NOT NULL))
);
INSERT INTO notifications_new (seq, natural_key, at, cluster_id, kind, outcome, apply_request_id, upgrade_request_id)
    SELECT seq, natural_key, at, cluster_id, kind, outcome, apply_request_id, upgrade_request_id FROM notifications;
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

UPDATE table_classes SET note = 'the bell: a closed list of events the hub saw (an apply request ended, a cluster went disconnected or came back, an agent said goodbye, an upgrade request paused on a held drain, a control plane joined or left, a machine joined on an older Talos), by cluster id and kind, never a text or a value of a cluster; the newest 1,000 kept' WHERE name = 'notifications';

UPDATE table_classes SET note = 'history of what agents reported, machines joining and leaving included; the hub''s own record, like the audit log; lost with the hub' WHERE name = 'changes';
