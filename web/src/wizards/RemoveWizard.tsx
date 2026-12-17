// The remove wizard, a right-side panel of numbered steps: what goes and
// what stays, one minosctl detach command on the owner's own files and contexts (it deletes
// the agent's Deployment first, so that the agent says goodbye), the
// goodbye as the one live stream shows it, then "Remove from the hub", the
// API's delete of the cluster. A cluster that is gone, or that no agent ever
// joined, is removed from the hub with its name typed. The way by hand is
// in the documentation, one fold away. The four fields of the command are
// kept in this browser per cluster, as the add wizard keeps them.

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { forgetCluster } from "../lib/browserstore";
import { canOperate, ROLE_WHY } from "../lib/roles";
import { meQuery } from "../shell/session";
import { useEffect, useId, useRef, useState } from "react";

import { useInventory } from "../api/inventory";
import { holdReads, isHeld, releaseReads } from "../api/live";
import { deleteCluster, getGetClusterQueryOptions } from "../api/gen/minosd";
import type { Cluster } from "../api/gen/minosd.schemas";
import { agentTone } from "../lib/tone";
import { removable, removeState } from "../lib/detachcmds";
import { ago, plural } from "../lib/format";
import { detachCommand, loadFiles, saveFiles, type Files } from "../lib/minosctl";
import { useNow } from "../lib/useNow";
import { DocRef, Status } from "../ui/bits";
import { GoesAndStays } from "./goes";
import { Command, FilesFields } from "./parts";
import "../styles/cluster.css";

export function RemoveWizard({ cluster, onClose, onRemoved }: { cluster: Cluster; onClose(): void; onRemoved(name: string): void }) {
  const live = useQuery(getGetClusterQueryOptions(cluster.id));
  const c = live.data ?? cluster;
  const state = removeState(c.attachment.state);
  const [gone, setGone] = useState(state === "pending");
  return gone ? (
    <Gone c={c} pending={state === "pending"} onBack={state === "pending" ? onClose : () => setGone(false)} onRemoved={onRemoved} />
  ) : (
    <Detach c={c} onClose={onClose} onGone={() => setGone(true)} onRemoved={onRemoved} />
  );
}

function useRemove(c: Cluster, onRemoved: (name: string) => void) {
  const client = useQueryClient();
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const inFlight = useRef(false);
  const remove = async () => {
    if (inFlight.current) {
      return;
    }
    inFlight.current = true;
    setBusy(true);
    setError("");
    // Nothing of this cluster is read again from here on: a read that
    // reached the hub after the delete would answer 404 (live updates of
    // other objects keep coming). A read already sent is cancelled.
    const path = `/api/v1alpha1/clusters/${c.id}`;
    holdReads(path);
    try {
      await client.cancelQueries({ predicate: (q) => isHeld(q.queryKey) });
      await deleteCluster(c.id);
      // What was typed for its commands in this browser goes with it.
      forgetCluster(c.id);
      // The lists read again. What was read of this cluster itself is
      // dropped by the owner once this panel is gone: dropped while the
      // panel still shows it, it would be read again and answer 404.
      void client.invalidateQueries({ predicate: (q) => q.queryKey[0] === "/api/v1alpha1/clusters" });
      onRemoved(c.name);
    } catch (e) {
      releaseReads(path);
      inFlight.current = false;
      setBusy(false);
      setError(`Not removed: ${e instanceof Error ? e.message : "the hub did not answer"}`);
    }
  };
  return { remove, error, busy };
}

/** The one command, on the fields typed, remembered per cluster. */
function Run({ c, focus }: { c: Cluster; focus: boolean }) {
  const [files, setFiles] = useState<Files>(() => loadFiles(c.id));
  const body = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (focus) {
      body.current?.querySelector<HTMLElement>("[data-focus]")?.focus();
    }
  }, [focus]);
  return (
    <div className="wz" ref={body}>
      <ol className="dsteps">
        <li>
          <FilesFields
            value={files}
            onChange={(f) => {
              setFiles(f);
              saveFiles(c.id, f);
            }}
          />
        </li>
        <li>
          <Command label="the command" lines={detachCommand({ clusterId: c.id, files })} focus />
          <p className="fhint">
            Lists what it deletes, then asks. Run it where attach ran; attached by hand: drop --cluster-id, apply its patch.
          </p>
        </li>
      </ol>
    </div>
  );
}

/** Detach by hand, in the documentation: it works also when the hub is gone. */
function ByHand() {
  return (
    <details className="fold">
      <summary>Without minosctl</summary>
      <div className="in">
        <p className="fhint">
          kubectl and talosctl by hand: <DocRef page="attach.md" section="Detach by hand" />.
        </p>
      </div>
    </details>
  );
}

function Detach({ c, onClose, onGone, onRemoved }: { c: Cluster; onClose(): void; onGone(): void; onRemoved(name: string): void }) {
  const now = useNow();
  const state = removeState(c.attachment.state);
  const inv = useInventory();
  const { remove, error, busy } = useRemove(c, onRemoved);
  const [typed, setTyped] = useState("");
  const confirm = useId();
  const cps = c.observed?.machines.controlPlane;
  // After the goodbye the button is offered; for a silent agent (no goodbye) the name is typed first.
  // The hub lets an operator of the cluster remove it: a viewer is told so, and is offered no button the hub would refuse.
  const me = useQuery(meQuery()).data;
  const allowed = !me?.grants || canOperate(me, c.id);
  const can = allowed && (removable(state) || (state === "silent" && typed === c.name));

  // Drawn once the inventory answered, so that nothing in the panel moves when it arrives.
  if (inv.isPending) {
    return (
      <p className="sb solo" role="status">
        Loading…
      </p>
    );
  }
  return (
    <div className="pw">
      <div className="pb">
        <div className="sb wz solo">
          <p className="stl">
            <b>
              <span className="data">{c.name}</span>
            </b>
            <span>
              agent <Status tone={agentTone(c.attachment.state)} word={c.attachment.state} />
            </span>
            {cps !== undefined && <span>{plural(cps, "control plane")}</span>}
          </p>
          <ul className="how">
            <li>The agent goes first, to say goodbye; then what attach made; then the Talos setting.</li>
            <li>The namespace goes last, if nothing of yours is in it.</li>
          </ul>
          {inv.data ? <GoesAndStays inventory={inv.data} /> : <p className="fwarn">The list of what attach made could not be read: see docs/attach.md.</p>}
          <Run c={c} focus />
          <ByHand />
          {/* Kept in sight at the foot of the panel: the commands after the goodbye make it long. */}
          <Live state={state} lastSeen={c.attachment.lastSeenAt} now={now} />
          {state === "silent" && (
            <div className="f">
              <label htmlFor={confirm}>
                Type <b className="data">{c.name}</b> to remove it without a goodbye
              </label>
              <input id={confirm} className="filter plain" value={typed} onChange={(e) => setTyped(e.target.value)} autoComplete="off" spellCheck={false} />
            </div>
          )}
          <p className="ferr" role="status">
            {error}
          </p>
        </div>
      </div>
      <div className="df acts">
        <button type="button" className="lnk" onClick={onGone}>
          The cluster is gone?
        </button>
        <span className="sp" />
        <button type="button" className="btn" onClick={onClose}>
          Close
        </button>
        <button type="button" className="btn danger" disabled={!can || busy} title={can ? undefined : allowed ? "After the goodbye" : ROLE_WHY.remove} onClick={() => void remove()}>
          Remove from the hub
        </button>
      </div>
    </div>
  );
}

function Live({ state, lastSeen, now }: { state: ReturnType<typeof removeState>; lastSeen: string | undefined; now: number }) {
  switch (state) {
    case "detached":
      return (
        <>
          {/* The goodbye is the agent's; the clean-up is the command's, and the console cannot see how it ended. */}
          <div className="live-s" role="note">
            <span>
              <b>Clean-up:</b> see the command's output.
            </span>
          </div>
          <div className="live-s ok pin" role="status">
            <span>
              <b>The agent disconnected ✓</b>
            </span>
          </div>
        </>
      );
    case "silent":
      return (
        <div className="live-s warn pin" role="status">
          <span>
            <b>No goodbye;</b> the agent is silent for <span className="data">{ago(lastSeen, now)}</span>.
          </span>
        </div>
      );
    default:
      return (
        <div className="live-s pin" role="status">
          <span className="spin" aria-hidden="true" />
          <span>
            <b>Waiting for the goodbye…</b> <span className="dim">after the command</span>
          </span>
        </div>
      );
  }
}

function Gone({ c, pending, onBack, onRemoved }: { c: Cluster; pending: boolean; onBack(): void; onRemoved(name: string): void }) {
  const [typed, setTyped] = useState("");
  const { remove, error, busy } = useRemove(c, onRemoved);
  const field = useId();
  const me = useQuery(meQuery()).data;
  const allowed = !me?.grants || canOperate(me, c.id);
  const ok = allowed && typed === c.name;
  const input = useRef<HTMLInputElement>(null);
  useEffect(() => input.current?.focus(), []);
  return (
    <div className="pw">
      <div className="pb">
        <div className="sb wz solo">
          {pending ? <p>No agent has joined it. Nothing is run in a cluster.</p> : <p>For a cluster that no longer exists. Nothing is run in it.</p>}
          <p className="fhint">If it still runs, its agent is refused from now on.</p>
          <details className="fold">
            <summary>Ran the command of Add? Undo it:</summary>
            <div className="in">
              <p className="fhint">
                <DocRef page="attach.md" section="Detach by hand" />
              </p>
            </div>
          </details>
          <form
            className="f"
            onSubmit={(e) => {
              e.preventDefault();
              if (ok) {
                void remove();
              }
            }}
          >
            <label htmlFor={field}>
              Type <b className="data">{c.name}</b> to confirm
            </label>
            <input ref={input} id={field} className="filter plain" value={typed} onChange={(e) => setTyped(e.target.value)} autoComplete="off" spellCheck={false} data-step-focus data-focus />
          </form>
          <p className="ferr" role="status">
            {error}
          </p>
        </div>
      </div>
      <div className="df acts">
        <span className="sp" />
        <button type="button" className="btn" onClick={onBack}>
          {pending ? "Cancel" : "Back"}
        </button>
        <button type="button" className="btn danger" disabled={!ok || busy} title={allowed ? undefined : ROLE_WHY.remove} onClick={() => void remove()}>
          Remove from the hub
        </button>
      </div>
    </div>
  );
}
