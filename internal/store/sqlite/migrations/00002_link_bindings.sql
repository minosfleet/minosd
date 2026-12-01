-- +goose Up

INSERT INTO table_classes (name, class, note) VALUES
    ('link_bindings',     'minosd-owned', 'attachment records: which attach of a cluster the agent link trusts now, and which ones it refuses for good'),
    ('link_stream_marks', 'minosd-owned', 'attachment records: the highest position ever committed for each stream of a binding; not history, never trimmed'),
    ('link_ca',           'minosd-owned', 'the SHA-256 fingerprint of the certificate of the link CA this hub runs with; public, not the key');

-- Which link CA this store belongs to: the fingerprint of the CA's
-- certificate, recorded when the hub creates the CA or first loads one. The
-- hub does not start with CA files that do not match it, or without them.
-- One row at most. The database refuses an UPDATE of it and a second row;
-- deleting the row is how an operator starts over with a new CA, on
-- purpose. It does not stop raw SQL that replaces the row (INSERT OR
-- REPLACE, or DELETE then INSERT): the store's interface has no method that
-- does either, and whoever can run SQL on the store can also delete the row.
--
-- The checks of text in this file count bytes, not characters, and refuse a
-- NUL byte: SQLite's length() and GLOB stop at the first NUL of a text
-- value, so that "32 characters, all hexadecimal" alone would let any bytes
-- follow a NUL.
CREATE TABLE link_ca (
    id          INTEGER PRIMARY KEY CHECK (id = 1),
    fingerprint TEXT NOT NULL CHECK (typeof(fingerprint) = 'text' AND length(CAST(fingerprint AS BLOB)) = 64
                                     AND instr(CAST(fingerprint AS BLOB), x'00') = 0 AND fingerprint NOT GLOB '*[^0-9a-f]*'),
    recorded_at BIGINT NOT NULL
);

-- +goose StatementBegin
CREATE TRIGGER link_ca_no_update BEFORE UPDATE ON link_ca
BEGIN
    SELECT RAISE(ABORT, 'the recorded link CA is not updated');
END;
-- +goose StatementEnd

-- One row per attach of a cluster. A binding is 128 random bits in
-- hexadecimal; it is in the agent's certificate and is not a secret.
--
--   pending  made by an attach; no certificate of it exists yet
--   active   the join issued a certificate: the one binding the link serves
--   revoked  detached, or replaced by a new attach; final
--
-- A row goes only with its cluster's record.
--
-- What the database refuses, also to a statement that goes around the
-- store's interface: a binding that is not 32 lower-case hexadecimal
-- digits; a row inserted in another state than pending; a second binding
-- of a cluster that is not revoked; an UPDATE of a revoked row; an UPDATE
-- that moves a binding to another cluster, renames it or takes an active
-- one back to pending. What it does not refuse: a caller with raw SQL can
-- delete a row and insert it again (DELETE then INSERT, or INSERT OR
-- REPLACE), and a revoked binding is then pending anew. Nothing in the hub
-- does that; the store's interface has no such method.
CREATE TABLE link_bindings (
    binding    TEXT PRIMARY KEY CHECK (typeof(binding) = 'text' AND length(CAST(binding AS BLOB)) = 32
                                    AND instr(CAST(binding AS BLOB), x'00') = 0 AND binding NOT GLOB '*[^0-9a-f]*'),
    cluster_id TEXT NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
    state      TEXT NOT NULL CHECK (state IN ('pending', 'active', 'revoked')),
    created_at BIGINT NOT NULL,
    revoked_at BIGINT,
    CHECK ((state = 'revoked') = (revoked_at IS NOT NULL))
);
CREATE INDEX link_bindings_cluster ON link_bindings (cluster_id);

-- A cluster has at most one binding that is not revoked: a new attach must
-- revoke the one before it in the same transaction.
CREATE UNIQUE INDEX link_bindings_current ON link_bindings (cluster_id) WHERE state <> 'revoked';

-- +goose StatementBegin
CREATE TRIGGER link_bindings_start_pending BEFORE INSERT ON link_bindings
WHEN NEW.state <> 'pending'
BEGIN
    SELECT RAISE(ABORT, 'a binding starts pending');
END;
-- +goose StatementEnd

-- An UPDATE cannot undo a detach: see the list above.
-- +goose StatementBegin
CREATE TRIGGER link_bindings_forward_only BEFORE UPDATE ON link_bindings
WHEN OLD.state = 'revoked'
  OR NEW.binding <> OLD.binding
  OR NEW.cluster_id <> OLD.cluster_id
  OR NEW.created_at <> OLD.created_at
  OR (OLD.state = 'active' AND NEW.state = 'pending')
BEGIN
    SELECT RAISE(ABORT, 'a binding only moves forward, and a revoked one is final');
END;
-- +goose StatementEnd

-- For every stream of a binding, the highest position ever committed for
-- it, by a snapshot or by a delta. The rule against snapshots that go back
-- reads this, never the history, which retention trims. A mark goes only
-- with the record of its binding.
--
-- A stream is named by the agent, at random. Its name is text of 1 to 64
-- bytes without a NUL, which holds 256 bits in hexadecimal: a binding collects one
-- row per stream for as long as its record lives, and an agent must not be
-- able to make those rows large.
--
-- A mark is created or raised only for a binding that is active: nothing is
-- taken of a pending or a revoked one. The marks a binding had when it was
-- revoked stay. As above, raw SQL that deletes and inserts is not stopped.
CREATE TABLE link_stream_marks (
    binding TEXT NOT NULL REFERENCES link_bindings (binding) ON DELETE CASCADE,
    stream  TEXT NOT NULL CHECK (typeof(stream) = 'text' AND length(CAST(stream AS BLOB)) BETWEEN 1 AND 64
                                 AND instr(CAST(stream AS BLOB), x'00') = 0),
    mark    BIGINT NOT NULL CHECK (mark >= 0),
    PRIMARY KEY (binding, stream)
);

-- +goose StatementBegin
CREATE TRIGGER link_stream_marks_never_down BEFORE UPDATE ON link_stream_marks
WHEN NEW.mark < OLD.mark OR NEW.binding <> OLD.binding OR NEW.stream <> OLD.stream
BEGIN
    SELECT RAISE(ABORT, 'a mark never goes down');
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER link_stream_marks_active_insert BEFORE INSERT ON link_stream_marks
WHEN (SELECT state FROM link_bindings WHERE binding = NEW.binding) IS NOT 'active'
BEGIN
    SELECT RAISE(ABORT, 'a mark is taken only for an active binding');
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER link_stream_marks_active_update BEFORE UPDATE ON link_stream_marks
WHEN (SELECT state FROM link_bindings WHERE binding = NEW.binding) IS NOT 'active'
BEGIN
    SELECT RAISE(ABORT, 'a mark is taken only for an active binding');
END;
-- +goose StatementEnd
