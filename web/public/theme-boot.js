// Applies the viewer's theme override before the first paint (see
// src/shell/theme.ts). Loaded as a file, not inline, so that the page works
// under a content security policy without inline scripts.
try {
  var t = localStorage.getItem("minosd.theme");
  if (t === "light" || t === "dark") document.documentElement.setAttribute("data-theme", t);
} catch (e) {
  // Storage blocked: follow the system.
}
