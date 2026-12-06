-- +goose Up

-- Reports of an upgrade request are numbered, a whole request's refusal
-- keeps its word, and a machine's step keeps the Node the run cordoned.
--
-- revision: the highest report number the hub took of the request from
-- the session sent_epoch names; 0 for none, and for an agent that does not
-- number its reports. A report whose number is not higher changes nothing.
-- A takeover sets it back to 0.
--
-- refused_because: the agent's word for a request it refused before any
-- machine changed (pathRefused, signatureRefused or refused): one word of
-- the agent's closed list of a machine's reasons; NULL for none.
--
-- machines: each step may now carry nodeUid, the UID of the Kubernetes Node
-- the run cordoned; the agent uncordons only a Node of that UID.
ALTER TABLE upgrade_requests ADD COLUMN revision INTEGER NOT NULL DEFAULT 0 CHECK (revision >= 0);
ALTER TABLE upgrade_requests ADD COLUMN refused_because TEXT CHECK (refused_because IS NULL OR (typeof(refused_because) = 'text' AND length(CAST(refused_because AS BLOB)) BETWEEN 1 AND 64 AND refused_because NOT GLOB '*[^a-zA-Z]*'));
UPDATE table_classes SET note = 'the owner''s requests that a cluster''s agent upgrade Talos on its machines, and how each went: who asked, the version, the options, the image factory schematic the owner named and the acknowledgement of its override, the addresses of the machines a request of every machine was given for, states and reasons from closed lists, the number of the last report taken and the word of a refusal, and per machine its address, role, state, a reason word, the version it ran, the digest of the installer it installed and the UID of the Kubernetes Node it cordoned; versions, schematics, digests and Node UIDs are public' WHERE name = 'upgrade_requests';
