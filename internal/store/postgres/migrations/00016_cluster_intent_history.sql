-- +goose Up

INSERT INTO table_classes (name, class, note) VALUES
    ('cluster_intent_history', 'minosd-owned', 'every version of a cluster''s intent the owner saved through the API, the newest 100 per cluster: a record of what the owner asked the hub for, never the cluster''s configuration; kept after the intent is deleted, gone with the cluster');

-- One row per saved version of a cluster's intent, never changed after it
-- is written. The save that gives a version writes its row in the same
-- transaction and trims the cluster's rows to the newest 100.
--
--   version     the intent's version this text had
--   patches     the text as the owner saved it
--   digest      "sha256:" and the hex SHA-256 of the text
--   saved_by_*  who saved this version (an actor of the API)
CREATE TABLE cluster_intent_history (
    cluster_id    TEXT COLLATE "C" NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
    version       BIGINT NOT NULL CHECK (version >= 1),
    patches       TEXT NOT NULL,
    digest        TEXT NOT NULL,
    saved_by_kind TEXT NOT NULL,
    saved_by_id   TEXT,
    saved_at      BIGINT NOT NULL,
    PRIMARY KEY (cluster_id, version)
);

-- The current intent of each cluster is its first kept version.
INSERT INTO cluster_intent_history (cluster_id, version, patches, digest, saved_by_kind, saved_by_id, saved_at)
SELECT cluster_id, version, patches, digest, saved_by_kind, saved_by_id, saved_at FROM cluster_intents;
