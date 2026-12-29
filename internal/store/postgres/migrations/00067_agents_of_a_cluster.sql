-- +goose Up

-- The PostgreSQL form of internal/store/sqlite/migrations/00067_agents_of_a_cluster.sql,
-- which says what each column and rule is for; how the dialects differ is
-- said at the top of 00002_link_bindings.sql. Besides: a check that names
-- other columns than its own is a constraint of the table here, one for
-- each column, as SQLite counts them; and the trigger that keeps the live
-- bindings of a cluster of one form locks the cluster's row first, so that
-- two writes around the store's interface cannot each insert a binding of
-- another form.

UPDATE table_classes SET note = 'attachment records: which agents of a cluster the agent link trusts now, and which ones it refuses for good; for each, its form, who bound it, the hub''s id of its machine, and the last certificate issued for it with the fingerprints of its current and previous keys; public, never a private key, no hardware identifier' WHERE name = 'link_bindings';

INSERT INTO table_classes (name, class, note) VALUES
    ('link_agent_status', 'cache', 'what each agent of a cluster said of itself when it was last heard: its mode, version, image and whether it is ready; rebuilt from the agents, which say it again every 30 seconds');

ALTER TABLE link_bindings ADD COLUMN form TEXT NOT NULL DEFAULT 'deployment'
    CHECK (form IN ('deployment', 'talosContainer'));
ALTER TABLE link_bindings ADD COLUMN bound_by TEXT NOT NULL DEFAULT 'attach'
    CHECK (bound_by IN ('attach', 'owner', 'sibling') AND (form = 'talosContainer' OR bound_by = 'attach'));
ALTER TABLE link_bindings ADD COLUMN machine_id TEXT COLLATE "C";
ALTER TABLE link_bindings ADD CONSTRAINT link_bindings_machine_id_check
    CHECK (machine_id IS NULL OR (form = 'talosContainer' AND machine_id ~ '^mc-[0-9a-f]{16}$' AND octet_length(machine_id) = 19));
ALTER TABLE link_bindings ADD COLUMN key_fingerprint TEXT COLLATE "C";
ALTER TABLE link_bindings ADD CONSTRAINT link_bindings_key_fingerprint_check
    CHECK (CASE WHEN key_fingerprint IS NULL THEN form = 'deployment' OR state <> 'active'
                ELSE form = 'talosContainer' AND state <> 'pending' AND octet_length(key_fingerprint) = 64
                     AND key_fingerprint !~ '[^0-9a-f]' END);
ALTER TABLE link_bindings ADD COLUMN prev_key_fingerprint TEXT COLLATE "C";
ALTER TABLE link_bindings ADD CONSTRAINT link_bindings_prev_key_fingerprint_check
    CHECK (prev_key_fingerprint IS NULL OR (octet_length(prev_key_fingerprint) = 64 AND prev_key_fingerprint !~ '[^0-9a-f]'
                                           AND key_fingerprint IS NOT NULL AND prev_key_fingerprint <> key_fingerprint));
ALTER TABLE link_bindings ADD COLUMN last_cert TEXT;
ALTER TABLE link_bindings ADD CONSTRAINT link_bindings_last_cert_check
    CHECK ((last_cert IS NULL) = (key_fingerprint IS NULL)
           AND (last_cert IS NULL OR (octet_length(last_cert) <= 16384 AND starts_with(last_cert, '-----BEGIN CERTIFICATE-----')
                                      AND strpos(last_cert, 'PRIVATE KEY') = 0)));
ALTER TABLE link_bindings ADD COLUMN cert_not_before BIGINT;
ALTER TABLE link_bindings ADD CONSTRAINT link_bindings_cert_not_before_check
    CHECK ((cert_not_before IS NULL) = (key_fingerprint IS NULL));
ALTER TABLE link_bindings ADD COLUMN cert_not_after BIGINT;
ALTER TABLE link_bindings ADD CONSTRAINT link_bindings_cert_not_after_check
    CHECK ((cert_not_after IS NULL) = (key_fingerprint IS NULL) AND (cert_not_after IS NULL OR cert_not_after > cert_not_before));

DROP INDEX link_bindings_current;
CREATE UNIQUE INDEX link_bindings_current ON link_bindings (cluster_id) WHERE state <> 'revoked' AND form = 'deployment';

-- +goose StatementBegin
CREATE FUNCTION link_bindings_one_form() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM 1 FROM clusters WHERE id = NEW.cluster_id FOR UPDATE;
    IF EXISTS (SELECT 1 FROM link_bindings WHERE cluster_id = NEW.cluster_id AND state <> 'revoked' AND form <> NEW.form) THEN
        RAISE EXCEPTION 'the live bindings of a cluster are of one form';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER link_bindings_one_form BEFORE INSERT ON link_bindings
    FOR EACH ROW EXECUTE FUNCTION link_bindings_one_form();

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION link_bindings_forward_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.state = 'revoked'
       OR NEW.binding <> OLD.binding
       OR NEW.cluster_id <> OLD.cluster_id
       OR NEW.created_at <> OLD.created_at
       OR (OLD.state = 'active' AND NEW.state = 'pending')
       OR NEW.form <> OLD.form
       OR NEW.bound_by <> OLD.bound_by
       OR (OLD.key_fingerprint IS NOT NULL AND NEW.key_fingerprint IS NULL)
       OR (OLD.prev_key_fingerprint IS NOT NULL AND NEW.prev_key_fingerprint IS NULL)
       OR (OLD.machine_id IS NOT NULL AND NEW.machine_id IS DISTINCT FROM OLD.machine_id)
       OR (OLD.cert_not_before IS NOT NULL AND NEW.cert_not_before < OLD.cert_not_before) THEN
        RAISE EXCEPTION 'a binding only moves forward, and a revoked one is final';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION link_bindings_revoke_ends_epoch() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.state = 'revoked' AND OLD.state <> 'revoked'
       AND (NEW.form = 'deployment'
            OR EXISTS (SELECT 1 FROM link_sessions WHERE cluster_id = NEW.cluster_id AND binding = NEW.binding)) THEN
        INSERT INTO link_sessions (cluster_id, epoch, binding, stream) VALUES (NEW.cluster_id, 0, NULL, NULL)
            ON CONFLICT (cluster_id) DO NOTHING;
        UPDATE link_sessions SET epoch = epoch + 1, binding = NULL, stream = NULL WHERE cluster_id = NEW.cluster_id;
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

CREATE TABLE link_agent_status (
    binding       TEXT COLLATE "C" PRIMARY KEY REFERENCES link_bindings (binding) ON DELETE CASCADE,
    heard_at      BIGINT NOT NULL CHECK (heard_at >= 0),
    mode          TEXT NOT NULL CHECK (mode IN ('observe', 'manage')),
    agent_version TEXT NOT NULL CHECK (octet_length(agent_version) BETWEEN 1 AND 64),
    agent_image   TEXT NOT NULL CHECK (octet_length(agent_image) BETWEEN 1 AND 512),
    ready         BOOLEAN NOT NULL
);
