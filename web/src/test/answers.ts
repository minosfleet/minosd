// What the hub's stand-in of a test answers with. contract.ts holds every
// answer to the contract, these included.

import type { AgentImages, Caller, Cluster, ClusterHealth, ClusterLead, HubInfo, Machine, NotificationReadMark } from "../api/gen/minosd.schemas";

/** An answer with a body; an error is problem details, with a title and its status unless the test gives its own. */
export function json(status: number, body: unknown): Response {
  if (status === 204) {
    return new Response(null, { status });
  }
  if (status >= 400) {
    return new Response(JSON.stringify({ title: "Refused", status, ...(body as object) }), { status, headers: { "Content-Type": "application/problem+json" } });
  }
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
}

/** A cluster nobody attached yet, with what a test says of it. */
export const someCluster = (over: { id: string; name: string } & Partial<Cluster>): Cluster => ({
  labels: {}, etag: "1", createdAt: "2026-01-01T00:00:00Z", leadBy: "hub", attachment: { state: "pending", mode: "observe" }, ...over,
});

/** A worker that runs, with what a test says of it. */
export const someMachine = (over: { id: string; hostname: string } & Partial<Machine>): Machine => ({
  clusterId: "cl-a", role: "worker", stage: "running", ready: true, addresses: [], versions: { talos: "v1.14.5", extensions: [] }, lastSeenAt: "2026-01-01T00:00:00Z", ...over,
});

/** Who asks, where the test does not say: an administrator of the fleet. */
export const someAdmin: Caller = { kind: "user", userId: "us-1", grants: [{ role: "admin", scope: "fleet", clusterIds: [] }], expiresAt: "2099-01-01T00:00:00Z" };

/**
 * The answer to a read the test says nothing of: that of a hub where there
 * is nothing to say. A path of one object that has no such answer is not
 * found; the test gives it if the screen needs it.
 */
export function unasked(path: string): Response {
  const cluster = /\/clusters\/([^/]+)\//.exec(path)?.[1] ?? "";
  const last = path.slice(path.lastIndexOf("/") + 1);
  switch (last) {
    case "me":
      return json(200, someAdmin);
    case "hub":
      return json(200, { version: "v0.2.0" } satisfies HubInfo);
    case "read-mark":
      return json(200, { readThrough: 0, unread: 0, etag: "m0" } satisfies NotificationReadMark);
    case "health":
      return json(200, { clusterId: cluster, status: "unknown", conditions: [], etcdMembers: [] } satisfies ClusterHealth);
    case "lead":
      return json(200, { clusterId: cluster, by: "hub", state: "active", etag: "l0" } satisfies ClusterLead);
    case "agent-images":
      return json(200, {} satisfies AgentImages);
    case "link-ca":
      return json(404, {});
    case "intent":
    case "intent-report":
    case "description":
    case "settings":
      return json(404, {});
  }
  return /\/clusters\/[^/]+$/.test(path) ? json(404, {}) : json(200, { items: [] });
}
