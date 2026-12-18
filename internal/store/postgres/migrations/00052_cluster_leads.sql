-- +goose Up

INSERT INTO table_classes (name, class, note) VALUES
    ('cluster_leads', 'minosd-owned', 'who changes each cluster''s configuration: the hub, or an external writer (Git through CI) named by a label the owner writes and the id of the one token that sends its descriptions; no secret, no value of the cluster');

-- Who leads a cluster's configuration; a cluster without a row is led by
-- the hub.
--
--   lead_by     hub or external
--   state       active, or pending: a move to an external writer that
--               waits for its first version equal to the hub's
--   source      the owner's label of where the writer keeps it; '' for the hub
--   token_id    the writer's token; '' for the hub. Not a reference: the
--               token may be deleted, and the lead then says so
--   changed_*   who changed the lead and when (an actor of the API)
CREATE TABLE cluster_leads (
    cluster_id      TEXT COLLATE "C" PRIMARY KEY REFERENCES clusters (id) ON DELETE CASCADE,
    lead_by         TEXT NOT NULL CHECK (lead_by IN ('hub', 'external')),
    state           TEXT NOT NULL CHECK (state IN ('active', 'pending')),
    source          TEXT NOT NULL,
    token_id        TEXT NOT NULL,
    changed_by_kind TEXT NOT NULL,
    changed_by_id   TEXT,
    changed_at      BIGINT NOT NULL,
    etag            TEXT NOT NULL,
    CHECK ((lead_by = 'hub' AND token_id = '' AND source = '' AND state = 'active')
        OR (lead_by = 'external' AND token_id <> '' AND source <> ''))
);

-- What a token may do beyond its role and scope: '' all its role allows,
-- 'description' only the description of its one cluster.
ALTER TABLE tokens ADD COLUMN limited_to TEXT NOT NULL DEFAULT ''
    CHECK (limited_to IN ('', 'description'));

