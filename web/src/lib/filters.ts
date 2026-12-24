// The filters of the lists other than clusters: what the viewer types,
// turned into the query parameters of the API. The server filters; the page
// never does. Each filter is words separated by spaces; "key:value" words
// name a parameter, and the bare words are a search, sent together as q:
// each must be found, ignoring case, in what the row shows.

import {
  AuditOutcome,
  ChangeKind,
  MachineRole,
  MachineStage,
  Role,
  type ListAuditEventsParams,
  type ListMachinesParams,
  type ListRoleBindingsParams,
} from "../api/gen/minosd.schemas";
import { withSearch } from "./query";

export type Parsed<P> = { params: P; error?: undefined } | { params?: undefined; error: string };

type Handler<P> = (params: P, value: string) => string | undefined;

/** Parses words with the handlers of each key; the bare words are the search q. */
export function parse<P extends { q?: string }>(text: string, handlers: Record<string, Handler<P>>, keys: string): Parsed<P> {
  const params = {} as P;
  const words: string[] = [];
  for (const word of text.trim().split(/\s+/).filter(Boolean)) {
    const colon = word.indexOf(":");
    const key = colon > 0 ? word.slice(0, colon) : "";
    const value = colon > 0 ? word.slice(colon + 1) : word;
    if (!key) {
      words.push(value);
      continue;
    }
    const handle = handlers[key];
    if (!handle) {
      return { error: `Unknown filter "${key}:". Use ${keys}` };
    }
    if (!value) {
      return { error: `Enter a value after "${key}:"` };
    }
    const error = handle(params, value);
    if (error) {
      return { error };
    }
  }
  return withSearch(params, words);
}

function oneOf<T extends string>(what: string, allowed: readonly T[], aliases: Record<string, T> = {}) {
  return (value: string): T | string => {
    const v = aliases[value] ?? value;
    return (allowed as readonly string[]).includes(v) ? (v as T) : `Invalid ${what}. Use ${allowed.join(", ")}`;
  };
}

function yesNo(what: string) {
  return (value: string): boolean | string => {
    if (value === "yes" || value === "true") {
      return true;
    }
    if (value === "no" || value === "false") {
      return false;
    }
    return `Invalid ${what}. Use yes or no`;
  };
}

function push<P, K extends keyof P>(params: P, key: K, value: NonNullable<P[K]> extends (infer E)[] ? E : never) {
  const list = (params[key] ?? []) as unknown[];
  list.push(value);
  params[key] = list as P[K];
}

const hostnamePattern = /^[A-Za-z0-9]([-A-Za-z0-9.]*[A-Za-z0-9])?$/;
const roles = oneOf("role", Object.values(MachineRole), { cp: "controlplane" });
const stages = oneOf("stage", Object.values(MachineStage));
const ready = yesNo("ready");

export type MachineFilter = Omit<ListMachinesParams, "pageSize" | "cursor" | "sort" | "clusterId">;

/**
 *   cp-1 eu              a search: each word found in what the row shows
 *   host:node-17         a hostname (exact; several mean any of them)
 *   role:worker          role: controlplane (or cp), worker
 *   stage:running        the Talos stage
 *   ready:no             readiness: yes or no
 *   talos:v1.14.5        Talos version
 */
export function parseMachineFilter(text: string): Parsed<MachineFilter> {
  return parse<MachineFilter>(
    text,
    {
      host: (p, v) => (hostnamePattern.test(v) ? void push(p, "hostname", v) : `Invalid hostname "${v}"`),
      role: (p, v) => {
        const r = roles(v);
        return r === "controlplane" || r === "worker" ? void push(p, "role", r) : r;
      },
      stage: (p, v) => {
        const s = stages(v);
        return (Object.values(MachineStage) as string[]).includes(s) ? void push(p, "stage", s as MachineStage) : s;
      },
      ready: (p, v) => {
        const r = ready(v);
        return typeof r === "boolean" ? void (p.ready = r) : r;
      },
      talos: (p, v) => void push(p, "talosVersion", v),
    },
    "host:, role:, stage:, ready:, talos: or plain text",
  );
}

/** The fleet's changes; a cluster is named by its name and found through the API. */
export interface ChangeFilter {
  q?: string;
  kind?: ChangeKind[];
  pathPrefix?: string;
  clusterName?: string;
}

const kinds = oneOf("kind", Object.values(ChangeKind));
const clusterNamePattern = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/;

/**
 *   kubelet                    a search: each word found in the path, kind or cluster
 *   kind:modified              added, removed or modified
 *   path:machine.kubelet       paths that start with this
 *   cluster:prod-eu-core       one cluster, by its name
 */
export function parseChangeFilter(text: string): Parsed<ChangeFilter> {
  return parse<ChangeFilter>(
    text,
    {
      kind: (p, v) => {
        const k = kinds(v);
        return (Object.values(ChangeKind) as string[]).includes(k) ? void push(p, "kind", k as ChangeKind) : k;
      },
      path: (p, v) => (p.pathPrefix ? "Use only one path: filter" : void (p.pathPrefix = v)),
      cluster: (p, v) =>
        p.clusterName ? "Use only one cluster: filter" : clusterNamePattern.test(v) ? void (p.clusterName = v) : `Invalid cluster name "${v}"`,
    },
    "kind:, path:, cluster: or plain text",
  );
}

export type AuditFilter = Pick<ListAuditEventsParams, "outcome" | "action" | "resourceType" | "actorId" | "q">;

const outcomes = oneOf("outcome", Object.values(AuditOutcome));

/**
 *   alice tokens         a search: each word found in what the entry shows
 *   outcome:denied       success, denied or failed
 *   action:createToken   the API call, or signIn, signOut
 *   resource:clusters    the collection it was about
 *   actor:<id>           a user or token id
 */
export function parseAuditFilter(text: string): Parsed<AuditFilter> {
  return parse<AuditFilter>(
    text,
    {
      outcome: (p, v) => {
        const o = outcomes(v);
        return (Object.values(AuditOutcome) as string[]).includes(o) ? void push(p, "outcome", o as AuditOutcome) : o;
      },
      action: (p, v) => void push(p, "action", v),
      resource: (p, v) => void push(p, "resourceType", v),
      actor: (p, v) => void push(p, "actorId", v),
    },
    "outcome:, action:, resource:, actor: or words",
  );
}

export type BindingFilter = Pick<ListRoleBindingsParams, "role" | "subjectKind" | "subjectId" | "q">;

const hubRoles = oneOf("role", Object.values(Role));

/**
 *   platform          a search: each word found in the subject, role, scope or clusters
 *   role:admin        viewer, operator or admin
 *   user:<id>         bindings of one user
 *   group:<name>      bindings of one group
 */
export function parseBindingFilter(text: string): Parsed<BindingFilter> {
  // One subject at a time: kind and id are separate parameters, so two
  // subjects would also match their crossings.
  const subject = (kind: "user" | "group") => (p: BindingFilter, v: string) => {
    if (p.subjectId) {
      return "Use only one user: or group: filter";
    }
    push(p, "subjectKind", kind);
    push(p, "subjectId", v);
    return undefined;
  };
  return parse<BindingFilter>(
    text,
    {
      role: (p, v) => {
        const r = hubRoles(v);
        return (Object.values(Role) as string[]).includes(r) ? void push(p, "role", r as Role) : r;
      },
      user: subject("user"),
      group: subject("group"),
    },
    "role:, user:, group: or words",
  );
}
