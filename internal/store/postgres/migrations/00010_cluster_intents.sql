-- +goose Up

INSERT INTO table_classes (name, class, note) VALUES
    ('cluster_intents',         'minosd-owned', 'the intent an owner declared for a cluster through the API: Talos patches, refused when they carry a form of a secret the hub recognises; the hub cannot prove free text holds none'),
    ('cluster_intent_versions', 'minosd-owned', 'the last version number given to an intent of each cluster, kept after the intent is deleted so that no number is given twice');

-- The intent of a cluster: one per cluster.
--
--   id          a new one each time an intent is created for the cluster
--   patches     the text as the owner saved it
--   version     the number of this text among the cluster's intents
--   digest      "sha256:" and the hex SHA-256 of the text
--   saved_by_*  who saved this version (an actor of the API)
CREATE TABLE cluster_intents (
    cluster_id    TEXT COLLATE "C" PRIMARY KEY REFERENCES clusters (id) ON DELETE CASCADE,
    id            TEXT COLLATE "C" NOT NULL UNIQUE,
    patches       TEXT NOT NULL,
    version       BIGINT NOT NULL CHECK (version >= 1),
    digest        TEXT NOT NULL,
    saved_by_kind TEXT NOT NULL,
    saved_by_id   TEXT,
    saved_at      BIGINT NOT NULL,
    created_at    BIGINT NOT NULL,
    etag          TEXT NOT NULL
);

-- The last version given to an intent of a cluster. It outlives the intent
-- and goes with the cluster, whose id is never given again.
CREATE TABLE cluster_intent_versions (
    cluster_id   TEXT COLLATE "C" PRIMARY KEY REFERENCES clusters (id) ON DELETE CASCADE,
    last_version BIGINT NOT NULL CHECK (last_version >= 1)
);
