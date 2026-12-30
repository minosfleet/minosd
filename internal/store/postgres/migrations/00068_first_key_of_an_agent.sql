-- +goose Up

-- The PostgreSQL form of internal/store/sqlite/migrations/00068_first_key_of_an_agent.sql,
-- which says what the column and its rules are for, and what the rows that
-- exist already are given. Besides: the rule that a binding with a current
-- key has a first key is a constraint of the table here, added once the
-- rows that exist have their first key; and the rule of a binding that only
-- moves forward is switched off while they are given it, as it refuses any
-- update of a revoked row.

UPDATE table_classes SET note = 'attachment records: which agents of a cluster the agent link trusts now, and which ones it refuses for good; for each, its form, who bound it, the hub''s id of its machine, and the last certificate issued for it with the fingerprints of its first, current and previous keys; public, never a private key, no hardware identifier' WHERE name = 'link_bindings';

ALTER TABLE link_bindings ADD COLUMN first_key_fingerprint TEXT COLLATE "C";

ALTER TABLE link_bindings DISABLE TRIGGER link_bindings_forward_only;
UPDATE link_bindings SET first_key_fingerprint = COALESCE(prev_key_fingerprint, key_fingerprint)
WHERE form = 'talosContainer' AND key_fingerprint IS NOT NULL;
ALTER TABLE link_bindings ENABLE TRIGGER link_bindings_forward_only;

ALTER TABLE link_bindings ADD CONSTRAINT link_bindings_first_key_fingerprint_check
    CHECK ((first_key_fingerprint IS NULL) = (key_fingerprint IS NULL)
           AND (first_key_fingerprint IS NULL OR (octet_length(first_key_fingerprint) = 64 AND first_key_fingerprint !~ '[^0-9a-f]'
                                                 AND (prev_key_fingerprint IS NOT NULL OR first_key_fingerprint = key_fingerprint))));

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
       OR (OLD.cert_not_before IS NOT NULL AND NEW.cert_not_before < OLD.cert_not_before)
       OR (OLD.first_key_fingerprint IS NOT NULL AND NEW.first_key_fingerprint IS DISTINCT FROM OLD.first_key_fingerprint) THEN
        RAISE EXCEPTION 'a binding only moves forward, and a revoked one is final';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
