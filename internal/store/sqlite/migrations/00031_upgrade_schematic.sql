-- +goose Up

-- An upgrade request may name the image factory schematic of every chosen
-- machine's installer, instead of each machine's own.
--
-- schematic: the schematic named, 64 lowercase hex digits; NULL for each
-- machine's own.
--
-- schematic_override: the caller acknowledged that the named schematic may
-- change the extensions of machines whose own schematic differs from it;
-- the hub writes it only with a schematic.
--
-- clusters.agent_upgrade_schematic_epoch: the session epoch in whose Hello
-- the agent said, with upgrade_requests, that it takes a named schematic;
-- 0 for none. A request that names one is taken and offered only while it
-- is the epoch of the cluster's session.
ALTER TABLE upgrade_requests ADD COLUMN schematic TEXT CHECK (schematic IS NULL OR (typeof(schematic) = 'text' AND length(CAST(schematic AS BLOB)) = 64
    AND instr(CAST(schematic AS BLOB), x'00') = 0 AND schematic NOT GLOB '*[^0-9a-f]*'));
ALTER TABLE upgrade_requests ADD COLUMN schematic_override BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE clusters ADD COLUMN agent_upgrade_schematic_epoch INTEGER NOT NULL DEFAULT 0;
UPDATE table_classes SET note = 'the owner''s requests that a cluster''s agent upgrade Talos on its machines, and how each went: who asked, the version, the options, the image factory schematic the owner named and the acknowledgement of its override, the addresses of the machines a request of every machine was given for, states and reasons from closed lists, and per machine its address, role, state, a reason word, the version it ran and the digest of the installer it installed; versions, schematics and digests are public' WHERE name = 'upgrade_requests';
