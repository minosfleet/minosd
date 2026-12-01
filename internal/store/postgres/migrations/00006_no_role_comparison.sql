-- +goose Up

-- The hub no longer compares the machines of a role with each other, so it
-- keeps no differences between them. The table held only a cache of what
-- the agent last reported, rebuilt from the clusters: nothing is lost.
DROP TABLE cluster_differences;
DELETE FROM table_classes WHERE name = 'cluster_differences';
