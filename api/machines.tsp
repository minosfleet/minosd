// Machines of the fleet, and the changes observed in their configuration.

import "@typespec/http";
import "@typespec/openapi";

using Http;
using OpenAPI;

namespace Minosd;

enum MachineRole {
  controlplane,
  worker,
}

/** The machine stage, as Talos reports it. */
enum MachineStage {
  booting,
  installing,
  maintenance,
  running,
  rebooting,
  shuttingDown,
  upgrading,
  resetting,
  `unknown`,
}

/** A system extension installed on a machine. */
model MachineExtension {
  name: string;
  version: string;
}

/** Versions of what runs on a machine. */
model MachineVersions {
  talos: string;
  kernel?: string;
  kubelet?: string;
  extensions: MachineExtension[];
}

/** A machine of an attached cluster, as last observed. A cache: it is rebuilt from the cluster. */
model Machine {
  /** Identifier assigned by the hub; stable while the cluster stays attached. */
  @visibility(Lifecycle.Read)
  @minLength(1)
  id: string;

  clusterId: string;

  /** The machine's host name as Talos reports it, sent by the agent only when it has the strict form of a DNS name (lower-case labels of letters, digits and inner hyphens, each of 1 to 63 characters, at most 253 in all, no trailing dot). Otherwise, and from an agent that sends no host name, the address the machine is read at, the first of its addresses. */
  hostname: string;

  role: MachineRole;
  versions: MachineVersions;
  stage: MachineStage;
  ready: boolean;

  /** The machine's addresses; the first is the one the agent reads it at, from which its id is made. */
  addresses: string[];

  /** When the machine last booted; uptime is the time since. */
  bootedAt?: utcDateTime;

  lastSeenAt: utcDateTime;
}

enum MachineSort {
  hostname: "hostname",
  hostnameDesc: "-hostname",
  lastSeenAt: "lastSeenAt",
  lastSeenAtDesc: "-lastSeenAt",
}

/** Filters and sort of a machine list. */
model MachineFilters {
  @query sort?: MachineSort = MachineSort.hostname;
  @query(#{ explode: true }) hostname?: string[];
  @query(#{ explode: true }) role?: MachineRole[];
  @query(#{ explode: true }) stage?: MachineStage[];
  @query ready?: boolean;
  @query(#{ explode: true }) talosVersion?: string[];

  /**
   * A search: words separated by spaces, each found as a part, ignoring case, in the machine's
   * hostname, addresses, role, stage, readiness ("ready" or "not ready"), Talos or kubelet version,
   * or the name of its cluster.
   */
  @query @maxLength(200) q?: string;
}

@route("/machines")
@tag("Machines")
interface Machines {
  /** List the machines of every attached cluster. */
  @operationId("listMachines")
  @get
  list(
    ...PageParams,
    ...MachineFilters,
    @query(#{ explode: true }) clusterId?: string[],
  ): PageResponse<Machine> | CommonErrors;

  /** Read one machine. */
  @operationId("getMachine")
  @get
  @route("/{id}")
  get(@path id: string): {
    @statusCode statusCode: 200;
    @body body: Machine;
  } | CommonErrors | ProblemResponse<404>;
}

// ---------------------------------------------------------------------------
// Changes

enum ChangeKind {
  added,
  removed,
  modified,
}

/** Whether a machine joined the cluster or left it. A later version may add a value. */
// The Go names say whose values they are.
@extension("x-enum-varnames", #["MembershipJoined", "MembershipLeft"])
enum MembershipEvent {
  /** The machine appeared in the agent's report. */
  joined,

  /** The machine went from the agent's report. */
  left,
}

/** A machine that joined the cluster or left it, as the hub saw it between two reports of the cluster's agent. Not recorded on the cluster's first report. */
model MachineMembership {
  event: MembershipEvent;

  /** The machine's host name then, as Machine gives it. */
  @maxLength(253)
  hostname: string;

  role: MachineRole;

  /** The machine's Talos version then; absent when it was not read. */
  @maxLength(64)
  talos?: string;

  /** True when the machine joined on a Talos older than that of every other machine of the cluster then. */
  olderTalos?: boolean;
}

/** A change of one configuration field on one machine, as the agent observed it. The hub's own history, like the audit log: a new hub starts it again from its first report and cannot read earlier changes back from the cluster. */
model Change {
  @visibility(Lifecycle.Read)
  @minLength(1)
  id: string;

  clusterId: string;

  /** Absent for a change of the cluster as a whole. */
  machineId?: string;

  observedAt: utcDateTime;

  /** The field path in the machine configuration. */
  path: string;

  kind: ChangeKind;

  /** Absent when kind is added. */
  before?: ObservedValue;

  /** Absent when kind is removed. */
  after?: ObservedValue;

  /**
   * Present when the change is a machine joining the cluster (kind added) or leaving it (kind
   * removed): path is then empty, and before and after are absent.
   */
  membership?: MachineMembership;
}

enum ChangeSort {
  observedAt: "observedAt",
  observedAtDesc: "-observedAt",
}

@route("/changes")
@tag("Changes")
interface Changes {
  /** List observed changes, newest first by default. */
  @operationId("listChanges")
  @get
  list(
    ...PageParams,
    @query sort?: ChangeSort = ChangeSort.observedAtDesc,
    @query(#{ explode: true }) clusterId?: string[],
    @query(#{ explode: true }) machineId?: string[],
    @query(#{ explode: true }) kind?: ChangeKind[],

    /** Paths that start with this prefix. */
    @query pathPrefix?: string,

    /** Changes observed at or after this time. */
    @query since?: utcDateTime,

    /** Changes observed before this time. */
    @query until?: utcDateTime,

    /**
     * A search: words separated by spaces, each found as a part, ignoring case, in the change's
     * path, kind, or the name of its cluster.
     */
    @query @maxLength(200) q?: string,
  ): PageResponse<Change> | CommonErrors;

  /** Read one change. */
  @operationId("getChange")
  @get
  @route("/{id}")
  get(@path id: string): {
    @statusCode statusCode: 200;
    @body body: Change;
  } | CommonErrors | ProblemResponse<404>;
}
