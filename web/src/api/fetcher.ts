// The one place where the interface talks to the hub. The generated client
// (src/api/gen) calls apiFetch for every operation of the contract; nothing
// else in the interface may call fetch (the lint refuses it).

import { UNREACHABLE } from "../lib/stream";

/** Problem details (RFC 9457), as every error of the API is. */
export interface ProblemDetails {
  title?: string;
  status?: number;
  detail?: string;
}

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
    throw new ApiError(res.status, problem);
  }
  if (res.status === 204) {
    return undefined as T;
  }
  return (await res.json()) as T;
};
