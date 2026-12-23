// Import the whole configuration: the agent reads every machine after
// Talos's own redaction (createConfigImport), the page follows the import
// until it is ready, then shows the hub's proposal: the base, the role
// layers and the machines' own layers, with what stays on the machines.
// The proposal is asked for in the settings form first: the machines'
// differences from Talos's defaults of one version (ADR 0213); when the
// agent gives none, the page says why and proposes the whole form.
// Save makes it the cluster's intent in the proposal's form (saveConfigImport),
// replacing the intent the proposal names. Cancel drops the read values at
// once (deleteConfigImport); otherwise the hub drops them an hour after
// the read. With an intent of the whole form the read is compared with it
// first (Differences, 5A), and ?add=<machine> takes one machine not in the
// configuration in, ?add=all every one (AddMachine, 6A).

import "../styles/config.css";

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useRef, useState, type ReactNode } from "react";
import { Link, useNavigate, useSearchParams } from "react-router";

import { ApiError } from "../api/fetcher";
import { createConfigImport, deleteConfigImport, getGetConfigImportProposalQueryOptions, getGetConfigImportQueryOptions, listMachines, saveConfigImport } from "../api/gen/minosd";
import type { Cluster, ClusterIntent, ConfigImport, ConfigImportKeptReason, ConfigImportMachineReason, ConfigImportPart, ConfigImportProposal, ConfigImportSettings, Machine } from "../api/gen/minosd.schemas";
import { canOperate, failure } from "../lib/applyStart";
import { failureWords } from "../lib/configImport";
import { ago, count, plural } from "../lib/format";
import { useNow } from "../lib/useNow";
import { isLive, viewState } from "../lib/tone";
import { meQuery } from "../shell/session";
import { ClusterFrame } from "../ui/ClusterFrame";
import { CodeLines } from "../ui/code";
import { PageHead } from "../ui/head";
import { useIntent } from "../ui/intent";
import { Alert, Card } from "../ui/parts";
import { SaveStopsApply } from "../ui/saveStops";
import { AddMachine, Differences } from "./ImportDifferences";
import { targetWords } from "../lib/layers";

/** The most machines a cluster's view holds: their names are read up to it. */
const MAX_MACHINES = 256;

/** How often a pending or reading import is read again. */
const POLL_MS = 2000;

export default function ClusterConfigImport() {
  return <ClusterFrame>{(c) => <Import c={c} />}</ClusterFrame>;
}

async function machinesOf(clusterId: string): Promise<Machine[]> {
  const out: Machine[] = [];
  let cursor: string | undefined;
  do {
    const page = await listMachines({ clusterId: [clusterId], pageSize: 200, ...(cursor ? { cursor } : {}) });
    out.push(...page.items);
    cursor = page.nextCursor;
  } while (cursor && out.length < MAX_MACHINES);
  return out;
}

const reasonWords: Record<ConfigImportMachineReason, string> = {
  unreachable: "not reached",
  unreadable: "not readable by the agent",
  privateKey: "holds a private key outside Talos's secrets: nothing sent",
  secretCopied: "a secret of Talos is also written elsewhere: nothing sent",
};

// Why a machine read gave no settings, as the agent or the hub names it, and what the owner can
// do about it where something can be done.
const settingsWords: Record<string, string> = {
  noControlPlane: "no control plane was read to make Talos's defaults with. Import again when one answers",
  noCleanContract: "a secret of the cluster stands where the defaults of that Talos version do not keep it. Read again with the closest version; if none was asked for, settings cannot say this cluster yet",
  unknownContract: "it was not read against the Talos version asked, or the hub does not know that version. Read again with another version",
  secretInSettings: "it holds a private key in a text of its own (a manifest, a file), or a token other than its cluster's. Move the key out of the configuration, then import again",
  identityInSettings: "it says who the cluster is otherwise than the cluster's secrets do (an endpoint, a CA). On a worker, make it the same as the control plane with talosctl. During a CA rotation, or with a CA of your own added on Talos 1.14, settings cannot say this machine: remove nothing for it",
  tooLarge: "its configuration and settings are too large to send together. Move its long files or manifests out, then import again",
  notFixpoint: "Talos's defaults with its settings do not give back what it runs. This is a fault of minosd: please report it",
  unreadable: "its settings could not be made from its configuration, for example without a cluster endpoint or a kubelet version",
};

/** Why the import proposes the whole configuration and not settings, in a sentence. */
function noSettings(s: ConfigImportSettings | undefined, name: (id: string) => string): string {
  if (s?.state === "mixedContracts") {
    return `The machines' configurations are Talos's defaults of different versions (${(s.contracts ?? []).join(", ")}).`;
  }
  const w = s?.without ?? [];
  if (s?.state === "settingsMissing" && w.length) {
    const first = w[0];
    const why = first?.reason ? (settingsWords[first.reason] ?? first.reason) : "the cluster's agent is older than this import";
    return `No settings for ${first ? name(first.machineId) : "a machine"}${w.length > 1 ? ` and ${plural(w.length - 1, "more machine")}` : ""}: ${why}.`;
  }
  return "The hub gave no settings for this read.";
}

const keptWords: Record<ConfigImportKeptReason, string> = {
  secret: "Talos's secrets",
  identity: "The cluster's identity",
  ownedByUpgrades: "Images owned by upgrades",
};

function Import({ c }: { c: Cluster }) {
  const me = useQuery(meQuery());
  const operator = canOperate(me.data, c.id);
  const back = `/clusters/${c.id}/intent`;
  const [search, setSearch] = useSearchParams();
  const add = search.get("add") ?? undefined;
  // From the configuration page's "Convert" (ADR 0216): straight to the proposal, no comparison first.
  const convert = search.get("convert") === "1";
  const read = useIntent(c.id);
  const intent = read.state === "declared" && read.intent.form === "whole" ? read.intent : undefined;
  // One machine is taken into settings too; settings are not compared with a read here.
  const into = add && read.state === "declared" && read.intent.form !== "patches" ? read.intent : undefined;
  const [id, setId] = useState<string | undefined>(undefined);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  // One key per body: a retry of the same version sends the same create, another version a new one.
  const key = useRef({ contract: "", value: "" });
  const live = isLive(viewState(c.attachment));

  // A contract: read against that Talos version's defaults (ADR 0214); none: the agent takes the closest.
  const start = async (contract?: string): Promise<boolean> => {
    if (busy) {
      return false;
    }
    setBusy(true);
    setError("");
    if (!key.current.value || key.current.contract !== (contract ?? "")) {
      key.current = { contract: contract ?? "", value: crypto.randomUUID() };
    }
    try {
      const made = await createConfigImport(c.id, contract ? { contract } : {}, { headers: { "Idempotency-Key": key.current.value } });
      key.current = { contract: "", value: "" };
      setId(made.id);
      return true;
    } catch (e) {
      setError(failure(e));
      return false;
    } finally {
      setBusy(false);
    }
  };

  let body;
  if (me.data && !operator) {
    body = <Alert tone="info" title="Only operators import">The read holds the cluster's configuration in clear.</Alert>;
  } else if (!id) {
    const setting = c.attachment.configImport;
    body = (
      <Card title="Read the machines">
        {!intent && !add && <ImportSteps at={1} />}
        <div className="cbody">
          <p>The agent reads each machine's configuration. Talos's secrets and the cluster's identity stay on the machines.</p>
          {(intent ?? into) && <p>{add ? `The hub then shows what ${add === "all" ? "the machines" : "the machine"} would add to the configuration.` : `The hub then shows where the machines differ from version ${intent?.version}.`}</p>}
          <p className="dim">Nothing is saved until you save. The hub drops the values within an hour.</p>
          {setting === "forbidden" && <p className="note stale">{failureWords.importForbidden}</p>}
          {setting === undefined && <p className="note stale">{failureWords.agentTooOld}</p>}
          {!live && (
            <p className="note stale">
              The agent of {c.name} is not connected, so nothing can read the machines now. If the cluster was detached, attach it again first.
            </p>
          )}
          {error && (
            <p className="note stale" role="alert">
              {error}
            </p>
          )}
        </div>
        <div className="acts body">
          <button type="button" className="btn primary" disabled={busy || setting !== "allowed" || !live} onClick={() => void start()}>
            Read the machines
          </button>
          <Link className="btn" to={back}>
            Cancel
          </Link>
        </div>
      </Card>
    );
  } else {
    const shown = id;
    body = (
      <Following
        c={c}
        id={id}
        back={back}
        again={() => setId(undefined)}
        held={busy}
        error={error}
        readAgainst={(line) => {
          // The new read is made first; only then is the one shown dropped (the hub would drop it within the hour).
          void start(line).then(async (made) => {
            if (made) {
              await deleteConfigImport(c.id, shown).catch(() => undefined);
            }
          });
        }}
        intent={intent}
        into={into}
        known={read.state !== "loading"}
        add={add}
        convert={convert}
        onAdd={(m) => setSearch({ add: m })}
      />
    );
  }
  const title = add === "all" ? "Import the machines" : add ? "Import a machine" : intent ? "Compare with the cluster" : "Import the configuration";
  return (
    <>
      <PageHead title={title} trail={[{ label: "Configuration", to: back }, { label: title }]} />
      {body}
    </>
  );
}

/** The import as it goes: read again until it is ready or ended. */
function Following({
  c,
  id,
  back,
  again,
  held,
  error,
  readAgainst,
  intent,
  into,
  known,
  add,
  convert,
  onAdd,
}: {
  c: Cluster;
  id: string;
  back: string;
  again(): void;
  /** A new read is being made: the proposal shown takes no step meanwhile. */
  held: boolean;
  /** Why the new read could not be made; the proposal shown stays as it was. */
  error: string;
  readAgainst(line: string): void;
  intent: ClusterIntent | undefined;
  /** The version one machine (add) is taken into. */
  into: ClusterIntent | undefined;
  /** Whether the intent was read: until then the read is neither compared nor proposed. */
  known: boolean;
  add: string | undefined;
  /** Open on the proposal: the intent is of an old form, and an import converts it. */
  convert: boolean;
  onAdd(machineId: string): void;
}) {
  // Against an intent of the whole form the read is compared first; the
  // proposal (the whole cluster again, replacing every part) is asked for.
  const [whole, setWhole] = useState(convert);
  const imp = useQuery({
    ...getGetConfigImportQueryOptions(c.id, id),
    // A read the hub refuses (the role went, the cluster was removed) is not asked for again.
    refetchInterval: (q) => (q.state.status !== "error" && q.state.data && (q.state.data.state === "pending" || q.state.data.state === "reading") ? POLL_MS : false),
  });
  const ready = imp.data?.state === "ready";
  const compare = Boolean(intent) && !whole;
  const asked = ready && known && !compare && !add;
  const settings = useQuery({ ...getGetConfigImportProposalQueryOptions(c.id, id, { form: "settings" }), enabled: asked, retry: false, staleTime: Infinity });
  const inSettings = settings.data?.settings?.state === "ready";
  // The whole form only once the settings form is known to give nothing.
  const proposal = useQuery({ ...getGetConfigImportProposalQueryOptions(c.id, id), enabled: asked && Boolean(settings.data) && !inSettings, retry: false, staleTime: Infinity });
  const machines = useQuery({ queryKey: ["import-machines", c.id], queryFn: () => machinesOf(c.id), enabled: ready });

  // Once the import is ready, a read that fails keeps the choices made in it and is said in a line.
  // One the hub refuses (the values were dropped, the role went) leaves nothing to save from.
  const refused = imp.error instanceof ApiError && (imp.error.status === 404 || imp.error.status === 403);
  if (imp.isError && (!ready || refused)) {
    return <Alert tone="err" title="The import cannot be read">{failure(imp.error)}</Alert>;
  }
  const i = imp.data;
  if (!i || i.state === "pending" || i.state === "reading") {
    return (
      <div className="note dim">
        <p>{i?.state === "reading" ? "The agent is reading the machines…" : "Waiting for the agent…"}</p>
        {!isLive(viewState(c.attachment)) && (
          <p role="alert">The agent of {c.name} is not connected: the read starts when it is back, and not at all if the cluster was detached.</p>
        )}
        <p>
          <button
            type="button"
            className="btn"
            onClick={() => {
              // Best effort: an import nobody saves is dropped by the hub within the hour anyway.
              void deleteConfigImport(c.id, id).catch(() => undefined);
              again();
            }}
          >
            Stop waiting
          </button>
        </p>
      </div>
    );
  }
  if (i.state === "failed" || i.state === "expired") {
    return (
      <Alert tone="err" title={i.state === "expired" ? "The values were dropped" : "The import failed"} action={<button type="button" className="btn" onClick={again}>Read again</button>}>
        <p>{i.state === "expired" ? "An import is kept for an hour after the read." : (i.failure && failureWords[i.failure]) || i.failure}</p>
      </Alert>
    );
  }
  if ((!machines.data && !machines.isError) || !known) {
    return <p className="note dim">Loading…</p>;
  }
  const named = new Map((machines.data ?? []).map((m) => [m.id, m.hostname || m.id]));
  const nameOf = (m: string) => named.get(m) ?? m;
  const shown = (what: ReactNode) => (
    <>
      {imp.isError && (
        <p className="note stale" role="status">
          The hub did not answer the last read ({String(imp.error.message)}): what is shown may be out of date.
        </p>
      )}
      {what}
    </>
  );
  if (add && into) {
    // "all": every machine read that the version does not cover.
    const covered = new Set(into.machineIds ?? []);
    const ids = add === "all" ? i.machines.filter((m) => m.read && !covered.has(m.machineId)).map((m) => m.machineId) : [add];
    return shown(<AddMachine c={c} i={i} into={into} machineIds={ids} name={nameOf} back={back} />);
  }
  if (compare && intent) {
    return shown(<Differences c={c} i={i} intent={intent} name={nameOf} back={back} onWhole={() => setWhole(true)} onAdd={onAdd} />);
  }
  if (inSettings && settings.data) {
    return shown(<Proposal c={c} i={i} p={settings.data} name={nameOf} back={back} readAgainst={readAgainst} held={held} error={error} />);
  }
  const failed = settings.isError ? settings.error : proposal.isError ? proposal.error : null;
  if (failed) {
    const e = failed;
    return (
      <Alert tone="err" title="No proposal" action={<button type="button" className="btn" onClick={again}>Read again</button>}>
        <p>{e instanceof ApiError ? e.message : failure(e)}</p>
      </Alert>
    );
  }
  if (!proposal.data) {
    return <p className="note dim">Loading…</p>;
  }
  return shown(<Proposal c={c} i={i} p={proposal.data} name={nameOf} back={back} why={noSettings(settings.data?.settings, nameOf)} />);
}

// pathsOf says what a part names: its paths, or, for a part that only keeps
// documents its machines hold with no field the text writes, that.
function pathsOf(p: ConfigImportPart): string {
  return p.paths > 0 ? plural(p.paths, "path") : "documents only";
}

function partName(p: ConfigImportPart, name: (id: string) => string): string {
  if (!p.target) {
    return "Common";
  }
  if (p.target.kind === "role") {
    return p.target.role === "controlplane" ? "Control planes" : "Workers";
  }
  return p.target.kind === "machine" ? `Machine ${name(p.target.machineId)}` : p.target.kind === "labels" ? "Labels" : targetWords(p.target, name);
}

function Proposal({
  c,
  i,
  p,
  name,
  back,
  why,
  readAgainst,
  held = false,
  error = "",
}: {
  c: Cluster;
  i: ConfigImport;
  p: ConfigImportProposal;
  name(id: string): string;
  back: string;
  why?: string;
  readAgainst?(line: string): void;
  held?: boolean;
  error?: string;
}) {
  const now = useNow();
  const navigate = useNavigate();
  const client = useQueryClient();
  const [shown, setShown] = useState(0);
  const [busy, setBusy] = useState(false);
  const [outcome, setOutcome] = useState("");
  const key = useRef(crypto.randomUUID());
  const unread = i.machines.filter((m) => !m.read);
  const paths = p.parts.reduce((n, x) => n + x.paths, 0);
  const kept = new Map<ConfigImportKeptReason, number>();
  for (const k of p.kept) {
    kept.set(k.reason, (kept.get(k.reason) ?? 0) + 1);
  }
  const refused = p.refusedParts.length > 0;
  const part = p.parts[shown];
  // Review, then the check and the save: the check is the proposal held against its own read.
  const [step, setStep] = useState<2 | 3>(2);

  const save = async () => {
    if (busy || refused) {
      return;
    }
    setBusy(true);
    setOutcome("");
    try {
      await saveConfigImport(c.id, i.id, { ...(p.replacesVersion ? { intentVersion: p.replacesVersion } : {}), ...(p.form === "settings" ? { form: "settings" as const } : {}) }, { headers: { "Idempotency-Key": key.current } });
      const prefix = `/api/v1alpha1/clusters/${c.id}/intent`;
      await client.invalidateQueries({ predicate: (q) => String(q.queryKey[0]).startsWith(prefix) });
      navigate(back);
    } catch (e) {
      setOutcome(e instanceof ApiError ? e.message : failure(e));
    } finally {
      setBusy(false);
    }
  };
  const cancel = async () => {
    // The values are dropped now rather than in an hour; a failure here
    // changes nothing of the cluster, and the hub drops them anyway.
    await deleteConfigImport(c.id, i.id).catch(() => undefined);
    navigate(back);
  };

  if (step === 3) {
    return (
      <div className="cfg imp">
        <ImportSteps at={3} />
        <CheckStep p={p} name={name} />
        {outcome && (
          <p className="note stale" role="alert">
            {outcome}
          </p>
        )}
        <SaveStopsApply clusterId={c.id} />
        {p.replacesVersion !== undefined && <p className="note">Saving replaces version {p.replacesVersion}: its text and every part.</p>}
        <div className="imp-bar">
          <button type="button" className="btn" disabled={busy} onClick={() => setStep(2)}>
            Back
          </button>
          <span className="sp" />
          <span className="dim">{p.replacesVersion ? `Saves version ${p.replacesVersion + 1} of the configuration.` : "Saves the configuration."} Nothing changes on the cluster.</span>
          <button type="button" className="btn primary" disabled={busy || refused} onClick={() => void save()}>
            Save the configuration
          </button>
        </div>
      </div>
    );
  }
  return (
    <div className="cfg imp">
      <ImportSteps at={2} />
      <div className="imp-bar">
        <span className="dim">
          Read from {count(p.machineIds.length)} of {plural(i.machines.length, "machine")} {ago(p.readAt, now)} ago · {plural(paths, "path")} · nothing is saved until you save
        </span>
        <span className="sp" />
        <button type="button" className="btn" disabled={busy || held} onClick={() => void cancel()}>
          Cancel
        </button>
        <button type="button" className="btn primary" disabled={refused || held} onClick={() => setStep(3)}>
          Next: check and save
        </button>
      </div>
      {outcome && (
        <p className="note stale" role="alert">
          {outcome}
        </p>
      )}
      {p.form === "settings" ? (
        <p className="note">
          {plural(paths, "setting")} differ from Talos {p.contract}&apos;s defaults. Everything else on the machines is Talos&apos;s default and is not written down.
        </p>
      ) : (
        why && (
          <p className="note">
            {why} The proposal is the machines&apos; whole configuration.
          </p>
        )
      )}
      {p.form === "settings" && readAgainst && (p.contracts?.length ?? 0) > 1 && (
        <div className="note" role="group" aria-label="Talos's defaults of which version">
          <p>
            Talos&apos;s defaults of which version? A cluster keeps those of the version it was created on, also after upgrades. Another choice changes no machine, only how many of Talos&apos;s defaults are written down as your settings.
          </p>
          {error && (
            <p className="note stale" role="alert">
              The proposal below stays: {error}
            </p>
          )}
          <ul>
            {(p.contracts ?? []).map((x) => (
              <li key={x.contract}>
                {x.contract} · {plural(x.lines, "line")}{" "}
                {x.contract === p.contract ? (
                  <span className="dim">this proposal</span>
                ) : x.refused ? (
                  <span className="dim">would carry a secret</span>
                ) : (
                  <button type="button" className="btn sm" disabled={held} onClick={() => readAgainst(x.contract)}>
                    Read against {x.contract}
                  </button>
                )}
              </li>
            ))}
          </ul>
        </div>
      )}
      <div className="cm imp-cm">
        <div>
          <Card title="Parts proposed">
            <table className="t parts">
              <tbody>
                {p.parts.map((x, n) => (
                  <tr key={n} className={n === shown ? "on" : ""} onClick={() => setShown(n)}>
                    <td>
                      <button type="button" className="lnk pn" aria-pressed={n === shown} onClick={() => setShown(n)}>
                        {partName(x, name)}
                      </button>
                    </td>
                    <td className="num" data-row>
                      {x.paths > 0 ? x.paths : "documents"}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </Card>
          <Card title="Not in the text">
            <ul className="imp-left" data-row>
              {[...kept].map(([reason, n]) => (
                <li key={reason}>
                  {keptWords[reason] ?? reason}: {plural(n, "path")}
                </li>
              ))}
              {unread.map((m) => (
                <li key={m.machineId}>
                  {name(m.machineId)}: {(m.reason && reasonWords[m.reason]) || "not read"}
                </li>
              ))}
              {p.refusedParts.map((r, n) => (
                <li key={`r${n}`}>
                  {r.target ? partName({ target: r.target, patches: "", paths: 1, machines: 1 }, name) : "Common"}: refused as a save would refuse it
                </li>
              ))}
            </ul>
          </Card>
        </div>
        <Card title={part ? partName(part, name) : "Text"} actions={part && <span className="dim small">{plural(part.machines, "machine")} · {pathsOf(part)}</span>}>
          {part && <CodeLines text={part.patches} label={partName(part, name)} kept />}
        </Card>
      </div>
    </div>
  );
}

/** The three steps of an import, the current one marked. */
function ImportSteps({ at }: { at: 1 | 2 | 3 }) {
  const steps = ["Read the machines' configuration", "Review what is common, what differs", "Save with a check that nothing changes"];
  return (
    <ol className="imp-steps" aria-label="Steps of the import">
      {steps.map((t, n) => (
        <li key={t} className={n + 1 === at ? "on" : n + 1 < at ? "done" : ""} aria-current={n + 1 === at ? "step" : undefined}>
          {t}
        </li>
      ))}
    </ol>
  );
}

/** The hub's check of a proposal against its own read, in a sentence and the machines it names. */
function CheckStep({ p, name }: { p: ConfigImportProposal; name(id: string): string }) {
  const c = p.check;
  const all = p.machineIds.length;
  const passed = c.changing.length === 0 && c.notChecked.length === 0;
  return (
    <Alert tone={passed ? "ok" : "warn"} title={passed ? "The check passed" : c.changing.length ? `${plural(c.changing.length, "machine")} would change` : "Some machines could not be checked"}>
      <p>
        Applying this configuration would change nothing on {count(c.unchanged)} of {plural(all, "machine")}.
      </p>
      {c.changing.length > 0 && (
        <ul data-row>
          {c.changing.map((m) => (
            <li key={m.machineId}>
              {name(m.machineId)}: {plural(m.paths, "path")}
            </li>
          ))}
        </ul>
      )}
      {c.notChecked.length > 0 && <p>Not checked: {c.notChecked.map(name).join(", ")}.</p>}
      <p className="dim">
        {passed
          ? "Each machine was built from the parts that reach it and compared with what it runs, setting by setting."
          : "Saving is still allowed: the configuration then says what you want, and the page shows the machines that differ. Nothing is applied by saving."}
      </p>
    </Alert>
  );
}
