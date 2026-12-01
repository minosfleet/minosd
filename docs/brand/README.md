# The minosd logo

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="minosd-logo-on-dark.svg">
  <img src="minosd-logo-on-light.svg" alt="minosd" width="320">
</picture>

The mark is an M with a crab's claws and eyes; the word is drawn as
outlines, so no font is needed.

| File | Use |
|---|---|
| `minosd-logo.svg` | the mark with the word: the interface's side bar and sign-in card, documentation |
| `minosd-logo-on-light.svg`, `minosd-logo-on-dark.svg` | the same logo in one fixed colour each, for pages that cannot pass on their text colour, such as a README on GitHub (shown by the reader's colour scheme with `<picture>`) |
| `minosd-mark.svg` | the mark alone, square, 48 px and larger |
| `minosd-mark-small.svg` | the mark for 16-32 px: favicons, tabs; it leaves out the eyes, makes the claws and the arms larger and the gap between the body and the legs wider, so that the pieces stay apart at small sizes |

- `minosd-logo.svg` and the two marks draw in `currentColor`, so they take
  the text colour of the theme: dark on light, light on dark. Use one
  colour, never a gradient or an outline.
- Keep clear space around the logo of at least the height of the letter
  "o".
- Do not stretch it, rotate it, change its proportions or rebuild the name
  in another typeface.
- The Apache License 2.0 of this repository covers the code. It does not
  grant permission to use the name or the logo as a trademark (section 6 of
  the licence).
