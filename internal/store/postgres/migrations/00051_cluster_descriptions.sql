-- +goose Up

INSERT INTO table_classes (name, class, note) VALUES
    ('cluster_descriptions',         'minosd-owned', 'the description an owner saved for a cluster through the API: the description file and its layer files as written, refused when one carries a form of a secret the hub recognises; the owner''s own copy (Git) is the one that leads'),
    ('cluster_description_versions', 'minosd-owned', 'the last version number given to a description of each cluster, kept after the description is deleted so that no number is given twice');

-- The description of a cluster: one per cluster.
--
--   id          a new one each time a description is created for the cluster
--   file        the path of the description file among files
--   files       a JSON array of {"path", "text"}, in the order they were
--               sent, each text byte for byte as saved
--   version     the number of these files among the cluster's descriptions
--   saved_by_*  who saved this version (an actor of the API)
CREATE TABLE cluster_descriptions (
    cluster_id    TEXT COLLATE "C" PRIMARY KEY REFERENCES clusters (id) ON DELETE CASCADE,
    id            TEXT COLLATE "C" NOT NULL UNIQUE,
    file          TEXT NOT NULL,
    files         TEXT NOT NULL CHECK (json_array_length(files::json) BETWEEN 1 AND 101),
    version       BIGINT NOT NULL CHECK (version >= 1),
    saved_by_kind TEXT NOT NULL,
    saved_by_id   TEXT,
    saved_at      BIGINT NOT NULL,
    created_at    BIGINT NOT NULL,
    etag          TEXT NOT NULL
);

-- The last version given to a description of a cluster. It outlives the
-- description and goes with the cluster, whose id is never given again.
CREATE TABLE cluster_description_versions (
    cluster_id   TEXT COLLATE "C" PRIMARY KEY REFERENCES clusters (id) ON DELETE CASCADE,
    last_version BIGINT NOT NULL CHECK (last_version >= 1)
);
