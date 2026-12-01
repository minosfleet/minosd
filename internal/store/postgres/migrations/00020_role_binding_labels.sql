-- +goose Up

-- A role binding of scope labels covers the clusters whose labels match,
-- at each request: a JSON object of label keys and values, every one of
-- which a cluster must have. Empty for a binding of scope fleet or
-- clusters, as every binding made before this column is.
ALTER TABLE role_bindings ADD COLUMN cluster_labels TEXT NOT NULL DEFAULT '';
