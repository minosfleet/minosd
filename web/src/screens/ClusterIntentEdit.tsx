// The configuration's change, in two steps on one page: the edit, then a
// review of what the draft changes against the saved version, whose main
// button saves and opens the apply's confirmation (each machine's change is
// shown there, before anything is sent). The text is saved with the version
// it was read at. A refused save lists the refused parts by
// line, path and reason, as the hub sends them, and nothing else; the hub
// never repeats a value of the text, and neither does this screen. The hub
// validates the text as it is typed, and again before a save; a save goes
// with warnings and errors too (the hub does not refuse it for them).

import "../styles/config.css";

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useRef, useState, type ReactNode } from "react";
import { Link, useNavigate } from "react-router";

import { ApiError, describedClusterText, intentTooLargeText, isDescribedCluster, isIntentTooLarge } from "../api/fetcher";
import { createClusterIntent, deleteClusterIntent, getGetClusterIntentQueryKey, getGetClusterIntentQueryOptions, replaceClusterIntent } from "../api/gen/minosd";
import type { Cluster, ClusterIntent, IntentRefusedPart } from "../api/gen/minosd.schemas";
import { contractsOf } from "../lib/contracts";
import { count, plural, utc } from "../lib/format";
import { checkedForm, reasonWords, textFormatted } from "../lib/intent";
import { canOperate, ROLE_WHY, useOnceTrue } from "../lib/roles";
import { meQuery } from "../shell/session";
import { dropsAValue } from "../lib/linediff";
import { useScreenKey } from "../shell/keys";
import { ColGroup, Th, useColumnWidths } from "../table/columns";
import { ClusterFrame } from "../ui/ClusterFrame";
import { PageHead } from "../ui/head";
import { Confirm } from "../ui/Dialog";
import { useDraftGuard } from "../ui/draftGuard";
import { useFormat } from "../ui/format";
import { useIntent } from "../ui/intent";
import { isWhole } from "../lib/intentform";
import { SaveStopsApply } from "../ui/saveStops";
import { PatchText, type EditorHandle } from "../ui/lazyText";
import { ProblemTable, selectLine, useValidation, ValidationLine, type Validation } from "../ui/validation";
import { Who } from "../ui/who";
import { Counts, DiffLines, diffCounts, useDiff } from "../ui/code";
import { StateBadge } from "../ui/page";
import { Alert, Card, Details } from "../ui/parts";
import { Icon } from "../shell/icons";

export default function ClusterIntentEdit() {
  return <ClusterFrame>{(c) => <Load c={c} />}</ClusterFrame>;
}

function Load({ c }: { c: Cluster }) {
  // The hub gives a viewer no text and refuses every write of theirs: the
  // page says so instead of an empty editor with buttons that would fail.
  // An editor once shown stays: a role lowered meanwhile is said by the refused save, with the text kept.
  const operator = useOnceTrue(canOperate(useQuery(meQuery()).data, c.id));
  return operator ? <Editable c={c} /> : <ViewOnly c={c} />;
}

function ViewOnly({ c }: { c: Cluster }) {
  return (
    <>
      <PageHead title="Change the configuration" trail={[{ label: "change" }]} facts="view only" />
      <Alert tone="info" title={ROLE_WHY.declare} action={<Link className="btn" to={`/clusters/${c.id}/intent`}>Open the configuration</Link>}>
        Your role shows the configuration&apos;s paths and states, not its text.
      </Alert>
    </>
  );
}

function Editable({ c }: { c: Cluster }) {
  const read = useIntent(c.id);
  // The editor takes the version read first and stays: neither a read in the
  // background nor one that fails replaces or removes the text typed here.
  const [first, setFirst] = useState<{ intent: ClusterIntent | undefined } | null>(null);
  if (!first && (read.state === "none" || read.state === "declared")) {
    setFirst({ intent: read.state === "declared" ? read.intent : undefined });
  }
  if (first) {
    const stale = read.state === "error" ? read.message : read.state === "declared" ? read.stale : "";
    return (
      <>
        {stale && (
          <p className="note stale" role="status">
            The hub did not answer the last read ({stale}). Your text is kept.
          </p>
        )}
        <Editor c={c} current={first.intent} />
      </>
    );
  }
  if (read.state === "error") {
    return <p className="note">The hub did not answer: {read.message}.</p>;
  }
  return <p className="note dim">Loading…</p>;
}

/** What the last save attempt came to, in the words of this screen. */
type Outcome =
  | { kind: "refused"; parts: IntentRefusedPart[] }
  | { kind: "moved" }
  | { kind: "notDeleted" }
  | { kind: "lost" }
  | { kind: "gone" }
  | { kind: "failed"; text: string }
  | null;

/** Whether this browser names the command key Cmd. */
const mac = typeof navigator !== "undefined" && /Mac|iPhone|iPad/.test(navigator.platform);

function Editor({ c, current }: { c: Cluster; current: ClusterIntent | undefined }) {
  const client = useQueryClient();
  const navigate = useNavigate();
  const back = `/clusters/${c.id}/intent`;
  // The version this text was read at: a save sends it, and the hub refuses the save if another came since.
  const [base, setBase] = useState(current);
  const [text, setText] = useState(current?.patches ?? "");
  const [outcome, setOutcome] = useState<Outcome>(null);
  const [busy, setBusy] = useState(false);
  const [deleting, setDeleting] = useState(false);
  // The text, or what it changes against the saved version.
  const [changes, setChanges] = useState(false);
  // The edit, or the review of the draft; the editor stays in the page, hidden, while it is reviewed.
  const [step, setStep] = useState<"edit" | "review">("edit");
  const manage = c.attachment.mode === "manage";
  // With nothing declared the hub numbers the save itself, after the versions it kept: no number is promised here.
  const next = base ? base.version + 1 : undefined;
  const area = useRef<EditorHandle>(null);
  const whole = isWhole(base);
  // Without a saved version the next save starts settings, whatever a deleted one was.
  const as = base ?? { form: "settings" as const };
  const settings = as.form === "settings";
  const contracts = contractsOf(c.observed?.talosVersions);
  const [chosen, setContract] = useState("");
  const contract = chosen || contracts[0];
  // The whole form is checked when it is saved.
  const { v, check } = useValidation(c.id, whole ? "" : text, undefined, checkedForm(as));
  // Format and Rewrite answer a new text; it replaces this one only on the person's word.
  const fmt = useFormat({
    clusterId: c.id,
    // A text Format does not read is not sent.
    text: !whole && textFormatted(as, text) ? text : "",
    v,
    onReplace: (t) => {
      setText(t);
      area.current?.focus();
    },
  });
  // One key per text sent: a create whose answer was lost is sent again with the same key.
  const keys = useRef(new Map<string, string>());
  // Leaving with text that differs from the saved version asks first: Esc, a
  // key or the palette of the console, a link, or closing the page.
  const dirty = text !== (base?.patches ?? "");
  const { ask, question } = useDraftGuard(dirty, "Your changes to the configuration are not saved.");
  useScreenKey("Escape", () => {
    if (step === "review") {
      setStep("edit");
      return;
    }
    if (!ask(back)) {
      navigate(back);
    }
  });
  const refresh = () => client.invalidateQueries({ predicate: (q) => String(q.queryKey[0]).startsWith(`/api/v1alpha1/clusters/${c.id}/intent`) });

  const review = () => {
    if (!text.trim() || (!base && !contract)) {
      return;
    }
    setOutcome(null);
    setChanges(false);
    setStep("review");
  };

  // Saves the draft; "apply" then opens the apply's confirmation on the Configuration page.
  const save = async (then: "apply" | "later") => {
    if (busy) {
      return;
    }
    setBusy(true);
    setOutcome(null);
    try {
      // The advice of the hub, shown beside the text; the save goes whatever it says.
      await check();
      if (base) {
        await replaceClusterIntent(c.id, { patches: text }, { headers: { "If-Match": `"${base.etag}"` } });
      } else {
        const said = `${contract} ${text}`;
        let key = keys.current.get(said);
        if (!key) {
          key = crypto.randomUUID();
          keys.current.set(said, key);
        }
        await createClusterIntent(c.id, { patches: text, contract }, { headers: { "Idempotency-Key": key } });
      }
      await refresh();
      navigate(back, then === "apply" ? { state: { apply: true } } : undefined);
    } catch (e) {
      if (base && e instanceof ApiError && e.status === 404) {
        // Deleted meanwhile: the text stays, and the next save declares it anew.
        setBase(undefined);
        setOutcome({ kind: "gone" });
      } else {
        setOutcome(outcomeOf(e, Boolean(base)));
      }
      // What was refused is shown beside the text, where it can be fixed.
      setStep("edit");
    } finally {
      setBusy(false);
    }
  };

  // The version saved meanwhile, read again on the person's word: the text typed here is replaced only then.
  // A read that fails keeps the text and the version it was read at; only an intent that is gone makes the next save a declaration.
  const reload = async () => {
    try {
      const fresh = await client.fetchQuery({ ...getGetClusterIntentQueryOptions(c.id), staleTime: 0 });
      setBase(fresh);
      setText(fresh.patches ?? "");
      setOutcome(null);
    } catch (e) {
      if (e instanceof ApiError && e.status === 404) {
        setBase(undefined);
        setOutcome({ kind: "gone" });
      } else {
        setOutcome({ kind: "failed", text: "the current version could not be read" });
      }
    }
  };

  const goTo = (line: number) => {
    if (!changes) {
      selectLine(area.current, line);
      return;
    }
    setChanges(false);
    // The text field is back in the next frame.
    setTimeout(() => selectLine(area.current, line), 0);
  };

  const onKey = (e: KeyboardEvent) => {
    // Format reads the patches form only: with the whole form its key does nothing, as its buttons are not shown.
    if (!whole && fmt.onKey(e)) {
      return;
    }
    if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) {
      e.preventDefault();
      review();
    }
  };

  const diff = useDiff(base?.patches ?? "", text);
  const { add, del } = diffCounts(diff);
  const lines = text ? text.replace(/\n$/, "").split("\n").length : 0;
  const errLine = v.state === "done" ? v.result.problems.find((x) => x.severity === "error" && x.line)?.line : undefined;
  const errors = !whole && v.state === "done" && v.result.errors > 0;
  const reviewing = step === "review";
  const editActions = (
    <>
      {base && (
        <button type="button" className="btn danger" onClick={() => setDeleting(true)}>
          <Icon name="trash-2" />
          Delete…
        </button>
      )}
      <Link className="btn" to={back} aria-keyshortcuts="Escape">
        Cancel <kbd aria-hidden="true">Esc</kbd>
      </Link>
      {!whole && fmt.buttons}
      <button type="button" className="btn primary" disabled={busy || !text.trim() || (!base && !contract)} onClick={review} aria-keyshortcuts="Control+Enter Meta+Enter">
        Review <kbd aria-hidden="true">{mac ? "⌘ Enter" : "Ctrl Enter"}</kbd>
      </button>
    </>
  );
  const reviewActions = (
    <>
      <button type="button" className="btn" onClick={() => setStep("edit")} aria-keyshortcuts="Escape">
        Back to the edit <kbd aria-hidden="true">Esc</kbd>
      </button>
      <button type="button" className={manage && base ? "btn" : "btn primary"} disabled={busy} onClick={() => void save("later")}>
        {next === undefined ? "Save" : manage ? `Save as version ${next}, apply later` : `Save as version ${next}`}
      </button>
      {/* A new text covers no machine: there is nothing to apply yet. */}
      {manage && base && (
        <button type="button" className="btn primary" disabled={busy || errors} onClick={() => void save("apply")}>
          Save and apply…
        </button>
      )}
    </>
  );
  return (
    <>
      <PageHead
        title={next === undefined ? "Write settings by hand" : `Version ${next}`}
        trail={[{ label: next === undefined ? "draft" : `v${next} draft` }]}
        badge={<StateBadge tone="acc" word="Draft" />}
        facts={
          base?.refused
            ? `the hub refuses version ${base.version} and does not show it; write new patches`
            : base
              ? `editing the base · version ${base.version} stays until you save`
              : "nothing is compared until you save"
        }
        actions={reviewing ? reviewActions : editActions}
      />
      <ChangeSteps at={reviewing ? 2 : 1} manage={manage && Boolean(base)} />
      {reviewing && <SaveStopsApply clusterId={c.id} />}
      {reviewing && <Review base={base} next={next} add={add} del={del} lines={lines} diff={diff} whole={whole} manage={manage} v={v} errors={errors} />}
      <div className="stack" hidden={reviewing}>
      <Result outcome={outcome} base={base} onLine={goTo} onReload={() => void reload()} />
      {!base && (
        <Alert tone="info" title="These settings cover no machine yet">
          <p>A machine is added after its own settings are read, so nothing it holds is lost.</p>
        </Alert>
      )}
      {base && !whole && !settings && dropsAValue(diff) && (
        <p className="note dim" role="note">
          Deleting a line removes nothing from the machines. To take a value back, revert the apply that set it (Activity, or the apply&apos;s page), or remove it with talosctl.
        </p>
      )}
      {v.state === "done" && v.result.errors > 0 && (
        <Alert
          tone="err"
          title={`${plural(v.result.errors, "error")}${v.result.warnings ? `, ${plural(v.result.warnings, "warning")}` : ""}`}
          action={
            errLine ? (
              <button type="button" className="btn" onClick={() => goTo(errLine)}>
                Go to line {errLine}
              </button>
            ) : undefined
          }
        >
          <p>A save is still possible; an apply waits until they are fixed.</p>
        </Alert>
      )}
      <div className="cm">
        <div className="col">
          <section className="panel" aria-labelledby="pe-h">
            <div className="ph">
              <h2 id="pe-h">{whole ? "Configuration" : settings ? "Settings" : "Patches"}</h2>
              {base && <Counts add={add} del={del} />}
              <div className="r">
                <div className="seg" role="group" aria-label="Show">
                  <button type="button" className="chip" aria-pressed={!changes} onClick={() => setChanges(false)}>
                    Text
                  </button>
                  <button type="button" className="chip" aria-pressed={changes} disabled={!base} onClick={() => setChanges(true)}>
                    Changes
                  </button>
                </div>
              </div>
            </div>
            <div className="fileh">
              <Icon name="file-text" />
              <b>base</b>
              <span className="dim">for all machines</span>
              <span className="vv" data-row>
                {base ? (
                  <>
                    v{base.version} <Icon name="chevron-right" /> <b>v{base.version + 1} draft</b>
                  </>
                ) : (
                  <b>new draft</b>
                )}
              </span>
            </div>
            {!base &&
              (contract ? (
                <div className="body fld-l">
                  <label htmlFor="ct">Defaults of Talos</label>
                  <select className="sel" id="ct" value={contract} onChange={(e) => setContract(e.target.value)}>
                    {contracts.map((x, n) => (
                      <option key={x} value={x}>
                        {x}
                        {n === 0 ? ", what the cluster runs" : ""}
                      </option>
                    ))}
                  </select>
                  <span className="dim small">The version the cluster was made with fits best. Import finds it by itself.</span>
                </div>
              ) : (
                <p className="body note" role="status">
                  Settings are a difference from Talos&apos;s defaults of a version, and the agent has not said which one the machines run yet.
                </p>
              ))}
            {changes && base ? (
              diff ? (
                <DiffLines diff={diff} label={`Version ${base.version} to the draft`} kept={whole} />
              ) : (
                <p className="body dim">The texts are too long to compare here.</p>
              )
            ) : (
              <PatchText area={area} value={text} onChange={setText} onKeyDown={onKey} v={v} label={whole ? "Configuration, YAML" : settings ? "Settings, YAML" : "Patches, YAML"} whole={whole} focus talosVersions={c.observed?.talosVersions} />
            )}
            <div className="pf">
              {whole ? <span className="dim">checked when saved</span> : <ValidationLine v={v} />}
              <span className="sp" />
              <span data-row>{plural(lines, "line")} · YAML</span>
            </div>
          </section>
          {!whole && (
            <section className="panel" aria-labelledby="pr-h">
              <div className="ph">
                <h2 id="pr-h">Problems</h2>
                <span className="dim">from the hub&apos;s validators</span>
              </div>
              {/* Below the text, so that nothing above moves when the hub's answer arrives. */}
              <div className="body">
                <ProblemTable v={v} onLine={goTo} />
              </div>
            </section>
          )}
        </div>
        <div className="col">
          <Card title="Draft">
            <Details
              items={[
                ["Based on", base ? <span data-row>{base.version} · {utc(base.savedAt)}</span> : "nothing declared"],
                ...(base ? [["Saved by", <Who a={base.savedBy} />] as [ReactNode, ReactNode]] : []),
                ...(base ? [["Lines", <span data-row>+{add} −{del}</span>] as [ReactNode, ReactNode]] : []),
              ]}
            />
            {whole ? (
              <p className="body rules">
                The machines&apos; whole configuration, as the import read it. A value shown as &ldquo;kept on the machine&rdquo; (<span className="mono">!kept</span>) stays on the machine: delete its whole line to drop it. A layer may remove a field with{" "}
                <span className="mono">$patch: delete</span>; this text removes nothing. Saving changes no node.
              </p>
            ) : settings ? (
              <p className="body rules">
                The cluster&apos;s settings over Talos&apos;s defaults, in Talos&apos;s own documents. A line you delete goes back to Talos&apos;s default on the machines at the next apply. No secrets or fields Talos hides. Saving changes no node.
              </p>
            ) : (
              <p className="body rules">
                Strategic-merge patches, as <span className="mono">talosctl patch</span> takes them. No secrets or fields Talos hides. Saving changes no node.
              </p>
            )}
          </Card>
        </div>
      </div>
      </div>
      {fmt.dialog}
      {question}
      {deleting && (
        <Confirm
          title={`Delete the intent of ${c.name}?`}
          text="The agent stops comparing and the reports go. Nothing changes in the cluster."
          action="Delete the intent"
          onCancel={() => setDeleting(false)}
          onConfirm={async () => {
            // The version this page read is the one deleted: one saved since stays, and the page says so.
            try {
              await deleteClusterIntent(c.id, base ? { headers: { "If-Match": `"${base.etag}"` } } : undefined);
            } catch (e) {
              if (e instanceof ApiError && e.status === 412) {
                setDeleting(false);
                setOutcome({ kind: "notDeleted" });
                return;
              }
              if (isDescribedCluster(e)) {
                setDeleting(false);
                setOutcome({ kind: "failed", text: describedClusterText });
                return;
              }
              // Already gone (deleted elsewhere, or a first answer was lost): what was asked for is done.
              if (!(e instanceof ApiError && e.status === 404)) {
                throw e;
              }
            }
            // Gone: its paths are none at once, so that the intent is not asked again (a 404) before they are read.
            const paths = `/api/v1alpha1/clusters/${c.id}/intent/paths`;
            client.setQueriesData<{ items: unknown[] }>({ predicate: (q) => q.queryKey[0] === paths }, (old) => (old ? { ...old, items: [], nextCursor: undefined } : old));
            client.removeQueries({ queryKey: getGetClusterIntentQueryKey(c.id), exact: true });
            navigate(back);
            void client.invalidateQueries({ predicate: (q) => String(q.queryKey[0]).startsWith(`${paths.slice(0, -"/paths".length)}/`) });
          }}
        >
          <SaveStopsApply clusterId={c.id} act="Deleting" />
        </Confirm>
      )}
    </>
  );
}

/** A save that did not go through, said from the status alone: never the hub's detail of a refused text. */
function outcomeOf(e: unknown, replace: boolean): Outcome {
  if (e instanceof ApiError) {
    const refused = (e.problem as { refused?: IntentRefusedPart[] } | undefined)?.refused;
    if (e.status === 422 && Array.isArray(refused) && refused.length) {
      return { kind: "refused", parts: refused };
    }
    if (isDescribedCluster(e)) {
      return { kind: "failed", text: describedClusterText };
    }
    if (isIntentTooLarge(e)) {
      return { kind: "failed", text: intentTooLargeText };
    }
    if (e.status === 412 || e.status === 409) {
      return { kind: "moved" };
    }
    if (e.status === 422) {
      return { kind: "failed", text: "the hub refused the request" };
    }
    if (e.status === 403) {
      return { kind: "failed", text: "your role does not allow it" };
    }
    if (e.status === 401) {
      return { kind: "failed", text: "your session has ended: sign in again in a new tab, then save here, your text stays" };
    }
    if (e.status < 500) {
      return { kind: "failed", text: `the hub answered ${e.status}` };
    }
  }
  // No answer, or not the hub's: a declaration is sent again with the same key and is not made twice; a replace may have gone through.
  return replace ? { kind: "lost" } : { kind: "failed", text: "the hub's answer was lost; save again to repeat the same request" };
}

function Result({ outcome, base, onLine, onReload }: { outcome: Outcome; base: ClusterIntent | undefined; onLine(line: number): void; onReload(): void }) {
  if (!outcome) {
    return null;
  }
  const stays = base ? `version ${base.version} stays` : "nothing was declared";
  switch (outcome.kind) {
    case "refused":
      return (
        <div className="refused" role="alert">
          <p>
            <b>Not saved.</b> The hub refused {count(outcome.parts.length)} {outcome.parts.length === 1 ? "part" : "parts"}; {stays}.
          </p>
          <RefusedParts parts={outcome.parts} onLine={onLine} />
        </div>
      );
    case "moved":
      return (
        <div className="refused" role="alert">
          <p>
            <b>Not saved.</b> Another version was saved meanwhile. Copy your text if you need it, then{" "}
            <button type="button" className="lk" onClick={onReload}>
              load the current version
            </button>
            .
          </p>
        </div>
      );
    case "notDeleted":
      return (
        <div className="refused" role="alert">
          <p>
            <b>Not deleted.</b> Another version was saved meanwhile, and it stays.{" "}
            <button type="button" className="lk" onClick={onReload}>
              Load the current version
            </button>{" "}
            before you delete it.
          </p>
        </div>
      );
    case "lost":
      return (
        <div className="refused" role="alert">
          <p>
            <b>Not known if saved:</b> the hub&apos;s answer was lost.{" "}
            <button type="button" className="lk" onClick={onReload}>
              Load the current version
            </button>{" "}
            to see.
          </p>
        </div>
      );
    case "gone":
      return (
        <div className="refused" role="alert">
          <p>
            <b>Not saved: the configuration was deleted meanwhile.</b> Your text stays here. A new configuration is settings: save it as such, or import the cluster.
          </p>
        </div>
      );
    case "failed":
      return (
        <div className="refused" role="alert">
          <p>
            <b>Not saved:</b> {outcome.text}; {stays}.
          </p>
        </div>
      );
  }
}

const REFUSED_COLUMNS = [{ id: "line", width: "64px" }, { id: "path", width: "36%" }, { id: "why" }];

function RefusedParts({ parts, onLine }: { parts: IntentRefusedPart[]; onLine(line: number): void }) {
  const cols = useColumnWidths(REFUSED_COLUMNS, "intent.refused");
  return (
    <div className="hx">
      <table className="t" {...cols.table} aria-label="Refused parts">
        <ColGroup cols={cols} />
        <thead>
          <tr>
            <Th cols={cols} id="line" label="Line" />
            <Th cols={cols} id="path" label="Path" />
            <Th cols={cols} id="why" label="Why" />
          </tr>
        </thead>
        <tbody>
          {parts.map((p, i) => (
            <tr key={i}>
              <td className="num">
                <button type="button" className="lk" onClick={() => onLine(p.line)} aria-label={`Go to line ${p.line}`}>
                  {p.line}
                </button>
              </td>
              <td className="mono">{p.path || <span className="dim">—</span>}</td>
              <td>{reasonWords(p.reason)}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

/** The steps of a change: the edit, its review, and the apply (only where the cluster is managed). */
function ChangeSteps({ at, manage }: { at: 1 | 2; manage: boolean }) {
  const steps = manage ? ["Edit", "Review", "Apply"] : ["Edit", "Review"];
  return (
    <ol className="imp-steps" aria-label="Steps of the change">
      {steps.map((t, n) => (
        <li key={t} className={n + 1 === at ? "on" : n + 1 < at ? "done" : ""} aria-current={n + 1 === at ? "step" : undefined}>
          {t}
        </li>
      ))}
    </ol>
  );
}

/** The draft against the saved version: the outcome in a sentence, then the lines. */
function Review(p: {
  base: ClusterIntent | undefined;
  next: number | undefined;
  add: number;
  del: number;
  lines: number;
  diff: ReturnType<typeof useDiff>;
  whole: boolean;
  manage: boolean;
  v: Validation;
  errors: boolean;
}) {
  const { base, next, add, del } = p;
  const what = !base
    ? `The new configuration holds ${plural(p.lines, "line")}.`
    : add || del
      ? `Version ${next} adds ${plural(add, "line")} and removes ${plural(del, "line")} against version ${base.version}.`
      : `Version ${next} is the same text as version ${base.version}.`;
  const then = !base
    ? "It covers no machine: read the machines after the save, then apply."
    : p.manage
    ? "Nothing changes on a machine yet: Save and apply shows each machine's change before anything is sent."
    : "This cluster is observed: saving changes no machine, and the agent compares the machines with it.";
  return (
    <section className="panel" aria-labelledby="rv-h">
      <div className="ph">
        <h2 id="rv-h">What the draft changes</h2>
        {base && <Counts add={add} del={del} />}
        <div className="r">{p.whole ? <span className="dim">checked when saved</span> : <ValidationLine v={p.v} />}</div>
      </div>
      <p className="body">
        <b>{what}</b> {then}
      </p>
      {p.errors && <p className="body note err">The hub&apos;s validators found errors: saving is still possible; an apply waits until they are fixed.</p>}
      {p.diff ? <DiffLines diff={p.diff} label={base ? `Version ${base.version} to the draft` : "The draft"} kept={p.whole} /> : <p className="body dim">The texts are too long to compare here.</p>}
    </section>
  );
}
