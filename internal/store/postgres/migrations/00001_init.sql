-- +goose Up

-- The PostgreSQL dialect of the store. It has the tables, columns, classes,
-- indexes, unique and foreign keys and triggers of the SQLite one
-- (internal/store/sqlite/migrations), and a test compares the two; of the
-- CHECK constraints it compares only their number. Text that the hub orders
-- or pages by is compared byte by byte (COLLATE "C"), as SQLite does,
-- whatever the database's locale.

-- Every table of the hub is named here with its class. minosd may keep only
-- three kinds of data: a "delivery copy" of configuration handed to it, a
-- "cache" that can be read again from the clusters, and what is "minosd-owned"
-- (its users, access rules, attachment records, audit log, job history). A
-- table that is not named here fails the schema test.
CREATE TABLE table_classes (
    name  TEXT COLLATE "C" PRIMARY KEY,
    class TEXT NOT NULL CHECK (class IN ('delivery copy', 'cache', 'minosd-owned')),
    note  TEXT NOT NULL
);

INSERT INTO table_classes (name, class, note) VALUES
    ('table_classes',       'minosd-owned', 'this list'),
    ('goose_db_version',    'minosd-owned', 'which migrations were applied'),
    ('clusters',            'minosd-owned', 'attachment records: name, labels, state of the attachment'),
    ('join_tokens',         'minosd-owned', 'join tokens of an attachment, as hashes'),
    ('cluster_observed',    'cache',        'what the agent of a cluster last reported about the cluster'),
    ('machines',            'cache',        'machines as the agent last reported them'),
    ('cluster_health',      'cache',        'health as the agent last reported it'),
    ('cluster_differences', 'cache',        'differences between machines as the agent last reported them'),
    ('changes',             'minosd-owned', 'history of what agents reported; the hub''s own record, like the audit log; lost with the hub'),
    ('users',               'minosd-owned', 'people known to the hub'),
    ('user_groups',         'minosd-owned', 'groups of a user at their last sign-in'),
    ('role_bindings',       'minosd-owned', 'access rules'),
    ('tokens',              'minosd-owned', 'hub-issued tokens, as hashes'),
    ('sessions',            'minosd-owned', 'browser sessions, as hashes'),
    ('audit_events',        'minosd-owned', 'the audit log'),
    ('operations',          'minosd-owned', 'job history'),
    ('idempotency_keys',    'minosd-owned', 'answers to recent creates, for retries'),
    ('leases',              'minosd-owned', 'which replica runs the singleton jobs');

-- Times are whole microseconds since 1970-01-01 UTC.

CREATE TABLE clusters (
    id               TEXT COLLATE "C" PRIMARY KEY,
    name             TEXT COLLATE "C" NOT NULL UNIQUE,
    description      TEXT,
    labels           TEXT,
    etag             TEXT NOT NULL,
    created_at       BIGINT NOT NULL,
    attachment_state TEXT NOT NULL,
    attached_at      BIGINT
);

CREATE TABLE join_tokens (
    id          TEXT COLLATE "C" PRIMARY KEY,
    cluster_id  TEXT COLLATE "C" NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
    secret_hash TEXT NOT NULL UNIQUE,
    state       TEXT NOT NULL,
    expires_at  BIGINT NOT NULL,
    created_at  BIGINT NOT NULL,
    used_at     BIGINT
);
CREATE INDEX join_tokens_cluster ON join_tokens (cluster_id);

CREATE TABLE cluster_observed (
    cluster_id    TEXT COLLATE "C" PRIMARY KEY REFERENCES clusters (id) ON DELETE CASCADE,
    last_seen_at  BIGINT,
    agent_version TEXT,
    observed      TEXT
);

CREATE TABLE machines (
    id         TEXT COLLATE "C" PRIMARY KEY,
    cluster_id TEXT COLLATE "C" NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
    doc        TEXT NOT NULL
);
CREATE INDEX machines_cluster ON machines (cluster_id);

CREATE TABLE cluster_health (
    cluster_id TEXT COLLATE "C" PRIMARY KEY REFERENCES clusters (id) ON DELETE CASCADE,
    doc        TEXT NOT NULL
);

CREATE TABLE cluster_differences (
    cluster_id TEXT COLLATE "C" PRIMARY KEY REFERENCES clusters (id) ON DELETE CASCADE,
    doc        TEXT NOT NULL
);

CREATE TABLE changes (
    id          TEXT COLLATE "C" PRIMARY KEY,
    cluster_id  TEXT COLLATE "C" NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
    observed_at BIGINT NOT NULL,
    doc         TEXT NOT NULL
);
CREATE INDEX changes_cluster ON changes (cluster_id, observed_at);

CREATE TABLE users (
    id              TEXT COLLATE "C" PRIMARY KEY,
    issuer          TEXT NOT NULL,
    subject         TEXT NOT NULL,
    display_name    TEXT,
    email           TEXT,
    disabled        BOOLEAN NOT NULL,
    etag            TEXT NOT NULL,
    created_at      BIGINT NOT NULL,
    last_sign_in_at BIGINT,
    UNIQUE (issuer, subject)
);

CREATE TABLE user_groups (
    user_id    TEXT COLLATE "C" NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    group_name TEXT COLLATE "C" NOT NULL,
    PRIMARY KEY (user_id, group_name)
);

-- subject_id is a user id or a group name, so it is not a foreign key; the
-- bindings of a deleted user are deleted with the user by the store.
CREATE TABLE role_bindings (
    id           TEXT COLLATE "C" PRIMARY KEY,
    subject_kind TEXT NOT NULL,
    subject_id   TEXT NOT NULL,
    role         TEXT NOT NULL,
    scope        TEXT NOT NULL,
    cluster_ids  TEXT NOT NULL,
    etag         TEXT NOT NULL,
    created_at   BIGINT NOT NULL
);
CREATE INDEX role_bindings_subject ON role_bindings (subject_kind, subject_id);

CREATE TABLE tokens (
    id           TEXT COLLATE "C" PRIMARY KEY,
    secret_hash  TEXT NOT NULL UNIQUE,
    description  TEXT NOT NULL,
    role         TEXT NOT NULL,
    scope        TEXT NOT NULL,
    cluster_ids  TEXT NOT NULL,
    expires_at   BIGINT NOT NULL,
    created_at   BIGINT NOT NULL,
    created_by   TEXT COLLATE "C" NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    last_used_at BIGINT
);
CREATE INDEX tokens_created_by ON tokens (created_by);

CREATE TABLE sessions (
    id           TEXT COLLATE "C" PRIMARY KEY,
    secret_hash  TEXT NOT NULL UNIQUE,
    user_id      TEXT COLLATE "C" NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    created_at   BIGINT NOT NULL,
    expires_at   BIGINT NOT NULL,
    last_seen_at BIGINT NOT NULL
);
CREATE INDEX sessions_user ON sessions (user_id);

CREATE TABLE audit_events (
    id             TEXT COLLATE "C" PRIMARY KEY,
    time           BIGINT NOT NULL,
    actor_kind     TEXT NOT NULL,
    actor_id       TEXT,
    source_address TEXT,
    user_agent     TEXT,
    action         TEXT NOT NULL,
    resource_type  TEXT,
    resource_id    TEXT,
    request_id     TEXT,
    outcome        TEXT NOT NULL,
    status         BIGINT NOT NULL,
    reason         TEXT
);
CREATE INDEX audit_events_time ON audit_events (time);

-- The audit log is append-only: the database itself refuses a change, a
-- delete or an emptying of the log, whoever asks.
-- +goose StatementBegin
CREATE FUNCTION audit_events_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'the audit log is append-only';
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER audit_events_no_update BEFORE UPDATE ON audit_events
    FOR EACH ROW EXECUTE FUNCTION audit_events_append_only();
CREATE TRIGGER audit_events_no_delete BEFORE DELETE ON audit_events
    FOR EACH ROW EXECUTE FUNCTION audit_events_append_only();
CREATE TRIGGER audit_events_no_truncate BEFORE TRUNCATE ON audit_events
    FOR EACH STATEMENT EXECUTE FUNCTION audit_events_append_only();

CREATE TABLE operations (
    id          TEXT COLLATE "C" PRIMARY KEY,
    kind        TEXT NOT NULL,
    target_type TEXT NOT NULL,
    target_id   TEXT NOT NULL,
    state       TEXT NOT NULL,
    created_at  BIGINT NOT NULL,
    updated_at  BIGINT NOT NULL,
    error       TEXT
);
CREATE INDEX operations_state ON operations (state);

-- The answer to a create that carried an Idempotency-Key, kept for 24 hours.
-- response is the body of the first answer, or empty when that answer carried
-- a secret: then only created_id is kept.
CREATE TABLE idempotency_keys (
    scope        TEXT NOT NULL,
    key          TEXT NOT NULL,
    request_hash TEXT NOT NULL,
    created_at   BIGINT NOT NULL,
    created_id   TEXT NOT NULL,
    response     TEXT NOT NULL,
    PRIMARY KEY (scope, key)
);

CREATE TABLE leases (
    name       TEXT COLLATE "C" PRIMARY KEY,
    holder     TEXT NOT NULL,
    expires_at BIGINT NOT NULL
);
