-- +goose Up

-- Upgrade requests of kind kubernetes: the agent moves the image fields of
-- each machine's configuration to a Kubernetes version (to_version), and
-- leaves the bootstrap manifests to the owner's talosctl upgrade-k8s.
--
-- kind: talos or kubernetes. A request of kind kubernetes holds none of
-- the options of kind talos: no schematic, no acknowledgement of one, no
-- allowance of two control planes (upgrade_requests_kind_options).
--
-- clusters.agent_upgrade_kubernetes_epoch: the session epoch in whose
-- Hello the agent said, with upgrade_requests, that it runs requests of
-- kind kubernetes; 0 for none. The hub takes and offers such a request
-- only while it is the epoch of the cluster's session. No agent of this
-- release says it.
ALTER TABLE upgrade_requests DROP CONSTRAINT upgrade_requests_kind_check;
ALTER TABLE upgrade_requests ADD CONSTRAINT upgrade_requests_kind_check CHECK (kind IN ('talos', 'kubernetes'));
ALTER TABLE upgrade_requests ADD CONSTRAINT upgrade_requests_kind_options CHECK (kind = 'talos' OR (schematic IS NULL AND NOT schematic_override AND NOT allow_two_control_planes));
UPDATE table_classes SET note = 'the owner''s requests that a cluster''s agent upgrade Talos or Kubernetes on its machines, and how each went: who asked, the kind and the version, the options, the image factory schematic the owner named and the acknowledgement of its override, the addresses of the machines a request of every machine was given for, states and reasons from closed lists, the number of the last report taken and the word of a refusal, and per machine its address, role, state, a reason word, the version it ran, the digest of the installer it installed and the UID of the Kubernetes Node it cordoned; versions, schematics, digests and Node UIDs are public' WHERE name = 'upgrade_requests';
ALTER TABLE clusters ADD COLUMN agent_upgrade_kubernetes_epoch BIGINT NOT NULL DEFAULT 0;
