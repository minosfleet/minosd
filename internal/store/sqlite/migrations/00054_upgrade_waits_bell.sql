-- +goose Up

-- The bell says when a saved description names a Talos or Kubernetes
-- version newer than a machine of the cluster runs: an upgrade waits for
-- a person. One more kind, with no request of its own. SQLite cannot
-- change a CHECK in place: the table is made again with its rows, its
-- trigger, its index and its sequence, as in 00040.
CREATE TABLE notifications_new (
    seq                INTEGER PRIMARY KEY AUTOINCREMENT,
    natural_key        TEXT NOT NULL UNIQUE,
    at                 INTEGER NOT NULL,
    cluster_id         TEXT NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
    kind               TEXT NOT NULL CHECK (kind IN ('applyEnded', 'disconnected', 'reconnected', 'goodbye', 'upgradeHeld', 'controlPlaneJoined', 'controlPlaneLeft', 'joinedOnOlderTalos', 'wentBack', 'upgradeWaits')),
    outcome            TEXT CHECK (outcome IS NULL OR outcome IN ('succeeded', 'failed', 'refused', 'stopped', 'canceled')),
    apply_request_id   TEXT,
    upgrade_request_id TEXT,
    CHECK ((kind = 'applyEnded') = (outcome IS NOT NULL)),
    CHECK ((kind = 'applyEnded') = (apply_request_id IS NOT NULL)),
    CHECK ((kind IN ('upgradeHeld', 'wentBack')) = (upgrade_request_id IS NOT NULL))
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

UPDATE table_classes SET note = 'the bell: a closed list of events the hub saw (an apply request ended, a cluster went disconnected or came back, an agent said goodbye, an upgrade request paused on a held drain, a control plane joined or left, a machine joined on an older Talos, a cluster went back from the hub''s last upgrade, a description asks for an upgrade), by cluster id and kind, never a text or a value of a cluster; the newest 1,000 kept' WHERE name = 'notifications';
