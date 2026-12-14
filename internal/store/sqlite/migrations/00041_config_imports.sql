-- +goose Up

INSERT INTO table_classes (name, class, note) VALUES
    ('config_imports', 'cache', 'the machines'' configurations a cluster''s agent read on an operator''s request for a config import, after Talos''s own redaction, with the cluster''s identity marked and the images upgrades own left out; the values are dropped an hour after the read, a cluster keeps its newest 20 rows; read again from the cluster by importing again');

-- The config imports of a cluster.
--
--   state             pending, reading, ready, failed, expired
--   failure           why it failed: a word of a closed list
--   machine_ids       the machines asked for, as a JSON list of ids; NULL for every machine
--   machines          each machine asked for and whether it was read, as JSON (empty list before the read)
--   requested_by_*    the actor of the API
--   read_at           when the hub received the read
--   expires_at        when the values are dropped
--   reading           the values: per machine its role, its configuration text and the image fields
--                     left out, as JSON; NULL before the read and after expires_at
--   sent_epoch        the agent session the import was offered in: offered in one session only
CREATE TABLE config_imports (
    id                TEXT PRIMARY KEY,
    cluster_id        TEXT NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
    state             TEXT NOT NULL CHECK (state IN ('pending', 'reading', 'ready', 'failed', 'expired')),
    failure           TEXT CHECK (failure IS NULL OR failure IN ('importForbidden', 'agentTooOld', 'agentLost', 'noMachineRead', 'tooLarge')),
    machine_ids       TEXT,
    machines          TEXT NOT NULL DEFAULT '[]',
    requested_by_kind TEXT NOT NULL,
    requested_by_id   TEXT,
    created_at        INTEGER NOT NULL,
    read_at           INTEGER,
    expires_at        INTEGER,
    reading           TEXT,
    sent_epoch        INTEGER NOT NULL DEFAULT 0 CHECK (sent_epoch >= 0),
    CHECK ((state = 'failed') = (failure IS NOT NULL)),
    CHECK (state IN ('ready') OR reading IS NULL)
);
CREATE INDEX config_imports_cluster ON config_imports (cluster_id, created_at);

-- What the cluster's agent said of config imports in its last Hello:
--   agent_config_import_epoch  the session epoch in whose Hello the agent said it reads
--                              config imports; 0 when its last Hello did not
--   agent_config_import        the owner's setting the agent said: allowed or forbidden;
--                              '' when its last Hello said none
ALTER TABLE clusters ADD COLUMN agent_config_import_epoch INTEGER NOT NULL DEFAULT 0 CHECK (agent_config_import_epoch >= 0);
ALTER TABLE clusters ADD COLUMN agent_config_import TEXT NOT NULL DEFAULT '' CHECK (agent_config_import IN ('', 'allowed', 'forbidden'));

-- How an intent's text and layers are read: patches over each machine's
-- configuration (every intent before config imports), or the machines'
-- whole configuration, saved from an import.
ALTER TABLE cluster_intents ADD COLUMN form TEXT NOT NULL DEFAULT 'patches' CHECK (form IN ('patches', 'whole'));
ALTER TABLE cluster_intent_history ADD COLUMN form TEXT NOT NULL DEFAULT 'patches' CHECK (form IN ('patches', 'whole'));
