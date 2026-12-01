-- +goose Up

INSERT INTO table_classes (name, class, note) VALUES
    ('link_sessions', 'minosd-owned', 'attachment records: the epoch of the agent link of each cluster, and the binding and the stream its session was granted to');

-- One row per cluster that ever had a session or lost a binding: the epoch
-- of the agent link, and whom the session of that epoch was granted to.
--
--   epoch    the number of the last session, or of the end of one. It is
--            per cluster, not per binding: a detach and a new attach go on
--            from it and never start it again.
--   binding, stream
--            whom the session of this epoch was granted to; both NULL when
--            the epoch was ended (the binding was revoked) and no session
--            was granted since.
--
-- Whether a session is still live is not here: the session timer is in the
-- memory of the hub process, and a hub that starts again has no live
-- session.
--
-- A row goes only with its cluster's record. The binding is not a foreign
-- key: a row that went with its binding would start the epochs again.
--
-- What the database refuses, also to a statement that goes around the
-- store's interface: an UPDATE that does not raise the epoch or that moves
-- the row to another cluster; a row that names a session of a binding that
-- is not the active binding of that cluster; a stream that is not text of 1
-- to 64 bytes without a NUL. When a binding is revoked, the database itself
-- ends the epoch of its cluster in the same statement. As in the tables of
-- the bindings, raw SQL that deletes a row and inserts it again is not
-- stopped.
CREATE TABLE link_sessions (
    cluster_id TEXT PRIMARY KEY REFERENCES clusters (id) ON DELETE CASCADE,
    epoch      BIGINT NOT NULL CHECK (typeof(epoch) = 'integer' AND epoch >= 0),
    binding    TEXT,
    stream     TEXT CHECK (stream IS NULL OR (typeof(stream) = 'text' AND length(CAST(stream AS BLOB)) BETWEEN 1 AND 64
                                              AND instr(CAST(stream AS BLOB), x'00') = 0)),
    CHECK ((binding IS NULL) = (stream IS NULL))
);

-- +goose StatementBegin
CREATE TRIGGER link_sessions_epoch_up BEFORE UPDATE ON link_sessions
WHEN NEW.epoch <= OLD.epoch OR NEW.cluster_id <> OLD.cluster_id
BEGIN
    SELECT RAISE(ABORT, 'an epoch only goes up');
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER link_sessions_active_insert BEFORE INSERT ON link_sessions
WHEN NEW.binding IS NOT NULL
 AND (SELECT state FROM link_bindings WHERE binding = NEW.binding AND cluster_id = NEW.cluster_id) IS NOT 'active'
BEGIN
    SELECT RAISE(ABORT, 'a session is granted only to the active binding of its cluster');
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER link_sessions_active_update BEFORE UPDATE ON link_sessions
WHEN NEW.binding IS NOT NULL
 AND (SELECT state FROM link_bindings WHERE binding = NEW.binding AND cluster_id = NEW.cluster_id) IS NOT 'active'
BEGIN
    SELECT RAISE(ABORT, 'a session is granted only to the active binding of its cluster');
END;
-- +goose StatementEnd

-- A binding that is revoked takes its session with it: the epoch of the
-- cluster is ended in the statement that revokes, whoever runs it.
-- +goose StatementBegin
CREATE TRIGGER link_bindings_revoke_ends_epoch AFTER UPDATE ON link_bindings
WHEN NEW.state = 'revoked' AND OLD.state <> 'revoked'
BEGIN
    INSERT OR IGNORE INTO link_sessions (cluster_id, epoch, binding, stream) VALUES (NEW.cluster_id, 0, NULL, NULL);
    UPDATE link_sessions SET epoch = epoch + 1, binding = NULL, stream = NULL WHERE cluster_id = NEW.cluster_id;
END;
-- +goose StatementEnd
