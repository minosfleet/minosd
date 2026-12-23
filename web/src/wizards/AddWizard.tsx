// The add wizard (a right-side panel): the cluster's Talos line, name and
// labels, then one minosctl command with a one-time link, on the owner's
// own files and contexts, and the steps the hub sees as the one live stream
// shows them: the link fetched, the agent joined, its first report.
//
// The link's address is a secret until something fetches it. It is held in
// this component's state only: the create is called directly, never through
// the query or mutation cache, and closing the panel, or leaving the page,
// drops it. A link that expires, or a new expiry, makes a new link; a new
// link ends the cluster's links that were not fetched. The four fields of
// the command are kept in this browser per cluster; the link never is.

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useRef, useState, type FormEvent, type ReactNode } from "react";
import { Link } from "react-router";

import { ApiError } from "../api/fetcher";
import { createAttachLink, createCluster, getGetAttachLinkQueryOptions, getGetClusterQueryOptions, getGetHubQueryOptions, getGetTalosAccessPatchesQueryOptions, getListJoinTokensQueryOptions, listAttachLinks } from "../api/gen/minosd";
import type { AttachLink, AttachLinkIssued, Cluster } from "../api/gen/minosd.schemas";
import { defaultLine, NS, reportedLine } from "../lib/attachcmds";
import { addState, countdown, DEFAULT_EXPIRY, EXPIRIES, linkRefusal, safeUrl, stepsSeen, type AddState } from "../lib/attachlink";
import { agentsLine, attachLine, lineSteps, runStopped } from "../lib/attachline";
import { parseLabels } from "../lib/labels";
import { answerLost, idempotent } from "../lib/issue";
import { attachCommand, kubeFlags, loadFiles, saveFiles, type Files } from "../lib/minosctl";
import { ago } from "../lib/format";
import { useNow } from "../lib/useNow";
import { Icon } from "../shell/icons";
import "../styles/attach.css";
import { DocRef, Facts } from "../ui/bits";
import { LabelChips } from "../ui/clusterCells";
import { KEEP_TYPED } from "../ui/Dialog";
import { Checklist, Command, FilesFields, Pick } from "./parts";

const namePattern = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/;

const listsOfClusters = (q: { queryKey: readonly unknown[] }) => String(q.queryKey[0]).startsWith("/api/v1alpha1/clusters");

/** Link unused: its address cannot be shown again once the panel closes. */
export const KEEP_LINK = "The link is unused: close with ✕ to end it.";

/**
 * onKeep is told what closing the panel would lose, or "" when nothing:
 * a link nothing has fetched yet, or a name or labels typed and not sent.
 * The panel then closes only by its close button.
 */
export function AddWizard({ start, onClose, onKeep }: { start?: Cluster; onClose(): void; onKeep?(keep: string): void }) {
  const client = useQueryClient();
  const [cluster, setCluster] = useState<Cluster | null>(start ?? null);
  const [issued, setIssued] = useState<AttachLinkIssued | null>(null);
  const [expiry, setExpiry] = useState(DEFAULT_EXPIRY);
  const [line, setLine] = useState("");
  const [files, setFiles] = useState<Files | null>(() => (start ? loadFiles(start.id) : null));
  const [linkError, setLinkError] = useState("");
  const [making, setMaking] = useState(false);
  // A link of this cluster that something fetched before the panel opened: it cannot be shown again.
  const [spent, setSpent] = useState<AttachLink | null>(null);
  const now = useNow(1000);

  // The page is left: the link goes with it, as a secret shown once does.
  useEffect(() => {
    window.addEventListener("pagehide", onClose);
    return () => window.removeEventListener("pagehide", onClose);
  }, [onClose]);

  const id = cluster?.id ?? "";
  const live = useQuery({ ...getGetClusterQueryOptions(id), enabled: Boolean(cluster) });
  const c = live.data ?? cluster ?? undefined;
  const link = useQuery({ ...getGetAttachLinkQueryOptions(id, issued?.id ?? ""), enabled: Boolean(issued) });
  const linkNow = link.data ?? issued ?? undefined;
  // The link is gone from the hub (the cluster was removed elsewhere, or the link was ended): its
  // line is taken away, since running it would only get a 404.
  const linkGone = link.error instanceof ApiError && link.error.status === 404;
  if (linkGone && issued) {
    setIssued(null);
    setLinkError("The hub no longer has this link: the cluster was removed, or the link was ended. Close this panel, or make a new link.");
  }
  const used = linkNow?.state === "used";
  // The hub's version names the release whose attach.sh the line fetches.
  const hub = useQuery({ ...getGetHubQueryOptions(), staleTime: Infinity, retry: false });
  // A cluster opened again whose agent is bound gets no link (the hub answers 409): said at once.
  const [bound] = useState(() => start?.attachment.state === "connected" || start?.attachment.state === "stale");
  const joined = c?.attachment.state === "connected" || c?.attachment.state === "stale";
  // The join token the fetch issued is read again while the agent is awaited (live events, and a poll: no event says it expired).
  const tokens = useQuery({ ...getListJoinTokensQueryOptions(id, { sort: "-createdAt", pageSize: 20 }), enabled: Boolean(issued) && used, refetchInterval: used && !joined ? 15_000 : false });
  const state: AddState = addState({ cluster: c, link: linkNow, tokens: tokens.data?.items, now });
  const seen = stepsSeen({ cluster: c, link: spent ?? linkNow, tokens: tokens.data?.items });

  // The Talos lines the hub knows. Picked before the record is made (it only
  // points the by-hand fold at that line's inventory), then fixed in the
  // step's summary; the line the cluster reports wins once it reports one.
  const patches = useQuery(getGetTalosAccessPatchesQueryOptions());
  const lines = (patches.data?.lines ?? []).map((l) => l.line);
  const reported = [...(c?.observed?.talosVersions ?? [])];
  const knownLine = reportedLine(lines, reported) || line;
  const shownLine = knownLine || defaultLine(lines);

  // One request at a time; the newest asked for wins.
  const asked = useRef(0);
  const makeLink = useCallback(async (clusterId: string, seconds: number) => {
    const n = ++asked.current;
    setMaking(true);
    setLinkError("");
    setSpent(null);
    try {
      const l = await createAttachLink(clusterId, { expiresInSeconds: seconds }, idempotent(crypto.randomUUID()));
      if (n === asked.current) {
        setIssued(l);
      }
    } catch (e) {
      if (n === asked.current) {
        setIssued(null);
        setLinkError(
          answerLost(e)
            ? "The answer was lost. Make a new link: it ends any the hub made."
            : (e instanceof ApiError && linkRefusal(e.status)) || `Not made: ${e instanceof Error ? e.message : "the hub refused"}`,
        );
      }
    } finally {
      if (n === asked.current) {
        setMaking(false);
      }
    }
  }, []);

  // Entering the command makes the link: for a new cluster when it is added,
  // for one opened again here. A cluster opened again whose last link was
  // fetched shows that link as spent first, unless its agent came and said
  // goodbye since: that link brought the attachment that ended.
  const entered = useRef("");
  useEffect(() => {
    if (!start || bound || entered.current === start.id) {
      return;
    }
    entered.current = start.id;
    const cluster = start;
    void (async () => {
      try {
        const last = (await listAttachLinks(cluster.id, { sort: "-createdAt", pageSize: 1 })).items[0];
        const ended = cluster.attachment.state === "detached" && Date.parse(last?.usedAt ?? "") <= Date.parse(cluster.attachment.lastSeenAt ?? "");
        if (last?.state === "used" && !ended) {
          setSpent(last);
          return;
        }
      } catch {
        // Nothing known of earlier links: a new one is made.
      }
      void makeLink(cluster.id, expiry);
    })();
  }, [start, bound, expiry, makeLink]);

  const [typed, setTyped] = useState(false);
  const holding = Boolean(issued) && state === "unused";
  const keep = holding ? KEEP_LINK : !cluster && typed ? KEEP_TYPED : "";
  useEffect(() => onKeep?.(keep), [keep, onKeep]);

  const newLink = (seconds = expiry) => {
    if (cluster) {
      setExpiry(seconds);
      void makeLink(cluster.id, seconds);
    }
  };
  const changeFiles = (f: Files) => {
    setFiles(f);
    if (cluster) {
      saveFiles(cluster.id, f);
    }
  };

  // The focus follows the steps: the line's Copy when the line appears (the first field when
  // there is no line), the outcome after.
  const panel = useRef<HTMLDivElement>(null);
  const focusKey = !cluster ? "name" : `${state}:${issued ? "cmd" : spent ? "spent" : "wait"}`;
  const lastFocus = useRef("");
  useEffect(() => {
    if (lastFocus.current === focusKey || focusKey.endsWith(":wait") || focusKey.startsWith("waiting")) {
      return;
    }
    const first = lastFocus.current === "";
    lastFocus.current = focusKey;
    if (first && focusKey === "name") {
      return; // The dialog puts the focus on the name itself.
    }
    panel.current?.querySelector<HTMLElement>("[data-step-focus]")?.focus();
  }, [focusKey]);

  const f = files ?? loadFiles(id);
  const ticks = lineSteps({ link: spent ?? linkNow, cluster: c });
  const stopped = !joined && runStopped(spent ?? linkNow);
  const claimed = Boolean((spent ?? linkNow)?.claimedAt);
  const ranAt = (spent ?? linkNow)?.claimedAt ?? (spent ?? linkNow)?.usedAt;
  return (
    <div className="pw add" ref={panel}>
      <div className="pb">
        <Step n={1} title="Cluster" done={Boolean(cluster && c)}>
          {!cluster || !c ? (
            <>
              {/* Drawn before the lines are read, empty, so that nothing below it moves when they arrive. */}
              <Pick<string> label="Talos version of the cluster" name="line" options={lines.map((l): [string, string] => [l, l])} value={shownLine} onChange={setLine} />
              <NameStep
                onTyped={setTyped}
                onAdded={(added) => {
                  setCluster(added);
                  // The line shown when the record was made is the one kept.
                  setLine(shownLine);
                  setFiles(loadFiles(added.id));
                  void makeLink(added.id, expiry);
                  void client.invalidateQueries({ predicate: listsOfClusters });
                }}
              />
            </>
          ) : (
            <p className="asum">
              <b className="data">{c.name}</b>
              <LabelChips labels={c.labels} />
              {knownLine && <span className="dim">Talos {knownLine}</span>}
              <span className="mono dim">{c.id}</span>
            </p>
          )}
        </Step>
        {cluster && c && (
          <>
            <Step
              n={2}
              title="Run one line in a terminal"
              done={seen.ran || claimed}
              aside={
                ranAt && (
                  <>
                    ran <span className="mono">{ranAt.slice(11, 19)}</span>
                  </>
                )
              }
            >
              <p className="fhint">On a machine with the cluster's admin kubeconfig and talosconfig. It asks before it changes anything.</p>
              <Run
                version={hub.data?.version}
                issued={issued}
                link={linkNow}
                spent={spent}
                joined={joined}
                making={making}
                error={bound ? linkRefusal(409) : linkError}
                bound={bound}
                expiry={expiry}
                clusterId={c.id}
                files={f}
                now={now}
                onFiles={changeFiles}
                onExpiry={newLink}
                onNewLink={() => newLink()}
              />
            </Step>
            <Step n={3} title="Following the terminal" done={ticks.every((t) => t.done)} aside={`${ticks.filter((t) => t.done).length} of ${ticks.length}`}>
              <Checklist items={ticks.map((t) => ({ title: t.title, done: t.done }))} />
              {stopped ? (
                <Live tone="bad" role="alert" onNewLink={() => newLink()}>
                  <b>The run stopped</b> before it changed the cluster. A new link ends this one.
                </Live>
              ) : (
                state !== "unused" && <Connect state={state} cluster={c} link={linkNow} issued={issued} files={f} now={now} onNewLink={() => newLink()} />
              )}
              <WithoutMinosctl line={shownLine} />
            </Step>
          </>
        )}
      </div>
      <div className="df acts">
        {holding && <span className="fhint">The link is shown only while this panel is open.</span>}
        <span className="sp" />
        {!cluster ? (
          <>
            <button type="button" className="btn" onClick={onClose}>
              Cancel
            </button>
            <button type="submit" form="add-name" className="btn primary">
              Next
            </button>
          </>
        ) : (
          <>
            <button type="button" className="btn" onClick={onClose}>
              Close
            </button>
            {state === "connected" && c && (
              <Link className="btn primary" to={`/clusters/${c.id}`} data-step-focus onClick={onClose}>
                Open <span className="data">{c.name}</span>
              </Link>
            )}
          </>
        )}
      </div>
    </div>
  );
}

/** A step of the panel: its number, or a tick once done, its title, and what it holds. */
function Step({ n, title, done, aside, children }: { n: number; title: string; done: boolean; aside?: ReactNode; children: ReactNode }) {
  return (
    <section className={done ? "astep done" : "astep"}>
      <span className="anum" aria-hidden="true">
        {done ? <Icon name="check" /> : n}
      </span>
      <div className="wz">
        <h3>
          {title}
          {done && <span className="vh">, done</span>}
          {aside && <span className="r">{aside}</span>}
        </h3>
        {children}
      </div>
    </section>
  );
}

/** The way by hand, in the documentation: it works also when the hub is gone. One sentence per place, each whole. */
function WithoutMinosctl({ line }: { line: string }) {
  return (
    <details className="fold">
      <summary>Without minosctl</summary>
      <div className="in">
        <ul className="how">
          <li>
            talosctl and kubectl by hand: <DocRef page="attach.md" section="From the console: a one-time link" />
          </li>
          {line && (
            <li>
              What it creates: <DocRef page="attach.md" section={`The inventory, Talos ${line}`} />
            </li>
          )}
        </ul>
      </div>
    </details>
  );
}

function NameStep({ onAdded, onTyped }: { onAdded(c: Cluster): void; onTyped(typed: boolean): void }) {
  const [name, setName] = useState("");
  const [labels, setLabels] = useState("");
  const typed = name !== "" || labels !== "";
  useEffect(() => onTyped(typed), [typed, onTyped]);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const inFlight = useRef(false);
  // An empty name is said only once the form was sent: before that it is a form not filled in yet.
  const [sent, setSent] = useState(false);
  const nameError = !name
    ? sent
      ? "Give the cluster a name."
      : ""
    : name.length > 63
      ? `At most 63 characters; this one has ${name.length}.`
      : !namePattern.test(name)
        ? "Lower-case letters, digits and dashes; a letter or digit at each end."
        : "";
  const parsed = parseLabels(labels);
  const labelError = "error" in parsed ? parsed.error : "";
  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setSent(true);
    if (!name || nameError || "error" in parsed) {
      // The field that stops the form is shown and takes the focus.
      document.getElementById(!name || nameError ? "add-n" : "add-l")?.focus();
      return;
    }
    if (inFlight.current) {
      return;
    }
    inFlight.current = true;
    setBusy(true);
    setError("");
    try {
      onAdded(await createCluster({ name, ...(Object.keys(parsed.labels).length ? { labels: parsed.labels } : {}) }));
    } catch (err) {
      setError(err instanceof ApiError && err.status === 409 ? `${name} is in the hub already.` : `Not added: ${err instanceof Error ? err.message : "the hub did not answer"}`);
    } finally {
      inFlight.current = false;
      setBusy(false);
    }
  };
  const shownError = error || nameError;
  return (
    <form id="add-name" className="wz" onSubmit={(e) => void submit(e)} noValidate aria-busy={busy || undefined}>
      <div className="f">
        <label htmlFor="add-n">Name</label>
        <input
          id="add-n"
          className="filter plain"
          value={name}
          onChange={(e) => {
            setName(e.target.value.trim());
            setError("");
          }}
          placeholder="edge-ams-2"
          aria-invalid={shownError ? true : undefined}
          aria-describedby="add-n-e"
          autoComplete="off"
          spellCheck={false}
          data-focus
        />
        <span id="add-n-e" className="ferr" role="status">
          {shownError}
        </span>
      </div>
      <div className="f">
        <label htmlFor="add-l">
          Labels <span className="dim">optional</span>
        </label>
        <input
          id="add-l"
          className="filter plain"
          value={labels}
          onChange={(e) => setLabels(e.target.value)}
          placeholder="env=prod, region=eu"
          aria-invalid={labelError ? true : undefined}
          aria-describedby="add-l-e"
          autoComplete="off"
          spellCheck={false}
        />
        <span id="add-l-e" className="ferr" role="status">
          {labelError}
        </span>
      </div>
      <ul className="how">
        <li>The agent dials out to the hub and only observes: it changes nothing.</li>
        <li>Only versions, health, addresses and names leave the cluster in clear; other values leave as keyed digests. No secrets, no application data.</li>
        <li>Remove it any time; the cluster keeps working.</li>
      </ul>
    </form>
  );
}

/** Step 2: the line with the link inside, and the link's state; the flags for scripts folded. */
function Run(p: {
  version?: string;
  issued: AttachLinkIssued | null;
  link: AttachLink | undefined;
  spent: AttachLink | null;
  joined: boolean;
  making: boolean;
  error: string;
  bound: boolean;
  expiry: number;
  clusterId: string;
  files: Files;
  now: number;
  onFiles(f: Files): void;
  onExpiry(s: number): void;
  onNewLink(): void;
}) {
  // Which of the hub's addresses the machine that runs the line reaches: asked only where the hub serves the attach on its agents' address too.
  const [reach, setReach] = useState<"console" | "agents">("console");
  if (p.error) {
    return (
      <Live tone="bad" role="alert" onNewLink={p.bound ? undefined : p.onNewLink}>
        {p.error}
      </Live>
    );
  }
  const spentAt = p.spent?.usedAt ?? (p.link?.state === "used" ? p.link.usedAt : undefined);
  if (p.link?.state === "claimed" && !p.spent) {
    return (
      <p className="stl">
        <b>Link claimed</b>
        <span>
          by a run on <span className="data">{p.link.claimedBy?.host ?? "—"}</span> at <span className="data">{p.link.claimedAt?.slice(11, 19)}</span>
        </span>
        <span>a copy of the line is worthless now</span>
      </p>
    );
  }
  if (p.spent || (p.link && p.link.state !== "active" && p.link.state !== "claimed")) {
    const expired = p.link?.state === "expired" && !p.spent;
    return (
      <>
        <p className="stl">
          <b>{expired ? "Link expired" : "Link used"}</b>
          {spentAt && (
            <span>
              at <span className="data">{spentAt.slice(11, 19)}</span>
              {p.joined ? ", the agent joined" : ", no agent yet"}
            </span>
          )}
        </p>
        {/* A link fetched before the panel opened: something may have used it first. An expired one is said under Connected. */}
        {p.spent && !p.joined && (
          <Live tone="warn" role="status" onNewLink={p.onNewLink}>
            <b>This link is spent.</b> Command got 404? Something else used it first (a chat preview, a proxy).
          </Live>
        )}
      </>
    );
  }
  if (!p.issued) {
    return (
      <p className="stl" aria-busy="true">
        <b>Making a link…</b>
      </p>
    );
  }
  // Past its end by this page's clock the line is worth nothing: it is not offered for copying,
  // whether or not the hub's word of it has arrived.
  if (Date.parse(p.issued.expiresAt) <= p.now && !p.making) {
    return (
      <>
        <p className="stl">
          <b>Link expired</b>
          <span>unused</span>
        </p>
        <Live tone="bad" role="alert" onNewLink={p.onNewLink}>
          <b>The link expired unused.</b> Make a new one; the command changes.
        </Live>
      </>
    );
  }
  const cmd = attachCommand({ url: p.issued.secretUrl, trust: p.issued.fetchTrust, clusterId: p.clusterId, files: p.files });
  // Without minosctl on the hub the line would fail on either address: minosctl with flags only.
  const whyNot = p.issued.viaAgentsNotOffered;
  const consoleLine = whyNot === "noMinosctl" ? { lines: [], fromHub: false } : attachLine({ url: p.issued.secretUrl, trust: p.issued.fetchTrust, version: p.version });
  const via = p.issued.viaAgents;
  const agents = via ? agentsLine({ via, version: p.version }) : undefined;
  const onAgents = reach === "agents" && agents !== undefined && agents.lines.length > 0;
  const line = onAgents ? { lines: agents.lines, fromHub: agents.fromHub } : consoleLine;
  const reachPick =
    via && agents && agents.lines.length > 0 && safeUrl(p.issued.secretUrl) ? (
      <Pick<"console" | "agents">
        label="Reachable from there"
        name="reach"
        options={[
          ["console", `the console, ${new URL(p.issued.secretUrl).host}`],
          ["agents", `only the agents' address, ${new URL(via.secretUrl).host}`],
        ]}
        value={reach}
        onChange={setReach}
      />
    ) : null;
  const flags = (
    <>
      {whyNot === "noMinosctl" && (
        <p className="fwarn">
          <span>
            This hub serves no minosctl, so there is no one-line attach. Give it the release&apos;s archives (<code>clients-dir</code>, <DocRef page="install.md" section="One machine" />) and make a new link, or run minosctl with these flags.
          </span>
        </p>
      )}
      <FilesFields value={p.files} onChange={p.onFiles} focus={line.lines.length === 0} />
      <Command label="the command" lines={cmd} />
      {cmd.length === 0 ? (
        <p className="fwarn">The hub gave an address no command can carry.</p>
      ) : (
        <>
          <p className="fhint">Paste the link when asked (hidden); it then shows its changes and asks.</p>
          <Command label="the link" lines={[p.issued.secretUrl]} />
        </>
      )}
    </>
  );
  return (
    <>
      <p className="stl" aria-busy={p.making || undefined}>
        <b>Link unused</b>
        <span>
          ends in <span className="data">{countdown(Date.parse(p.issued.expiresAt) - p.now)}</span>
        </span>
        <span>works for one run</span>
      </p>
      {reachPick}
      {line.lines.length === 0 ? (
        flags
      ) : (
        <>
          <Command label="the line" lines={line.lines} stepFocus />
          {line.fromHub && <p className="fwarn">This hub runs no release: its own script compares minosctl with the hub only.</p>}
          <p className="fhint">
            macOS (Apple silicon) and Linux.{onAgents && " It checks the link CA's sum first."} <DocRef page="attach.md" section="The attach line" />
          </p>
          {onAgents && agents.offline.length > 0 && (
            <details className="fold">
              <summary>No internet from there</summary>
              <div className="in">
                <Command label="the line without the release's script" lines={agents.offline} />
              </div>
            </details>
          )}
          {whyNot === "otherProcess" && <p className="fhint">Reaching only the agents&apos; address? Here the hub&apos;s API and agent link run apart, so that address serves no attach: use a join token from the cluster&apos;s Attachment tab.</p>}
          {!onAgents && (
            <details className="fold">
              <summary>minosctl with flags, for scripts</summary>
              <div className="in">{flags}</div>
            </details>
          )}
        </>
      )}
      <div className="picks">
        <Pick label="Link expires in" name="exp" options={EXPIRIES} value={p.expiry} onChange={p.onExpiry} />
      </div>
    </>
  );
}

function Connect({ state, cluster, link, issued, files, now, onNewLink }: { state: AddState; cluster: Cluster | undefined; link: AttachLink | undefined; issued: AttachLinkIssued | null; files: Files; now: number; onNewLink(): void }) {
  const usedAt = link?.usedAt;
  const kube = kubeFlags(files);
  switch (state) {
    case "connected": {
      const o = cluster?.observed;
      const a = cluster?.attachment;
      return (
        <>
          <div className="live-s ok big" role="status">
            <b>Connected ✓</b>
            <span className="sp" />
            {a?.attachedAt && (
              <span className="dim small">
                joined <span className="data">{a.attachedAt.slice(11, 19)}</span>
              </span>
            )}
          </div>
          <Facts
            items={[
              ["Agent", a && `${a.agentVersion ?? "—"} · ${a.mode}`],
              ["Talos", o?.talosVersions.join(", ")],
              ["Kubernetes", o?.kubernetesVersion],
              ["Machines", o && `${o.machines.total} · ${o.machines.controlPlane} cp`],
            ]}
          />
        </>
      );
    }
    case "expired":
      return (
        <Live tone="bad" role="alert" onNewLink={onNewLink}>
          <b>The link expired unused.</b> Make a new one; the command changes.
        </Live>
      );
    case "noAgent":
      return (
        <>
          <div className="live-s warn" role="alert">
            <span>
              <b>No agent yet</b>, <span className="data">{ago(usedAt, now)}</span> after the link was used.
            </span>
          </div>
          <ul className="how">
            <li>
              <code data-cmd>
                kubectl {kube} -n {NS} get pods
              </code>{" "}
              shows <code>ImagePullBackOff</code>: let the cluster reach <code className="data">{issued?.agentImage.replace(/@.*/, "").replace(/\/[^/]*$/, "") ?? "the agent's registry"}</code> or mirror the image.
            </li>
            <li>
              <code data-cmd>
                kubectl {kube} -n {NS} logs deploy/minosd-agent
              </code>{" "}
              says <code>dial</code> or <code>timeout</code>: allow egress to the hub's link address.
            </li>
            <li>
              Command got 404? Something else used the link first:{" "}
              <button type="button" className="lnk" data-step-focus onClick={onNewLink}>
                new link
              </button>
            </li>
          </ul>
        </>
      );
    case "refused":
      return (
        <Live tone="bad" role="alert" onNewLink={onNewLink}>
          <b>The hub refuses the agent:</b> its join token expired before it joined. Make a new link and run the command again.
        </Live>
      );
    default:
      return (
        <>
          <div className="live-s" role="status">
            <span className="spin" aria-hidden="true" />
            <span>
              <b>Waiting for the agent…</b> <span className="dim">usually under a minute</span>
            </span>
          </div>
          <p className="fhint">
            Link used at <span className="data">{usedAt?.slice(11, 19) ?? "—"}</span>. Command got 404? Something else used it first:{" "}
            <button type="button" className="lnk" onClick={onNewLink}>
              new link
            </button>
            .
          </p>
        </>
      );
  }
}

/** A state of the link with the button that makes a new one. */
function Live({ tone, role, onNewLink, children }: { tone: string; role: "alert" | "status"; onNewLink?(): void; children: ReactNode }) {
  return (
    <div className={`live-s ${tone}`} role={role}>
      <span>{children}</span>
      <span className="sp" />
      {onNewLink && (
        <button type="button" className="btn sm primary" data-step-focus onClick={onNewLink}>
          New link
        </button>
      )}
    </div>
  );
}
