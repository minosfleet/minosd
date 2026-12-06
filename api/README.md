# The minosd API contract

The API, version `v1alpha1`: it attaches clusters, shows their machines,
versions, health and changes, and manages who may see them. It changes a
cluster only in the manage mode the owner sets in the cluster, and then
only through a request the cluster's agent runs: an apply request, an
upgrade request (Talos upgrades, which reboot machines) or an update of
the agent itself. Every path starts with
`/api/v1alpha1`. An alpha version may still change in ways that break
clients; once a release is tagged, every such change goes through the
breaking-change gate below.

## How the contract is made

1. `main.tsp` and the files it imports describe the API in
   [TypeSpec](https://typespec.io): `common.tsp` (errors, paging, request
   templates, observed values), `clusters.tsp`, `machines.tsp`, `intent.tsp`,
   `apply.tsp`, `access.tsp` and `operations.tsp`.
2. `make api-gen` compiles them to `openapi.yaml` (OpenAPI 3.1.0). That file
   is the contract: the Go server, the Go client and every check read it, and
   it is committed.
3. The same target generates the Go code from `openapi.yaml` with
   oapi-codegen: `internal/api/server` (models, a standard library router,
   typed handlers) and `internal/api/client`. Do not edit generated files.

Settings: `tspconfig.yaml` (emitter options), `codegen/*.yaml` (Go
generator), `redocly.yaml` and `lint/` (lint rules), `package.json` and
`package-lock.json` (exact versions of the Node tools).

## Resources

| Resource | Paths | Operations |
|---|---|---|
| Clusters | `/clusters`, `/clusters/{id}` | create (pending), list, read, replace, delete (detach from the hub side) |
| Refresh | `/clusters/{clusterId}/refresh` | start (202, an operation) |
| Join tokens | `/clusters/{clusterId}/join-tokens`, `.../{id}` | create (the secret is shown once), list, read, delete (revoke) |
| Attach links | `/clusters/{clusterId}/attach-links`, `.../{id}` | create (the address is shown once), list, read, delete (revoke); the link itself is fetched once at `GET /attach/<value>`, outside the API ([docs/hub.md](../docs/hub.md#attach-links)) |
| Talos access patches | `/talos-access-patches` | read: the attach and detach patch of each supported Talos line, the same for every cluster |
| Agent images | `/agent-images` | read: the agent's images of the observe and the manage mode this hub was given, each absent when it was not |
| Link CA | `/link-ca` | read: the certificate of the hub's link CA (PEM) and its SHA-256 fingerprint, as the hub logs it at start; never the key; 404 when the hub cannot read it |
| Health | `/clusters/{clusterId}/health` | read |
| Intent edits | `/clusters/{clusterId}/intent/edits`, `/clusters/{clusterId}/intent/layers/{layerId}/edits` | action: set fields of the text or a layer in its one document of their kind, saved with every check of a replace |
| Settings | `/clusters/{clusterId}/settings` | read: the fields the manage mode may change, per field its kind, its value where it is safe by type, on how many machines and where they differ |
| Components | `/clusters/{clusterId}/components` | read: the control plane, etcd and the kubelet as Talos reports them, and the Deployments and DaemonSets of kube-system, with whether each part could be read |
| Machines | `/machines`, `/machines/{id}`, `/clusters/{clusterId}/machines` | list (fleet-wide or per cluster), read |
| Changes | `/changes`, `/changes/{id}` | list, read |
| Intent | `/clusters/{clusterId}/intent` | create, read, replace, delete: at most one per cluster |
| Intent layers | `/clusters/{clusterId}/intent/layers`, `.../{layerId}` | create, list (in the order they take effect), read, replace, delete: patches for a role, node labels or one machine, at most 100 per cluster |
| Intent reverts | `/clusters/{clusterId}/intent/reverts` | make (or say, with `dryRun`) the version that reverts an ended apply request |
| Intent versions | `/clusters/{clusterId}/intent/versions`, `.../{version}` | list (newest first, without text), read (with the text and the layers it had): every saved version, the newest 100 per cluster; read-only |
| Intent validation | `/clusters/{clusterId}/intent/validation` | POST: the hub's advice on a text, per Talos line, before it is saved or applied; stores nothing |
| Intent format | `/clusters/{clusterId}/intent/format` | POST: a text laid out, in Talos's order, or rewritten for Talos 1.14, with the changes in words; stores nothing |
| Intent paths | `/clusters/{clusterId}/intent/paths` | list: each field path of the intent with the number of machines in each state |
| Intent reports | `/clusters/{clusterId}/intent/reports`, `/machines/{machineId}/intent-report` | list per cluster, read per machine: how each machine stands against the intent |
| History | `/clusters/{clusterId}/history` | list: the cluster's kept intent versions, apply requests and observed changes in one feed, newest first, filtered by kind; read-only, stored nowhere ([docs/hub.md](../docs/hub.md#a-clusters-history)) |
| Apply requests | `/clusters/{clusterId}/apply-requests`, `.../{id}`, `.../{id}/cancel` | create, list, read, cancel: the owner asks the cluster's agent, in the manage mode, to apply a version of the intent ([docs/hub.md](../docs/hub.md#apply-requests)) |
| Upgrade targets | `/clusters/{clusterId}/upgrade-targets` | read: the Talos versions an upgrade request may name for the cluster, newest first, each with the hub's checks (path, Kubernetes, etcd, the agent, what is open) and what only the agent checks; from the image factory's list or an operator's file; with `?kind=kubernetes`, at most two Kubernetes versions (the newest patch of the next minor and of the running one), from the Kubernetes release markers or the file ([docs/hub.md](../docs/hub.md#upgrade-targets)) |
| Apply requests of the fleet | `/apply-requests` | list: the requests of every cluster the caller may read, by the rule of the list of clusters; read-only |
| Notifications | `/notifications`, `/notifications/read-mark` | list: the newest notifications of the clusters the caller may read (an apply request ended, a cluster went disconnected or came back, an agent said goodbye); read and replace the caller's read mark, which only moves forward ([docs/hub.md](../docs/hub.md#notifications)) |
| Users | `/users`, `/users/{id}` | create, list, read, replace, delete |
| Groups | `/groups` | list: the groups of users' last sign-ins; nothing writes them (they belong to the identity provider) |
| Role bindings | `/role-bindings`, `/role-bindings/{id}` | create, list, read, replace, delete: a role on the fleet, on chosen clusters, or on clusters by labels |
| Cluster access | `/clusters/{clusterId}/access` | list: who reaches the cluster now, their role there and every grant it comes from ([docs/hub.md](../docs/hub.md#roles-and-tokens)) |
| Tokens | `/tokens`, `/tokens/{id}` | create (the secret is shown once), list, read, delete (revoke) |
| Login tokens | `/login-tokens` | exchange the one-time code of `minosctl login` for a token of the kind `login` (the secret is shown once; no credential) |
| Audit events | `/audit-events`, `/audit-events/{id}` | list, read; nothing writes them |
| Operations | `/operations`, `/operations/{id}` | list, read |
| Events | `/events` | a stream of server-sent events |
| The caller | `/me` | read: who the caller is, what it may do, when its credential ends |

Deleting a cluster revokes its join tokens and its attach links with it:
none of them can be used afterwards, also not for a new cluster of the same
name, and the stream carries a `deleted` event for each of them before the one of the cluster.
The conformance test and the tests of `internal/api/memory` check it. Role
bindings and tokens whose scope names the deleted cluster keep its id in
`clusterIds`: an identifier is never used again, so the entry grants
nothing, and whether detach should remove it is not decided.

Machines, health and changes are what the agent in a cluster reported.
They have no create, replace or delete. Machines and health are a cache
the hub rebuilds from the cluster. Changes are the
hub's own history, like the audit log: the cluster's current state is
always read back, but a new hub starts the history again from its first
report and cannot get earlier changes back.

The intent of a cluster is the owner's own declaration: Talos patches in
the strategic-merge form, as YAML text, kept by the hub as the owner saved
it. It changes nothing in the cluster: the agent compares every machine's
configuration against it, on a copy with the secrets removed, and reports
for each field path the intent names a state (`matches`, `differs`,
`absent`, `invalid`), never a value and never a path the intent does not
name. The reports are a cache like machines and health. A cluster has at
most one intent, so it is a sub-resource with its own address, like
health, created with POST and replaced with PUT and its etag, as every other
resource. A save is refused with 422 for the cluster's own secrets only:
fields Talos redacts (also left empty), the documents that exist to carry
a secret (`RegistryAuthConfig`, `RegistryTLSConfig`), and a private key
anywhere in the text, comments included (a PEM block of any type but a
certificate, a request, a revocation list, a public key or a signature, its
base64, or a binary scalar); also a JSON 6902 patch, a strategic-merge
directive and a text that is not a Talos configuration in YAML. Only LF and
CRLF line ends are accepted; another line break, a byte-order mark, a
control character or invalid UTF-8 refuses the text. Its problem details
list each refused part by line, path and reason, never by value. Everything
else the owner writes, free-form fields included (files, environments,
manifests, untyped configuration, a CRI fragment), is stored as written,
and the text is given back only to operators and admins of the cluster: a
viewer reads the intent, its layers and its kept versions without their
text and digest, the machines' reports without the intent's digest, and
the history without values; the paths and the
comparison's states stay (see
[ADR-0057](../docs/adr/0057-cluster-intent.md) and
[ADR-0101](../docs/adr/0101-owner-text.md)).

Every save that gives the intent a new version (a create, and a replace
with another text) also keeps that version: its text, digest, who saved it
and when, never changed afterwards. The hub keeps the newest 100 versions
of each cluster, the current one among them; deleting the intent keeps
them, deleting the cluster removes them. They are read-only: the list
gives them newest first without their text, the read of one version gives
its text, and a version trimmed away, or one the cluster never had, is
404. They are read by whoever may read the intent, and like it: a kept
text this hub refuses is served without its text and its digest, with the
refused parts, and a viewer reads them without text and digest. There is no operation that compares two versions; a client
reads both. The versions are the hub's record of what the owner asked for,
not the cluster's configuration: what was applied lives in the cluster
([ADR-0075](../docs/adr/0075-intent-versions.md)).

The history of a cluster lists its kept versions with the paths that
changed against the version before, named in words from the line's schema
and with the new value where the intent sets it, together with its apply
requests and its observed changes, each change marked `throughMinosd` only
when an apply request reached that machine at that time. It gives no old
value and no value of an observed change
([ADR-0081](../docs/adr/0081-cluster-history.md)).

The intent's text reaches every machine. Targeted layers add patches for
fewer: a role (`{"kind": "role", "role": "worker"}`), Kubernetes node
labels, equal on every key given (`{"kind": "labels", "labels": {...}}`),
or one machine of the cluster (`{"kind": "machine", "machineId": "..."}`,
422 when it names no machine of the cluster at save). Each is a resource
with its own id, read, replaced with its etag and deleted like any other, so
a provider can manage each one; its text is held to every rule of the
intent's text, with the same 422. They take effect after the text, by rank,
so a narrower one wins on the same field: roles, then labels, then a
machine; inside one rank by `position`, then id, and the list is in that
order. A layer belongs to the intent: creating one on a cluster without an
intent creates the intent with no text (its read then has no `patches` and
no `digest`), every write of a layer gives the intent its next version and
etag, and deleting the intent deletes its layers. A kept version holds the
layers it had, served on the read of that version. An intent holds at most
100 layers, whose texts hold at most 1 MiB together (409 beyond). Agents do
not read the layers yet: they compare and apply the text only (see Known
limits; [ADR-0076](../docs/adr/0076-targeted-intent-layers.md)).

An ended apply request can be reverted:
`POST /clusters/{clusterId}/intent/reverts` with `{"applyRequestId": "...",
"dryRun": true}` says per path what the new version would do (`remove`,
`restore`, `unnamed`, `unknown`, `documentAdded`) and makes nothing; without
`dryRun`, with a choice (`leave`, `remove` or `value` with YAML) for every
`unknown` path, it makes the next version from the version before the
reverted one, with `removals` for the scalar fields the reverted version added where no
machine had them. Only the latest apply is reverted (an ended request with
a machine confirmed, whose version is the current one). If-Match carries the intent's etag; a stale one
gets 412. Removals are read-only (`removals` on the intent, a layer and a
kept version); no client writes one, and `$patch: delete` stays refused in
every text ([ADR-0082](../docs/adr/0082-revert-of-an-apply.md)).

A text can be validated before it is saved or applied:
`POST /clusters/{clusterId}/intent/validation` with `{"patches": "..."}`,
optionally the `target` it will be saved with as a layer and the
`talosLines` to validate for (`["1.13", "1.14"]`); otherwise the lines are
those of the machines the target reaches (a role's machines, one machine,
or all of them), and a cluster without machines gets 422. It is read like
the intent, by the cluster's viewers, and stores nothing. The answer has
one entry per line, ascending, each with its problems: the document and
field path, the text's line, `severity` (`error` when Talos refuses it on
every configuration of the line the hub tried, `warning` otherwise),
`kind` (`unknownField`, `unknownDocument`, `invalidValue`, `conflict`,
`deprecated`, `moved`), Talos's own `message`, and a `hint` where a field
moved (Talos 1.14 moved node labels, annotations and taints, and some
kubelet settings, to a `KubeNodeConfig` document). A line the hub does not
validate for (it validates for 1.13 and 1.14) is listed with `validated:
false`. The hub applies the text with Talos's patcher to configurations it
generates for the line, both roles (on 1.14 also one upgraded from 1.13),
and runs Talos's strict decoder and validation on the result; it also reads
each document against the line's published schema, where a field the
schema does not describe is an error only when Talos refuses it too. It is
advice: a save does not depend on it, a text with problems can be saved,
and the agent's comparison on the machines is the last word. A text a save
would refuse gets the same 422 and is not validated; a validation that runs
past 10 s gets 503 ([ADR-0077](../docs/adr/0077-intent-validation.md)).

A text can be formatted: `POST /clusters/{clusterId}/intent/format` with
`{"patches": "...", "action": "layout"}` (or `schemaOrder`, or `rewrite`,
optionally with the layer `target`). The answer is the new `patches`, the
`changes` in words, and `refusals` with a `reason` when the hub leaves the
text as it is; nothing is stored, and it is read like the intent. `layout`
sets two-space indentation, one quoting style and `---` between documents,
keeping key order and comments; `schemaOrder` also orders the fields as
Talos's types declare them; `rewrite` moves the six fields Talos 1.14 took
to a `KubeNodeConfig` document, for a cluster whose machines are all on one
line from Talos 1.14.0, and answers the new text's `validation` too. The
hub checks every result against the text (the same data, every comment
still there) and refuses rather than answer a lossy one. A rewrite is
refused while the cluster's agent is not connected, and where its last
settings report does not show that no machine carries the old fields
(Talos 1.14 refuses `KubeNodeConfig` beside them) and that every control
plane holds its role label in a `KubeNodeConfig` (Talos adds the label and
taint itself only to the old form)
([ADR-0087](../docs/adr/0087-intent-format-and-rewrite.md)).

An apply request is the owner's request that the cluster's agent apply a
version of the intent: long-running work, so it is a resource with a state
(`pending`, `sent`, `running`, `done`, `failed`, `canceled`) that a client
polls or follows on the event stream, created with POST and an
`Idempotency-Key`, and canceled with a POST on its `cancel` path rather
than deleted, because the record of what was done stays (a Terraform
provider models destroy as a cancel). A replace of a cluster without
`apply` sets it to `report`. It is made only
when the cluster's setting `apply` is `onRequest` and the cluster's agent
said in its session that the owner switched it to the manage mode;
otherwise, and when the version named is not the current one, the hub
refuses the stored intent or another request is open, the answer is 409
with `conflict` naming the rule. Its machines carry the agent's engine's
states and reasons from closed lists, never a configuration
([ADR-0067](../docs/adr/0067-apply-requests.md)), and each machine's log:
the agent's own steps, with outcomes, times, gates and the intent's paths,
words of open enums (`ApplyStepKind`, `ApplyStepOutcome`, `ApplyGate`),
never a value or a text of Talos; absent from an agent of an earlier
version ([ADR-0080](../docs/adr/0080-apply-log-per-machine.md)).

## Conventions

These hold for every resource; the lint rules below enforce the ones a
document can show.

- **Identifiers** are set by the server, never change, are never given to
  another object after a delete, and are required, read-only strings named
  `id`.
- **Labels** of a cluster are at most 64 pairs. A key is what a label
  selector can name (1 to 253 letters, digits, `.`, `-`, `_`, `/`, starting
  and ending with a letter or a digit), a value up to 63 letters, digits,
  `.`, `-`, `_`. The number and the values are in the schema (400); the rule
  for keys the schema cannot carry, so the server checks it (422).
- **Request bodies** carry only what a client may write: `ClusterCreate`,
  `ClusterReplace` and so on are separate from the read model, because a
  JSON Schema validator treats `readOnly` as a note, not a rule. A field set
  once on create (the subject of a role binding, the identity of a user) is
  not in the replace body.
- **Lists** take `pageSize` (1 to 200, default 50), `cursor` and `sort`, and
  return `{ items, nextCursor }`; `nextCursor` is absent on the last page.
  `sort` names one field, with a leading `-` for descending order; ties are
  broken by `id`. Filters are query parameters named after the field, and
  different ones must all hold. A filter on a value is repeated, and
  repeating it means "any of these values" (`role=worker&role=controlplane`).
  Four kinds take one value, because "any of" means nothing for them: a
  boolean (`ready`, `disabled`), a prefix (`pathPrefix`), a time
  window (`since`, at or after; `until`, before) and `label`, one selector of
  comma-separated requirements (`env=prod,team`) that must all hold. A cursor
  is bound to the sort, the filters and the parent it was made with; used
  with others it gets 400.
- **Search.** The lists a person reads row by row (clusters, the machines
  of the fleet and of a cluster, changes, users, groups, role bindings and
  the audit log) take `q`, at most 200 characters: words separated by
  spaces, each of which must be found as a part of what the row shows,
  ignoring case (Unicode's simple case folding, so `KÖLN` finds `Köln`; a
  folding that changes the length, `ß` and `ss`, is not made). A word is
  found inside one field, never across two. `q` combines with the other
  filters by AND, and a cursor is bound to it like any filter. Which
  fields each list searches is in that operation's description of `q`; a
  name shown beside an id (a cluster's, a user's) is searched too. The hub
  matches on the rows it has read, before it sorts and pages.
- **Versions.** A resource that can be replaced (clusters, users, role
  bindings) has an `etag` field and an `ETag` header, which is the field in
  double quotes. A replace must send it in `If-Match`, compared strongly: a
  weak tag never matches. A stale tag gets 412, unless the object already is
  what the request asks for: then it gets 200, so the same request sent twice
  gives the same result. The tag versions only the fields clients write; a
  new observation of a cluster does not change it. Tags come from a counter
  and are never reused, so a change and its reversal give a new tag. A
  delete takes no `If-Match`: it is not conditional, so a delete sent while
  another client replaces the object removes it all the same.
- **Idempotency-Key** on every create (also the refresh that starts an
  operation): the same key and body within 24 hours return the first
  response and create nothing; the same key with another body gets 422. Keys
  are kept per operation and, for a sub-resource, per parent. A replay is the
  first response as it was, also when the object has changed or been deleted
  since: a client that needs the object reads it, and 404 says it is gone. A
  key belongs to the caller that sent it, and whether a caller may make the
  request is decided before its key is looked up. A create that
  issues a secret (join tokens, attach links, tokens) answers a replay with 409 naming the
  object created first, because its secret is not shown twice: the client
  revokes it and creates another. A cluster's name is unique, so a client
  that lost a create response finds the cluster by name and adopts it.
- **Long-running work** is a resource: `POST /clusters/{clusterId}/refresh`
  returns 202 with `Location` of an `Operation`, whose `state` is `pending`,
  `running`, `succeeded` or `failed`, with an `error` when it failed.
- **Errors** are `application/problem+json` (RFC 9457) and nothing else.
  Every operation declares 400, 401, 403 and 500; a 500 never describes the
  server. A request that matches no operation also gets problem details,
  which the document cannot declare because there is no operation to hold
  them: 404 for a path it does not have, 405 with `Allow` for a method a path
  does not have. A request body larger than 1 MiB gets 413, also as problem
  details and also not in the document, with or without a credential: the
  request validator reads the body before it asks for the credential, so the
  limit is what bounds a body sent by anyone. A 400 says where the request does
  not match the contract (the parameter, or the place in the body, and the
  schema keyword) and never repeats a value of the request, nor the name of
  a member the contract does not have. A 401 has one fixed detail: why a
  credential was refused stays on the server.
- **Observed values.** The agent sends in clear only the values whose field
  path is on a reviewed allow-list; every other value leaves the cluster as a
  keyed HMAC-SHA256 digest. In the contract such a value is an
  `ObservedValue`: either `{"kind": "clear", "text": ...}` or
  `{"kind": "digest", "digest": {"algorithm": "hmac-sha256", "hex": ...}}`.
  A digest is never a plain string, so no client can mistake it for the
  value. Digests compare only within one cluster: each has its own key.
- **Secrets.** No read returns a secret. A join token's and a token's secret
  value appear once, in the body of the response that creates them; the hub
  keeps only a hash. These responses, and the exchange of `minosctl login`, which
  returns a token's value the same way, are the only exceptions to the
  lint rule below, each named in `lint/minosd-rules.js` with its reason,
  and all carry `Cache-Control: no-store`. No header
  and no event carries such a value: the response headers are a short
  reviewed list, and an event names an object and never holds a field of it.
- **Credentials.** Every operation accepts a hub-issued bearer token
  (`Authorization: Bearer ...`) or the browser's session cookie
  (`__Host-minosd-session`). One operation is open: `exchangeLoginCode`,
  whose caller has no credential yet and presents a one-time code and its
  PKCE verifier instead; a code that does not work gets 400 with one fixed
  detail. Every other operation answers 401 without a credential, before
  the request is looked at any further. A request
  presents one of the two; both together are refused. Sign-in itself is not
  in this contract (a browser is sent to its paths under `/auth`, see
  [docs/hub.md](../docs/hub.md)), and neither are the health and readiness
  endpoints of the hub, which are not part of the public API. What each
  operation needs of the caller is in
  [ADR-0022](../docs/adr/0022-permissions.md).
- **The audit log** records calls that are not reads, and only those of a
  caller whose credential was accepted. A request without one (401), one
  that matches no operation (404, 405) and a body over the limit (413) leave
  no entry and send no event, so nobody without a credential can write to
  the log, fill the events the hub keeps for a resuming client, or make
  every open stream carry its traffic. Every string of an entry is bounded
  in the contract; the `User-Agent` is cut to 256 bytes. The object is named
  by its id only when the call made or found it (a success, 409 or 412): the
  id in the path of a call that found nothing is what the caller typed,
  possibly a secret value in the place of an id, and neither the log nor the
  404 repeats it.
- **Live updates**: `GET /events` is a `text/event-stream`. An event named
  `resource` carries a `ResourceEvent` (kind, id, action, cluster) and no
  field of the object; the client reads the object again if it shows it. An
  event named `reset` carries a `ResetEvent` and means "events were missed,
  read again". `Last-Event-ID` resumes a dropped stream; a comment line is
  sent every 15 seconds while nothing happens. Event ids are opaque and
  belong to one run of the hub: after a restart, an id from before it gets a
  reset, never a resume that would skip events.

## Checks

| Target | Fails when |
|---|---|
| `make api-check` | `openapi.yaml` or the generated Go code differs from what the sources generate |
| `make api-lint` | the document is invalid; an operation has no `operationId`; an operation does not demand a credential: the document has no security requirement, or an operation replaces it with an empty one (`security: []`), with an entry that names no scheme (`{}`) or with a scheme that is not defined, unless it is named in `lint/minosd-rules.js` with the reason (`exchangeLoginCode`, which must then say `security: []` or `[{}]` and nothing else), and a name there that matches no such operation fails too; a security scheme is not one of the two reviewed ones exactly as listed there (the bearer header and the `__Host-` session cookie), so a credential cannot move into the URL; a response of any status contains a property named like a secret or like cluster credentials (`secret`, `password`, `passphrase`, `token`, `credential`, `kubeconfig`, `talosconfig`, `privateKey`, `cert`, `caCrt`, `caKey`, `bundle`, `hash`, `jwt`, `session`, `cookie`, `pem`, `psk`, `bearer`, `signature`, a name ending in `key`), except the four shown-once responses (the secrets of `createJoinToken`, `createToken` and `exchangeLoginCode`, and the address of `createAttachLink`), and an exception that matches nothing fails too (a response given by reference is read like one written in place); a shown-once response does not declare `Cache-Control` with the one value `no-store`; a response of any status can carry a value its schema does not name: an object that is not sealed, a map other than the listed `labels`, an array without `items`, a schema without a type, `not` in any form but `not: {}`, or a schema keyword the rule does not read (`patternProperties`, `if`, `prefixItems` and any other outside its list); a response of any status has a header that is not on the reviewed list in `lint/minosd-rules.js` (`ETag`, `Location`, `Cache-Control`) or is not a plain string, and a listed header that no response has, or one that carries a credential by definition (`Set-Cookie`, `Authorization` and the like), fails too; an event schema (`ResourceEvent`, `ResetEvent`) has a property named like a secret at any depth or any of the shapes just listed, and it may hold no map at all; a schema is referenced by no operation and by no event schema, so that no check reads it; a resource has no required, read-only string `id`; a list (every GET on a path that does not end in a parameter, except the ones named in `lint/minosd-rules.js` with the reason, and a name there that matches nothing fails too) does not take `pageSize`, `cursor` and `sort`, returns anything but `items` and `nextCursor`, or has a filter that is not repeated and is not a boolean, a prefix, a time window or `label`; a replace does not require `If-Match`, or its PUT or GET answers without `ETag`; a create (201 or 202) takes no optional `Idempotency-Key`; a response that is not a 2xx (an error, `default`, a redirect) is not problem details: the `Problem` schema, or a schema named in `lint/minosd-rules.js` with its reason that has every property of `Problem` with the same schema (`IntentProblem`, which adds the refused parts of an intent), and a name there that no response uses fails too. It also refuses to run (`lint/check-config.js`) when `redocly.yaml` does not switch Redocly's usage telemetry off, does not set every rule of the contract to `error`, or has a setting or an ignore file that would switch a finding off |
| `make api-breaking` | oasdiff rates a change against the last release as an error or a warning (a renamed query parameter is a warning). A change accepted on review is listed in `baseline/accepted-breaks.md`. A value added to an enum in a response is not a break (see "Enum values"). The comparison is with `api/openapi.yaml` at the last release tag reachable from the commit (before the first release a committed baseline file stood in for it; it is gone); it fails in a shallow clone, when release tags exist but none is reachable, and when a release tag exists and a file `baseline/openapi.yaml` is there again |
| `make race` | among others, the conformance test in `internal/api/conformance` (below), under the race detector; `make test-norace` runs its bounds of time and memory without it |

`make check` runs all four, and the lint of the CI workflows.

The conformance test drives two implementations through the generated
client over a real HTTP server and validates every response against
`openapi.yaml`: the in-memory one (`internal/api/memory`), which checks no
credential, and the hub as the binary assembles it
(`internal/hub`: the store, the authenticator, the permission table), as
its bootstrap admin in a browser session. For every
resource it checks that created then read gives back what was sent, that the
same update sent twice changes nothing the second time, and that deleted then
read is gone; for the observed resources, that what the agent reported reads
back as reported. It fails when an operation of the contract was never
called, and when a response has a header that the contract does not declare
for it (other than `Content-Type`, `Content-Length` and `Date`, and
`X-Content-Type-Options`, which the hub sets to `nosniff` on every response
and which may have no other value). Last, it
opens the event stream, issues a join token, a token and a one-time attach
link, calls every read
operation of the contract while they are valid, and reads the stream up to
an event made after all of that. It fails if the value of an issued secret
is anywhere but once in the body of the response that issued it: in another
response, in an event, or in a header of any response, the issuing one
included. It also fails if the stream did not carry the events about the three
issued objects, because then the events were not searched.

`TestListConventions`, in the same package, checks the list convention on
every list of the contract, on a server of its own with contents chosen for
it: each sort value orders by its field both ways with ties broken by id,
leaving `sort` out gives the documented default, pages of two give the
same items as one page, a cursor is refused with another sort, filter or
parent, and each filter keeps exactly the items that match it and nothing
when no item can match. Two filters name who did something: `createdBy` of
tokens and `actorId` of the audit log. The in-memory implementation records
nobody, so for it only the empty case is checked.

`TestNoCredentialNoAccess`, in the same package, reaches each
implementation as a caller whose credential is not accepted (the in-memory
one behind an authenticator that refuses everything, the hub through its
real authenticator) and calls every operation of the contract that takes a
credential, which is every one but `exchangeLoginCode` (the exchange of a
`minosctl login` code, which takes none), each on an object that exists and with a
request the contract accepts, with no credential and with one that is
refused. Every call must answer 401 with problem details, also when the rest
of the request is invalid, with one fixed detail that repeats neither the
authenticator's reason nor the credential presented. It then sends some
1,100 more requests without a credential: to the contract, to paths outside
it, with a 100,000-byte `User-Agent` and with bodies over the limit.
Afterwards every read must return what it returned before, the audit log
must be exactly what it was, and a stream that was open all the while must
have received no event.

The test is a black box: it proves that the requests it sends are refused,
not that no request exists that is let through. A bypass that depends on
something the test does not send (a header, a source address) is invisible
to it, and is a matter for review of the HTTP layer. The operations are taken from the contract, so
a new one is covered without being named; one that takes a body needs a
valid body in the test's table, and the test fails until it has one.

## Enum values

Enum values in responses are open, and the contract says so in its
description: a later version may add a value to any enum a response carries
(a new attachment state, a new operation kind) without a new API version.
A client must handle a value it does not know: show it as it is, or fall
back to a neutral default. The generated Go client does (an enum is a
`string` type and decoding takes any value), and so does the console.
`baseline/severity-levels.txt` tells oasdiff to rate an added value in a
response as information. Removing or renaming a value is still a break,
and so is any change of an enum in a request.

The schemas keep plain `enum`, so the generated code keeps its named
constants. `x-extensible-enum` would make oasdiff treat a set as open by
itself, but neither generator reads it, and the guidelines that introduced
it have since replaced it.

What `make api-breaking` does not catch: changes that oasdiff rates only as
information. One of them does break clients: removing an optional property
from a response (removing `nextCursor` would stop every pager after one
page). Such a change needs a reviewer's eye.

## Known limits

- `workersAtOnce` of an apply request is a text, as Kubernetes writes
  `maxUnavailable`: `"5"` or `"10%"`, from 1 to 50, checked by the
  contract's pattern and again by the hub (422). A request with more than "1" reaches
  only an agent that says it takes batches (`agentCannotBatch`
  otherwise); the console's time estimate is the console's, the agent
  decides per machine whether its change waits for its Node or the
  settling time.
- Targeted layers reach only an agent that says it takes them: an agent
  of an earlier version is given no intent that has layers, and an apply
  request on one is refused (`agentCannotLayer`). A layer for a machine
  the hub cannot name now refuses an apply request on the intent
  (`machineLayerUnresolved`); the layer's read does not say so yet. A write of a layer gives
  the intent its next version, so earlier reports read as outdated until
  the agent compares again. A report's `intentDigest` names the text and
  its layers together, so with layers it is not the intent's `digest`.
- The validation of a text judges configurations the hub generates for a
  line, with the Talos machinery of its newest line, not the cluster's own
  configurations: what comes from a machine's own settings is not seen, and
  a field that only a newer line knows is a warning on an older line, not
  an error. A labels target is validated on both roles.
- A rewrite for Talos 1.14 removes nothing from the machines: where a
  machine's own configuration has `machine.nodeLabels` or another field
  `KubeNodeConfig` replaces (control planes first configured on 1.13 do),
  it is refused, and the old fields stay valid on 1.14 with a warning. The
  agent's settings report, which decides it, does not show a false boolean,
  an empty map or struct, or `cluster.allowSchedulingOnControlPlanes`, and
  counts the machines it read rather than naming them; the role label is
  judged by machine id, from what the hub keeps of the same report.
- What the owner writes in free-form fields of an intent (files,
  environments, manifests, arguments) is stored by the hub as written, in
  its database and its kept versions; only operators and admins of the
  cluster read it back. A machine is compared once its agent
  is of a version that compares; until then its report is "not compared".

- OpenAPI 3.1 cannot type the events of a `text/event-stream` body (that
  needs `itemSchema` of 3.2). The stream is a string in the document; its
  event schemas, `ResourceEvent` and `ResetEvent`, are components that no
  operation references, kept by emitting unreferenced types
  (`tspconfig.yaml`) and by not pruning them (`codegen/*.yaml`). The
  conformance test validates each event against them, and the lint rule
  reads them from its own list, because no operation leads to them.
- The two checks on secrets go by the name of a field and by the values of
  the four shown-once responses. A value issued by a later operation under a
  name that does not look like a secret (`value`, `payload`) is seen by
  neither, until the operation is added to both shown-once lists. A field
  that returns something secret under an innocent name is caught only by
  review.
- A document can show the name and the shape of a header or of an event, not
  its value: `Location` is a string, and nothing in the document stops a
  server from putting a secret in it. That is what the conformance test
  searches for, in the in-memory implementation; a later implementation must
  pass the same test.
- A custom method in the form `/clusters/{id}:refresh` cannot be served by
  the standard library router (a path parameter must be a whole segment), so
  actions are sub-paths: `/clusters/{clusterId}/refresh`.
- `description` of a cluster is `string | null`; the generated Go type is a
  pointer, so "absent" and "null" cannot be told apart. Both mean none.
- The generator embeds the document in the server with each `operationId`
  renamed to its Go name (`createCluster` becomes `CreateCluster`); the HTTP
  layer turns it back for the audit log.
- Every object schema is sealed (`unevaluatedProperties: false` in effect),
  requests and responses alike. Adding an optional property to a response is
  not breaking for oasdiff, yet a client that validates responses strictly
  against an older contract would reject the new ones. Clients must not
  validate responses strictly against an older contract; the conformance
  test does so only against the current one.
- A read that is refused, or that an accepted caller makes, leaves no audit
  entry: the log records calls that are not reads. The hub also leaves out
  the refused calls of a caller who is granted nothing (see
  [docs/hub.md](../docs/hub.md)).
- A call whose audit entry cannot be written is answered 500, whatever the
  operation would have answered.
- What the hub decides and the document cannot show, each tested in
  `internal/api/conformance/access_test.go`: an Idempotency-Key record
  belongs to the caller that sent it; an event stream checks its credential
  again every 15 seconds and ends when it no longer works, and sends a
  caller only the events of what it may read; a cross-site request that
  would change something is refused with 403 by the browser's own report of
  its origin (`Sec-Fetch-Site`, or `Origin`), which also covers
  `POST /clusters/{clusterId}/refresh`, a request without a body that a
  browser sends without a preflight.
- The hub stores an observed value in clear exactly as the agent sent it.
  What may leave a cluster in clear is decided by the allow-list on the
  agent's side; the hub's check of a report is a net under it: it refuses
  the whole report when a clear value or a text has the form of key
  material, and does not otherwise judge a clear value.
- The in-memory implementation checks no credential, keeps everything in
  maps and loses it on exit. It is kept as a second implementation for the
  conformance test; the binary serves the one in `internal/hub/apiserver`.
- Refused requests are counted by the hub
  (`minosd_auth_refused_total`, `minosd_auth_denied_total`) and not
  limited.
