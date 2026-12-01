// Light or dark: the system's choice unless the viewer overrides it. The
// override is a convenience of this browser only (public/theme-boot.js
// applies it before the first paint, so the page does not flash).

export type Theme = "light" | "dark";

const key = "minosd.theme";

export function storedTheme(): Theme | null {
  try {
    const t = localStorage.getItem(key);
    return t === "light" || t === "dark" ? t : null;
  } catch {
    return null;
  }
}

export function effectiveTheme(): Theme {
  const t = document.documentElement.dataset.theme;
  if (t === "light" || t === "dark") {
    return t;
  }
  return window.matchMedia?.("(prefers-color-scheme: dark)").matches ? "dark" : "light";
}

/** Sets the override, or with null follows the system again. */
export function setTheme(theme: Theme | null): void {
  if (theme) {
    document.documentElement.dataset.theme = theme;
  } else {
    delete document.documentElement.dataset.theme;
  }
  try {
    if (theme) {
      localStorage.setItem(key, theme);
    } else {
      localStorage.removeItem(key);
    }
  } catch {
    // Storage may be blocked; the choice then lasts until the page is closed.
  }
  window.dispatchEvent(new Event(THEME_EVENT));
}

/** Sent on the window when the theme is set, so that every control that shows it is redrawn. */
export const THEME_EVENT = "minosd-theme";
