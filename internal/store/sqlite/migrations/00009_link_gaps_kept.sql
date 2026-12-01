-- +goose Up

-- A cluster keeps its newest 1,000 gap markers: the write of a marker deletes
-- the older ones in the same transaction (store.LinkGapsKept, which must
-- equal the number below). A marker is still never updated, and the only
-- delete allowed is of a marker that has at least 1,000 newer ones of its
-- cluster, or of a marker whose cluster is gone (the cascade of a deleted
-- cluster, which runs after the cluster's row is deleted).
-- +goose StatementBegin
CREATE TRIGGER link_gaps_kept BEFORE DELETE ON link_gaps
WHEN EXISTS (SELECT 1 FROM clusters WHERE id = OLD.cluster_id)
 AND (SELECT count(*) FROM (SELECT 1 FROM link_gaps AS newer
      WHERE newer.cluster_id = OLD.cluster_id AND newer.id > OLD.id LIMIT 1000)) < 1000
BEGIN
    SELECT RAISE(ABORT, 'a gap marker is deleted only when 1,000 newer ones of its cluster are kept');
END;
-- +goose StatementEnd
