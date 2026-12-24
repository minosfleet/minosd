// The wizard that moves a cluster's lead to Git (the mock-up's four steps):
// the files for the repository, a token for the CI shown once, the CI's two
// steps, then the move and the wait for the writer's first version. The
// move completes only on a version equal to the hub's; one that differs is
// shown with its differences, and the person takes it or fixes the
// repository. The token's value is in this panel's state only (ShownOnce).

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useId, useState, type ReactNode } from "react";

import { ApiError } from "../api/fetcher";
import { createToken, getGetClusterIntentQueryOptions, getGetClusterLeadQueryOptions, replaceClusterLead } from "../api/gen/minosd";
import type { Cluster, ClusterLead } from "../api/gen/minosd.schemas";
import { plural, utc } from "../lib/format";
import { ciSteps } from "../lib/lead";
import { Icon } from "../shell/icons";
import { Command } from "../wizards/parts";
import { DownloadFiles } from "./description";
import { Dialog } from "./Dialog";
import { ShownOnce } from "./ShownOnce";

// A CI token lives a year, the longest the hub issues.
const TOKEN_DAYS = 366;

export default function LeadPanel({ c, lead, onClose }: { c: Cluster; lead: ClusterLead; onClose(): void }) {
  const client = useQueryClient();
  // The files are the description's when it has one, else the export of the intent.
  const intent = useQuery({ ...getGetClusterIntentQueryOptions(c.id), retry: false });
  const described = intent.data?.descriptionVersion !== undefined;
  const [source, setSource] = useState(lead.source ?? "");
  const [dir, setDir] = useState(`clusters/${c.name}`);
  const [tokenId, setTokenId] = useState(lead.writerId ?? "");
  const [secret, setSecret] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const srcId = useId();
  const dirId = useId();
  const moved = lead.by === "external";
  const active = moved && lead.state === "active";
  const refresh = () => client.invalidateQueries({ queryKey: getGetClusterLeadQueryOptions(c.id).queryKey });
  const run = async (what: () => Promise<unknown>) => {
    setBusy(true);
    setError("");
    try {
      await what();
      await refresh();
    } catch (e) {
      setError(`Request failed: ${e instanceof ApiError ? e.message : "can't connect to minosd"}`);
    } finally {
      setBusy(false);
    }
  };
  const issue = () =>
    run(async () => {
      const t = await createToken({
        description: `CI: ${source || c.name}`,
        role: "operator",
        scope: "clusters",
        clusterIds: [c.id],
        limit: "description",
        expiresAt: new Date(Date.now() + TOKEN_DAYS * 86_400_000).toISOString(),
      });
      setTokenId(t.id);
      setSecret(t.secret);
    });
  const move = () => run(() => replaceClusterLead(c.id, { by: "external", source: source.trim(), writerId: tokenId }, { headers: { "If-Match": `"${lead.etag}"` } }));
  const take = () =>
    run(() => replaceClusterLead(c.id, { by: "external", source: lead.source, writerId: lead.writerId, takeOffer: true }, { headers: { "If-Match": `"${lead.etag}"` } }));
  const steps = ciSteps(c.id, window.location.origin, dir);
  const o = lead.offer;
  return (
    <Dialog title={`Manage ${c.name} from Git`} onClose={onClose} panel>
      <div className="pw">
        <div className="pb">
          <div className="sb wz solo">
            <ol className="vst">
              <Step n={1} done={moved} title="Add files to your repository">
                {!moved && (
                  <>
                    <DownloadFiles c={c} described={described} />
                  </>
                )}
              </Step>
              <Step n={2} done={moved || tokenId !== ""} title="Create a CI token">
                {!moved && !tokenId && (
                  <>
                    <div className="f">
                      <label htmlFor={srcId}>Repository</label>
                      <input id={srcId} className="filter plain" value={source} onChange={(e) => setSource(e.target.value)} placeholder="git: org/repo" autoComplete="off" spellCheck={false} />
                      <p className="fhint">Visible to all viewers of the cluster. Don't include credentials.</p>
                    </div>
                    <button type="button" className="btn sm primary" disabled={busy || source.trim() === ""} onClick={() => void issue()}>
                      Create token
                    </button>
                  </>
                )}
                {tokenId && !moved && <p className="fhint">Token <span className="mono">{tokenId}</span>, limited to this cluster&apos;s configuration files</p>}
              </Step>
              <Step n={3} done={moved} title="Add CI steps">
                {!moved && tokenId && (
                  <>
                    <div className="f">
                      <label htmlFor={dirId}>Directory in the repository</label>
                      <input id={dirId} className="filter plain" value={dir} onChange={(e) => setDir(e.target.value)} autoComplete="off" spellCheck={false} />
                    </div>
                    <Command label="the plan step" lines={steps.plan} />
                    <Command label="the push step" lines={steps.push} />
                    <p className="fhint">In CI, write the token to the file $MINOSD_TOKEN_FILE.</p>
                    <button type="button" className="btn sm primary" disabled={busy} onClick={() => void move()}>
                      Switch to Git
                    </button>
                  </>
                )}
              </Step>
              <Step n={4} done={active} title="Push from CI">
                {moved && !active && !o && (
                  <p className="fhint row">
                    <span className="spin" aria-hidden="true" />
                    Waiting for the first push. It must match the current configuration.
                  </p>
                )}
                {moved && !active && o && <Offer o={o} busy={busy} onTake={() => void take()} />}
              </Step>
            </ol>
            {error && (
              <p className="fwarn" role="alert">
                {error}
              </p>
            )}
            {active && (
              <div className="live-s ok" role="status">
                <span>
                  <b>Managed by Git</b> · {lead.source}
                </span>
              </div>
            )}
          </div>
        </div>
        <div className="df acts">
          <span className="sp" />
          <button type="button" className={`btn${active ? " primary" : ""}`} onClick={onClose}>
            {active ? "Done" : "Close"}
          </button>
        </div>
      </div>
      {secret && (
        <ShownOnce title="CI token" secret={secret} what="CI token" revoke="Revoke it in Access › API tokens and create a new one" onClose={() => setSecret("")}>
          <p className="fhint">Save it as a CI secret.</p>
        </ShownOnce>
      )}
    </Dialog>
  );
}

function Offer({ o, busy, onTake }: { o: NonNullable<ClusterLead["offer"]>; busy: boolean; onTake(): void }) {
  return (
    <div className="offer">
      <p className="fwarn">
        The version pushed {utc(o.at)} was not saved: {plural(o.count, "difference")}
      </p>
      {o.differences.length > 0 && (
        <ul className="fhint">
          {o.differences.map((d) => (
            <li key={d}>{d}</li>
          ))}
        </ul>
      )}
      {o.taken ? (
        <p className="fhint">Version accepted. Run the CI job again to finish.</p>
      ) : (
        <>
          <p className="fhint">Fix the files and run CI again, or accept this version: the next CI run then replaces the configuration here. Machines don't change until you apply it.</p>
          <button type="button" className="btn sm" disabled={busy} onClick={onTake}>
            Accept this version
          </button>
        </>
      )}
    </div>
  );
}

function Step({ n, done, title, children }: { n: number; done: boolean; title: string; children?: ReactNode }) {
  return (
    <li className={done ? "done" : undefined}>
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
