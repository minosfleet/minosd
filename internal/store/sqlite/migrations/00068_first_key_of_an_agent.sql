-- +goose Up

-- The first key of each agent that Talos runs. A binding of the form
-- talosContainer remembers three keys: the current and the previous one
-- (00067_agents_of_a_cluster.sql), and from here the first one it was bound
-- with:
--
--   first_key_fingerprint   the SHA-256, in lower-case hexadecimal, of the
--                           public key (its SubjectPublicKeyInfo) of the
--                           first certificate the hub issued for the
--                           binding. It is public and of one size: one key,
--                           not a history. A binding gets it when it is made
--                           active with its first certificate, the same as
--                           its current key then; it never changes and is
--                           never set back to none, also when the binding is
--                           revoked. A binding that has a current key has a
--                           first key; one that has none (pending, today's
--                           form, or revoked before it was active) has
--                           none. While a binding has no previous key, its
--                           first key is its current key.
--
-- The hub refuses to bind a key that is the first, the current or the
-- previous key of any binding of the cluster, live or revoked: an agent's
-- first request, left in its directory and sent again after it renewed
-- twice, is not made a second agent beside the first.
--
-- The rows of the form talosContainer that exist already get, as their
-- first key, their previous key when they have one, else their current
-- key. The keys before the previous one were never kept: for a binding
-- that renewed twice or more before this migration, the key so recorded is
-- not the one it was bound with. Rows of today's form, and rows without a
-- key, get none.
--
-- That a binding with a current key has a first key is held by the trigger
-- below on every update: SQLite tests a check of an added column against
-- the rows already there, before they could be given a value. No insert
-- can carry a key (a binding starts pending, 00002_link_bindings.sql).

UPDATE table_classes SET note = 'attachment records: which agents of a cluster the agent link trusts now, and which ones it refuses for good; for each, its form, who bound it, the hub''s id of its machine, and the last certificate issued for it with the fingerprints of its first, current and previous keys; public, never a private key, no hardware identifier' WHERE name = 'link_bindings';

ALTER TABLE link_bindings ADD COLUMN first_key_fingerprint TEXT
    CHECK (first_key_fingerprint IS NULL OR (typeof(first_key_fingerprint) = 'text' AND length(CAST(first_key_fingerprint AS BLOB)) = 64
                                            AND instr(CAST(first_key_fingerprint AS BLOB), x'00') = 0 AND first_key_fingerprint NOT GLOB '*[^0-9a-f]*'
                                            AND key_fingerprint IS NOT NULL
                                            AND (prev_key_fingerprint IS NOT NULL OR first_key_fingerprint = key_fingerprint)));

-- The rule of a binding that only moves forward refuses any update of a
-- revoked row: it is taken away while the rows that exist are given their
-- first key, and put back with the first key in it.
DROP TRIGGER link_bindings_forward_only;

UPDATE link_bindings SET first_key_fingerprint = COALESCE(prev_key_fingerprint, key_fingerprint)
WHERE form = 'talosContainer' AND key_fingerprint IS NOT NULL;

-- As in 00067_agents_of_a_cluster.sql, and besides: a first key recorded
-- never changes and is never set back to none, and a binding given a
-- current key has a first key.
-- +goose StatementBegin
CREATE TRIGGER link_bindings_forward_only BEFORE UPDATE ON link_bindings
WHEN OLD.state = 'revoked'
  OR NEW.binding <> OLD.binding
  OR NEW.cluster_id <> OLD.cluster_id
  OR NEW.created_at <> OLD.created_at
  OR (OLD.state = 'active' AND NEW.state = 'pending')
  OR NEW.form <> OLD.form
  OR NEW.bound_by <> OLD.bound_by
  OR (OLD.key_fingerprint IS NOT NULL AND NEW.key_fingerprint IS NULL)
  OR (OLD.prev_key_fingerprint IS NOT NULL AND NEW.prev_key_fingerprint IS NULL)
  OR (OLD.machine_id IS NOT NULL AND NEW.machine_id IS NOT OLD.machine_id)
  OR (OLD.cert_not_before IS NOT NULL AND NEW.cert_not_before < OLD.cert_not_before)
  OR (OLD.first_key_fingerprint IS NOT NULL AND NEW.first_key_fingerprint IS NOT OLD.first_key_fingerprint)
  OR (NEW.key_fingerprint IS NOT NULL AND NEW.first_key_fingerprint IS NULL)
BEGIN
    SELECT RAISE(ABORT, 'a binding only moves forward, and a revoked one is final');
END;
-- +goose StatementEnd
