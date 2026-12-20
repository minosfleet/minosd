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
import { utc } from "../lib/format";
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
      setError(`Not done: ${e instanceof ApiError ? e.message : "the hub did not answer"}`);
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
    <Dialog title={`Lead ${c.name} from Git`} onClose={onClose} panel>
      <div className="pw">
        <div className="pb">
          <div className="sb wz solo">
            <ol className="vst">
              <Step n={1} done={moved} title="Your repository holds the description">
                {!moved && (
                  <>
                    <p className="fhint">Commit these files to your repository. No secret is in them.</p>
                    <DownloadFiles c={c} described={described} />
                  </>
                )}
              </Step>
              <Step n={2} done={moved || tokenId !== ""} title="A token for your CI">
                {!moved && !tokenId && (
                  <>
                    <div className="f">
                      <label htmlFor={srcId}>Where it is kept</label>
                      <input id={srcId} className="filter plain" value={source} onChange={(e) => setSource(e.target.value)} placeholder="git: org/repo" autoComplete="off" spellCheck={false} />
                      <p className="fhint">A label every viewer of the cluster reads: no credential in it.</p>
                    </div>
                    <button type="button" className="btn sm primary" disabled={busy || source.trim() === ""} onClick={() => void issue()}>
                      Create the token
                    </button>
                  </>
                )}
                {tokenId && !moved && <p className="fhint">Token <span className="mono">{tokenId}</span>: it may only send this cluster's description and read its plan.</p>}
              </Step>
              <Step n={3} done={moved} title="Add two steps to your CI">
                {!moved && tokenId && (
                  <>
                    <div className="f">
                      <label htmlFor={dirId}>Directory in the repository</label>
                      <input id={dirId} className="filter plain" value={dir} onChange={(e) => setDir(e.target.value)} autoComplete="off" spellCheck={false} />
                    </div>
                    <Command label="the plan step" lines={steps.plan} />
                    <Command label="the push step" lines={steps.push} />
                    <p className="fhint">The CI writes the token from its secrets to the file $MINOSD_TOKEN_FILE.</p>
                    <button type="button" className="btn sm primary" disabled={busy} onClick={() => void move()}>
                      Wait for Git
                    </button>
                  </>
                )}
              </Step>
              <Step n={4} done={active} title="The first version from Git">
                {moved && !active && !o && (
                  <p className="fhint row">
                    <span className="spin" aria-hidden="true" />
                    The lead moves to Git when your CI sends a version equal to the hub's. Until then the hub still leads.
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
                  <b>Git leads</b> · {lead.source}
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
        <ShownOnce title="The CI token" secret={secret} what="CI token" revoke="revoke it on Access › Tokens, and create another here" onClose={() => setSecret("")}>
          <p className="fhint">Put it in your CI's secrets: the CI writes it to the file $MINOSD_TOKEN_FILE.</p>
        </ShownOnce>
      )}
    </Dialog>
  );
}

function Offer({ o, busy, onTake }: { o: NonNullable<ClusterLead["offer"]>; busy: boolean; onTake(): void }) {
  return (
    <div className="offer">
      <p className="fwarn">
        The version Git sent ({utc(o.at)}) differs from the hub's in {o.count} {o.count === 1 ? "way" : "ways"}; it was not saved.
      </p>
      {o.differences.length > 0 && (
        <ul className="fhint">
          {o.differences.map((d) => (
            <li key={d}>{d}</li>
          ))}
        </ul>
      )}
      {o.taken ? (
        <p className="fhint">Taken: run the CI job again, and this version becomes the hub's and moves the lead.</p>
      ) : (
        <>
          <p className="fhint">Fix the repository and run the CI again, or take this version: it becomes the hub's when the CI sends it again, and nothing is applied until you ask.</p>
          <button type="button" className="btn sm" disabled={busy} onClick={onTake}>
            Take it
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
