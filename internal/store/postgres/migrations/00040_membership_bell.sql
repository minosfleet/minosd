-- +goose Up

-- The PostgreSQL form of internal/store/sqlite/migrations/00040_membership_bell.sql;
-- how the dialects differ is said at the top of 00002_link_bindings.sql.
ALTER TABLE notifications DROP CONSTRAINT notifications_kind_check;
ALTER TABLE notifications ADD CONSTRAINT notifications_kind_check
    CHECK (kind IN ('applyEnded', 'disconnected', 'reconnected', 'goodbye', 'upgradeHeld', 'controlPlaneJoined', 'controlPlaneLeft', 'joinedOnOlderTalos'));

UPDATE table_classes SET note = 'the bell: a closed list of events the hub saw (an apply request ended, a cluster went disconnected or came back, an agent said goodbye, an upgrade request paused on a held drain, a control plane joined or left, a machine joined on an older Talos), by cluster id and kind, never a text or a value of a cluster; the newest 1,000 kept' WHERE name = 'notifications';

UPDATE table_classes SET note = 'history of what agents reported, machines joining and leaving included; the hub''s own record, like the audit log; lost with the hub' WHERE name = 'changes';
