# 0170. The YAML editor is CodeMirror 6

Date: 2026-12-15

## Context

The two screens that edit a configuration's text (the intent's editor
and a layer's panel) had a plain text field: no colour, folding or
search. A whole configuration is hundreds of lines. Consoles that edit
configuration use CodeMirror, Monaco or Ace; Monaco weighs about 740 kB
and writes inline styles.

## Decision

- CodeMirror 6 with its YAML language, in one chunk of its own that
  only those screens load: colour, folding, search and replace, the
  hub's problems as a wave under their line and in the gutter, Tab
  indent, closing brackets, several cursors. Ctrl/Cmd+Enter still saves
  and Alt+Shift+F formats.
- In a text of the whole form, a kept value is a badge "kept on the
  machine" that the cursor steps over. An edit that cuts the token,
  glues text to it, joins it with the next line or leaves its key empty
  is refused and said; its whole line may go, and undo brings it back.
  In the patches form the hub refuses the token, and the editor leaves
  it as text.
- Its styles are a `<style>` element with the page's nonce (0169).
  Typing over a selection is done by the editor: the browser's own
  replace writes a style attribute the policy refuses.
- The budget: those screens keep 50 kB of their own code; the editor
  may add 150 kB (129 kB measured) and a direct link 340 kB (288 kB).
  It loads beside the screen, which reads its data meanwhile. On
  1 Mbit/s a direct link may take 6.5 s, not 4 (4.6 to 5.7 measured).
- CodeMirror has one maintainer; it is taken as a named exception, as
  the Talos libraries are.

## Consequences

- jsdom does not lay the editor out: its styles, colour, badge and
  focus are checked in a browser, the gutter's marks on its state.
- Completion of Talos fields from the schema needs an API read first.

Later: Talos fields complete from that read, in
[0172](0172-talos-fields-complete-in-the-editor.md).
