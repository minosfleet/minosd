// Every answer a test gives in the hub's place is held to the contract
// (api/openapi.yaml): the path and the method are operations of it, the
// status is one the operation answers with, and the body is of its schema.
// A test that answers with what the hub never sends proves nothing about the
// console; so does an answer invented for a path nobody wrote down.
//
// setup.ts puts it under every stub of fetch and fails the test that broke
// the contract, after it ran: thrown from fetch, it would read as the
// network's failure, which the console handles.

import { Ajv2020, type ValidateFunction } from "ajv/dist/2020";
import { parse } from "yaml";

import text from "../../../api/openapi.yaml?raw";

interface Media {
  schema?: object;
}
interface Answer {
  content?: Record<string, Media>;
}
interface Operation {
  responses: Record<string, Answer>;
}
interface Contract {
  paths: Record<string, Record<string, Operation>>;
}

const contract = parse(text) as Contract;
const id = "minosd";
const whole = (bits: number) => ({ type: "number" as const, validate: (n: number) => Number.isInteger(n) && Math.abs(n) <= 2 ** bits });
const ajv = new Ajv2020({
  strict: false,
  allErrors: true,
  // The formats the contract names, and no other: an unknown one stops here.
  formats: { "date-time": /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:\d\d)$/, int32: whole(31), int64: whole(63) },
});
ajv.addSchema({ ...contract, $id: id }, id);

const literally = (s: string) => s.replace(/[\\^$.*+?()[\]{}|]/g, "\\$&");
const templates = Object.keys(contract.paths).map((template) => ({
  template,
  fixed: template.split("/").filter((s) => s.startsWith("{")).length,
  re: new RegExp(`^${template.split(/\{[^}]+\}/).map(literally).join("[^/]+")}$`),
}));
// A path with fewer parameters is the closer match.
templates.sort((a, b) => a.fixed - b.fixed);

const compiled = new Map<string, ValidateFunction>();
const pointer = (s: string) => encodeURIComponent(s.replaceAll("~", "~0").replaceAll("/", "~1"));

/** What is wrong with an answer to a request, by the contract; none when it is one the hub may give. */
export function broken(method: string, path: string, status: number, type: string, body: string): string[] {
  const at = `${method} ${path}`;
  const found = templates.find((t) => t.re.test(path));
  const op = found && contract.paths[found.template]?.[method.toLowerCase()];
  if (!found || !op) {
    return [`${at}: no operation of the contract`];
  }
  const answer = op.responses[String(status)] ?? op.responses[`${String(status)[0]}XX`] ?? op.responses.default;
  if (!answer) {
    return [`${at}: the contract has no answer ${status} (it has ${Object.keys(op.responses).join(", ")})`];
  }
  const media = type.split(";")[0]?.trim() ?? "";
  const content = answer.content ?? {};
  if (Object.keys(content).length === 0) {
    return body === "" ? [] : [`${at}: ${status} has no body in the contract`];
  }
  if (!(media in content)) {
    return [`${at}: ${status} is ${Object.keys(content).join(" or ")}, not ${media || "without a type"}`];
  }
  if (!media.endsWith("json")) {
    return [];
  }
  const key = String(status) in op.responses ? String(status) : `${String(status)[0]}XX` in op.responses ? `${String(status)[0]}XX` : "default";
  const ref = `${id}#/paths/${pointer(found.template)}/${method.toLowerCase()}/responses/${key}/content/${pointer(media)}/schema`;
  let validate = compiled.get(ref);
  if (!validate) {
    validate = ajv.compile({ $ref: ref });
    compiled.set(ref, validate);
  }
  let value: unknown;
  try {
    value = JSON.parse(body);
  } catch {
    return [`${at}: ${status} is no JSON`];
  }
  if (validate(value)) {
    return [];
  }
  return (validate.errors ?? []).map((e) => {
    const extra = (e.params as { unevaluatedProperty?: string; additionalProperty?: string }).unevaluatedProperty ?? (e.params as { additionalProperty?: string }).additionalProperty;
    return `${at}: ${status}${e.instancePath}: ${e.message ?? e.keyword}${extra ? ` (${extra})` : ""}`;
  });
}

/** What one test's answers broke, and the answers still on their way. */
interface Heard {
  broke: string[];
  coming: Set<Promise<unknown>>;
  another?: { why: string; what: RegExp };
}
const fresh = (): Heard => ({ broke: [], coming: new Set() });
let heard = fresh();
const late: Heard[] = [];

/**
 * This test answers as a hub of another release, or as something that is not
 * the hub, would. why says what for; what is the part of the contract it
 * breaks for that, as the failure words it: anything else it breaks is still
 * a failure, and so is breaking nothing.
 */
export function anotherHub(why: string, what: RegExp): void {
  heard.another = { why, what };
}

function verdict({ broke, another }: Heard): string[] {
  const all = [...new Set(broke)];
  if (!another) {
    return all;
  }
  const meant = all.filter((s) => another.what.test(s));
  return [...(meant.length > 0 ? [] : [`anotherHub (${another.why}): no answer breaks ${another.what}`]), ...all.filter((s) => !meant.includes(s))];
}

/** What the answers since the last call broke, and forgets it. One still on its way is told by lateAnswers. */
export function brokenAnswers(): string[] {
  const was = heard;
  heard = fresh();
  const said = verdict(was);
  if (was.coming.size > 0) {
    // Only what comes from here on, by the same leave.
    late.push({ ...was, broke: (was.broke = []) });
  }
  return said;
}

// The tests' fake timers do not reach these.
const { setTimeout: later } = globalThis;

/** Waits for answers on their way, ms at most; one that never comes is a test's own way to show a wait. */
async function awaited(coming: Iterable<Promise<unknown>>, ms: number): Promise<void> {
  const all = [...coming];
  if (all.length > 0) {
    await Promise.race([Promise.allSettled(all), new Promise((done) => later(done, ms))]);
  }
}

/** Waits a little for this test's answers on their way. */
export const settled = () => awaited(heard.coming, 5);

/** What answers broke that came after their test had ended, and forgets it: read after a file's last test, it waits longer. */
export async function lateAnswers(): Promise<string[]> {
  await awaited(late.flatMap((h) => [...h.coming]), 200);
  return late.splice(0).flatMap(({ broke, another }) => [...new Set(broke)].filter((s) => !another?.what.test(s)));
}

type Fetch = typeof globalThis.fetch;

/** The stub, its answers read on the way: it stays the function the test made, its calls included. */
export function held<F extends Fetch>(stub: F): F {
  return new Proxy(stub, {
    apply(target, self, args: Parameters<Fetch>) {
      const asked = heard;
      const [input, init] = args;
      const url = new URL(input instanceof Request ? input.url : String(input), location.origin);
      const method = (init?.method ?? (input instanceof Request ? input.method : "GET")).toUpperCase();
      const coming = (async () => {
        const answer = await (Reflect.apply(target, self, args) as Promise<Response>);
        // A file of the console itself is none of the hub's answers.
        if (!url.pathname.startsWith("/api/")) {
          return answer;
        }
        if (!(answer instanceof Response)) {
          asked.broke.push(`${method} ${url.pathname}: the stub gave no Response`);
          return answer;
        }
        // An answer is read from a copy; what a stream says is its own test's matter.
        const type = answer.headers.get("Content-Type") ?? "";
        asked.broke.push(...broken(method, url.pathname, answer.status, type, answer.bodyUsed || type.startsWith("text/event-stream") ? "" : await answer.clone().text()));
        return answer;
      })();
      asked.coming.add(coming);
      const gone = () => void asked.coming.delete(coming);
      coming.then(gone, gone);
      return coming;
    },
  });
}
