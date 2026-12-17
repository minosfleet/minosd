-- +goose Up

-- An agent's word that it cannot read its cluster: kept until the agent's
-- next snapshot, which deletes it. A cache, as cluster_observed is: the
-- agent says it again within a period while it still cannot read.
--
--   reason    a word of the link's closed list (talosUnreachable,
--             noMachinesListed, noDigestKey, readFailed)
--   since     when the hub first heard it after the last snapshot
--   heard_at  when the hub last heard it; the attachment state counts it
--             as hearing the agent
CREATE TABLE cluster_read_failures (
    cluster_id TEXT PRIMARY KEY REFERENCES clusters (id) ON DELETE CASCADE,
    reason     TEXT NOT NULL,
    since      INTEGER NOT NULL,
    heard_at   INTEGER NOT NULL
);

INSERT INTO table_classes (name, class, note) VALUES
    ('cluster_read_failures', 'cache', 'an agent''s word that it cannot read its cluster, until its next snapshot');
