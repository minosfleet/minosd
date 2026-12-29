-- +goose Up

-- The agents of a cluster. A cluster has its agent in one of two forms:
--
--   deployment       today's form: one agent in a Kubernetes Deployment, with
--                    one binding that is not revoked, as before
--   talosContainer   an agent in a container that Talos runs, on every
--                    control plane, each with a binding of its own
--
-- Every binding made before this migration is of the form deployment, made
-- by an attach, with no key recorded: its agent goes on as it did, with the
-- certificate it holds.
--
-- What a binding gains:
--
--   form             the form above; it never changes. The live bindings of
--                    a cluster are all of one form: an attach in the other
--                    form revokes the earlier ones first, in the same write.
--   bound_by         who made it: attach (the owner's attach, through its
--                    link or a join token), owner (the owner's call for one
--                    agent), sibling (the agent holding the cluster's term
--                    sent the request of a new control plane's agent). It
--                    never changes. A binding of the form deployment is
--                    always made by an attach.
--   machine_id       the hub's own id of the machine the agent runs on (the
--                    id the machines cache is keyed by, derived from the
--                    cluster and the machine's address); none in the form
--                    deployment, whose agent moves between nodes, and none
--                    while the machine is not known. It is set once, where it
--                    was not known, and never moved or cleared: an agent on
--                    another machine is another binding. Two bindings may
--                    name one machine (the observing and the managing
--                    container of a control plane). It is not a foreign key:
--                    the machines are a cache, rebuilt from the agent's
--                    reports. No hardware identifier is kept, here or
--                    anywhere in the store: not a UUID, a serial or a MAC.
--   key_fingerprint, prev_key_fingerprint, last_cert, cert_not_before, cert_not_after
--                    the certificate of the agent, all public: the SHA-256,
--                    in lower-case hexadecimal, of the public key (its
--                    SubjectPublicKeyInfo) of the last certificate the hub
--                    issued for the binding (the current key); the same of
--                    the key before it, from the first renewal on (the
--                    previous key); that certificate in PEM, and its
--                    NotBefore and NotAfter in Unix seconds. They are the
--                    rule of keys of an agent that Talos runs: a binding of
--                    the form talosContainer gets them when it is made
--                    active with its first certificate, and has them from
--                    then on. A binding of the form deployment never has
--                    them, neither one made before this migration nor one
--                    made after: today's agent is not held to that rule. A
--                    pending binding has none. The current key, the
--                    certificate and its times are all there or none is; the
--                    previous key is there only beside a current key that
--                    differs from it. A renewal recorded under the current
--                    key replaces them all, the current key becoming the
--                    previous, only with a NotBefore not before the one
--                    recorded and a key that is not the previous one; one
--                    presented under the previous key for the
--                    current key is answered with the certificate kept, and
--                    changes nothing. What the database refuses besides: the
--                    current or the previous key set back to none. It does
--                    not check that a new value comes from a renewal: the
--                    store's queries and the link decide that. No private key
--                    is ever kept.
--
-- The rule of one binding that is not revoked holds for the form deployment
-- only. Revoking a binding ends the cluster's epoch, as before, when the
-- binding is of the form deployment or holds the cluster's session; a
-- binding of the form talosContainer that does not hold it is revoked alone,
-- and the session of another agent goes on.
--
-- The checks of text count bytes and refuse a NUL byte, as in
-- 00002_link_bindings.sql.

UPDATE table_classes SET note = 'attachment records: which agents of a cluster the agent link trusts now, and which ones it refuses for good; for each, its form, who bound it, the hub''s id of its machine, and the last certificate issued for it with the fingerprints of its current and previous keys; public, never a private key, no hardware identifier' WHERE name = 'link_bindings';

INSERT INTO table_classes (name, class, note) VALUES
    ('link_agent_status', 'cache', 'what each agent of a cluster said of itself when it was last heard: its mode, version, image and whether it is ready; rebuilt from the agents, which say it again every 30 seconds');

ALTER TABLE link_bindings ADD COLUMN form TEXT NOT NULL DEFAULT 'deployment'
    CHECK (form IN ('deployment', 'talosContainer'));
ALTER TABLE link_bindings ADD COLUMN bound_by TEXT NOT NULL DEFAULT 'attach'
    CHECK (bound_by IN ('attach', 'owner', 'sibling') AND (form = 'talosContainer' OR bound_by = 'attach'));
ALTER TABLE link_bindings ADD COLUMN machine_id TEXT
    CHECK (machine_id IS NULL OR (form = 'talosContainer' AND typeof(machine_id) = 'text'
                                  AND length(CAST(machine_id AS BLOB)) = 19 AND instr(CAST(machine_id AS BLOB), x'00') = 0
                                  AND substr(machine_id, 1, 3) = 'mc-' AND substr(machine_id, 4) NOT GLOB '*[^0-9a-f]*'));
ALTER TABLE link_bindings ADD COLUMN key_fingerprint TEXT
    CHECK (CASE WHEN key_fingerprint IS NULL THEN form = 'deployment' OR state <> 'active'
                ELSE form = 'talosContainer' AND state <> 'pending' AND typeof(key_fingerprint) = 'text' AND length(CAST(key_fingerprint AS BLOB)) = 64 AND instr(CAST(key_fingerprint AS BLOB), x'00') = 0 AND key_fingerprint NOT GLOB '*[^0-9a-f]*' END);
ALTER TABLE link_bindings ADD COLUMN prev_key_fingerprint TEXT
    CHECK (prev_key_fingerprint IS NULL OR (typeof(prev_key_fingerprint) = 'text' AND length(CAST(prev_key_fingerprint AS BLOB)) = 64 AND instr(CAST(prev_key_fingerprint AS BLOB), x'00') = 0 AND prev_key_fingerprint NOT GLOB '*[^0-9a-f]*'
                                           AND key_fingerprint IS NOT NULL AND prev_key_fingerprint <> key_fingerprint));
ALTER TABLE link_bindings ADD COLUMN last_cert TEXT
    CHECK ((last_cert IS NULL) = (key_fingerprint IS NULL)
           AND (last_cert IS NULL OR (typeof(last_cert) = 'text' AND length(CAST(last_cert AS BLOB)) <= 16384
                                      AND instr(CAST(last_cert AS BLOB), x'00') = 0
                                      AND substr(last_cert, 1, 27) = '-----BEGIN CERTIFICATE-----'
                                      AND instr(last_cert, 'PRIVATE KEY') = 0)));
ALTER TABLE link_bindings ADD COLUMN cert_not_before BIGINT
    CHECK ((cert_not_before IS NULL) = (key_fingerprint IS NULL) AND (cert_not_before IS NULL OR typeof(cert_not_before) = 'integer'));
ALTER TABLE link_bindings ADD COLUMN cert_not_after BIGINT
    CHECK ((cert_not_after IS NULL) = (key_fingerprint IS NULL)
           AND (cert_not_after IS NULL OR (typeof(cert_not_after) = 'integer' AND cert_not_after > cert_not_before)));

-- One binding that is not revoked, for the form deployment only.
DROP INDEX link_bindings_current;
CREATE UNIQUE INDEX link_bindings_current ON link_bindings (cluster_id) WHERE state <> 'revoked' AND form = 'deployment';

-- The live bindings of a cluster are of one form.
-- +goose StatementBegin
CREATE TRIGGER link_bindings_one_form BEFORE INSERT ON link_bindings
WHEN EXISTS (SELECT 1 FROM link_bindings WHERE cluster_id = NEW.cluster_id AND state <> 'revoked' AND form <> NEW.form)
BEGIN
    SELECT RAISE(ABORT, 'the live bindings of a cluster are of one form');
END;
-- +goose StatementEnd

-- As before, and besides: the form and who bound it never change, a key
-- recorded is never set back to none, a machine recorded never changes, and
-- the NotBefore of the certificate recorded never goes back. Two
-- certificates of one second are let in: the times are whole seconds, and two
-- renewals can fall in one.
DROP TRIGGER link_bindings_forward_only;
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
BEGIN
    SELECT RAISE(ABORT, 'a binding only moves forward, and a revoked one is final');
END;
-- +goose StatementEnd

-- A revoked binding ends its cluster's epoch when it is of the form
-- deployment, as before, or when it holds the session.
DROP TRIGGER link_bindings_revoke_ends_epoch;
-- +goose StatementBegin
CREATE TRIGGER link_bindings_revoke_ends_epoch AFTER UPDATE ON link_bindings
WHEN NEW.state = 'revoked' AND OLD.state <> 'revoked'
 AND (NEW.form = 'deployment' OR EXISTS (SELECT 1 FROM link_sessions WHERE cluster_id = NEW.cluster_id AND binding = NEW.binding))
BEGIN
    INSERT OR IGNORE INTO link_sessions (cluster_id, epoch, binding, stream) VALUES (NEW.cluster_id, 0, NULL, NULL);
    UPDATE link_sessions SET epoch = epoch + 1, binding = NULL, stream = NULL WHERE cluster_id = NEW.cluster_id;
END;
-- +goose StatementEnd

-- What each agent said of itself when it was last heard, one row per
-- binding. It is a cache: the agents say it again every 30 seconds, and the
-- hub writes it at most once a minute; losing it loses nothing. It goes with
-- its binding's record. The store writes it only for an active binding, and
-- never for a time before the one it holds.
--
--   heard_at       when the hub last heard the agent, Unix seconds
--   mode           observe or manage, as the agent said it
--   agent_version  the agent's version, as it said it: 1 to 64 bytes
--   agent_image    the agent's image reference, as it said it: 1 to 512 bytes
--   ready          whether the agent said it is ready to take the term
CREATE TABLE link_agent_status (
    binding       TEXT PRIMARY KEY REFERENCES link_bindings (binding) ON DELETE CASCADE,
    heard_at      BIGINT NOT NULL CHECK (typeof(heard_at) = 'integer' AND heard_at >= 0),
    mode          TEXT NOT NULL CHECK (mode IN ('observe', 'manage')),
    agent_version TEXT NOT NULL CHECK (typeof(agent_version) = 'text' AND length(CAST(agent_version AS BLOB)) BETWEEN 1 AND 64
                                       AND instr(CAST(agent_version AS BLOB), x'00') = 0),
    agent_image   TEXT NOT NULL CHECK (typeof(agent_image) = 'text' AND length(CAST(agent_image AS BLOB)) BETWEEN 1 AND 512
                                       AND instr(CAST(agent_image AS BLOB), x'00') = 0),
    ready         BOOLEAN NOT NULL
);
