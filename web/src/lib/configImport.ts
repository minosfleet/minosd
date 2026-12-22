// Words of a config import that more than one screen says: why an import
// ended without a read.

import type { ConfigImportFailure } from "../api/gen/minosd.schemas";

export const failureWords: Record<ConfigImportFailure, string> = {
  importForbidden: "The cluster's owner forbade imports on the agent.",
  agentTooOld: "The agent is older than this hub and reads no configuration.",
  agentLost: "The agent stopped answering before it sent the read.",
  noMachineRead: "No machine could be read.",
  tooLarge: "The configuration is larger than the hub takes.",
  readRefused: "The hub refused the agent's read twice; its log names the rule.",
};
