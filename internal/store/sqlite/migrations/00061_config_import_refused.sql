-- +goose Up

-- An import whose read the hub refused twice fails readRefused. SQLite
-- cannot change a CHECK in place: the table is made again with its rows and
-- its index, as in 00055. Nothing else refers to it. The columns are
-- described in 00041 and 00057.
CREATE TABLE config_imports_new (
    id                TEXT PRIMARY KEY,
    cluster_id        TEXT NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
    state             TEXT NOT NULL CHECK (state IN ('pending', 'reading', 'ready', 'failed', 'expired')),
    failure           TEXT CHECK (failure IS NULL OR failure IN ('importForbidden', 'agentTooOld', 'agentLost', 'noMachineRead', 'tooLarge', 'readRefused')),
    machine_ids       TEXT,
    machines          TEXT NOT NULL DEFAULT '[]',
    requested_by_kind TEXT NOT NULL,
    requested_by_id   TEXT,
    created_at        INTEGER NOT NULL,
    read_at           INTEGER,
    expires_at        INTEGER,
    reading           TEXT,
    sent_epoch        INTEGER NOT NULL DEFAULT 0 CHECK (sent_epoch >= 0),
    contract          TEXT NOT NULL DEFAULT '' CHECK (length(contract) <= 8),
    CHECK ((state = 'failed') = (failure IS NOT NULL)),
    CHECK (state IN ('ready') OR reading IS NULL)
);
INSERT INTO config_imports_new (id, cluster_id, state, failure, machine_ids, machines, requested_by_kind, requested_by_id, created_at, read_at, expires_at, reading, sent_epoch, contract)
    SELECT id, cluster_id, state, failure, machine_ids, machines, requested_by_kind, requested_by_id, created_at, read_at, expires_at, reading, sent_epoch, contract FROM config_imports;
DROP TABLE config_imports;
ALTER TABLE config_imports_new RENAME TO config_imports;
CREATE INDEX config_imports_cluster ON config_imports (cluster_id, created_at);
