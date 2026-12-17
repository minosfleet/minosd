// Who is signed in. The console asks the hub once, before any screen
// (GET /me), and shows one of five states:
//   - not signed in (401): a card whose one action is the hub's sign-in;
//   - signed in with roles: the console, with who it is in the top bar;
//   - signed in with no role: a card that says to ask an admin;
//   - the hub could not check (503, or no answer): a card with "Try again",
//     never the sign-in, because signing in again would not help;
//   - signed out: a card that says the session ended.
// A sign-out the hub could not finish comes back to the signed-out page
// with a word that says so, and the page offers sign-out again.
// Sign-in and sign-out are navigations of the whole page to the hub's
// /auth paths, never requests of the script: the session cookie is the
// hub's alone.

import { useQuery } from "@tanstack/react-query";
import { useEffect, useState, type ReactNode } from "react";
import { Link, Navigate, Outlet, useLocation } from "react-router";

import { ApiError, FORBIDDEN, UNAUTHORIZED } from "../api/fetcher";
import { getGetMeQueryOptions } from "../api/gen/minosd";
import type { Caller, Grant } from "../api/gen/minosd.schemas";
import { forgetTyped, notePerson } from "../lib/browserstore";
import { utcInstant } from "../lib/format";
import { Icon } from "./icons";
import { Logo } from "./logo";
import { Shell } from "./Shell";

/**
 * Set in this tab's session storage just before the sign-out form is sent.
 * When the provider's own sign-out sends the browser back to "/", the hub
 * answers 401 and the mark tells the console to say "Signed out" rather
 * than show the sign-in. Losing it only shows the sign-in instead.
 */
export const SIGNING_OUT = "minosd.signing-out";

function mark(on: boolean) {
  try {
    if (on) {
      sessionStorage.setItem(SIGNING_OUT, "1");
    } else {
      sessionStorage.removeItem(SIGNING_OUT);
    }
  } catch {
    // Storage may be unavailable; the console works without the mark.
  }
}

function marked(): boolean {
  try {
    return sessionStorage.getItem(SIGNING_OUT) === "1";
  } catch {
    return false;
  }
}

/** The hub's sign-in, coming back to the given address of this hub. */
export function signInHref(back: string): string {
  return `/auth/login?return_to=${encodeURIComponent(back)}`;
}

/**
 * The query of GET /me: never retried, so that a failure shows at once.
 * It is asked again when the tab is looked at again, and when the hub
 * refuses a request (the gate does that): a role changed elsewhere shows
 * here without a reload.
 */
export function meQuery() {
  return getGetMeQueryOptions({ query: { retry: false, staleTime: Infinity, refetchOnWindowFocus: "always" } });
}

/** The console behind the answer of GET /me: a layout route around every screen. */
export function Gate() {
  const q = useQuery(meQuery());
  const location = useLocation();
  const unauthorized = q.error instanceof ApiError && q.error.status === 401;

  // The mark is read when the console starts. Any answer of GET /me
  // removes it from storage; an answer that someone is signed in also ends
  // it here, so that a 401 after that (a session ending on its own, or a
  // sign-out that failed and was left) shows the sign-in, not "Signed out".
  const [wasSigningOut, setWasSigningOut] = useState(marked);
  if (q.data && wasSigningOut) {
    setWasSigningOut(false);
  }
  const signedOut = unauthorized && wasSigningOut;
  useEffect(() => {
    if (q.data || q.error) {
      mark(false);
    }
  }, [q.data, q.error]);

  // A refusal of any request asks again who is signed in: at most once in
  // ten seconds, since a screen may send several requests at once.
  const { refetch } = q;
  useEffect(() => {
    let last = 0;
    const again = () => {
      if (Date.now() - last > 10_000) {
        last = Date.now();
        // One already in flight (the query client asks too, after a refused read) is not started again.
        void refetch({ cancelRefetch: false });
      }
    };
    // A window that was never hidden (two side by side) is asked again when it takes the focus.
    window.addEventListener(UNAUTHORIZED, again);
    window.addEventListener(FORBIDDEN, again);
    window.addEventListener("focus", again);
    return () => {
      window.removeEventListener(UNAUTHORIZED, again);
      window.removeEventListener(FORBIDDEN, again);
      window.removeEventListener("focus", again);
    };
  }, [refetch]);

  // Another person signed in under this page (in the tab the band offers, or any other): nothing
  // read or typed by the first one is shown to them. The page starts afresh.
  const [firstUser, setFirstUser] = useState<string | undefined>(undefined);
  if (q.data && firstUser === undefined) {
    setFirstUser(q.data.userId);
  }
  const userId = q.data?.userId;
  useEffect(() => {
    if (userId) {
      notePerson(userId);
    }
  }, [userId]);
  const otherPerson = Boolean(q.data && firstUser !== undefined && q.data.userId !== firstUser);
  useEffect(() => {
    if (otherPerson) {
      forgetTyped();
      window.location.reload();
    }
  }, [otherPerson]);
  if (otherPerson) {
    return null;
  }

  // A session that ended while the console was open keeps the screen, with
  // what was typed on it: the sign-in is offered in another tab, and this
  // one goes on when the hub knows the person again.
  const ended = unauthorized && Boolean(q.data) && !signedOut && (q.data?.grants.length ?? 0) > 0;
  if (unauthorized && !ended) {
    if (signedOut) {
      return <SignedOut atProvider />;
    }
    return <SignIn back={location.pathname + location.search + location.hash} />;
  }
  if (q.data) {
    if (q.data.grants.length === 0) {
      return <NoRole me={q.data} />;
    }
    // The band and the screen keep their places among the shell's children whether or not the
    // band shows: the screen is the same element before and after, so its state is not lost.
    return (
      <Shell me={q.data}>
        <SessionEnded key="ended" show={ended} onCheck={() => void q.refetch()} busy={q.isFetching} />
        <Outlet key="screen" />
      </Shell>
    );
  }
  if (q.error) {
    return <Unreachable error={q.error} onRetry={() => void q.refetch()} busy={q.isFetching} />;
  }
  // Until the hub answers, nothing is drawn: a frame drawn now would move
  // or vanish when it does.
  return null;
}

/** The band over a screen whose session ended; nothing while it has not. */
function SessionEnded({ show, onCheck, busy }: { show: boolean; onCheck(): void; busy: boolean }) {
  if (!show) {
    return null;
  }
  return (
    <div className="note stale session-ended" role="alert">
      <b>Your session has ended.</b> Nothing more is saved or read until you{" "}
      <a href={signInHref("/")} target="_blank" rel="noreferrer">
        sign in again in a new tab
      </a>
      . What you typed here stays; come back to this tab after signing in.{" "}
      <button type="button" className="btn sm" onClick={onCheck} disabled={busy}>
        Check again
      </button>
    </div>
  );
}

/** A card on an empty page: the logo and the hub's address, a title, the rest. */
function Card({ title, tone, children }: { title: string; tone: string; children: ReactNode }) {
  useEffect(() => {
    document.title = `${title} · minosd`;
  }, [title]);
  return (
    <div className="gate">
      <main id="main" className="card">
        <div className="ch">
          <Logo />
          <span className="sp mono dim" data-row>
            {window.location.host}
          </span>
        </div>
        <div className="cb">
          <h1 className={`s ${tone}`}>{title}</h1>
          {children}
        </div>
      </main>
    </div>
  );
}

/** State 1: not signed in. */
export function SignIn({ back }: { back: string }) {
  return (
    <Card title="Not signed in" tone="unk">
      <p>Sign in with the identity provider of this hub.</p>
      {back !== "/" && (
        <table className="dl">
          <tbody>
            <tr>
              <th scope="row">Then open</th>
              <td className="mono" data-row>
                {back}
              </td>
            </tr>
          </tbody>
        </table>
      )}
      <div className="acts">
        <a className="btn primary" href={signInHref(back)}>
          Continue to sign-in
        </a>
      </div>
    </Card>
  );
}

/** Who the caller is, in a few words: the email, else the name, else the subject. */
function who(me: Caller): string {
  return me.person?.email || me.person?.displayName || me.person?.subject || me.issued?.description || me.userId;
}

/** State 3: signed in, with no role. */
export function NoRole({ me }: { me: Caller }) {
  const groups = me.person?.groups ?? [];
  return (
    <Card title="Signed in, no access" tone="warn">
      <table className="dl">
        <tbody>
          <tr>
            <th scope="row">Signed in as</th>
            <td data-row>{who(me)}</td>
          </tr>
          <tr>
            <th scope="row">Groups</th>
            <td data-row>{groups.length ? groups.join(", ") : "none"}</td>
          </tr>
          <tr>
            <th scope="row">Roles</th>
            <td>none</td>
          </tr>
        </tbody>
      </table>
      <p>{groups.length ? "Ask an admin of this hub to map one of your groups to a role." : "Ask an admin of this hub to give you a role."}</p>
      <div className="acts">
        <SignOut primary />
      </div>
    </Card>
  );
}

/** State 4: the hub did not say who the caller is. */
export function Unreachable({ error, onRetry, busy }: { error: unknown; onRetry: () => void; busy: boolean }) {
  const answer = error instanceof ApiError ? error : undefined;
  return (
    <Card title="The hub is not answering" tone="crit">
      <table className="dl">
        <tbody>
          <tr>
            <th scope="row">Answer</th>
            <td data-row>{answer ? `${answer.status}${answer.problem?.title ? `, ${answer.problem.title.toLowerCase()}` : ""}` : "none, the hub cannot be reached"}</td>
          </tr>
          {answer?.problem?.detail && (
            <tr>
              <th scope="row">It said</th>
              <td data-row>{answer.problem.detail}</td>
            </tr>
          )}
        </tbody>
      </table>
      <p>Not a sign-in problem: signing in again will not help.</p>
      <div className="acts">
        <button className="btn primary" type="button" onClick={onRetry} disabled={busy}>
          Try again
        </button>
      </div>
    </Card>
  );
}

/**
 * The page a local sign-out ends on, and a browser's sign-out that failed.
 * The hub names a failure with a fixed word in the query (sign-out=):
 *   - not-ended: the hub could not end the session, which still works;
 *     while GET /me says so, the page says sign-out did not finish and
 *     offers it again;
 *   - not-recorded: the session ended, but the hub could not record it.
 * The word counts only when this tab's sign-out form set the mark (a link
 * from another site could carry it). Opened by hand while still signed in,
 * with no such word or no mark, it goes to the console. It asks GET /me, and shows nothing until the hub has answered.
 * Only a 401 (or this tab's own not-recorded sign-out) says the session
 * ended; any other failure shows that the hub is not answering.
 */
export function SignedOutPage() {
  const q = useQuery(meQuery());
  // The failure word counts only in the tab whose sign-out form set the
  // mark: a link from elsewhere to this address must not say a sign-out
  // failed to someone who never tried one. Read once, when the page starts;
  // the cards below remove the mark.
  const [signingOut] = useState(marked);
  const word = new URLSearchParams(useLocation().search).get(SIGN_OUT_QUERY);
  const failed = signingOut ? word : null;
  if (failed === NOT_ENDED && !(q.error instanceof ApiError && q.error.status === 401)) {
    if (q.data || q.error) {
      return <SignOutFailed />;
    }
    return null;
  }
  if (q.data) {
    return <Navigate to="/" replace />;
  }
  // Only a 401 says the session has ended. A sign-out this tab sent and the
  // hub reported as ended but unrecorded says so on its own word. Any other
  // failure (a 503, no answer) says nothing about the session: the hub is
  // not answering, and the session may well still work.
  if (q.error && ((q.error instanceof ApiError && q.error.status === 401) || failed === NOT_RECORDED)) {
    return <SignedOut unrecorded={failed === NOT_RECORDED} />;
  }
  if (q.error) {
    return <Unreachable error={q.error} onRetry={() => void q.refetch()} busy={q.isFetching} />;
  }
  return null;
}

/** The query word of the signed-out page that names a failed sign-out; the hub sets it. */
export const SIGN_OUT_QUERY = "sign-out";
export const NOT_ENDED = "not-ended";
export const NOT_RECORDED = "not-recorded";

/**
 * State 5: signed out. atProvider: the browser came back from the
 * provider's own sign-out; otherwise the hub ended only its own session.
 * unrecorded: the hub could not write the sign-out to its audit log.
 */
export function SignedOut({ atProvider = false, unrecorded = false }: { atProvider?: boolean; unrecorded?: boolean }) {
  useEffect(() => mark(false), []);
  return (
    <Card title="Signed out" tone="unk">
      <p>
        Your session on this hub has ended.
        {!atProvider && " Your identity provider may still have you signed in."}
      </p>
      {unrecorded && <p>The hub could not record the sign-out in its audit log.</p>}
      <div className="acts">
        <a className="btn primary" href={signInHref("/")}>
          Sign in again
        </a>
      </div>
    </Card>
  );
}

/** A sign-out the hub could not finish: the session still works. */
export function SignOutFailed() {
  useEffect(() => mark(false), []);
  return (
    <Card title="Sign-out did not finish" tone="warn">
      <p>You are still signed in.</p>
      <div className="acts">
        <SignOut primary />
        <Link className="btn" to="/">
          Back to minosd
        </Link>
      </div>
    </Card>
  );
}

/**
 * The sign-out: a form the browser itself sends, a POST with no field, so
 * that the hub can send the browser on to the provider's sign-out.
 */
export function SignOut({ primary = false }: { primary?: boolean }) {
  return (
    <form className="so" method="post" action="/auth/logout" onSubmit={() => {
        // The next person at this browser does not find this one's file paths and context names.
        forgetTyped();
        mark(true);
      }}
    >
      <button className={primary ? "btn primary" : "btn sm"} type="submit">
        Sign out
      </button>
    </form>
  );
}

/** One grant in words: "admin on all clusters", "operator on 2 clusters". */
function grantWords(g: Grant): string {
  if (g.scope === "fleet") {
    return `${g.role} on all clusters`;
  }
  const n = g.clusterIds.length;
  return `${g.role} on ${n} ${n === 1 ? "cluster" : "clusters"}`;
}

/** The end of a session: the time alone on the same day, else the date too. */
function until(iso: string, now = new Date()): string {
  const u = utcInstant(iso);
  const day = u.slice(0, 10);
  const time = u.slice(11, 16);
  return day === now.toISOString().slice(0, 10) ? `${time} UTC` : `${day} ${time} UTC`;
}

/** A grant in the top bar: "admin · all clusters", "operator · 2 clusters". */
function grantShort(g: Grant): string {
  const n = g.clusterIds.length;
  return `${g.role} · ${g.scope === "fleet" ? "all clusters" : `${n} ${n === 1 ? "cluster" : "clusters"}`}`;
}

/**
 * State 2: who is signed in, in the top bar at every width: a button with the
 * identity and the first grant, whose menu holds every grant, the end of the
 * session and the sign-out.
 */
export function WhoAmI({ me }: { me: Caller }) {
  const shown = me.grants.slice(0, 2);
  const more = me.grants.length - shown.length;
  const first = me.grants[0];
  return (
    <div className="who">
      <button type="button" className="tbtn" popoverTarget="who-menu" title={who(me)}>
        <span className="avatar">
          <Icon name="user" />
        </span>
        <span className="who-b">
          <b className="who-id" data-row>
            {who(me)}
          </b>
          <small data-row>{first ? grantShort(first) : ""}</small>
        </span>
        <Icon name="chevron-down" className="i caret" />
      </button>
      <div id="who-menu" className="menu who-menu" popover="auto">
        <p className="who-roles" data-row>
          {shown.map(grantWords).join(", ")}
          {more > 0 && (
            <>
              {" "}
              <Link to="/access">and {more} more</Link>
            </>
          )}
        </p>
        <p className="who-end">
          until <span data-row>{until(me.expiresAt)}</span>
        </p>
        <SignOut />
      </div>
    </div>
  );
}
