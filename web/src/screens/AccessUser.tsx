// A user's page: who they are as the provider described them, the groups of
// their last sign-in and what the claim said, and their access: their own
// bindings, editable in place, and what their groups grant. Disable and
// enable are one replace; delete asks first. Only an admin of the whole
// fleet reads users and bindings; anyone else is sent to their own access.

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { Link, Navigate, useNavigate, useParams } from "react-router";

import { ApiError } from "../api/fetcher";
import { deleteUser, getGetUserQueryOptions, listTokens, replaceUser } from "../api/gen/minosd";
import { Role, type RoleBinding, type User } from "../api/gen/minosd.schemas";
import { ago, utc } from "../lib/format";
import { useNow } from "../lib/useNow";
import { Icon } from "../shell/icons";
import {
  claimWarning,
  fleetAdmin,
  GroupsTable,
  GiveAccess,
  labelsText,
  OnWhere,
  refreshAccess,
  refusal,
  RemoveBinding,
  useSaveBinding,
  formKeys,
  RoleTag,
  ScopeFields,
  staysFor,
  useAllBindings,
  useMe,
  userName,
  useScreenKey,
  type Where,
} from "../ui/access";
import { Rows, Status } from "../ui/bits";
import { Dialog } from "../ui/Dialog";
import { PageHeader, StateBadge } from "../ui/page";
import { Card, Details } from "../ui/parts";
import "../styles/access.css";

export default function AccessUser() {
  const { id = "" } = useParams();
  const me = useMe();
  const admin = fleetAdmin(me);
  const now = useNow();
  const client = useQueryClient();
  const navigate = useNavigate();
  const q = useQuery({ ...getGetUserQueryOptions(id), enabled: admin });
  const bindings = useAllBindings({}, admin);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [adding, setAdding] = useState(false);
  const [removing, setRemoving] = useState<RoleBinding | null>(null);
  const [choosing, setChoosing] = useState<RoleBinding | null>(null);
  const u = q.data;
  // One's own page: the hub refuses disabling or deleting oneself (409), so
  // the console offers neither.
  const self = u !== undefined && me !== undefined && u.id === me.userId;

  const toggle = async (user: User) => {
    if (busy || user.id === me?.userId) {
      return;
    }
    setBusy(true);
    setError("");
    try {
      await replaceUser(
        user.id,
        { ...(user.displayName !== undefined ? { displayName: user.displayName } : {}), disabled: !user.disabled },
        { headers: { "If-Match": `"${user.etag}"` } },
      );
    } catch (e) {
      setError(refusal(e));
    } finally {
      setBusy(false);
      refreshAccess(client);
    }
  };
  useScreenKey("Delete", () => setDeleting(true), { shift: true, enabled: Boolean(u) && !self });

  if (me && !admin) {
    return <Navigate to="/access" replace />;
  }
  if (q.error instanceof ApiError && q.error.status === 404) {
    return (
      <>
        <PageHeader crumbs={[{ label: "Access", to: "/access" }]} title="No such user" />
        <p className="note">
          The hub has no user with this id. <Link to="/access">Go to the users</Link>.
        </p>
      </>
    );
  }
  if (!u) {
    return null;
  }

  const name = userName(u, u.id);
  const all = bindings.data?.items ?? [];
  const own = all.filter((b) => b.subject.kind === "user" && b.subject.id === u.id);
  // How many own bindings, only when every binding was read.
  const ownCount = bindings.data && !bindings.data.capped ? own.length : undefined;
  const groups = u.groups ?? [];
  const warning = claimWarning(u.groupsClaim);

  return (
    <div className="access">
      <PageHeader
        crumbs={[{ label: "Access", to: "/access" }, { label: "Users", to: "/access/users" }]}
        title={
          <span className="uid">
            <span className="pic" aria-hidden="true">
              <Icon name="user" />
            </span>
            <span data-row>{name}</span>
          </span>
        }
        badge={<StateBadge tone={u.disabled ? "off" : "ok"} word={u.disabled ? "Disabled" : "Active"} />}
        facts={
          <>
            {u.lastSignInAt ? (
              <>
                Last sign-in <span className="mono" data-row>{utc(u.lastSignInAt)}</span> · <span data-row>{ago(u.lastSignInAt, now)} ago</span>
              </>
            ) : (
              "Never signed in"
            )}
            {warning && (
              <>
                {" · "}
                <Status tone="warn" word={warning} />
              </>
            )}
          </>
        }
        actions={
          self ? (
            <span className="dim">You: another admin must disable or delete you.</span>
          ) : (
            <>
              <button type="button" className="btn" disabled={busy} onClick={() => void toggle(u)}>
                {u.disabled ? "Enable" : "Disable"}
              </button>
              <button type="button" className="btn danger" onClick={() => setDeleting(true)} aria-keyshortcuts="Shift+Delete">
                Delete…
              </button>
            </>
          )
        }
      />
      <p className="ferr" role="status">
        {error}
      </p>
      <div className="two">
        <Card title="Details">
          <Details
            items={[
              ["Email", u.email ? <span data-row>{u.email}</span> : "—"],
              ["Issuer", <span className="mono" data-row>{u.issuer}</span>],
              ["Subject", <span className="mono" data-row>{u.subject}</span>],
              ["Recorded", <span className="mono" data-row>{utc(u.createdAt)}</span>],
            ]}
          />
        </Card>
        <Card title="Groups">
          <GroupsTable claim={u.groupsClaim} groups={groups} leftOut={u.groupsLeftOut} />
        </Card>
      </div>
      <Card
        className="spaced"
        title="Effective rights"
        actions={
          <span className="dim own">
            {ownCount === undefined ? (
              "own bindings not known"
            ) : (
              <>
                <span data-row>{ownCount}</span> own {ownCount === 1 ? "binding" : "bindings"}
              </>
            )}
          </span>
        }
      >
        {/* The own lines come from the bindings, read after the user: drawn
            before they answered, the button below them would move down when
            they did. What the person holds, and from where, is the hub's
            answer in the user's read. */}
        {(bindings.data || bindings.isError) && (
          <div className="lines">
            {u.disabled && <p className="note">Disabled: no access while disabled.</p>}
            <table className="t mt" aria-label="Access and where it comes from">
              <thead>
                <tr>
                  <th scope="col">Role</th>
                  <th scope="col">On</th>
                  <th scope="col">From</th>
                </tr>
              </thead>
              <tbody>
                {u.access
                  .filter((a) => a.source === "bootstrap")
                  .map((a) => (
                    <tr key="bootstrap" aria-label="admin, bootstrap admin">
                      <td>
                        <RoleTag role={a.role} />
                      </td>
                      <td>
                        <OnWhere scope={a.scope} ids={a.clusterIds} labels={a.clusterLabels} bare />
                      </td>
                      <td>
                        bootstrap admin of this hub <span className="dim">(set where the hub starts; cannot be removed here)</span>
                      </td>
                    </tr>
                  ))}
                {bindings.data
                  ? // The role is in the key: a line whose role was changed elsewhere starts from the new one.
                    own.map((b) => <OwnLine key={`${b.id} ${b.role}`} b={b} onChoose={() => setChoosing(b)} onRemove={() => setRemoving(b)} />)
                  : u.access
                      .filter((a) => a.source === "user")
                      .map((a) => (
                        <tr key={a.roleBindingId}>
                          <td>
                            <RoleTag role={a.role} />
                          </td>
                          <td>
                            <OnWhere scope={a.scope} ids={a.clusterIds} labels={a.clusterLabels} bare />
                          </td>
                          <td>own binding</td>
                        </tr>
                      ))}
                {u.access
                  .filter((a) => a.source === "group")
                  .map((a) => (
                    <tr key={a.roleBindingId}>
                      <td>
                        <RoleTag role={a.role} />
                      </td>
                      <td>
                        <OnWhere scope={a.scope} ids={a.clusterIds} labels={a.clusterLabels} bare />
                      </td>
                      <td>
                        through{" "}
                        <Link data-row to={`/access/bindings?q=${encodeURIComponent(`group:${a.group ?? ""}`)}`}>
                          {a.group}
                        </Link>
                      </td>
                    </tr>
                  ))}
              </tbody>
            </table>
            {!u.disabled && u.access.length === 0 && <p className="note">No access: nothing grants them any.</p>}
            {adding ? (
              <GiveAccess person={{ id: u.id, name }} onClose={() => setAdding(false)} />
            ) : (
              <div className="bar">
                <button type="button" className="btn sm" onClick={() => setAdding(true)}>
                  + access for <span data-row>{name}</span>
                </button>
              </div>
            )}
          </div>
        )}
      </Card>
      {choosing && <ChooseWhere b={choosing} onClose={() => setChoosing(null)} />}
      {removing && <RemoveBinding b={removing} who={name} stays={bindings.data && !bindings.data.capped ? staysFor(removing, u, all) : "not known: more bindings than are read"} onClose={() => setRemoving(null)} />}
      {deleting && !self && (
        <DeleteUser
          u={u}
          name={name}
          own={ownCount}
          onCancel={() => setDeleting(false)}
          onDisable={async () => {
            setDeleting(false);
            await toggle(u);
          }}
          onDeleted={() => {
            refreshAccess(client);
            void navigate("/access");
          }}
        />
      )}
    </div>
  );
}

/**
 * One own binding, edited in place: a new role is sent only by Save (a
 * select also changes as one types or uses the arrows), its clusters in a
 * dialog. Giving up one's own admin of the fleet asks first. A binding the
 * hub does not decide on says so and offers only its removal.
 */
function OwnLine({ b, onChoose, onRemove }: { b: RoleBinding; onChoose(): void; onRemove(): void }) {
  const [role, setRole] = useState<Role>(b.role);
  const { save, error, busy, question } = useSaveBinding(b, () => {});
  return (
    <tr aria-label={`${b.role}, own binding`}>
      <td>
        <select className="sel" aria-label="Role" value={role} onChange={(e) => setRole(e.target.value as Role)}>
          {/* Admin is granted on all clusters only: not offered for a binding on chosen ones. */}
          {Object.values(Role).filter((r) => r !== "admin" || b.scope === "fleet" || b.role === "admin").map((r) => (
            <option key={r} value={r}>
              {r}
            </option>
          ))}
        </select>{" "}
        {role !== b.role && (
          <>
            <button type="button" className="btn sm primary" disabled={busy} onClick={() => save(role, b.scope, [...b.clusterIds])}>
              Save
            </button>{" "}
            <button type="button" className="btn sm" onClick={() => setRole(b.role)}>
              Cancel
            </button>
          </>
        )}
      </td>
      <td>
        <OnWhere scope={b.scope} ids={b.clusterIds} labels={b.clusterLabels} bare />{" "}
        <button type="button" className="btn sm" onClick={onChoose}>
          Where…
        </button>
      </td>
      <td>
        {b.notInEffect ? <span className="tag warn">not in effect: admin is for all clusters only</span> : "own binding"}{" "}
        <button type="button" className="x" aria-label={`Remove the ${b.role} binding`} onClick={onRemove}>
          <Icon name="x" />
        </button>{" "}
        <span className="ferr" role="status">
          {error}
        </span>
        {question}
      </td>
    </tr>
  );
}

/** Where an own binding holds, changed and saved against the version read. */
function ChooseWhere({ b, onClose }: { b: RoleBinding; onClose(): void }) {
  const [scope, setScope] = useState<Where>({ scope: b.scope, ids: [...b.clusterIds], labels: labelsText(b.clusterLabels) });
  const { save, error, busy, question } = useSaveBinding(b, onClose);
  const changed = scope.scope !== b.scope || scope.ids.length !== b.clusterIds.length || scope.ids.some((id) => !b.clusterIds.includes(id));
  return (
    <Dialog title={`Where ${b.role} holds`} onClose={onClose} keep={changed ? "The change is not saved: close with ✕ or Cancel to drop it." : ""}>
      <form
        className="add"
        onSubmit={(e) => {
          e.preventDefault();
          save(b.role, scope.scope, scope.ids, scope.labels);
        }}
        onKeyDown={formKeys}
      >
        <ScopeFields where={scope} onChange={setScope} />
        <p className="ferr" role="status">
          {error}
        </p>
        <div className="acts">
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="btn primary" disabled={busy} data-focus>
            Save
          </button>
        </div>
        {question}
      </form>
    </Dialog>
  );
}

/** The question before a user goes: what goes with them, and that disabling keeps them out. */
function DeleteUser(p: { u: User; name: string; own: number | undefined; onCancel(): void; onDisable(): Promise<void>; onDeleted(): void }) {
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const tokens = useQuery({
    queryKey: ["/api/v1alpha1/tokens", { createdBy: [p.u.id] }, "count"],
    queryFn: ({ signal }) => listTokens({ createdBy: [p.u.id], pageSize: 200 }, { signal }),
  });
  const n = tokens.data?.items.length;
  return (
    <Dialog title={`Delete ${p.name}?`} onClose={p.onCancel} role="alertdialog">
      <Rows
        label="What goes"
        rows={[
          [
            "Goes",
            <>
              the user, {p.own === undefined ? "own bindings (how many is not known)" : <><span data-row>{p.own}</span> own {p.own === 1 ? "binding" : "bindings"}</>}, <span data-row>{n ?? "…"}</span>
              {n !== undefined && tokens.data?.nextCursor ? "+" : ""} {n === 1 ? "token" : "tokens"}
            </>,
          ],
          ["Later", "a new sign-in records them again, with the access their groups give"],
          ["To keep them out", "disable instead"],
        ]}
      />
      <p className="ferr" role="status">
        {error}
      </p>
      <div className="acts">
        <button type="button" className="btn" onClick={p.onCancel} data-focus>
          Cancel
        </button>
        {!p.u.disabled && (
          <button type="button" className="btn" onClick={() => void p.onDisable()}>
            Disable instead
          </button>
        )}
        <button
          type="button"
          className="btn danger"
          disabled={busy}
          onClick={() => {
            setBusy(true);
            deleteUser(p.u.id)
              .then(p.onDeleted)
              .catch((e: unknown) => {
                setBusy(false);
                setError(refusal(e));
              });
          }}
        >
          Delete the user
        </button>
      </div>
    </Dialog>
  );
}
