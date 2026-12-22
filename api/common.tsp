// Shapes shared by every resource of the minosd API: errors, paging, the
// request templates, labels, and observed values that may be digests.

import "@typespec/http";
import "@typespec/openapi";
import "@typespec/json-schema";

using Http;
using OpenAPI;

namespace Minosd;

// ---------------------------------------------------------------------------
// Request templates
//
// Request bodies carry only the fields a client may write. A separate schema
// per request keeps server-set fields (id, etag, timestamps) out of requests:
// a JSON Schema validator treats readOnly as a note, not a rule.
//
// Create<T> keeps the fields visible on create; Replace<T> keeps exactly the
// fields visible on update, so a field that is set once on create (for
// example the subject of a role binding) cannot be changed by a replace.

alias Replace<
  T extends Reflection.Model,
  NameTemplate extends valueof string = "{name}Replace"
> = FilterVisibility<T, #{ all: #[Lifecycle.Update] }, NameTemplate>;

// ---------------------------------------------------------------------------
// Errors

/** An error, as RFC 9457 problem details. */
model Problem {
  /** A URI reference that identifies the problem type. */
  type?: string = "about:blank";

  /** A short summary of the problem type. */
  title: string;

  /** The HTTP status code. */
  @minValue(100)
  @maxValue(599)
  status: int32;

  /** An explanation specific to this occurrence. */
  detail?: string;
}

@error
model ProblemResponse<Status extends int32> {
  @statusCode statusCode: Status;
  @header contentType: "application/problem+json";
  @body body: Problem;
}

/**
 * The errors any operation can return: a request the contract refuses, no or a bad credential, no
 * permission, an error of the server, whose detail never describes the server, and 503 when the
 * credential could not be checked because the hub's store failed. A 503 says nothing about the
 * credential: the client keeps it and tries again.
 */
alias CommonErrors =
  | ProblemResponse<400>
  | ProblemResponse<401>
  | ProblemResponse<403>
  | ProblemResponse<500>
  | ProblemResponse<503>;

// ---------------------------------------------------------------------------
// Paging, sorting and filtering
//
// One convention for every list:
// - `pageSize` and `cursor` page through the results; the response is
//   `{ items, nextCursor }`, and `nextCursor` is absent on the last page.
// - `sort` names one field, with a leading "-" for descending order. Ties are
//   broken by `id`, so the order is total and paging is stable.
// - Filters are query parameters named after the field. Different parameters
//   must all match. A filter on a value is repeated, and repeating it means
//   "any of these values". Four kinds of filter take one value, because "any
//   of" means nothing for them: a boolean (`ready`, `disabled`), a
//   prefix (`pathPrefix`, `namePrefix`), a time window (`since`, at or after; `until`,
//   before) and `label`, a selector whose comma-separated requirements must
//   all hold. The list-convention lint rule enforces this.
// - A cursor is bound to the list, the sort and the filters it was made with;
//   reusing it with others gives 400.

/** Paging parameters of every list. */
model PageParams {
  /** Maximum number of items on the page. */
  @query
  @minValue(1)
  @maxValue(200)
  pageSize?: int32 = 50;

  /** The nextCursor of the previous page. Valid only for the same list, with the same sort and filters. */
  @query
  @minLength(1)
  @maxLength(2048)
  cursor?: string;
}

/** One page of a list. */
@friendlyName("{name}Page", T)
model Page<T> {
  items: T[];

  /** Opaque cursor for the next page; absent on the last page. */
  nextCursor?: string;
}

alias PageResponse<T> = {
  @statusCode statusCode: 200;
  @body body: Page<T>;
};

/**
 * A label selector: requirements separated by commas, all of which must hold. "key" matches objects
 * that have the label, "key=value" those where it has that value.
 */
@pattern("^[A-Za-z0-9]([A-Za-z0-9._/-]{0,251}[A-Za-z0-9])?(=[A-Za-z0-9._-]{0,63})?(,[A-Za-z0-9]([A-Za-z0-9._/-]{0,251}[A-Za-z0-9])?(=[A-Za-z0-9._-]{0,63})?)*$")
@maxLength(4096)
scalar LabelSelector extends string;

/** The value of a label: up to 63 letters, digits, dots, dashes and underscores; may be empty. */
@pattern("^[A-Za-z0-9._-]{0,63}$")
scalar LabelValue extends string;

/**
 * Labels the owner gives an object: at most 64, each a key and a value that a label selector can
 * name. A key is 1 to 253 letters, digits, dots, dashes, underscores and slashes, and starts and
 * ends with a letter or a digit; a request with any other key gets 422. (The rule for keys is
 * stated here and enforced by the server: the schema below cannot carry it.)
 */
@JsonSchema.maxProperties(64)
model Labels is Record<LabelValue>;

/** The Idempotency-Key header of a create. */
model IdempotencyKeyHeader {
  /**
   * Makes a create safe to retry. The same key with the same body, within 24 hours, returns the
   * first response again and creates nothing new; the replay is the first response as it was, even
   * if the object has changed or been deleted since. A create that issues a secret answers a replay
   * with 409 instead, because the secret is shown only once. The same key with another body is
   * refused with 422. Keys are kept per operation and, for a sub-resource, per parent object.
   *
   * A key belongs to the caller that sent it: the same key sent by another caller is another key,
   * and whether a caller may make the request is decided before its key is looked up, so a key
   * never returns one caller's response, or the id of what it created, to another.
   */
  @header("Idempotency-Key")
  @minLength(1)
  @maxLength(255)
  idempotencyKey?: string;
}

/** The If-Match header of a replace. */
model IfMatchHeader {
  /**
   * The ETag header of the last read: the etag field in double quotes, or "*". Compared strongly:
   * a weak tag (W/"...") never matches. A stale tag gets 412, unless the object already is what the
   * request asks for: then the request has in effect succeeded and gets 200.
   */
  @header("If-Match")
  ifMatch: string;
}

/** The If-Match header of a delete that is bound to what its caller read. */
model IfMatchOptionalHeader {
  /**
   * The ETag header of the last read, as on a replace. Without it the delete is of whatever is
   * there now. With it, a tag that is no longer the object's gets 412 and nothing is deleted.
   */
  @header("If-Match")
  ifMatch?: string;
}

alias ETagged<Status extends int32, T> = {
  @statusCode statusCode: Status;

  /** The etag field of the body, in double quotes. */
  @header("ETag") etag: string;

  @body body: T;
};

/** The response of a create that issues a secret: the only response that carries the value. */
alias CreatedOnce<T> = {
  @statusCode statusCode: 201;

  /** The address of the new object. */
  @header("Location") location: string;

  /** The body carries a value that is shown once: no cache, shared or private, may keep it. */
  @header("Cache-Control") cacheControl: "no-store";

  @body body: T;
};

alias ETaggedCreated<T> = {
  @statusCode statusCode: 201;

  /** The address of the new object. */
  @header("Location") location: string;

  /** The etag field of the body, in double quotes. */
  @header("ETag") etag: string;

  @body body: T;
};

alias NoContent = {
  @statusCode statusCode: 204;
};

// ---------------------------------------------------------------------------
// Observed values
//
// What the agent in a cluster sends is an allow-list: a value whose field
// path is on a reviewed list of structural, non-secret fields (versions,
// image references, addresses, feature switches, names) arrives in clear;
// every other value arrives only as a keyed digest. The contract never
// carries such a value as plain text: it is a Digest object.

/** A value that left the cluster only as a keyed digest. */
model Digest {
  /** The digest function. The key is generated in the cluster and never leaves it. */
  algorithm: "hmac-sha256";

  /**
   * The digest, as 64 lower-case hexadecimal digits. Two equal digests from one cluster mean equal
   * values; digests from different clusters cannot be compared, because each cluster has its own key.
   */
  @pattern("^[0-9a-f]{64}$")
  hex: string;
}

/** A value seen in clear, because its field path is on the allow-list. */
model ClearValue {
  kind: "clear";

  /** The value as text: a string as it is, a number or a boolean in its JSON form. */
  @maxLength(4096)
  text: string;
}

/** A value known only by its digest. */
model DigestValue {
  kind: "digest";
  digest: Digest;
}

/** A value of a field of a machine's configuration, in clear or as a digest. */
@discriminated(#{ envelope: "none", discriminatorPropertyName: "kind" })
union ObservedValue {
  clear: ClearValue,
  digest: DigestValue,
}

/** Health of a cluster or of a machine, as last observed. */
enum HealthStatus {
  healthy,
  degraded,
  unhealthy,
  `unknown`,
}
