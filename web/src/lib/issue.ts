// Creating something whose secret the hub shows once. The request carries an
// Idempotency-Key. When the hub's answer is lost (the connection broke, a
// proxy answered for the hub), the hub may have created the object all the
// same, and nobody has seen its secret. The next attempt with the same form
// then repeats the very same request, key and body: the hub creates nothing
// and answers 409, naming what the first request made, so that it can be
// revoked, where a blind second create would leave two live secrets.

import { ApiError } from "../api/fetcher";

export interface Attempt<T> {
  /** The form's values that made the request: another form is another request. */
  form: string;
  key: string;
  body: T;
}

/** The attempt to send: the one whose answer was lost, when the form is the same; a new one otherwise. */
export function attemptFor<T>(lost: Attempt<T> | null, form: string, body: () => T): Attempt<T> {
  if (lost && lost.form === form) {
    return lost;
  }
  return { form, key: crypto.randomUUID(), body: body() };
}

/** Whether a failure leaves it unknown that the hub did the create: no answer, or one that is not the hub's refusal. */
export function answerLost(e: unknown): boolean {
  return !(e instanceof ApiError) || e.status >= 500;
}

export function idempotent(key: string): { headers: Record<string, string> } {
  return { headers: { "Idempotency-Key": key } };
}
