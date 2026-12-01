-- +goose Up

-- The PostgreSQL form of internal/store/sqlite/migrations/00009_link_gaps_kept.sql;
-- how the dialects differ is said at the top of 00002_link_bindings.sql.

-- A cluster keeps its newest 1,000 gap markers: the write of a marker deletes
-- the older ones in the same transaction (store.LinkGapsKept, which must
-- equal the number below). A marker is still never updated, and the only
-- delete allowed is of a marker that has at least 1,000 newer ones of its
-- cluster, or of a marker whose cluster is gone (the cascade of a deleted
-- cluster, which runs after the cluster's row is deleted).
-- +goose StatementBegin
CREATE FUNCTION link_gaps_kept() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (SELECT 1 FROM clusters WHERE id = OLD.cluster_id)
       AND (SELECT count(*) FROM (SELECT 1 FROM link_gaps AS newer
            WHERE newer.cluster_id = OLD.cluster_id AND newer.id > OLD.id LIMIT 1000) AS n) < 1000 THEN
        RAISE EXCEPTION 'a gap marker is deleted only when 1,000 newer ones of its cluster are kept';
    END IF;
    RETURN OLD;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER link_gaps_kept BEFORE DELETE ON link_gaps
    FOR EACH ROW EXECUTE FUNCTION link_gaps_kept();
