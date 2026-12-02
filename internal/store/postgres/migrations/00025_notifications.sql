-- +goose Up

-- The PostgreSQL form of internal/store/sqlite/migrations/00025_notifications.sql;
-- how the dialects differ is said at the top of 00002_link_bindings.sql.

INSERT INTO table_classes (name, class, note) VALUES
    ('notifications', 'minosd-owned', 'the bell: a closed list of events the hub saw (an apply request ended, a cluster went disconnected or came back, an agent said goodbye), by cluster id and kind, never a text or a value of a cluster; the newest 1,000 kept'),
    ('notification_read_marks', 'minosd-owned', 'how far each person or token has read the notifications: one sequence number each, which only moves forward; gone with its person or token');

-- The notifications of the fleet, one row per event, the newest 1,000 kept:
-- the write of one deletes the older ones in the same transaction
-- (store.NotificationsKept). seq is the hub's sequence: an identity, whose
-- numbers are never given twice. It is taken under the store's write lock,
-- which every writer holds to its commit, so the numbers commit in order
-- and a reader never sees a larger one before a smaller one. natural_key is
-- made from stored data, so that every hub process that notices the same
-- event writes the same key and one row results (ON CONFLICT DO NOTHING).
--
--   kind              applyEnded, disconnected, reconnected, goodbye
--   outcome           how an apply request ended: a word of a closed list; applyEnded only
--   apply_request_id  the request, applyEnded only; no foreign key: a notification may outlive
--                     a request trimmed from its cluster's newest 100
CREATE TABLE notifications (
    seq              BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    natural_key      TEXT COLLATE "C" NOT NULL UNIQUE,
    at               BIGINT NOT NULL,
    cluster_id       TEXT COLLATE "C" NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
    kind             TEXT NOT NULL CHECK (kind IN ('applyEnded', 'disconnected', 'reconnected', 'goodbye')),
    outcome          TEXT CHECK (outcome IS NULL OR outcome IN ('succeeded', 'failed', 'refused', 'stopped', 'canceled')),
    apply_request_id TEXT COLLATE "C",
    CHECK ((kind = 'applyEnded') = (outcome IS NOT NULL)),
    CHECK ((kind = 'applyEnded') = (apply_request_id IS NOT NULL))
);
CREATE INDEX notifications_cluster ON notifications (cluster_id);

-- +goose StatementBegin
CREATE FUNCTION notifications_no_update() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'a notification is not updated';
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER notifications_no_update BEFORE UPDATE ON notifications
    FOR EACH ROW EXECUTE FUNCTION notifications_no_update();

-- One read mark per person (user_id) or per token (token_id), never both:
-- the sequence number read through. It only moves forward.
CREATE TABLE notification_read_marks (
    user_id      TEXT COLLATE "C" UNIQUE REFERENCES users (id) ON DELETE CASCADE,
    token_id     TEXT COLLATE "C" UNIQUE REFERENCES tokens (id) ON DELETE CASCADE,
    read_through BIGINT NOT NULL CHECK (read_through >= 0),
    CHECK ((user_id IS NULL) <> (token_id IS NULL))
);

-- +goose StatementBegin
CREATE FUNCTION notification_read_marks_forward() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.read_through < OLD.read_through OR NEW.user_id IS DISTINCT FROM OLD.user_id
       OR NEW.token_id IS DISTINCT FROM OLD.token_id THEN
        RAISE EXCEPTION 'a read mark only moves forward, and stays its own';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER notification_read_marks_forward BEFORE UPDATE ON notification_read_marks
    FOR EACH ROW EXECUTE FUNCTION notification_read_marks_forward();
