-- +goose Up

-- The settings document also keeps which machine has each value, for a
-- proposal of the intent's first version (an import), not only how many.
UPDATE table_classes SET note = 'the settings of a cluster as its agent last reported them: per field the manage mode may change, its path, its kind, its value only where the type says no secret can be in it, and which machines have each value; rebuilt by the agent''s next report'
WHERE name = 'cluster_settings';
