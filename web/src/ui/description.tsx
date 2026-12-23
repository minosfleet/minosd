// A cluster's description on its Configuration page. This file has what
// every configuration needs: whether there is a description, and "Download
// as files", which gives the description's files, or the hub's export of
// the intent when the cluster has none, as one tar archive. The card itself
// is a part of the page (screens/IntentDescription.tsx), loaded only for a
// cluster that has a description.

import { useQuery } from "@tanstack/react-query";
import { useState } from "react";

import { ApiError } from "../api/fetcher";
import { getClusterDescription, getClusterDescriptionExport, getGetClusterDescriptionQueryOptions } from "../api/gen/minosd";
import type { Cluster, ClusterDescription, DescriptionFile } from "../api/gen/minosd.schemas";
import { plural } from "../lib/format";
import { tar } from "../lib/tar";

export type DescriptionRead = { state: "loading" } | { state: "none" } | { state: "error"; message: string } | { state: "kept"; d: ClusterDescription };

/**
 * The cluster's description, read only when the intent names one
 * (descriptionVersion): none when it names none, or the hub keeps none (404).
 */
export function useDescription(clusterId: string, kept: boolean): DescriptionRead {
  const q = useQuery({ ...getGetClusterDescriptionQueryOptions(clusterId), retry: false, enabled: kept });
  if (!kept) {
    return { state: "none" };
  }
  if (q.data) {
    return { state: "kept", d: q.data };
  }
  if (q.error instanceof ApiError && q.error.status === 404) {
    return { state: "none" };
  }
  if (q.isError) {
    return { state: "error", message: String(q.error.message) };
  }
  return { state: "loading" };
}

/** Why a described cluster's configuration is not changed here. */
export const DESCRIBED_WHY = "The description's files lead: change them and push. Delete the description to edit here.";

/** Saves bytes as a file through the browser. */
function save(name: string, bytes: Uint8Array) {
  const url = URL.createObjectURL(new Blob([bytes as BlobPart], { type: "application/x-tar" }));
  const a = document.createElement("a");
  a.href = url;
  a.download = name;
  a.click();
  setTimeout(() => URL.revokeObjectURL(url), 0);
}

/**
 * The description's files as a tar archive, or the export of the intent
 * when the cluster has none. Only operators read the files' text, so only
 * they are offered it.
 */
export function DownloadFiles({ c, described }: { c: Cluster; described: boolean }) {
  const [said, setSaid] = useState("");
  const [busy, setBusy] = useState(false);
  const go = async () => {
    setBusy(true);
    setSaid("");
    try {
      let files: DescriptionFile[];
      let partial = 0;
      if (described) {
        files = (await getClusterDescription(c.id)).files;
      } else {
        const ex = await getClusterDescriptionExport(c.id);
        // The text of these forms is left out whole: what is left names the machines and no setting, and is no copy of the configuration.
        if (ex.files.length === 1 && ex.omitted.some((o) => o.omission === "wholeForm")) {
          setSaid("Nothing to save: a description holds patches, and this configuration is in another form. Its text is under Configuration, Edit.");
          return;
        }
        files = ex.files;
        partial = ex.omitted.length;
      }
      if (files.some((f) => f.text === undefined)) {
        throw new Error("the hub gave the paths only");
      }
      save(`${c.name}-description.tar`, tar(files.map((f) => ({ path: f.path, text: f.text ?? "" })), Date.now() / 1000));
      setSaid(
        described
          ? "Saved the description's files."
          : partial
            ? `Saved the export of the configuration; ${plural(partial, "part")} could not be exported: minosctl describe pull lists them.`
            : "Saved the export of the configuration: review it, then push it with --replace-intent.",
      );
    } catch (e) {
      setSaid(
        e instanceof ApiError && e.status === 409 ? `Not saved: ${e.problem?.detail ?? "the hub cannot export it now"}.` : `Not saved: ${e instanceof Error ? e.message : "the hub did not answer"}.`,
      );
    } finally {
      setBusy(false);
    }
  };
  return (
    <>
      <button type="button" className="btn" onClick={() => void go()} disabled={busy}>
        Download as files
      </button>
      {said && (
        <span className="note" role="status">
          {said}
        </span>
      )}
    </>
  );
}
