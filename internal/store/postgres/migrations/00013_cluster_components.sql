-- +goose Up

INSERT INTO table_classes (name, class, note) VALUES
    ('cluster_components', 'cache', 'the system components of a cluster as its agent last reported them: names, kinds, versions, images, ready and desired counts; rebuilt by the agent''s next report');

-- One document per cluster: the ClusterComponents of the API.
CREATE TABLE cluster_components (
    cluster_id TEXT COLLATE "C" PRIMARY KEY REFERENCES clusters (id) ON DELETE CASCADE,
    doc        TEXT NOT NULL
);
