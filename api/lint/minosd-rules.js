// Lint rules of the minosd API contract, loaded by Redocly CLI (redocly.yaml).

// A property whose name looks like a secret or like cluster credentials
// (kubeconfig, talosconfig, certificates, CA material, the hash the hub keeps
// of a value it issued, a session). Reading a resource must never return a
// secret, so no response and no event may contain such a field. The
// conformance test (internal/api/conformance) reads this line and fails when
// its own pattern differs. It matches more than secrets on purpose ("cert"
// also matches a public certificate, "hash" any hash): such a field gets a
// name that does not look like a secret.
const SECRET_NAME = /secret|password|passphrase|token|credential|kubeconfig|talosconfig|privatekey|cert|ca(crt|key)|bundle|hash|jwt|session|cookie|pem|psk|bearer|signature|key$/i;


// The only responses allowed to carry a secret: a value the hub issues and
// shows exactly once, in the response that creates it, and keeps only as a
// hash. Each entry allows one property, directly on the named schema of the
// response of one operation and status, and nothing else: the same property
// in another response, or nested deeper, is still an error. An entry that
// matches nothing is an error too, so the list cannot go stale. The same list
// is in internal/api/conformance/conformance_test.go, which also proves that
// no other response returns the issued value.
const SHOWN_ONCE = [
  // The join token an agent presents once to join the hub for a cluster.
  { operationId: 'createJoinToken', status: '201', schema: '#/components/schemas/JoinTokenIssued', property: 'secret' },
  // The bearer value of a hub-issued token for minosctl, Terraform or CI.
  { operationId: 'createToken', status: '201', schema: '#/components/schemas/TokenIssued', property: 'secret' },
  // The bearer value of the token that ends `minosctl login`, given once to
  // the minosctl that holds the code and its PKCE verifier.
  { operationId: 'exchangeLoginCode', status: '200', schema: '#/components/schemas/TokenIssued', property: 'secret' },
  // The address of a one-time attach link, whose last part is the value the
  // fetch presents; the hub keeps its hash.
  { operationId: 'createAttachLink', status: '201', schema: '#/components/schemas/AttachLinkIssued', property: 'secretUrl' },
  // The same attach link on the agents' address, for a machine that reaches
  // only that address: the same value, in the same one response.
  { operationId: 'createAttachLink', status: '201', schema: '#/components/schemas/AgentsAttach', property: 'secretUrl', depth: 2 },
];

// The response headers of the contract. A header is outside the body, where
// the checks on property names do not look, so each one is reviewed and
// listed here with what it carries; a response header that is not listed is
// an error, and so is an entry that no response uses. A listed header is a
// plain string. The same list is in
// internal/api/conformance/harness_test.go, which also proves that no header
// of any response carries an issued value.
const RESPONSE_HEADERS = [
  // The version of the object: the etag field, a counter value, in quotes.
  'ETag',
  // The address of the object a create made, or of the operation it started:
  // the path of the API and identifiers set by the server.
  'Location',
  // "no-store" on the event stream and on the responses that show a secret
  // once: one fixed value.
  'Cache-Control',
];

// Headers that carry a credential by their definition. None of them can be
// listed in RESPONSE_HEADERS, and neither can a name that looks like a secret.
const CREDENTIAL_HEADER = /^(set-cookie2?|cookie|authorization|proxy-authorization|authentication-info|proxy-authentication-info)$/i;

// The schemas of the events of the stream (GET /events). OpenAPI 3.1 cannot
// type the events of a text/event-stream body, so no operation references
// them and the checks on responses never reach them. Each one listed here is
// checked like a response: no property named like a secret at any depth, and
// every object in it is sealed, so that an event cannot carry a member the
// schema does not name. A schema that no operation references must be
// reachable from this list, and an entry that names no schema is an error.
const EVENT_SCHEMAS = [
  // The data of "event: resource": which object changed, never a field of it.
  'ResourceEvent',
  // The data of "event: reset": why the stream cannot resume.
  'ResetEvent',
];

// The properties that are maps: objects whose member names are data of the
// owner, not names the contract chose, so the checks on names cannot read
// them. Each is listed with what it holds; its values are plain strings. Any
// other object that accepts members it does not name is an error, and so is
// an entry that no response has. No event schema may contain a map.
const OWNER_MAPS = [
  // The labels the owner gave a cluster: their keys and values are the
  // owner's text. The contract bounds both; they are not fields of the API.
  'labels',
  // The labels a grant of scope labels needs on a cluster: label keys and
  // values as the owner wrote them, bounded like labels.
  'clusterLabels',
];

// The schema keywords the checks below understand. A schema of a response or
// of an event that uses any other keyword is an error: a keyword the checks
// do not read (patternProperties, if/then/else, dependentSchemas, contains,
// prefixItems, $defs and whatever comes later) could admit a value that no
// check has looked at.
const WALKED_KEYWORDS = ['$ref', 'properties', 'items', 'additionalProperties', 'unevaluatedProperties', 'allOf', 'anyOf', 'oneOf', 'not'];
const PLAIN_KEYWORDS = [
  'type', 'required', 'enum', 'const', 'format', 'pattern', 'minLength', 'maxLength', 'minimum', 'maximum',
  'exclusiveMinimum', 'exclusiveMaximum', 'multipleOf', 'minItems', 'maxItems', 'uniqueItems', 'minProperties',
  'maxProperties', 'description', 'title', 'default', 'readOnly', 'deprecated', 'discriminator', 'examples',
  // The names of an enum's Go constants: a note for the generator, which
  // widens nothing a response may carry.
  'x-enum-varnames',
];
const SCHEMA_KEYWORDS = new Set([...WALKED_KEYWORDS, ...PLAIN_KEYWORDS]);

// Whether a schema accepts nothing: "false", or the form the TypeSpec emitter
// writes, "not: {}".
function acceptsNothing(v) {
  return (
    v === false ||
    Boolean(v && typeof v === 'object' && Object.keys(v).length === 1 && v.not && typeof v.not === 'object' && !Array.isArray(v.not) && Object.keys(v.not).length === 0)
  );
}

// Read a schema of a response or of an event, and every schema it reaches,
// so that nothing in it can carry a value the contract does not describe.
// Follows $ref through ctx.resolve, each one once.
//
// opts.name(name, path, owner, depth) is called for each property name:
// owner is the $ref of the schema that holds the property, depth the number
// of properties above it plus one. opts.problem(text) is called for each
// shape that accepts more than the schema names:
// - a keyword that is not in SCHEMA_KEYWORDS;
// - a schema without a type, an enum, a const or a composition: it accepts
//   anything ("true" and "{}" among them);
// - "not" in any form but "not: {}";
// - an object that accepts members it does not name: one that is not sealed
//   by unevaluatedProperties or additionalProperties, or one whose
//   additionalProperties or unevaluatedProperties admit a value, unless the
//   property is in opts.maps (then opts.map(name) is called);
// - an array without "items".
function inspectSchema(schema, ctx, path, seen, opts, at = {}) {
  const owner = at.owner || '';
  const depth = at.depth || 1;
  const sealedAbove = Boolean(at.sealedAbove);
  if (acceptsNothing(schema)) return; // describes no value
  if (!schema || typeof schema !== 'object' || Array.isArray(schema)) {
    opts.problem(`a schema that accepts anything (${JSON.stringify(schema)}) at ${path}`);
    return;
  }
  if (schema.$ref) {
    const key = `${schema.$ref}|${sealedAbove}|${at.property || ''}`;
    if (seen.has(key)) return;
    seen.add(key);
    const { node } = ctx.resolve(schema);
    if (node === undefined) {
      opts.problem(`a reference that cannot be read (${schema.$ref}) at ${path}`);
      return;
    }
    inspectSchema(node, ctx, `${path} -> ${schema.$ref}`, seen, opts, { ...at, owner: schema.$ref });
    return;
  }

  for (const keyword of Object.keys(schema)) {
    if (!SCHEMA_KEYWORDS.has(keyword)) {
      opts.problem(`the keyword "${keyword}", which the checks do not read, at ${path}`);
    }
  }
  if (schema.not !== undefined) {
    opts.problem(`"not" in a form other than "not: {}", which accepts whatever it does not exclude, at ${path}`);
  }

  const types = [].concat(schema.type === undefined ? [] : schema.type);
  const parts = ['allOf', 'anyOf', 'oneOf'].filter((k) => schema[k] !== undefined);
  const composed = parts.some((k) => Array.isArray(schema[k]) && schema[k].length > 0);
  if (types.length === 0 && schema.enum === undefined && schema.const === undefined && !composed) {
    opts.problem(`a schema without a type, which accepts anything, at ${path}`);
  }

  const additional = schema.additionalProperties;
  const unevaluated = schema.unevaluatedProperties;
  const admits = (v) => v !== undefined && !acceptsNothing(v);
  const sealed = sealedAbove || acceptsNothing(additional) || acceptsNothing(unevaluated);
  const isObject = types.includes('object') || schema.properties !== undefined || additional !== undefined || unevaluated !== undefined;
  if (isObject) {
    if (admits(additional) || admits(unevaluated)) {
      if (at.property && opts.maps.includes(at.property) && schema.properties === undefined) {
        opts.map(at.property);
        for (const v of [additional, unevaluated]) {
          if (!admits(v)) continue;
          const value = v && v.$ref ? ctx.resolve(v).node : v;
          const plain = value && typeof value === 'object' && value.type === 'string' && Object.keys(value).every((k) => PLAIN_KEYWORDS.includes(k));
          if (!plain) opts.problem(`a map whose values are not plain strings at ${path}`);
        }
      } else {
        opts.problem(`an object that accepts members it does not name (additionalProperties or unevaluatedProperties admit a value) at ${path}`);
      }
    } else if (!sealed && !(composed && schema.properties === undefined)) {
      opts.problem(`an object that accepts members it does not name (not sealed) at ${path}`);
    }
  }
  for (const [name, sub] of Object.entries(schema.properties || {})) {
    opts.name(name, `${path}.${name}`, owner, depth);
    inspectSchema(sub, ctx, `${path}.${name}`, seen, opts, { depth: depth + 1, property: name });
  }

  if (types.includes('array') && schema.items === undefined) {
    opts.problem(`an array without "items", which holds anything, at ${path}`);
  }
  if (schema.items !== undefined) {
    inspectSchema(schema.items, ctx, `${path}[items]`, seen, opts, { depth: depth + 1 });
  }

  for (const k of parts) {
    if (!Array.isArray(schema[k])) {
      opts.problem(`"${k}" that is not a list at ${path}`);
      continue;
    }
    schema[k].forEach((sub, i) => inspectSchema(sub, ctx, `${path}[${k}/${i}]`, seen, opts, { owner, depth, sealedAbove: sealed, property: at.property }));
  }
}

// The responses of an operation as [code, response] pairs, with a response
// given by reference ($ref to components.responses) resolved: a check that
// read operation.responses directly would see no content and no headers in
// such a response, and pass it.
function responsesOf(operation, ctx) {
  return Object.entries(operation.responses || {}).map(([code, response]) => [
    code,
    response && response.$ref ? ctx.resolve(response).node : response,
  ]);
}

// The schemas of the responses of an operation, of every status and every
// media type.
function responseSchemas(operation, ctx) {
  const out = [];
  for (const [code, response] of responsesOf(operation, ctx)) {
    for (const [type, media] of Object.entries((response && response.content) || {})) {
      if (media && media.schema) out.push({ code, type, schema: media.schema });
    }
  }
  return out;
}

// The schemas of the 2xx responses of an operation, of every media type.
function successSchemas(operation, ctx) {
  return responseSchemas(operation, ctx).filter(({ code }) => /^2/.test(code));
}


// A stand-in for ctx.resolve that reads a reference from the document itself.
// ctx.resolve knows only the references that are written somewhere in the
// document, and answers with nothing for any other: "#/components/schemas/X"
// for a schema X that nothing references, which is what an event schema is.
// This one resolves any reference inside the document, and reports one it
// cannot resolve instead of treating it as an empty schema.
function documentResolver(root, report) {
  return {
    resolve(ref) {
      const pointer = ref && ref.$ref;
      let node = typeof pointer === 'string' && pointer.startsWith('#/') ? root : undefined;
      if (node) {
        for (const part of pointer.slice(2).split('/')) {
          const key = part.replace(/~1/g, '/').replace(/~0/g, '~');
          node = node && typeof node === 'object' ? node[key] : undefined;
        }
      }
      if (node === undefined) report(`The reference ${JSON.stringify(pointer)} cannot be read from the document, so what it names cannot be checked.`);
      return { node };
    },
  };
}

// Add to refs every $ref found anywhere under node, following each one.
function collectRefs(node, ctx, refs) {
  if (!node || typeof node !== 'object') return;
  if (Array.isArray(node)) {
    for (const item of node) collectRefs(item, ctx, refs);
    return;
  }
  if (typeof node.$ref === 'string') {
    if (refs.has(node.$ref)) return;
    refs.add(node.$ref);
    collectRefs(ctx.resolve(node).node, ctx, refs);
    return;
  }
  for (const value of Object.values(node)) collectRefs(value, ctx, refs);
}

// The method and the path of the operation being visited, from
// ctx.location.pointer ("#/paths/<escaped path>/<method>").
function methodAndPath(ctx) {
  const parts = ctx.location.pointer.split('/');
  return {
    method: parts[parts.length - 1],
    path: parts[parts.length - 2].replace(/~1/g, '/').replace(/~0/g, '~'),
  };
}

// The parameters of an operation, with each $ref resolved.
function parameters(operation, ctx) {
  return (operation.parameters || []).map((p) => (p && p.$ref ? ctx.resolve(p).node : p)).filter(Boolean);
}

function findParameter(operation, ctx, where, name) {
  return parameters(operation, ctx).find((p) => p.in === where && p.name.toLowerCase() === name.toLowerCase());
}


// No response and no event carries a secret, as far as a document can show:
// - no response body, of any status, has a property named like a secret,
//   except the shown-once values;
// - no response body accepts a value its schema does not name (see
//   inspectSchema), so that a member named like a secret cannot arrive
//   through an open object, a pattern or a keyword the check does not read;
// - every header of every response is one of RESPONSE_HEADERS and a plain
//   string;
// - the same two checks hold for each event schema, which may not contain a
//   map either.
function NoSecretInRead() {
  const used = new Set();
  const usedHeaders = new Set();
  const usedMaps = new Set();
  const shapes = new Set();
  const listed = new Map(RESPONSE_HEADERS.map((name) => [name.toLowerCase(), name]));
  return {
    Operation: {
      enter(operation, ctx) {
        for (const [code, response] of responsesOf(operation, ctx)) {
          for (const [name, given] of Object.entries((response && response.headers) || {})) {
            const header = given && given.$ref ? ctx.resolve(given).node : given;
            const problems = [];
            if (!listed.has(name.toLowerCase())) {
              problems.push('it is not in RESPONSE_HEADERS in api/lint/minosd-rules.js, where each response header is listed with what it carries');
            } else {
              usedHeaders.add(name.toLowerCase());
            }
            const schema = header && header.schema ? ctx.resolve(header.schema).node : undefined;
            if (!header || header.content || !schema || schema.type !== 'string') {
              problems.push('it is not a plain string (a schema of type string, no content)');
            }
            if (problems.length > 0) {
              ctx.report({
                message: `Response ${code} has the header "${name}": ${problems.join('; ')}. A header must never carry a secret.`,
                location: ctx.location.child(['responses', code]),
              });
            }
          }
        }
        for (const { code, type, schema } of responseSchemas(operation, ctx)) {
          inspectSchema(schema, ctx, 'response', new Set(), {
            maps: OWNER_MAPS,
            map: (name) => usedMaps.add(name),
            name: (name, path, owner, depth) => {
              if (!SECRET_NAME.test(name)) return;
              const allowed = SHOWN_ONCE.findIndex(
                (e) =>
                  e.operationId === operation.operationId &&
                  e.status === code &&
                  e.schema === owner &&
                  e.property === name &&
                  depth === (e.depth || 1),
              );
              if (allowed >= 0) {
                used.add(allowed);
                // The one response that carries the value forbids every
                // cache to keep it.
                const response = responsesOf(operation, ctx).find(([c]) => c === code)[1];
                const given = Object.entries((response && response.headers) || {}).find(([h]) => h.toLowerCase() === 'cache-control');
                const header = given && given[1] && given[1].$ref ? ctx.resolve(given[1]).node : given && given[1];
                const value = header && header.schema ? ctx.resolve(header.schema).node : undefined;
                const fixed = value && (value.const === 'no-store' || (Array.isArray(value.enum) && value.enum.length === 1 && value.enum[0] === 'no-store'));
                if (!fixed) {
                  ctx.report({
                    message: `Response ${code} of ${operation.operationId} shows a secret once but does not declare the header Cache-Control with the one value "no-store". A cache must not keep the value.`,
                    location: ctx.location.child(['responses', code]),
                  });
                }
                return;
              }
              ctx.report({
                message: `Response ${code} (${type}) has a property named like a secret: "${name}" at ${path}. A read must never return a secret.`,
                location: ctx.location.child(['responses', code]),
              });
            },
            // A shared schema is reported once, at the first response that has it.
            problem: (text) => {
              if (shapes.has(text)) return;
              shapes.add(text);
              ctx.report({
                message: `Response ${code} (${type}) has ${text}. A response carries only what its schema names, so that the check on names has read all of it.`,
                location: ctx.location.child(['responses', code]),
              });
            },
          });
        }
      },
    },
    Root: {
      leave(root, ctx) {
        const report = (message) => ctx.report({ message, location: ctx.location });
        SHOWN_ONCE.forEach((e, i) => {
          if (!used.has(i)) {
            report(`The shown-once exception for ${e.operationId} ${e.status} ${e.schema}.${e.property} matches no response; remove it from api/lint/minosd-rules.js.`);
          }
        });

        for (const name of RESPONSE_HEADERS) {
          if (SECRET_NAME.test(name) || CREDENTIAL_HEADER.test(name)) {
            report(`RESPONSE_HEADERS lists "${name}", a header that carries a credential or is named like a secret; a response must not have it.`);
          } else if (!usedHeaders.has(name.toLowerCase())) {
            report(`RESPONSE_HEADERS lists "${name}", which no response has; remove it from api/lint/minosd-rules.js.`);
          }
        }

        for (const name of OWNER_MAPS) {
          if (SECRET_NAME.test(name)) {
            report(`OWNER_MAPS lists "${name}", which is named like a secret.`);
          } else if (!usedMaps.has(name)) {
            report(`OWNER_MAPS lists "${name}", which is a map in no response; remove it from api/lint/minosd-rules.js.`);
          }
        }

        const schemas = (root && root.components && root.components.schemas) || {};
        const doc = documentResolver(root || {}, report);
        const fromEvents = new Set();
        for (const name of EVENT_SCHEMAS) {
          if (!Object.prototype.hasOwnProperty.call(schemas, name)) {
            report(`EVENT_SCHEMAS names ${name}, which is no schema of the document; remove it from api/lint/minosd-rules.js.`);
            continue;
          }
          const ref = { $ref: `#/components/schemas/${name}` };
          collectRefs(ref, doc, fromEvents);
          inspectSchema(ref, doc, 'event', new Set(), {
            maps: [],
            map: () => {},
            name: (property, path) => {
              if (SECRET_NAME.test(property)) {
                report(`The event schema ${name} has a property named like a secret: "${property}" at ${path}. An event must never carry a secret.`);
              }
            },
            problem: (text) => report(`The event schema ${name} has ${text}. An event carries only what its schema names.`),
          });
        }
        const fromOperations = new Set();
        collectRefs(root && root.paths, doc, fromOperations);
        collectRefs(root && root.webhooks, doc, fromOperations);
        for (const name of Object.keys(schemas)) {
          const ref = `#/components/schemas/${name}`;
          if (!fromOperations.has(ref) && !fromEvents.has(ref)) {
            report(`The schema ${name} is referenced by no operation and by no event schema, so no check reads it. If the event stream sends it, add it to EVENT_SCHEMAS in api/lint/minosd-rules.js; otherwise remove it.`);
          }
        }
      },
    },
  };
}


// A resource is what a GET on /<collection>/{param} or a 201 returns. It must
// have a required, read-only string property "id": the server sets it and it
// never changes, so a client (a Terraform provider one day) can track it.
function ResourceHasId() {
  return {
    Operation: {
      enter(operation, ctx) {
        const { method, path } = methodAndPath(ctx);
        const itemPath = /\/\{[^/}]+\}$/.test(path);
        for (const { code, schema } of successSchemas(operation, ctx)) {
          const isResource = (method === 'get' && itemPath && code === '200') || code === '201';
          if (!isResource) continue;
          const { node } = ctx.resolve(schema);
          const id = node && node.properties && node.properties.id;
          const idNode = id ? ctx.resolve(id).node : undefined;
          const ok =
            idNode &&
            idNode.type === 'string' &&
            idNode.readOnly === true &&
            Array.isArray(node.required) &&
            node.required.includes('id');
          if (!ok) {
            ctx.report({
              message: `${method.toUpperCase()} ${path} returns a resource (${code}) without a required, read-only string property "id".`,
              location: ctx.location.child(['responses', code]),
            });
          }
        }
      },
    },
  };
}

// The GETs on a path that does not end in a {parameter} that are not lists:
// each answers with one object. Every other such GET is a list. An entry
// that matches no GET is an error, so the list cannot go stale.
const NOT_A_LIST = [
  // The observed health of one cluster: one object per cluster.
  'getClusterHealth',
  // The system components of one cluster: one object per cluster, like
  // health, holding all of them.
  'getClusterComponents',
  // The settings of one cluster: one object per cluster, like the
  // components, holding all of them.
  'getClusterSettings',
  // The event stream: text/event-stream, not a page of objects.
  'streamEvents',
  // Who am I: one object, the caller of the request.
  'getMe',
  // A cluster's intent: at most one per cluster.
  'getClusterIntent',
  // A cluster's description: at most one per cluster.
  'getClusterDescription',
  // Who leads one cluster's configuration: one object per cluster.
  'getClusterLead',
  // The export of a cluster's intent as description files: one per cluster.
  'getClusterDescriptionExport',
  // How one machine stands against its cluster's intent: one per machine.
  'getMachineIntentReport',
  // The Talos patches of attach and detach: one fixed object, the same for
  // every cluster, with one entry per supported Talos line.
  'getTalosAccessPatches',
  // The agent's images this hub was given: one fixed object.
  'getAgentImages',
  // The hub's link CA certificate: one fixed object.
  'getLinkCA',
  // The hub itself, its version: one fixed object.
  'getHub',
  // The fields of one Talos line's published schema: one fixed object per line.
  'getTalosLineFields',
  // The caller's read mark of the notifications: one object per caller.
  'getNotificationReadMark',
  // A proposal for a cluster's first intent: one object per cluster, made
  // at each read.
  'getIntentImportProposal',
  // The intent a config import proposes: one object per import.
  'getConfigImportProposal',
  // The same as the files of a description: one object per import.
  'getConfigImportDescription',
  // What an apply would change on one machine an import read: one object
  // per import and machine, made at each read.
  'getConfigImportPreview',
  // The differences of an import's read against the intent: one object per
  // import, made at each read.
  'getConfigImportDifferences',
  // One machine's configuration rendered from an intent of the whole form:
  // one object per machine, made at each read.
  'renderClusterIntent',
  // The Talos versions an upgrade request may name for one cluster, with
  // the hub's checks of each: one object per cluster, made at each read.
  'getUpgradeTargets',
];

// Query parameters of a list that are not filters.
const PAGING = ['pageSize', 'cursor', 'sort'];

// The filters that take one value, because "any of" means nothing for them:
// a selector, the prefixes, the two ends of a time window and the search q,
// whose words must all be found. A boolean filter takes one value too; it is
// recognised by its type.
const SINGLE_FILTERS = ['label', 'pathPrefix', 'namePrefix', 'since', 'until', 'q'];

// Every list follows one convention. A list is a GET on a path that does not
// end in a {parameter}, unless it is in NOT_A_LIST: it takes the query
// parameters pageSize, cursor and sort; its 200 body is application/json with
// exactly "items" (a required array) and "nextCursor" (an optional string);
// and each other query parameter is a filter that is repeated (an array with
// explode, which is the default), unless it is a boolean or one of
// SINGLE_FILTERS.
function ListConvention() {
  const used = new Set();
  return {
    Operation: {
      enter(operation, ctx) {
        const { method, path } = methodAndPath(ctx);
        if (method !== 'get' || /\/\{[^/}]+\}$/.test(path)) return;
        if (NOT_A_LIST.includes(operation.operationId)) {
          used.add(operation.operationId);
          return;
        }
        const problems = [];
        for (const name of PAGING) {
          if (!findParameter(operation, ctx, 'query', name)) problems.push(`no query parameter "${name}"`);
        }
        for (const p of parameters(operation, ctx)) {
          if (p.in !== 'query' || PAGING.includes(p.name) || SINGLE_FILTERS.includes(p.name)) continue;
          const schema = p.schema && ctx.resolve(p.schema).node;
          if (schema && schema.type === 'boolean') continue;
          // A query parameter is exploded unless it says otherwise: style
          // form, the default, has explode true by default (OpenAPI 3.1, 4.8.12.4).
          const exploded = p.explode !== false && (p.style === undefined || p.style === 'form');
          if (!schema || schema.type !== 'array' || !exploded) {
            problems.push(`filter "${p.name}" is not repeated (an exploded array), and is neither a boolean nor one of ${SINGLE_FILTERS.join(', ')}`);
          }
        }
        const media = operation.responses && operation.responses['200'] && operation.responses['200'].content;
        const schema = media && media['application/json'] && media['application/json'].schema;
        const node = schema && ctx.resolve(schema).node;
        if (!node || !node.properties) {
          problems.push('no application/json object body on 200');
        } else {
          const names = Object.keys(node.properties).sort().join(',');
          if (names !== 'items,nextCursor') problems.push(`body properties are ${names}, want items,nextCursor`);
          const required = node.required || [];
          if (!required.includes('items')) problems.push('"items" is not required');
          if (required.includes('nextCursor')) problems.push('"nextCursor" is required');
          const items = node.properties.items && ctx.resolve(node.properties.items).node;
          if (!items || items.type !== 'array') problems.push('"items" is not an array');
          const next = node.properties.nextCursor && ctx.resolve(node.properties.nextCursor).node;
          if (next && next.type !== 'string') problems.push('"nextCursor" is not a string');
        }
        if (problems.length > 0) {
          ctx.report({
            message: `GET ${path} is a list but does not follow the list convention: ${problems.join('; ')}. If it is not a list, add its operationId to NOT_A_LIST in api/lint/minosd-rules.js with the reason.`,
            location: ctx.location,
          });
        }
      },
    },
    Root: {
      leave(_root, ctx) {
        for (const id of NOT_A_LIST) {
          if (!used.has(id)) {
            ctx.report({
              message: `NOT_A_LIST names ${id}, which is no GET on a path that ends without a parameter; remove it from api/lint/minosd-rules.js.`,
              location: ctx.location,
            });
          }
        }
      },
    },
  };
}

// A resource that can be replaced is versioned: its PUT requires If-Match,
// and the PUT and the GET of the same path answer with an ETag header.
function ReplaceIsConditional() {
  return {
    PathItem: {
      enter(pathItem, ctx) {
        if (!pathItem.put) return;
        const path = ctx.location.pointer.split('/').pop().replace(/~1/g, '/').replace(/~0/g, '~');
        const problems = [];
        const ifMatch = findParameter(pathItem.put, ctx, 'header', 'If-Match');
        if (!ifMatch || ifMatch.required !== true) problems.push('PUT has no required If-Match header');
        for (const method of ['put', 'get']) {
          const ok = pathItem[method] && pathItem[method].responses && pathItem[method].responses['200'];
          const headers = (ok && ok.headers) || {};
          if (!Object.keys(headers).some((h) => h.toLowerCase() === 'etag')) {
            problems.push(`${method.toUpperCase()} 200 has no ETag header`);
          }
        }
        if (problems.length > 0) {
          ctx.report({
            message: `${path} can be replaced but is not versioned: ${problems.join('; ')}.`,
            location: ctx.location,
          });
        }
      },
    },
  };
}

// A POST that creates something (201) or starts work (202) takes an optional
// Idempotency-Key header, so that a client can retry it safely.
function CreateTakesIdempotencyKey() {
  return {
    Operation: {
      enter(operation, ctx) {
        const { method, path } = methodAndPath(ctx);
        if (method !== 'post') return;
        const codes = Object.keys(operation.responses || {});
        if (!codes.includes('201') && !codes.includes('202')) return;
        const key = findParameter(operation, ctx, 'header', 'Idempotency-Key');
        if (!key || key.required === true) {
          ctx.report({
            message: `POST ${path} creates something but takes no optional Idempotency-Key header.`,
            location: ctx.location,
          });
        }
      },
    },
  };
}

// Every response that is not a success (2xx) is RFC 9457 problem details, and
// nothing else: an error, and also "default", a redirect or an informational
// status, which this API does not use and which would otherwise be a body
// that is neither a resource nor an error.
// Problem details that carry more than Problem, each with its reason. Such a
// schema must have every property of Problem, with the same schema and the
// same required ones, so that a client that reads Problem reads it too. An
// entry that no response uses is an error, so the list cannot go stale.
const PROBLEM_EXTENSIONS = [
  // A refused save of a cluster's intent lists the refused parts (line,
  // path, reason), never a value of the text.
  'IntentProblem',
  // A refused save of a cluster's description lists the problems in
  // stages; key material and a UUID are refused by line, never quoted.
  'DescriptionProblem',
  // A refused change of a cluster's lead names the rule (one word of a
  // closed list).
  'LeadProblem',
  // A refused apply request or cancel names the rule that refused it (one
  // word of a closed list).
  'ApplyProblem',
  // A create of an apply request refused for its machines names the rule
  // (one word of a closed list), never a machine.
  'ApplyCreateProblem',
  // A refused revert of an apply names the rule (one word of a closed list),
  // the path or layer it is about and the refused parts, never a value.
  'IntentRevertProblem',
  // A refused agent update names the rule that refused it (one word of a
  // closed list), never an image.
  'AgentUpdateProblem',
  // A refused upgrade request, cancel or resume names the rule that refused
  // it (one word of a closed list), never a version.
  'UpgradeProblem',
  // A create of an upgrade request refused for its body names the rule (one
  // word of a closed list), never the version or a machine.
  'UpgradeCreateProblem',
  // A refused import proposal names why (one word of a closed list), never
  // a value of the cluster.
  'IntentImportProblem',
  // A config import that cannot be read or saved names why (one word of a
  // closed list), never a value of the cluster.
  'ConfigImportProblem',
  // A read of upgrade targets without a list of Talos versions says why
  // (one word of a closed list), so that it is told from a proxy's 502.
  'UpgradeTargetsProblem',
];

function extendsProblem(name, ctx) {
  const schemas = (ctx.resolve({ $ref: '#/components/schemas/Problem' }) || {}).node;
  const ext = (ctx.resolve({ $ref: `#/components/schemas/${name}` }) || {}).node;
  if (!schemas || !ext || !schemas.properties || !ext.properties) return false;
  for (const [prop, schema] of Object.entries(schemas.properties)) {
    if (JSON.stringify(ext.properties[prop]) !== JSON.stringify(schema)) return false;
  }
  const want = (schemas.required || []).slice().sort().join(',');
  const got = (ext.required || []).filter((r) => r in schemas.properties).sort().join(',');
  return want === got;
}

function ErrorsAreProblems() {
  const used = new Set();
  return {
    Operation: {
      enter(operation, ctx) {
        const { method, path } = methodAndPath(ctx);
        for (const [code, response] of responsesOf(operation, ctx)) {
          if (/^2\d\d$/.test(code)) continue;
          const content = (response && response.content) || {};
          const types = Object.keys(content);
          const schema = content['application/problem+json'] && content['application/problem+json'].schema;
          const ref = schema && schema.$ref;
          const extension = PROBLEM_EXTENSIONS.find((n) => ref === `#/components/schemas/${n}`);
          if (extension) used.add(extension);
          const ok = ref === '#/components/schemas/Problem' || (extension && extendsProblem(extension, ctx));
          if (types.length !== 1 || !ok) {
            ctx.report({
              message: `${method.toUpperCase()} ${path} answers ${code} with ${types.join(', ') || 'no body'}; a response that is not a 2xx is application/problem+json with the Problem schema only, or with a schema in PROBLEM_EXTENSIONS that has every property of Problem.`,
              location: ctx.location.child(['responses', code]),
            });
          }
        }
      },
    },
    Root: {
      leave(_root, ctx) {
        for (const name of PROBLEM_EXTENSIONS) {
          if (!used.has(name)) {
            ctx.report({
              message: `PROBLEM_EXTENSIONS names ${name}, which no error response uses; remove it from api/lint/minosd-rules.js.`,
              location: ctx.location,
            });
          }
        }
      },
    },
  };
}

// The operations that take no credential, each with its reason. The health
// and readiness endpoints of the hub are outside the public API and are not
// in this document. An entry names an operationId; one that matches no
// operation, or an operation that does take a credential, is an error, so
// the list cannot go stale.
const NO_CREDENTIAL = [
  // The end of `minosctl login`: the caller has no credential yet. The
  // one-time code of a browser sign-in and the PKCE verifier it was issued
  // for are the credential; the hub checks them itself.
  'exchangeLoginCode',
];

// The ways to present a credential, each with where it travels. A security
// scheme of the document that is not one of these, or differs from its entry
// in anything but its description, is an error, and so is an entry the
// document does not define. A scheme that puts the credential into the URL
// (an apiKey in the query) can never be listed: a URL is written to access
// logs and sent on in Referer headers.
const CREDENTIAL_SCHEMES = {
  // "Authorization: Bearer <value>": a hub-issued token, in a request header.
  BearerAuth: { type: 'http', scheme: 'bearer' },
  // The session cookie of the browser. The "__Host-" prefix makes the browser
  // accept it only over TLS, for this host alone and for the path "/".
  SessionCookie: { type: 'apiKey', in: 'cookie', name: '__Host-minosd-session' },
};

// What is wrong with the security schemes of the document, as text.
function schemeProblems(schemes) {
  const problems = [];
  for (const [name, scheme] of Object.entries(schemes)) {
    const want = Object.prototype.hasOwnProperty.call(CREDENTIAL_SCHEMES, name) ? CREDENTIAL_SCHEMES[name] : undefined;
    if (!want) {
      problems.push(`the scheme "${name}" is not in CREDENTIAL_SCHEMES in api/lint/minosd-rules.js, where each way to present a credential is listed with where it travels`);
      continue;
    }
    const got = { ...(scheme && typeof scheme === 'object' ? scheme : {}) };
    delete got.description;
    if (typeof got.scheme === 'string') got.scheme = got.scheme.toLowerCase();
    const keys = [...new Set([...Object.keys(got), ...Object.keys(want)])].sort();
    const differs = keys.filter((k) => got[k] !== want[k]);
    if (differs.length > 0) {
      problems.push(`the scheme "${name}" is not what CREDENTIAL_SCHEMES says it is (it differs in: ${differs.join(', ')})`);
    }
  }
  for (const name of Object.keys(CREDENTIAL_SCHEMES)) {
    if (!Object.prototype.hasOwnProperty.call(schemes, name)) {
      problems.push(`CREDENTIAL_SCHEMES lists "${name}", which the document does not define; remove it from api/lint/minosd-rules.js`);
    }
  }
  return problems;
}

// What is wrong with a list of security requirements, as text; empty when it
// demands a credential. A request passes when it satisfies any one entry of
// the list, so an empty list, or an entry without a scheme ("{}"), lets a
// request through with no credential at all.
function requirementProblems(requirements, schemes) {
  if (!Array.isArray(requirements)) return ['it is not a list of requirements'];
  if (requirements.length === 0) return ['it is empty'];
  const problems = [];
  for (const requirement of requirements) {
    const names = requirement && typeof requirement === 'object' && !Array.isArray(requirement) ? Object.keys(requirement) : [];
    if (names.length === 0) problems.push('it has an entry that names no scheme ({}), which any request satisfies');
    for (const name of names) {
      if (!Object.prototype.hasOwnProperty.call(schemes, name)) {
        problems.push(`it names the scheme "${name}", which components.securitySchemes does not define`);
      }
    }
  }
  return problems;
}

// openRequirement reports whether a list of security requirements says
// plainly that no credential is taken: no entry, or one entry that names no
// scheme. A list that mixes an empty entry with schemes is not plain.
function openRequirement(requirements) {
  if (!Array.isArray(requirements)) return false;
  if (requirements.length === 0) return true;
  const one = requirements[0];
  return requirements.length === 1 && one !== null && typeof one === 'object' && !Array.isArray(one) && Object.keys(one).length === 0;
}

// Every operation demands a credential. The document has a security
// requirement of its own, so that a new operation is covered without saying
// so; an operation may replace it with another that also demands a
// credential, never with "security: []" or an entry without a scheme. The
// schemes a requirement can name are the ones in CREDENTIAL_SCHEMES. The
// only operations without a credential are the ones in NO_CREDENTIAL, and
// each of them says so itself with "security: []" or "security: [{}]"
// (TypeSpec's form of @useAuth(NoAuth)), and with nothing else.
function OperationRequiresCredential() {
  let root = {};
  const used = new Set();
  const schemes = () => (root.components && root.components.securitySchemes) || {};
  return {
    Root: {
      enter(node) {
        root = node || {};
      },
      leave(_root, ctx) {
        const problems = root.security === undefined ? ['it is missing'] : requirementProblems(root.security, schemes());
        if (problems.length > 0) {
          ctx.report({
            message: `The security requirement of the document does not demand a credential: ${problems.join('; ')}. Every operation without one of its own would be open.`,
            location: ctx.location,
          });
        }
        const wrong = schemeProblems(schemes());
        if (wrong.length > 0) {
          ctx.report({
            message: `The security schemes of the document are not the reviewed ones: ${wrong.join('; ')}. A credential travels only where it was reviewed to travel, never in a URL.`,
            location: ctx.location,
          });
        }
        for (const id of NO_CREDENTIAL) {
          if (!used.has(id)) {
            ctx.report({
              message: `NO_CREDENTIAL names ${id}, which is no operation without a credential ("security: []" or "[{}]"); remove it from api/lint/minosd-rules.js.`,
              location: ctx.location,
            });
          }
        }
      },
    },
    Operation: {
      enter(operation, ctx) {
        const { method, path } = methodAndPath(ctx);
        const own = Object.prototype.hasOwnProperty.call(operation, 'security');
        if (NO_CREDENTIAL.includes(operation.operationId)) {
          if (own && openRequirement(operation.security)) used.add(operation.operationId);
          return;
        }
        const problems = own
          ? requirementProblems(operation.security, schemes())
          : root.security === undefined
            ? ['the operation has none and neither has the document']
            : requirementProblems(root.security, schemes());
        if (problems.length > 0) {
          ctx.report({
            message: `${method.toUpperCase()} ${path} does not demand a credential. Its security requirement${own ? '' : ', the one of the document'}: ${problems.join('; ')}. An operation without a credential is listed in NO_CREDENTIAL in api/lint/minosd-rules.js with the reason.`,
            location: own ? ctx.location.child(['security']) : ctx.location,
          });
        }
      },
    },
  };
}

module.exports = function minosdRules() {
  return {
    id: 'minosd',
    rules: {
      oas3: {
        'operation-requires-credential': OperationRequiresCredential,
        'no-secret-in-read': NoSecretInRead,
        'resource-has-id': ResourceHasId,
        'list-convention': ListConvention,
        'replace-is-conditional': ReplaceIsConditional,
        'create-takes-idempotency-key': CreateTakesIdempotencyKey,
        'errors-are-problems': ErrorsAreProblems,
      },
    },
  };
};
