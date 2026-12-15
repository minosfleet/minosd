# 0171. Read views colour YAML with Prism's tokenizer

Date: 2026-12-15

## Context

The editor (0170) colours YAML, but the console shows most texts read
only: an import, a part's text, the result on a machine, differences
and the preview of an apply. There they were plain, and a value the
machine keeps showed as the bare word `!kept`. CodeMirror is too heavy
to load on every such screen.

## Decision

- Prism's tokenizer and YAML grammar (prismjs 1.30.0, MIT, about 4 kB)
  read each text whole; the tokens become React elements, never an
  HTML string, with the editor's colours.
- Prism is told it is used by hand, so it changes nothing on the page
  by itself.
- A difference reads its old and its new text each whole, so a removed
  line is coloured as it stood. The changed part of a changed line is
  still marked over the colours.
- A kept value is the badge "🔒 kept on the machine", as in the editor.
- The tokenizer is in the shell's chunk: no screen grows by it.

## Consequences

- A plain scalar, which Prism leaves untouched, takes a string's
  colour.
