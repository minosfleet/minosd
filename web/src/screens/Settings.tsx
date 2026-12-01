// Settings of this browser, and what this hub is. The hub has no settings
// that the interface changes: its configuration is the owner's, in the
// files and flags it starts with.

import { useState } from "react";

import { Icon } from "../shell/icons";
import { keyList } from "../shell/keylist";
import { setTheme, storedTheme, type Theme } from "../shell/theme";
import { Facts } from "../ui/bits";
import { PageHeader } from "../ui/page";

const choices: { value: Theme | null; label: string; text: string }[] = [
  { value: null, label: "Follow the system", text: "light or dark as the operating system says" },
  { value: "light", label: "Light", text: "always light" },
  { value: "dark", label: "Dark", text: "always dark" },
];

export default function Settings() {
  const [theme, setChoice] = useState<Theme | null>(() => storedTheme());
  return (
    <>
      <PageHeader title="Settings" facts="of this browser, and about this hub" />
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
                  <small>{c.text}</small>
                </span>
              </label>
            ))}
            <p className="dim">
              The choice is kept in this browser only. It is the one thing the interface stores here; everything else is read from the hub.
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
                ["Product", "minosd, a hub for Kubernetes clusters on Talos Linux"],
                ["Mode", "observe only: it attaches clusters and changes nothing in them"],
                ["API", <span className="mono">/api/v1alpha1</span>],
                ["Licence", "Apache-2.0"],
                ["Icons", "Lucide, ISC licence"],
              ]}
            />
            <p className="dim">
              A cluster owns itself: its secrets stay in it. If this hub is gone, it keeps working and talosctl and kubectl alone manage it. What the hub keeps of a cluster is a cache it can read again from the cluster.
            </p>
          </div>
        </section>
        <section className="panel c4" aria-labelledby="ky-h">
          <h2 id="ky-h">
            <Icon name="keyboard" />
            Keyboard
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
