# 0167. The Configuration page shows differences first

Date: 2026-12-15

## Context

A whole-form intent names every field of the configuration: 62 paths
in 30 documents on four machines. The page listed every path, all
"matches", above the parts' text in full: a difference had to be
searched for. It also validated a whole-form text as patches, which
refuse `!kept`: "a save would be refused" of a saved version, and "did
not answer" in the Apply dialog.

Terraform's plan hides unchanged attributes and blocks behind a count
per scope ("# (12 unchanged attributes hidden)", since 0.14); Argo CD's
diff lists only the resources that differ, one section per object.

## Decision

- The page leads with the state line and the table of what reaches
  each machine.
- Paths show, by default, those a machine differs on, lacks or cannot
  take, and those the hub refuses; the rest fold into one line with
  their count and "Show all". Under All (`?paths=all`) they are grouped
  by document, a document with a difference open. One document: no
  group.
- A machine that differs gets a band with what can be done about it:
  "Take it into the text…" (a whole form, where imports are allowed)
  and "Apply to it alone…" (the Apply dialog with that machine chosen).
  No band when neither can be done; at most three bands.
- The parts and their text are folded under one line that counts each
  part's lines: closed for a whole form, open for patches.
- Declared gives the number of documents; their names unfold from it.
- A whole-form text is not validated as patches: the part's footer says
  "checked when saved", the Apply dialog says the hub checked the text
  when it was saved and each machine's Talos judges what it gets.

## Consequences

- The whole form has no Talos validation before Apply beyond the rules
  checked at save; each machine's Talos and the agent's try mode remain.
- A path not compared yet is folded with those that match, and the fold
  line says how many of each.

Later: the tree counts on Configuration the machines this page leads with.
Later: 2026-12-22: nor is a settings text with `!kept`, `!remove` or
`!replace`, on any screen.
Later: 2026-12-22: it is, as settings: the check is told the form (0077).
