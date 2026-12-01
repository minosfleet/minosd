-- +goose Up

-- The PostgreSQL form of internal/store/sqlite/migrations/00002_link_bindings.sql:
-- the same tables, classes, keys and triggers, and the same rules held by the
-- database. Where the dialects differ:
--
--   - A column has the type it is declared with, so the checks of SQLite's
--     typeof() are the column types here.
--   - octet_length() counts bytes, as the SQLite checks do.
--   - A text value cannot hold a NUL byte: the server refuses one in any
--     text it is given ("The character with the code zero cannot be stored",
--     the PostgreSQL documentation, Character Types). The SQLite checks for
--     a NUL have no counterpart here.
--   - A trigger runs a PL/pgSQL function, which raises with the message of
--     the SQLite trigger. A raise ends the transaction, where SQLite's
--     RAISE(ABORT) ends only the statement; the store rolls back a write
--     that failed in either.
--   - Text keys are COLLATE "C", like the keys they refer to.

INSERT INTO table_classes (name, class, note) VALUES
    ('link_bindings',     'minosd-owned', 'attachment records: which attach of a cluster the agent link trusts now, and which ones it refuses for good'),
    ('link_stream_marks', 'minosd-owned', 'attachment records: the highest position ever committed for each stream of a binding; not history, never trimmed'),
    ('link_ca',           'minosd-owned', 'the SHA-256 fingerprint of the certificate of the link CA this hub runs with; public, not the key');

-- Which link CA this store belongs to: the fingerprint of the CA's
-- certificate, recorded when the hub creates the CA or first loads one. The
-- hub does not start with CA files that do not match it, or without them.
-- One row at most. The database refuses an UPDATE of it and a second row;
-- deleting the row is how an operator starts over with a new CA, on
-- purpose. It does not stop raw SQL that replaces the row (DELETE then
-- INSERT): the store's interface has no method that does that, and whoever
-- can run SQL on the store can also delete the row.
--
-- id is BIGINT because SQLite's INTEGER is a 64-bit integer.
CREATE TABLE link_ca (
    id          BIGINT PRIMARY KEY CHECK (id = 1),
    fingerprint TEXT NOT NULL CHECK (octet_length(fingerprint) = 64 AND fingerprint !~ '[^0-9a-f]'),
    recorded_at BIGINT NOT NULL
);

-- +goose StatementBegin
CREATE FUNCTION link_ca_no_update() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'the recorded link CA is not updated';
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER link_ca_no_update BEFORE UPDATE ON link_ca
    FOR EACH ROW EXECUTE FUNCTION link_ca_no_update();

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
-- delete a row and insert it again (DELETE then INSERT), and a revoked
-- binding is then pending anew. Nothing in the hub does that; the store's
-- interface has no such method.
CREATE TABLE link_bindings (
    binding    TEXT COLLATE "C" PRIMARY KEY CHECK (octet_length(binding) = 32 AND binding !~ '[^0-9a-f]'),
    cluster_id TEXT COLLATE "C" NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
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
CREATE FUNCTION link_bindings_start_pending() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.state <> 'pending' THEN
        RAISE EXCEPTION 'a binding starts pending';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER link_bindings_start_pending BEFORE INSERT ON link_bindings
    FOR EACH ROW EXECUTE FUNCTION link_bindings_start_pending();

-- An UPDATE cannot undo a detach: see the list above.
-- +goose StatementBegin
CREATE FUNCTION link_bindings_forward_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.state = 'revoked'
       OR NEW.binding <> OLD.binding
       OR NEW.cluster_id <> OLD.cluster_id
       OR NEW.created_at <> OLD.created_at
       OR (OLD.state = 'active' AND NEW.state = 'pending') THEN
        RAISE EXCEPTION 'a binding only moves forward, and a revoked one is final';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER link_bindings_forward_only BEFORE UPDATE ON link_bindings
    FOR EACH ROW EXECUTE FUNCTION link_bindings_forward_only();

-- For every stream of a binding, the highest position ever committed for
-- it, by a snapshot or by a delta. The rule against snapshots that go back
-- reads this, never the history, which retention trims. A mark goes only
-- with the record of its binding.
--
-- A stream is named by the agent, at random. Its name is text of 1 to 64
-- bytes (without a NUL, which text cannot hold), which holds 256 bits in
-- hexadecimal: a binding collects one row per stream for as long as its
-- record lives, and an agent must not be able to make those rows large.
--
-- A mark is created or raised only for a binding that is active: nothing is
-- taken of a pending or a revoked one. The marks a binding had when it was
-- revoked stay. As above, raw SQL that deletes and inserts is not stopped.
CREATE TABLE link_stream_marks (
    binding TEXT COLLATE "C" NOT NULL REFERENCES link_bindings (binding) ON DELETE CASCADE,
    stream  TEXT COLLATE "C" NOT NULL CHECK (octet_length(stream) BETWEEN 1 AND 64),
    mark    BIGINT NOT NULL CHECK (mark >= 0),
    PRIMARY KEY (binding, stream)
);

-- +goose StatementBegin
CREATE FUNCTION link_stream_marks_never_down() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.mark < OLD.mark OR NEW.binding <> OLD.binding OR NEW.stream <> OLD.stream THEN
        RAISE EXCEPTION 'a mark never goes down';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER link_stream_marks_never_down BEFORE UPDATE ON link_stream_marks
    FOR EACH ROW EXECUTE FUNCTION link_stream_marks_never_down();

-- One function serves the INSERT and the UPDATE: a subquery cannot be in
-- the WHEN of a PostgreSQL trigger, so the condition is in the function.
-- No row of the binding reads as NULL, which is not 'active'.
--
-- The binding's row is read FOR SHARE. The hub's writes take turns under
-- its write lock, but a statement that goes around the store does not, and
-- at READ COMMITTED a plain read would see the binding as it was before a
-- revoke that is not committed yet. FOR SHARE waits for such a revoke and
-- reads the row as it committed; a revoke that comes later waits until
-- this transaction ends. SQLite has one writer at a time and needs neither.
-- The same holds for the other functions that read link_bindings.
-- +goose StatementBegin
CREATE FUNCTION link_stream_marks_active() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    st TEXT;
BEGIN
    SELECT state INTO st FROM link_bindings WHERE binding = NEW.binding FOR SHARE;
    IF st IS DISTINCT FROM 'active' THEN
        RAISE EXCEPTION 'a mark is taken only for an active binding';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER link_stream_marks_active_insert BEFORE INSERT ON link_stream_marks
    FOR EACH ROW EXECUTE FUNCTION link_stream_marks_active();
CREATE TRIGGER link_stream_marks_active_update BEFORE UPDATE ON link_stream_marks
    FOR EACH ROW EXECUTE FUNCTION link_stream_marks_active();
