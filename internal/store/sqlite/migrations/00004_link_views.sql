-- +goose Up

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
-- that binding. So a view cannot be
-- written below a position that was committed for its stream, and not
-- without the mark being raised to it first, in the same transaction. Raw
-- SQL that deletes a mark's binding is not stopped.
CREATE TABLE link_views (
    cluster_id      TEXT PRIMARY KEY REFERENCES clusters (id) ON DELETE CASCADE,
    binding         TEXT NOT NULL,
    stream          TEXT NOT NULL CHECK (typeof(stream) = 'text' AND length(CAST(stream AS BLOB)) BETWEEN 1 AND 64
                                         AND instr(CAST(stream AS BLOB), x'00') = 0),
    position        BIGINT NOT NULL CHECK (typeof(position) = 'integer' AND position >= 0),
    key_generation  TEXT NOT NULL CHECK (typeof(key_generation) = 'text' AND length(CAST(key_generation AS BLOB)) BETWEEN 1 AND 64
                                         AND instr(CAST(key_generation AS BLOB), x'00') = 0),
    snapshot        TEXT NOT NULL CHECK (typeof(snapshot) = 'text' AND length(CAST(snapshot AS BLOB)) BETWEEN 1 AND 64
                                         AND instr(CAST(snapshot AS BLOB), x'00') = 0),
    snapshot_as_of  BIGINT NOT NULL CHECK (typeof(snapshot_as_of) = 'integer' AND snapshot_as_of >= 0),
    snapshot_chunks BIGINT NOT NULL CHECK (typeof(snapshot_chunks) = 'integer' AND snapshot_chunks >= 1),
    published_at    BIGINT NOT NULL
);

-- +goose StatementBegin
CREATE TRIGGER link_views_at_the_mark_insert BEFORE INSERT ON link_views
WHEN (SELECT m.mark FROM link_stream_marks m JOIN link_bindings b ON b.binding = m.binding
       WHERE b.cluster_id = NEW.cluster_id AND b.state = 'active' AND b.binding = NEW.binding AND m.stream = NEW.stream) IS NOT NEW.position
BEGIN
    SELECT RAISE(ABORT, 'a view stands at the mark of its stream');
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER link_views_at_the_mark_update BEFORE UPDATE ON link_views
WHEN NEW.cluster_id <> OLD.cluster_id
  OR (SELECT m.mark FROM link_stream_marks m JOIN link_bindings b ON b.binding = m.binding
       WHERE b.cluster_id = NEW.cluster_id AND b.state = 'active' AND b.binding = NEW.binding AND m.stream = NEW.stream) IS NOT NEW.position
BEGIN
    SELECT RAISE(ABORT, 'a view stands at the mark of its stream');
END;
-- +goose StatementEnd

-- What the published snapshot holds of one machine, as the encoded message
-- StoredObjects of the link's protocol. The machine is the address it was
-- read at; the empty name holds what is of the cluster as a whole.
CREATE TABLE link_view_objects (
    cluster_id TEXT NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
    machine    TEXT NOT NULL,
    objects    BLOB NOT NULL,
    PRIMARY KEY (cluster_id, machine)
);

-- One row per break in what the hub knows of a cluster: the view went from
-- one position to another by a snapshot, and why. from_stream and
-- from_position are NULL when there was no view before. A row is never
-- updated.
CREATE TABLE link_gaps (
    id            INTEGER PRIMARY KEY,
    cluster_id    TEXT NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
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
CREATE TRIGGER link_gaps_no_update BEFORE UPDATE ON link_gaps
BEGIN
    SELECT RAISE(ABORT, 'a gap marker is not updated');
END;
-- +goose StatementEnd
