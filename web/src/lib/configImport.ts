// Words of a config import that more than one screen says: why an import
// ended without a read.

import type { ConfigImportFailure } from "../api/gen/minosd.schemas";

export const failureWords: Record<ConfigImportFailure, string> = {
  importForbidden: "Imports are disabled in the cluster (agent setting).",
  agentTooOld: "The agent doesn't support import. Update it.",
  agentLost: "The agent disconnected before the import finished.",
  noMachineRead: "Couldn't read any machine.",
  tooLarge: "The configuration is too large to import.",
  readRefused: "The imported data is invalid. Check the minosd log.",
};
