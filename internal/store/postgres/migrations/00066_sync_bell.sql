-- +goose Up

-- The PostgreSQL form of internal/store/sqlite/migrations/00066_sync_bell.sql;
-- how the dialects differ is said at the top of 00002_link_bindings.sql.
ALTER TABLE notifications ADD COLUMN intent_version BIGINT;
ALTER TABLE notifications ADD COLUMN upgrade_kind TEXT CHECK (upgrade_kind IS NULL OR upgrade_kind IN ('talos', 'kubernetes'));
ALTER TABLE notifications ADD COLUMN from_version TEXT;
ALTER TABLE notifications ADD COLUMN to_version TEXT;
ALTER TABLE notifications DROP CONSTRAINT notifications_kind_check;
ALTER TABLE notifications ADD CONSTRAINT notifications_kind_check
    CHECK (kind IN ('applyEnded', 'disconnected', 'reconnected', 'goodbye', 'upgradeHeld', 'controlPlaneJoined', 'controlPlaneLeft', 'joinedOnOlderTalos', 'wentBack', 'upgradeWaits', 'outOfSync', 'versionWaits'));
ALTER TABLE notifications ADD CONSTRAINT notifications_intent_version_of_kind
    CHECK ((kind = 'versionWaits') = (intent_version IS NOT NULL));
ALTER TABLE notifications ADD CONSTRAINT notifications_upgrade_of_kind
    CHECK (kind = 'upgradeWaits' OR upgrade_kind IS NULL);
ALTER TABLE notifications ADD CONSTRAINT notifications_upgrade_whole
    CHECK ((upgrade_kind IS NULL) = (from_version IS NULL) AND (upgrade_kind IS NULL) = (to_version IS NULL));

UPDATE table_classes SET note = 'the bell: a closed list of events the hub saw (an apply request ended, a cluster went disconnected or came back, an agent said goodbye, an upgrade request paused on a held drain, a control plane joined or left, a machine joined on an older Talos, a cluster went back from the hub''s last upgrade, a description asks for an upgrade, machines changed outside minosd, a version waits for its apply), by cluster id and kind, with version numbers and never a text or a value of a cluster; the newest 1,000 kept' WHERE name = 'notifications';
