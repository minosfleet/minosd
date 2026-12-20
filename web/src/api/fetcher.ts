// The one place where the interface talks to the hub. The generated client
// (src/api/gen) calls apiFetch for every operation of the contract; nothing
// else in the interface may call fetch (the lint refuses it).

import { UNREACHABLE } from "../lib/stream";

/**
 * Sent to the window when the hub answers 401 (nobody is signed in any
 * more) or 403 (the caller's role does not allow it): the session gate
 * asks again who is signed in, and says so without leaving the screen.
 */
export const UNAUTHORIZED = "minosd:unauthorized";
export const FORBIDDEN = "minosd:forbidden";

/** Problem details (RFC 9457), as every error of the API is. */
export interface ProblemDetails {
  type?: string;
  title?: string;
  status?: number;
  detail?: string;
}

/** The problem type of a write of an intent that only the cluster's description writes. */
// eslint-disable-next-line no-restricted-syntax -- a problem type is a name the hub gives, never fetched
export const describedClusterType = "https://minosd.io/problems/described-cluster";

/** What the console says of it. */
export const describedClusterText = "the cluster has a description: change it in the description's files and push them, or delete the description to edit here";

/** The problem type of a write that would leave the intent larger than its agent reads at once. */
// eslint-disable-next-line no-restricted-syntax -- a problem type is a name the hub gives, never fetched
export const intentTooLargeType = "https://minosd.io/problems/intent-too-large";

/** What the console says of it. */
export const intentTooLargeText = "the configuration would be more than the cluster's agent reads at once (256 KiB with its patches): make it or its patches smaller, or use fewer patches";

/** Whether an error is the hub's refusal of a write that makes the intent too large for its agent. */
export const isIntentTooLarge = (e: unknown): boolean => e instanceof ApiError && e.status === 409 && e.problem?.type === intentTooLargeType;

/** Whether an error is the hub's refusal to write a described cluster's intent. */
export const isDescribedCluster = (e: unknown): boolean => e instanceof ApiError && e.status === 409 && e.problem?.type === describedClusterType;

/** An answer of the API that is not a success. */
export class ApiError extends Error {
  readonly status: number;
  readonly problem: ProblemDetails | undefined;

  constructor(status: number, problem: ProblemDetails | undefined) {
    super(problem?.detail ?? problem?.title ?? `the hub answered ${status}`);
    this.name = "ApiError";
    this.status = status;
    this.problem = problem;
  }
}

/**
 * Sends one request of the contract to the hub that served the interface.
 * The browser sends the session cookie itself (same origin); the interface
 * never holds a token.
 */
export const apiFetch = async <T>(url: string, init?: RequestInit): Promise<T> => {
  const headers = new Headers(init?.headers);
  headers.set("Accept", "application/json, application/problem+json");
  let res: Response;
  try {
    res = await fetch(url, { ...init, headers, credentials: "same-origin" });
  } catch (e) {
    // No answer at all (a TypeError; an aborted read is a DOMException):
    // the live stream is told, so the console stops saying "live".
    if (e instanceof TypeError && typeof window !== "undefined") {
      window.dispatchEvent(new Event(UNREACHABLE));
    }
    throw e;
  }
  if (!res.ok) {
    let problem: ProblemDetails | undefined;
    try {
      problem = (await res.json()) as ProblemDetails;
    } catch {
      problem = undefined;
    }
    if ((res.status === 401 || res.status === 403) && typeof window !== "undefined" && !url.endsWith("/me")) {
      window.dispatchEvent(new Event(res.status === 401 ? UNAUTHORIZED : FORBIDDEN));
    }
    throw new ApiError(res.status, problem);
  }
  if (res.status === 204) {
    return undefined as T;
  }
  return (await res.json()) as T;
};
