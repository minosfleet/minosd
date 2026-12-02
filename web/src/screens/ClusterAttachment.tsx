// How a cluster is attached (ADR 0088, reference 09): its mode with the
// applying switch of a cluster that manages, its agent, what attach created
// in the cluster (the generated inventory: what the command makes, not what
// was read from the cluster), the join tokens, and Detach, whose dialog gives
// the minosctl commands the owner runs with their own credentials. Nothing on
// this page runs in the cluster: `minosctl detach --dry-run` reads the
// cluster and is the one place that says what is there. A cluster whose
// agent manages has a line that pauses applying (the hub's setting `apply`
// at report) while the agent stays in the manage mode.

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useState, type ReactNode } from "react";
import { Link } from "react-router";

import { deleteJoinToken, getListJoinTokensQueryOptions } from "../api/gen/minosd";
import type { Cluster, JoinToken } from "../api/gen/minosd.schemas";
import { agentTone } from "../lib/tone";
import { ago, minorLine, plural, utc } from "../lib/format";
import { useNow } from "../lib/useNow";
import { Icon } from "../shell/icons";
import { meQuery } from "../shell/session";
import { operates } from "../lib/manage";
import { useApplyWrite } from "../ui/applyWrite";
import { Status } from "../ui/bits";
import { Cmds } from "../ui/cluster";
import { Card, Details } from "../ui/parts";
import { AgentUpdateLine } from "../ui/AgentUpdate";
import { switchable } from "../ui/ManageSwitch";
import { useInventory } from "../api/inventory";
import { plain, removalWords } from "../lib/inventory";
import { Ticks } from "../wizards/parts";
import "../styles/cluster.css";
import { ClusterFrame } from "../ui/ClusterFrame";
import { PageHead, reported } from "../ui/head";
import { Confirm, Dialog } from "../ui/Dialog";
import { IssueJoinToken } from "../ui/JoinToken";
import { ColGroup, Th, useColumnWidths } from "../table/columns";
import { UTC_WIDTH } from "../table/widths";

const TOKEN_COLUMNS = [{ id: "token" }, { id: "state", width: "100px" }, { id: "issued", width: "110px" }, { id: "expires", width: UTC_WIDTH }, { id: "used", width: UTC_WIDTH }, { id: "actions", width: "96px" }];

const flags = "--kubeconfig FILE --kube-context NAME --talosconfig FILE --record-file attach-record.yaml";

/** Applying of a manage cluster: on request, or paused with the agent still in the manage mode. */
function Applying({ c }: { c: Cluster }) {
  const me = useQuery(meQuery()).data;
  const { write, busy, error } = useApplyWrite();
  const on = (c.apply ?? "report") === "onRequest";
  return (
    <span className="acts-in" data-applying={on ? "on" : "paused"}>
      <span>{on ? "Applying on request." : "Applying paused: the hub gives the agent no apply request."}</span>
      {operates(me, c.id) && (
        <button type="button" className="btn sm" disabled={busy} title={on ? "Also cancels an open apply request" : undefined} onClick={() => void write(c, on ? "report" : "onRequest")}>
          {on ? "Pause applying" : "Resume applying"}
        </button>
      )}
      {error && (
        <span className="fwarn" role="alert">
          {error}
        </span>
      )}
    </span>
  );
}

/** The detach dialog: the dry run, then detach, with what goes and what stays. Nothing runs from the page. */
function DetachDialog({ c, onClose }: { c: Cluster; onClose(): void }) {
  const cps = c.observed?.machines.controlPlane;
  return (
    <Dialog title={`Detach ${c.name}`} onClose={onClose} wide>
      <p>minosd does not detach a cluster itself. Run these from your machine; the cluster keeps working throughout.</p>
      <ol className="dsteps" aria-label="Detach commands">
        <li>
          <b>See what it would do</b>
          <Cmds commands={[`minosctl detach --dry-run --cluster-id ${c.id} ${flags}`]} label="The dry run" />
        </li>
        <li>
          <b>Detach</b>
          <Cmds commands={[`minosctl detach --cluster-id ${c.id} ${flags}`]} label="Detach" />
        </li>
      </ol>
      <Details
        items={[
          ["Removes", `what attach created; the Talos access setting${cps ? ` on ${plural(cps, "control plane")}` : ""} is put back as it was, without a reboot`],
          ["Stays", "the objects Talos created for its feature"],
          ["Not touched", "your workloads, the cluster's keys, your talosconfig and kubeconfig"],
          ["Here afterwards", `${c.name} shows the agent gone until you remove it`],
        ]}
      />
      <div className="acts">
        <span className="dim">Nothing runs from this page.</span>
        <span className="sp" />
        <button type="button" className="btn" onClick={onClose}>
          Close
        </button>
      </div>
    </Dialog>
  );
}

/** What attach creates in a cluster, from the generated inventory, and what Talos creates and keeps. */
function Created({ c }: { c: Cluster }) {
  const inv = useInventory();
  const d = inv.data;
  // The lines of the versions the cluster reports; every line when none is known (as lib/inventory's linesFor, on the fetched data).
  const seen = new Set((c.observed?.talosVersions ?? []).map((v) => minorLine(v).replace(/^v/, "")));
  const hit = (d?.lines ?? []).filter((l) => seen.has(l.line));
  const lines = hit.length ? hit : (d?.lines ?? []);
  const objects = (d?.objects ?? []).filter((o) => o.by !== "the agent");
  const remains = d?.remains ?? [];
  return (
    <section className="panel" aria-labelledby="inv-h">
      <div className="ph">
        <h2 id="inv-h">What attach created in the cluster</h2>
        <span className="sub">nothing else is created</span>
      </div>
      <table className="t inv2" aria-label="What attach created">
        <colgroup>
          <col style={{ width: "18%" }} />
          <col style={{ width: "40%" }} />
          <col style={{ width: "12%" }} />
          <col />
        </colgroup>
        <thead>
          <tr>
            <th>Object</th>
            <th>Name</th>
            <th>Created by</th>
            <th>Detach</th>
          </tr>
        </thead>
        <tbody>
          {!d || !d.objects ? (
            <tr key="load">
              <td colSpan={4} className="load">
                {inv.isError ? "The list could not be read: see docs/attach.md." : "Loading…"}
              </td>
            </tr>
          ) : (
            <>
              <tr className="grp">
                <th colSpan={4}>Talos configuration</th>
              </tr>
              {lines.map((l) => (
                <tr key={l.line} data-row>
                  <td>Talos {l.line}</td>
                  <td className="mono">{plain(l.forms[0]?.name ?? l.change).replace(/^the (field|document) /, "")}</td>
                  <td>attach</td>
                  <td>put back as it was before attach</td>
                </tr>
              ))}
              <tr className="grp">
                <th colSpan={4}>Kubernetes · {objects.length} objects</th>
              </tr>
              {objects.map((o) => (
                <tr key={o.ref} data-row>
                  <td>{o.kind}</td>
                  <td className="mono">{o.namespace ? `${o.namespace}/${o.name}` : o.name}</td>
                  <td>{o.by}</td>
                  <td>{removalWords[o.removal]}</td>
                </tr>
              ))}
              <tr className="grp">
                <th colSpan={4}>Created by Talos when the feature is on · {remains.length}</th>
              </tr>
              {remains.map((r) => (
                <tr key={r.what} data-row>
                  <td colSpan={2}>
                    <Ticks s={r.what} />
                  </td>
                  <td>Talos</td>
                  <td>stays after detach</td>
                </tr>
              ))}
            </>
          )}
        </tbody>
      </table>
    </section>
  );
}

export default function ClusterAttachment() {
  return <ClusterFrame>{(c) => <Attachment c={c} />}</ClusterFrame>;
}

function Attachment({ c }: { c: Cluster }) {
  const now = useNow();
  const client = useQueryClient();
  const tokens = useQuery(getListJoinTokensQueryOptions(c.id, { sort: "-createdAt", pageSize: 50 }));
  // The token to revoke, with the cluster it belongs to: the request is made of this pair, whatever the screen shows by then.
  const [revoking, setRevoking] = useState<{ clusterId: string; token: JoinToken } | null>(null);
  const tokenCols = useColumnWidths(TOKEN_COLUMNS, "attachment.tokens");
  const state = c.attachment.state;
  const inv = useInventory();
  const [detaching, setDetaching] = useState(false);
  const manage = c.attachment.mode === "manage";
  // Drawn once the inventory (a file of the console's own build) answered, so that nothing moves when its rows arrive.
  if (inv.isPending) {
    return null;
  }
  return (
    <div className="stack">
      <PageHead
        facts={`${c.attachment.attachedAt ? `attached ${utc(c.attachment.attachedAt)}` : "no agent has joined yet"} · ${reported(c, now)}`}
      />
      <div className="two">
        <Card title={state === "pending" ? "Added, no agent yet" : state === "detached" ? "Detached by the owner" : `Attached, ${c.attachment.mode} mode`}>
          <Details
            items={[
              ["Mode", manage ? "Manage · the owner's grant, made in the cluster" : "Observe · minosd changes nothing in the cluster"],
              ...(manage ? [["Applying", <Applying c={c} />] as [string, ReactNode]] : []),
              [
                manage ? "Back to observe" : "Manage",
                switchable(c) ? (
                  <Link className="btn sm" to={`?manage=${manage ? "off" : "on"}`}>
                    {manage ? "Switch to observe…" : "Switch to manage…"}
                  </Link>
                ) : (
                  "only from the cluster"
                ),
              ],
            ]}
          />
        </Card>
        <Card
          title={
            <>
              Agent <Status tone={agentTone(state)} word={state} />
            </>
          }
        >
          <Details
            items={[
              ["Version", c.attachment.agentVersion ? <span className="mono">{c.attachment.agentVersion}</span> : "—"],
              ...(c.attachment.agentImage ? [["Image", <span className="mono">{c.attachment.agentImage}</span>] as [string, ReactNode]] : []),
              ["Update", <AgentUpdateLine c={c} />],
              ["Where", <span className="mono">{inv.data?.namespace ?? "minosd-system"}/minosd-agent</span>],
              ["Last report", c.attachment.lastSeenAt ? <span>{ago(c.attachment.lastSeenAt, now)} ago · <span className="mono">{utc(c.attachment.lastSeenAt)}</span></span> : "—"],
              ["Attached", c.attachment.attachedAt ? <span className="mono">{utc(c.attachment.attachedAt)}</span> : "not yet"],
              ["Talos access", "os:admin, issued by the cluster for 6 hours"],
            ]}
          />
        </Card>
      </div>
      <Created c={c} />
      <section className="panel" aria-labelledby="jt-h">
        <div className="ph">
          <Icon name="key-round" />
          <h2 id="jt-h">Join tokens</h2>
          <span className="sub">single use; the hub keeps a hash</span>
        </div>
        <div className="hx">
          <table className="t" {...tokenCols.table} aria-label="Join tokens">
            <ColGroup cols={tokenCols} />
            <thead>
              <tr>
                <Th cols={tokenCols} id="token" label="Token" />
                <Th cols={tokenCols} id="state" label="State" />
                <Th cols={tokenCols} id="issued" label="Created" />
                <Th cols={tokenCols} id="expires" label="Expires" />
                <Th cols={tokenCols} id="used" label="Used" />
                <Th cols={tokenCols} id="actions" label="Actions" className="r">
                  <span className="vh">Actions</span>
                </Th>
              </tr>
            </thead>
            <tbody>
              {!tokens.data ? (
                <tr key="load">
                  <td colSpan={6} className="load">
                    {tokens.isError ? "The hub did not answer." : "Loading…"}
                  </td>
                </tr>
              ) : !tokens.data.items.length ? (
                <tr key="empty">
                  <td colSpan={6} className="empty">
                    No join token was issued for this cluster.
                  </td>
                </tr>
              ) : (
                tokens.data.items.map((t) => (
                  <tr key={t.id} data-row>
                    <td className="mono">{t.id}</td>
                    <td>
                      <Status tone={t.state === "active" ? "ok" : "off"} word={t.state} />
                    </td>
                    <td>{ago(t.createdAt, now)} ago</td>
                    <td>{utc(t.expiresAt)}</td>
                    <td>{t.usedAt ? utc(t.usedAt) : <span className="dim">—</span>}</td>
                    <td className="r">
                      {t.state === "active" && (
                        <button type="button" className="btn sm" onClick={() => setRevoking({ clusterId: c.id, token: t })}>
                          Revoke<span className="vh"> {t.id}</span>
                        </button>
                      )}
                    </td>
                  </tr>
                ))
              )}
            </tbody>
          </table>
        </div>
        <div className="cl-b">
          <IssueJoinToken clusterId={c.id} clusterName={c.name} />
        </div>
      </section>
      <section className="panel dz" aria-labelledby="det-h">
        <div className="ph">
          <h2 id="det-h">Detach</h2>
        </div>
        <div className="cl-b dz-b">
          <p>Removes what attach created. It runs from your machine with your own kubeconfig and talosconfig, and does not need the hub.</p>
          <button type="button" className="btn danger" onClick={() => setDetaching(true)}>
            <Icon name="log-out" />
            Detach {c.name}…
          </button>
        </div>
      </section>
      {detaching && <DetachDialog c={c} onClose={() => setDetaching(false)} />}
      {revoking && revoking.clusterId === c.id && (
        <Confirm
          title={`Revoke join token ${revoking.token.id} of ${c.name}?`}
          text="It stops working at once. A joined agent is not affected."
          action="Revoke the token"
          onCancel={() => setRevoking(null)}
          onConfirm={async () => {
            await deleteJoinToken(revoking.clusterId, revoking.token.id);
            setRevoking(null);
            void client.invalidateQueries({ predicate: (q) => String(q.queryKey[0]).includes(`/clusters/${revoking.clusterId}/join-tokens`) });
          }}
        />
      )}
    </div>
  );
}
