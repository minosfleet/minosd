# 0169. The page carries a style nonce of each response

Date: 2026-12-15

## Context

The console's YAML editor will be CodeMirror 6. It mounts its styles
as a `<style>` element with text in the document's head; the policy
allows styles from files and two inline texts by their hashes, so the
browser would refuse the editor's. Its styles change with every
version and theme, so hashes do not fit. CodeMirror sets a nonce on
that element when given one (`EditorView.cspNonce`).

## Decision

- Every response of `index.html` carries a nonce of its own: 128 bits
  from the system's random source, in `style-src` and in the `nonce` of
  a `<meta property="csp-nonce">` element, the form Vite uses.
- The hub writes it where the build left one mark; a build with the
  mark twice is refused at start, and a page without one is served
  as it is.
- Scripts take no nonce: `script-src 'self'` stays. Files of the build
  keep the policy without a nonce.
- A script that can read the nonce can already run, so the nonce guards
  against an injected style element only. Such a script could also load
  a stylesheet from another origin with it, which `style-src 'self'`
  refused before; it could navigate away as well.

## Consequences

- `index.html` (about 1 kB) is sent whole and uncompressed, never
  cached, without ranges or conditions.
- A test sends the page four ways and wants a new nonce each time, the
  same in the policy and the page; a browser test applies a style
  element with the nonce and sees one without it refused.
