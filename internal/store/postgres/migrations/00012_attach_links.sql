-- +goose Up

INSERT INTO table_classes (name, class, note) VALUES
    ('attach_links', 'minosd-owned', 'one-time attach links of a cluster, as hashes: when each ends, who made it, when it was fetched and which join token the fetch issued');

-- A one-time link that serves the agent's manifest of a cluster once.
--
--   secret_hash     the SHA-256 of the link's value, as for join tokens
--   state           active, then used at the one fetch that served it
--   created_by_*    who created it (an actor of the API)
--   used_at         when it was fetched
--   join_token_id   the join token that fetch issued
--   denied_fetches  how many refused fetches of it were recorded in the
--                   audit log; the hub records the first few only
CREATE TABLE attach_links (
    id              TEXT COLLATE "C" PRIMARY KEY,
    cluster_id      TEXT COLLATE "C" NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
    secret_hash     TEXT NOT NULL UNIQUE,
    state           TEXT NOT NULL,
    expires_at      BIGINT NOT NULL,
    created_at      BIGINT NOT NULL,
    created_by_kind TEXT NOT NULL,
    created_by_id   TEXT,
    used_at         BIGINT,
    join_token_id   TEXT,
    denied_fetches  BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX attach_links_cluster ON attach_links (cluster_id);
