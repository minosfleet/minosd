// A cluster's apply requests (the item "Apply requests" of its tree, only
// where its agent manages): the newest the hub keeps, filtered by state
// (/clusters/<id>/intent/requests), and one request on its own address
// (/clusters/<id>/intent/requests/<request>), followed live while it runs.
// Requests are made on the Configuration page; "Apply again" goes there.

import "../styles/config.css";
import "../styles/apply.css";

import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";
import { Link, useParams, useSearchParams } from "react-router";

import type { Cluster } from "../api/gen/minosd.schemas";
import { canOperate } from "../lib/applyStart";
import { meQuery } from "../shell/session";
import { ApplyHistory, RequestPanel, useShownRequest } from "../ui/apply";
import { Icon } from "../shell/icons";
import { ClusterFrame } from "../ui/ClusterFrame";
import { useClusterMachines } from "../ui/clusterMachines";
import { PageHead } from "../ui/head";
import { useIntent, useIntentReports } from "../ui/intent";

export default function ClusterApply() {
  return <ClusterFrame>{(c) => <Page c={c} />}</ClusterFrame>;
}

function Page({ c }: { c: Cluster }) {
  const { rid } = useParams();
  const [search] = useSearchParams();
  if (rid) {
    return <One c={c} rid={rid} />;
  }
  // An observed cluster applies nothing: its requests are not listed.
  return (
    <>
      <PageHead
        facts="the newest 100 are kept"
        actions={
          <Link className="btn" to={`/clusters/${c.id}/intent`}>
            <Icon name="file-text" />
            Configuration
          </Link>
        }
      />
      {c.attachment.mode === "manage" ? <ApplyHistory c={c} filter={search.get("state") ?? ""} /> : <p className="note">Compared only: this cluster is observed, nothing is applied.</p>}
    </>
  );
}

function One({ c, rid }: { c: Cluster; rid: string }) {
  const shown = useShownRequest(c.id, rid);
  const reports = useIntentReports(c.id);
  const read = useIntent(c.id);
  const operator = canOperate(useQuery(meQuery()).data, c.id);
  const all = useClusterMachines(c.id, Boolean(c.observed));
  // A machine of a request is named by its id when the agent sent one, and otherwise by its address:
  // by either, its hostname, from the reports and the cluster's machines (ids and addresses never collide).
  const hosts = useMemo(
    () =>
      new Map([
        ...all.machines.flatMap((m) => [[m.id, m.hostname] as [string, string], ...m.addresses.map((a): [string, string] => [a, m.hostname])]),
        ...(reports.data?.items ?? []).map((r): [string, string] => [r.machineId, r.hostname]),
      ]),
    [reports.data, all.machines],
  );
  // Drawn once the machines' names are known (or cannot be), so that nothing moves when they arrive.
  if (shown.loading || (!reports.data && !reports.isError) || (c.observed && !all.settled) || read.state === "loading") {
    return <p className="note dim">Loading…</p>;
  }
  if (shown.missing) {
    return (
      <p className="note stale" role="status">
        The hub has no apply request with this id: it keeps the newest 100 of a cluster.
      </p>
    );
  }
  if (!shown.r) {
    return (
      <p className="note stale" role="status">
        This apply request was not read: {shown.error}.
      </p>
    );
  }
  return <RequestPanel c={c} r={shown.r} hosts={hosts} reports={reports.data?.items ?? []} current={read.state === "declared" ? read.intent.version : undefined} whole={read.state === "declared" && read.intent.form === "whole"} operator={operator} />;
}
