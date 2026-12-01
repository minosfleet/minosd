-- +goose Up

INSERT INTO table_classes (name, class, note) VALUES
    ('cluster_settings', 'cache', 'the settings of a cluster as its agent last reported them: per field the manage mode may change, its path, its kind, its value only where the type says no secret can be in it, and how many machines have each value; rebuilt by the agent''s next report');

-- One document per cluster: the ClusterSettings of the API.
CREATE TABLE cluster_settings (
    cluster_id TEXT COLLATE "C" PRIMARY KEY REFERENCES clusters (id) ON DELETE CASCADE,
    doc        TEXT NOT NULL
);
