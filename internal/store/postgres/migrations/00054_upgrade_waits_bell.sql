-- +goose Up

-- The PostgreSQL form of internal/store/sqlite/migrations/00054_upgrade_waits_bell.sql;
-- how the dialects differ is said at the top of 00002_link_bindings.sql.
ALTER TABLE notifications DROP CONSTRAINT notifications_kind_check;
ALTER TABLE notifications ADD CONSTRAINT notifications_kind_check
    CHECK (kind IN ('applyEnded', 'disconnected', 'reconnected', 'goodbye', 'upgradeHeld', 'controlPlaneJoined', 'controlPlaneLeft', 'joinedOnOlderTalos', 'wentBack', 'upgradeWaits'));

UPDATE table_classes SET note = 'the bell: a closed list of events the hub saw (an apply request ended, a cluster went disconnected or came back, an agent said goodbye, an upgrade request paused on a held drain, a control plane joined or left, a machine joined on an older Talos, a cluster went back from the hub''s last upgrade, a description asks for an upgrade), by cluster id and kind, never a text or a value of a cluster; the newest 1,000 kept' WHERE name = 'notifications';
