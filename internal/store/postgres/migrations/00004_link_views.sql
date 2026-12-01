-- +goose Up

-- The PostgreSQL form of internal/store/sqlite/migrations/00004_link_views.sql;
-- how the dialects differ is said at the top of 00002_link_bindings.sql.

INSERT INTO table_classes (name, class, note) VALUES
    ('link_views',        'cache',        'the position of the view of each cluster on the agent link, and which snapshot was published last; rebuilt by the next snapshot of the cluster''s agent'),
    ('link_view_objects', 'cache',        'what the agent last reported of each machine: allow-listed values in clear, every other value as a keyed digest; read again from the cluster'),
    ('link_gaps',         'minosd-owned', 'history of what agents reported: where the view of a cluster jumped, with the reason; lost with the hub');

-- One row per cluster whose agent published a snapshot: where the view
-- stands.
--
--   binding  the binding whose agent published the view. A view of a
--            binding that is no longer the active one is what the hub last
--            knew of the cluster, and is never continued: nothing of a
--            later binding is held against it or taken for a part of it.
--   stream, position, key_generation
--            the committed position of the view and the generation of the
--            digest key its digests were made with
--   snapshot, snapshot_as_of, snapshot_chunks
--            the snapshot published last: every chunk of it that comes
--            again is acknowledged again and nothing is assembled
--
-- What the database refuses, also to a statement that goes around the
-- store's interface: a view that is not written under the active binding
-- of its cluster, or does not stand exactly at the mark of its stream under
-- that binding. So a view cannot be written below a position that was
-- committed for its stream, and not without the mark being raised to it
-- first, in the same transaction. Raw SQL that deletes a mark's binding is
-- not stopped.
CREATE TABLE link_views (
    cluster_id      TEXT COLLATE "C" PRIMARY KEY REFERENCES clusters (id) ON DELETE CASCADE,
    binding         TEXT COLLATE "C" NOT NULL,
    stream          TEXT COLLATE "C" NOT NULL CHECK (octet_length(stream) BETWEEN 1 AND 64),
    position        BIGINT NOT NULL CHECK (position >= 0),
    key_generation  TEXT NOT NULL CHECK (octet_length(key_generation) BETWEEN 1 AND 64),
    snapshot        TEXT NOT NULL CHECK (octet_length(snapshot) BETWEEN 1 AND 64),
    snapshot_as_of  BIGINT NOT NULL CHECK (snapshot_as_of >= 0),
    snapshot_chunks BIGINT NOT NULL CHECK (snapshot_chunks >= 1),
    published_at    BIGINT NOT NULL
);

-- One function for the INSERT and the UPDATE. On an INSERT, OLD is NULL,
-- so only the UPDATE can move the row to another cluster. No mark reads as
-- NULL, which is distinct from any position. The rows of the binding and
-- of its mark are read FOR SHARE, as in the functions of the marks and the
-- sessions: a revoke, or a change of the mark, that is not committed yet
-- is waited for, and one that comes later waits for this transaction.
-- +goose StatementBegin
CREATE FUNCTION link_views_at_the_mark() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    mk BIGINT;
BEGIN
    IF TG_OP = 'UPDATE' AND NEW.cluster_id <> OLD.cluster_id THEN
        RAISE EXCEPTION 'a view stands at the mark of its stream';
    END IF;
    SELECT m.mark INTO mk FROM link_stream_marks m JOIN link_bindings b ON b.binding = m.binding
        WHERE b.cluster_id = NEW.cluster_id AND b.state = 'active' AND b.binding = NEW.binding AND m.stream = NEW.stream
        FOR SHARE;
    IF mk IS DISTINCT FROM NEW.position THEN
        RAISE EXCEPTION 'a view stands at the mark of its stream';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER link_views_at_the_mark_insert BEFORE INSERT ON link_views
    FOR EACH ROW EXECUTE FUNCTION link_views_at_the_mark();
CREATE TRIGGER link_views_at_the_mark_update BEFORE UPDATE ON link_views
    FOR EACH ROW EXECUTE FUNCTION link_views_at_the_mark();

-- What the published snapshot holds of one machine, as the encoded message
-- StoredObjects of the link's protocol. The machine is the address it was
-- read at; the empty name holds what is of the cluster as a whole. Machines
-- are listed in the order of their bytes, as in SQLite.
CREATE TABLE link_view_objects (
    cluster_id TEXT COLLATE "C" NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
    machine    TEXT COLLATE "C" NOT NULL,
    objects    BYTEA NOT NULL,
    PRIMARY KEY (cluster_id, machine)
);

-- One row per break in what the hub knows of a cluster: the view went from
-- one position to another by a snapshot, and why. from_stream and
-- from_position are NULL when there was no view before. A row is never
-- updated.
--
-- The id is given by the database, as SQLite's INTEGER PRIMARY KEY is, and
-- only by it (GENERATED ALWAYS): an id given by hand could later meet one
-- the sequence hands out. Writes take turns under the store's write lock,
-- so ids rise in the order the markers were committed, and the oldest
-- comes first when they are listed by id.
CREATE TABLE link_gaps (
    id            BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    cluster_id    TEXT COLLATE "C" NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
    binding       TEXT NOT NULL,
    from_stream   TEXT,
    from_position BIGINT,
    stream        TEXT NOT NULL,
    position      BIGINT NOT NULL,
    reason        TEXT NOT NULL CHECK (reason IN ('NoPreviousView', 'Violation', 'NewStream', 'KeyChanged', 'Overflow', 'OutOfOrder')),
    at            BIGINT NOT NULL,
    CHECK ((from_stream IS NULL) = (from_position IS NULL)),
    CHECK ((from_stream IS NULL) = (reason = 'NoPreviousView'))
);
CREATE INDEX link_gaps_cluster ON link_gaps (cluster_id, id);

-- +goose StatementBegin
CREATE FUNCTION link_gaps_no_update() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'a gap marker is not updated';
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER link_gaps_no_update BEFORE UPDATE ON link_gaps
    FOR EACH ROW EXECUTE FUNCTION link_gaps_no_update();
