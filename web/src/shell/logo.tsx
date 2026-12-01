import { LOGO } from "./brand";

/** The logo of docs/brand, named "minosd" for assistive technology. */
export function Logo() {
  return (
    <svg className="logo" viewBox={LOGO.viewBox} role="img" aria-label="minosd" focusable="false">
      <path fill="currentColor" stroke="currentColor" strokeWidth={LOGO.strokeWidth} strokeLinejoin={LOGO.strokeLinejoin} d={LOGO.mark} />
      <path fill="currentColor" d={LOGO.word} />
    </svg>
  );
}
