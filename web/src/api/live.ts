// One live stream per tab (GET /events of the contract). An event names an
// object and never carries a field of it, so the interface reads again what
// it shows: each event marks the matching queries stale.

import { setStreamLost, streamLostAt, UNREACHABLE } from "../lib/stream";
import { type QueryClient } from "@tanstack/react-query";
import { useEffect, useState } from "react";

import { getStreamEventsUrl } from "./gen/minosd";
import type { ResourceEvent } from "./gen/minosd.schemas";

export type LiveState = "connecting" | "live" | "offline";

// The collections whose lists and reads an event of each kind can change.
const affects: Record<string, string[]> = {
  // A cluster deleted or relabelled can change which apply requests the reader sees.
  cluster: ["clusters", "apply-requests", "notifications"],
  machine: ["machines", "clusters"],
  clusterHealth: ["clusters"],
  // A cluster's history lists its changes too; a report that brings them also sends machine events.
  change: ["changes", "clusters"],
  joinToken: ["clusters"],
  operation: ["operations"],
  user: ["users"],
  roleBinding: ["role-bindings"],
  token: ["tokens"],
  auditEvent: ["audit-events"],
  clusterIntent: ["clusters"],
  clusterDescription: ["clusters"],
  clusterLead: ["clusters"],
  intentLayer: ["clusters"],
  intentReport: ["clusters", "machines"],
  attachLink: ["clusters"],
  applyRequest: ["clusters", "apply-requests"],
  // The list of the bell and the caller's count of what is new.
  notification: ["notifications"],
  agentUpdate: ["clusters"],
  upgradeRequest: ["clusters", "upgrade-requests"],
  upgradeCheck: ["clusters"],
};

const prefix = "/api/v1alpha1/";

// What is being deleted: the reads under these paths are not asked again on
// an event, so that none reaches the hub after the delete and answers 404
// while the screen that showed the object is still going. A deleted object's
// path is held for good (ids are not reused); a delete that failed lets it go.
const held = new Set<string>();

/** Holds the reads of the object at path (an API path) and of everything under it. */
export function holdReads(path: string): void {
  held.add(path);
}

/** Lets the reads held by holdReads be asked again. */
export function releaseReads(path: string): void {
  held.delete(path);
}

/** Whether a query reads an object that is being deleted, or something under it. */
export function isHeld(key: readonly unknown[]): boolean {
  const k = key[0];
  if (typeof k !== "string") {
    return false;
  }
  for (const path of held) {
    if (k === path || k.startsWith(`${path}/`) || k.startsWith(`${path}?`)) {
      return true;
    }
  }
  return false;
}

// The pause before a closed stream is opened again, doubled each time.
const reopenFirst = 2000;
const reopenMost = 60_000;

/** Opens the stream while the shell is shown and reports its state. */
export function useLiveUpdates(client: QueryClient): LiveState {
  const [state, setState] = useState<LiveState>("connecting");

  useEffect(() => {
    if (typeof EventSource === "undefined") {
      return;
    }
    const stale = new Set<string>();
    let all = false;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let source: EventSource | undefined;
    let retry: ReturnType<typeof setTimeout> | undefined;
    let wait = reopenFirst;
    let missed = false;
    let resumes = false;
    let wasLive = false;

    // Events come in bursts (one report of an agent is many events): they
    // are gathered and the queries read again at most once a second.
    const flush = () => {
      timer = undefined;
      if (all) {
        void client.invalidateQueries({
          predicate: (q) => !isHeld(q.queryKey),
        });
      } else {
        for (const collection of stale) {
          void client.invalidateQueries({
            predicate: (q) =>
              typeof q.queryKey[0] === "string" &&
              q.queryKey[0].startsWith(prefix + collection) &&
              !isHeld(q.queryKey),
          });
        }
      }
      stale.clear();
      all = false;
    };
    const later = () => {
      timer ??= setTimeout(flush, 1000);
    };

    // A stream the browser closed for good (an answer that is not a stream,
    // or a connection it gave up on) is opened again after a pause that
    // doubles up to a minute; what changed meanwhile is read again once it
    // is open.
    const open = () => {
      retry = undefined;
      const s = new EventSource(getStreamEventsUrl());
      source = s;
      resumes = false;
      s.onopen = () => {
        if (s !== source) {
          return;
        }
        wait = reopenFirst;
        wasLive = true;
        setStreamLost(undefined);
        setState("live");
        if (missed) {
          missed = false;
          all = true;
          later();
        }
      };
      s.onerror = () => {
        if (s !== source) {
          return;
        }
        if (wasLive && streamLostAt() === undefined) {
          setStreamLost(Date.now());
        }
        if (s.readyState !== EventSource.CLOSED) {
          // The browser opens it again by itself, and the hub goes on from
          // the last event's id. A stream that carried no event has none:
          // it starts from now, so what it missed is read again.
          missed = missed || !resumes;
          setState("connecting");
          return;
        }
        setState("offline");
        s.close();
        source = undefined;
        missed = true;
        retry = setTimeout(open, wait);
        wait = Math.min(wait * 2, reopenMost);
      };
      listen(s);
    };

    const listen = (s: EventSource) => {
      s.addEventListener("resource", (e) => {
        resumes = resumes || Boolean((e as MessageEvent<string>).lastEventId);
        try {
          const ev = JSON.parse(
            (e as MessageEvent<string>).data,
          ) as ResourceEvent;
          for (const c of affects[ev.kind] ?? []) {
            stale.add(c);
          }
        } catch {
          all = true;
        }
        later();
      });
      // Events were missed: read everything again.
      s.addEventListener("reset", (e) => {
        resumes = resumes || Boolean((e as MessageEvent<string>).lastEventId);
        all = true;
        later();
      });
    };

    // The browser's offline mode, or a read that got no answer, does not
    // always end an open stream: the console would go on saying "live" and
    // green over a report that grows old. Either is taken as the stream
    // lost at once: closed, marked, and opened again after the pause. Back
    // online, it is opened again at once; only an open stream says "live".
    const lose = () => {
      if (wasLive && streamLostAt() === undefined) {
        setStreamLost(Date.now());
      }
      setState("offline");
      source?.close();
      source = undefined;
      missed = true;
      if (!retry) {
        retry = setTimeout(open, wait);
        wait = Math.min(wait * 2, reopenMost);
      }
    };
    const back = () => {
      if (retry) {
        clearTimeout(retry);
      }
      wait = reopenFirst;
      if (!source) {
        open();
      }
    };
    window.addEventListener("offline", lose);
    window.addEventListener(UNREACHABLE, lose);
    window.addEventListener("online", back);

    open();
    return () => {
      window.removeEventListener("offline", lose);
      window.removeEventListener(UNREACHABLE, lose);
      window.removeEventListener("online", back);
      setStreamLost(undefined);
      source?.close();
      if (retry) {
        clearTimeout(retry);
      }
      if (timer) {
        clearTimeout(timer);
      }
    };
  }, [client]);

  return state;
}
