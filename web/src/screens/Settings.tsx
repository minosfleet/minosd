// Settings of this browser, and what this hub is. The hub has no settings
// that the interface changes: its configuration is the owner's, in the
// files and flags it starts with.

import { useEffect, useState } from "react";

import { forgetAll } from "../lib/browserstore";
import { Icon } from "../shell/icons";
import { keyList } from "../shell/keylist";
import { setTheme, storedTheme, THEME_EVENT, type Theme } from "../shell/theme";
import { Facts } from "../ui/bits";
import { PageHeader } from "../ui/page";

const choices: { value: Theme | null; label: string }[] = [
  { value: null, label: "System" },
  { value: "light", label: "Light" },
  { value: "dark", label: "Dark" },
];

export default function Settings() {
  const [theme, setChoice] = useState<Theme | null>(() => storedTheme());
  const [forgotten, setForgotten] = useState(false);
  // The theme changed elsewhere (the top bar's switch, another tab) is the choice shown here.
  useEffect(() => {
    const read = () => setChoice(storedTheme());
    window.addEventListener(THEME_EVENT, read);
    window.addEventListener("storage", read);
    return () => {
      window.removeEventListener(THEME_EVENT, read);
      window.removeEventListener("storage", read);
    };
  }, []);
  return (
    <>
      <PageHeader title="Settings" />
      <div className="grid">
        <section className="panel c4" aria-labelledby="th-h">
          <h2 id="th-h">
            <Icon name="sun" />
            Theme
          </h2>
          <fieldset className="body radios">
            <legend className="vh">Theme</legend>
            {choices.map((c) => (
              <label key={c.label}>
                <input
                  type="radio"
                  name="theme"
                  checked={theme === c.value}
                  onChange={() => {
                    setTheme(c.value);
                    setChoice(c.value);
                  }}
                />
                <span>
                  <b>{c.label}</b>
                </span>
              </label>
            ))}
            <p className="dim">
              This browser also stores table layouts and the file paths and context names you entered.
            </p>
            <p>
              <button
                type="button"
                className="btn sm"
                onClick={() => {
                  forgetAll();
                  setForgotten(true);
                }}
              >
                Clear saved data
              </button>{" "}
              <span className="dim" role="status">
                {forgotten ? "Saved data cleared" : ""}
              </span>
            </p>
          </fieldset>
        </section>
        <section className="panel c4" aria-labelledby="ab-h">
          <h2 id="ab-h">
            <Icon name="info" />
            About
          </h2>
          <div className="body">
            <Facts
              items={[
                ["API", <span className="mono">/api/v1alpha1</span>],
                ["License", "Apache-2.0"],
              ]}
            />
            <p className="dim">
              Clusters keep their own secrets and keep working without minosd; manage them with talosctl and kubectl.
            </p>
          </div>
        </section>
        <section className="panel c4" aria-labelledby="ky-h">
          <h2 id="ky-h">
            <Icon name="keyboard" />
            Keyboard shortcuts
          </h2>
          <dl className="keys-list">
            {keyList.map(([k, what]) => (
              <div key={k}>
                <dt>
                  <kbd>{k}</kbd>
                </dt>
                <dd>{what}</dd>
              </div>
            ))}
          </dl>
        </section>
      </div>
    </>
  );
}
