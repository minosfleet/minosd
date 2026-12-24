// The remove wizard, a right-side panel of numbered steps: what goes and
// what stays, one minosctl detach command on the owner's own files and contexts (it deletes
// the agent's Deployment first, so that the agent says goodbye), the
// goodbye as the one live stream shows it, then "Delete record", the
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
import { agentTone, agentWord } from "../lib/tone";
import { removable, removeState } from "../lib/detachcmds";
import { ago } from "../lib/format";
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
      setError(`Couldn't delete the record: ${e instanceof Error ? e.message : "can't connect to minosd"}`);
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
            Run it where you ran attach: detach needs the attach-record.yaml saved there. If you attached by hand, drop --cluster-id and apply talos-detach-patch.yaml yourself.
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
          Manual steps: <DocRef page="attach.md" section="Detach by hand" />.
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
            <Status tone={agentTone(c.attachment.state)} word={agentWord(c.attachment.state)} />
          </p>
          {inv.data ? <GoesAndStays inventory={inv.data} /> : <p className="fwarn">Couldn't load the list of objects. See docs/attach.md.</p>}
          <Run c={c} focus />
          <ByHand />
          {/* Kept in sight at the foot of the panel: the commands after the goodbye make it long. */}
          <Live state={state} lastSeen={c.attachment.lastSeenAt} now={now} />
          {state === "silent" && (
            <div className="f">
              <label htmlFor={confirm}>
                Type <b className="data">{c.name}</b> to delete the record without a confirmed detach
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
          Delete record only
        </button>
        <span className="sp" />
        <button type="button" className="btn" onClick={onClose}>
          Close
        </button>
        <button type="button" className="btn danger" disabled={!can || busy} title={can ? undefined : allowed ? "Available after the agent detaches" : ROLE_WHY.remove} onClick={() => void remove()}>
          Delete record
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
              Check the command output for cleanup errors.
            </span>
          </div>
          <div className="live-s ok pin" role="status">
            <span>
              <b>Agent detached ✓</b>
            </span>
          </div>
        </>
      );
    case "silent":
      return (
        <div className="live-s warn pin" role="status">
          <span>
            <b>Agent disconnected</b>, last seen <span className="data">{ago(lastSeen, now)}</span> ago. Detach not confirmed.
          </span>
        </div>
      );
    default:
      return (
        <div className="live-s pin" role="status">
          <span className="spin" aria-hidden="true" />
          <span>
            <b>Waiting for the agent to detach…</b>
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
          <p>Deletes the configuration and history in minosd. The cluster itself is not changed.</p>
          <p className="fhint">If the agent still runs, it can't reconnect.</p>
          <details className="fold">
            <summary>Already ran the attach command?</summary>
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
          Delete record
        </button>
      </div>
    </div>
  );
}
