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
const ajv = new Ajv2020({ strict: false, validateFormats: false, allErrors: true });
ajv.addSchema({ ...contract, $id: id }, id);

const templates = Object.keys(contract.paths).map((template) => ({
  template,
  fixed: template.split("/").filter((s) => s.startsWith("{")).length,
  re: new RegExp(`^${template.replace(/[.]/g, "\\.").replace(/\{[^}]+\}/g, "[^/]+")}$`),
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

const said: string[] = [];
let another = "";

/**
 * This test answers as a hub of another release, or as something that is not
 * the hub, would: with what the contract does not have. why says what for.
 */
export function anotherHub(why: string): void {
  another = why;
}

/** What the answers since the last call broke, and forgets it. */
export function brokenAnswers(): string[] {
  const broken = [...new Set(said.splice(0))];
  const why = another;
  another = "";
  if (why === "") {
    return broken;
  }
  return broken.length > 0 ? [] : [`anotherHub (${why}): every answer is of the contract`];
}

type Fetch = typeof globalThis.fetch;

/** The stub, its answers read on the way: it stays the function the test made, its calls included. */
export function held<F extends Fetch>(stub: F): F {
  return new Proxy(stub, {
    async apply(target, self, args: Parameters<Fetch>) {
      const answer = await (Reflect.apply(target, self, args) as Promise<Response>);
      const [input, init] = args;
      const url = new URL(input instanceof Request ? input.url : String(input), location.origin);
      const method = (init?.method ?? (input instanceof Request ? input.method : "GET")).toUpperCase();
      const type = answer.headers.get("Content-Type") ?? "";
      // A file of the console itself is none of the hub's answers, and a
      // stream is its own test's matter. An answer is read from a copy.
      if (answer instanceof Response && url.pathname.startsWith("/api/") && !type.startsWith("text/event-stream")) {
        said.push(...broken(method, url.pathname, answer.status, type, answer.bodyUsed ? "" : await answer.clone().text()));
      }
      return answer;
    },
  });
}
