// The panel of the management switch (a right-side panel, as the add and
// remove wizards): what management grants, the owner's one minosctl command,
// the wait for the agent's report, and the hub's setting `apply`. The hub
// never switches the agent: the owner's command does, in the cluster, and
// the steps tick themselves when the agent reports its new mode on the live
// stream.
//
// On: the command, then the wait for the manage mode, then `apply` set to
// onRequest. Off: `apply` set to report first (no request reaches the
// agent from then on), then the command, then the wait for observe. The
// hub's setting is written only when a person clicks its step: opening the
// panel changes nothing, and closing it after the agent switched leaves
// `apply` where it was, as `minosctl manage on|off` does.
//
// While the agent is awaited the panel closes only by its ✕: the Dialog's
// `keep` says so when Esc or a click outside is tried.

import { useQuery } from "@tanstack/react-query";
import { useId, useState, type ReactNode } from "react";

import { getGetAgentImagesQueryOptions } from "../api/gen/minosd";
import type { AgentMode, Cluster } from "../api/gen/minosd.schemas";
import { imageFlag, loadWhere, manageCommand, operates, saveWhere, type Where } from "../lib/manage";
import { Icon } from "../shell/icons";
import { meQuery } from "../shell/session";
import { Command } from "../wizards/parts";
import { useApplyWrite } from "./applyWrite";
import { Dialog } from "./Dialog";

export default function ManagePanel({ c, to, onClose }: { c: Cluster; to: AgentMode; onClose(): void }) {
  const me = useQuery(meQuery()).data;
  if (!me || !operates(me, c.id)) {
    return null;
  }
  return <Panel key={`${c.id}/${to}`} c={c} on={to === "manage"} onClose={onClose} />;
}

function Panel({ c, on, onClose }: { c: Cluster; on: boolean; onClose(): void }) {
  const [where, setWhereState] = useState<Where>(() => loadWhere(c.id));
  const setWhere = (w: Where) => {
    setWhereState(w);
    saveWhere(c.id, w);
  };
  const { write, busy, error } = useApplyWrite();
  // The agent's image of the new mode, as the hub was given it.
  const images = useQuery(getGetAgentImagesQueryOptions());
  const image = on ? images.data?.agentManageImage : images.data?.agentImage;
  const manage = c.attachment.mode === "manage";
  const applying = (c.apply ?? "report") === "onRequest";
  // On: the agent reports manage, then the hub applies on request. Off: the hub stops applying, then the agent observes.
  const reported = on ? manage : !manage;
  const hubDone = on ? applying : !applying;
  const done = reported && hubDone;
  // The hub's step is due once its turn comes; only its button writes it.
  const due = on ? reported && !hubDone : !hubDone;
  // Off: the command is given once the hub applies nothing more.
  const commandShown = on || hubDone;
  const locked = !done && commandShown && !reported;

  const cmd = manageCommand(on, c.id, where, image, images.data?.agentImage);
  const hubStep = (
    <Step key="hub" n={on ? 3 : 1} done={hubDone} now={due} title={on ? "Resume applying" : "Pause applying"}>
      {!on && !hubDone && <p className="fhint">Cancels a running apply or upgrade.</p>}
      {due && (
        <button type="button" className="btn sm primary" disabled={busy} onClick={() => void write(c, on ? "onRequest" : "report")} data-focus>
          {busy ? "Saving…" : on ? "Resume applying" : "Pause applying"}
        </button>
      )}
      {error && due && (
        <p className="fwarn" role="alert">
          {error}
        </p>
      )}
    </Step>
  );
  const cmdStep = (
    <Step key="cmd" n={on ? 1 : 2} done={reported} now={commandShown && !reported} title="Run command">
      {commandShown && !reported && (
        <>
          <Fields where={where} onChange={setWhere} />
          {images.isPending ? (
            <p className="fhint">Loading…</p>
          ) : (
            <Command label="the command" lines={[cmd]} focus />
          )}
          {on && cmd.includes(" --agent-image ") && <p className="fhint">minosctl manage on also writes manage-off.yaml. Apply it with kubectl to turn management off without minosctl.</p>}
          {!images.isPending && !image && (
            <p className="fwarn">{images.isError ? "Couldn't load the agent image. Replace IMAGE@sha256:DIGEST in the command." : `${imageFlag(on)} is not set on the minosd server. Replace IMAGE@sha256:DIGEST in the command.`}</p>
          )}
        </>
      )}
    </Step>
  );
  const waitStep = (
    <Step key="wait" n={on ? 2 : 3} done={reported} now={commandShown && !reported} title="Wait for agent">
      {commandShown && !reported && (
        <p className="fhint row">
          <span className="spin" aria-hidden="true" />
          Waiting for the agent…
        </p>
      )}
    </Step>
  );

  return (
    <Dialog title={on ? "Turn on management" : "Turn off management"} onClose={onClose} panel keep={locked ? "Still waiting for the agent. Close with ✕." : undefined}>
      <div className="pw" data-locked={locked || undefined}>
        <div className="pb">
          <div className="sb wz solo">
            {on ? (
              <p>
                The agent can then do what cluster-admin can: read and change every object, Secrets included. Anyone who controls minosd can change this cluster.
              </p>
            ) : (
              <p>minosd can no longer change this cluster.</p>
            )}
            <ol className="vst">{on ? [cmdStep, waitStep, hubStep] : [hubStep, cmdStep, waitStep]}</ol>
            {done && (
              <div className="live-s ok" role="status">
                <span>
                  <b>{on ? "Management is on" : "Management is off"}</b>
                </span>
              </div>
            )}
          </div>
        </div>
        <div className="df acts">
          <span className="sp" />
          {!locked && (
            <button type="button" className={`btn${done ? " primary" : ""}`} onClick={onClose} data-focus={done || undefined}>
              {done ? "Done" : "Close"}
            </button>
          )}
        </div>
      </div>
    </Dialog>
  );
}

function Step({ n, done, now, title, children }: { n: number; done: boolean; now: boolean; title: string; children?: ReactNode }) {
  return (
    <li className={done ? "done" : undefined} aria-current={now && !done ? "step" : undefined}>
      <div className="sh">
        <span className="n" aria-hidden="true">
          {done ? <Icon name="tick" className="i mk" /> : <span className="nb">{n}</span>}
        </span>
        {title}
        {done && <span className="vh"> (done)</span>}
      </div>
      {children && <div className="sb wz">{children}</div>}
    </li>
  );
}

/** The kubeconfig file and context the command names, kept in this browser per cluster. */
function Fields({ where, onChange }: { where: Where; onChange(w: Where): void }) {
  const file = useId();
  const ctx = useId();
  return (
    <div className="picks">
      <div className="f">
        <label htmlFor={file}>Kubeconfig</label>
        <input id={file} className="filter plain" value={where.kubeconfig} onChange={(e) => onChange({ ...where, kubeconfig: e.target.value })} placeholder="~/.kube/config" autoComplete="off" spellCheck={false} />
      </div>
      <div className="f">
        <label htmlFor={ctx}>Kube context</label>
        <input id={ctx} className="filter plain" value={where.context} onChange={(e) => onChange({ ...where, context: e.target.value })} placeholder="KUBE_CONTEXT" autoComplete="off" spellCheck={false} />
      </div>
    </div>
  );
}
