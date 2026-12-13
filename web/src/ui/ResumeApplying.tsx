// Resume applying where a pause stops a person: beside the reason an
// apply or an upgrade cannot start. The same write as the Attachment tab's
// Resume applying (the hub's setting `apply` at onRequest, with If-Match);
// shown only to an operator of a cluster whose agent manages and whose
// applying is paused.

import { useQuery } from "@tanstack/react-query";

import type { Cluster } from "../api/gen/minosd.schemas";
import { operates } from "../lib/manage";
import { meQuery } from "../shell/session";
import { useApplyWrite } from "./applyWrite";

/** Whether applying of a manage cluster is paused: the agent manages and the hub only reports. */
export function paused(c: Cluster): boolean {
  return c.attachment.mode === "manage" && (c.apply ?? "report") !== "onRequest";
}

export function ResumeApplying({ c }: { c: Cluster }) {
  const me = useQuery(meQuery()).data;
  const { write, busy, error } = useApplyWrite();
  if (!paused(c) || !operates(me, c.id)) {
    return null;
  }
  return (
    <>
      <button type="button" className="btn sm" disabled={busy} onClick={() => void write(c, "onRequest")}>
        Resume applying
      </button>
      {error && (
        <span className="fwarn" role="alert">
          {error}
        </span>
      )}
    </>
  );
}
