// Where the cursor stands in a text of Talos documents, and what completes
// there: keys of the mapping it writes into, values of the key it follows.

import { describe, expect, it } from "vitest";
import type { TalosDocumentFields } from "../api/gen/minosd.schemas";
import { cursorAt, offers } from "./yamlPath";

/** The text with its last "|" taken out, and the cursor where it stood. */
function at(marked: string) {
  const pos = marked.lastIndexOf("|");
  return cursorAt(marked.slice(0, pos) + marked.slice(pos + 1), pos);
}

const docs: TalosDocumentFields[] = [
  {
    kind: "v1alpha1",
    fields: [
      { path: "cluster", type: "object" },
      { path: "machine", type: "object" },
      { path: "machine.network", type: "object" },
      { path: "machine.network.hostname", type: "string", description: "The host name." },
      { path: "machine.network.interfaces", type: "array" },
      { path: "machine.network.interfaces[].interface", type: "string" },
      { path: "machine.network.interfaces[].mtu", type: "integer" },
      { path: "machine.network.interfaces[].vlans", type: "array" },
      { path: "machine.network.interfaces[].vlans[].vlanId", type: "integer" },
      { path: "machine.type", type: "string", values: ["controlplane", "worker"] },
      { path: "version", type: "string" },
    ],
  },
  {
    kind: "HostnameConfig",
    apiVersion: "v1alpha1",
    fields: [
      { path: "apiVersion", type: "string", values: ["v1alpha1"] },
      { path: "auto", type: "string", values: ["stable", "off"] },
      { path: "hostname", type: "string" },
      { path: "kind", type: "string", values: ["HostnameConfig"] },
    ],
  },
  { kind: "KubeSpanConfig", apiVersion: "v1alpha1", fields: [] },
];

const labels = (marked: string) => {
  const a = at(marked);
  return a ? offers(a, docs).map((o) => o.label) : null;
};

describe("cursorAt", () => {
  it("a key under nested mappings", () => {
    expect(at("machine:\n  network:\n    ho|")).toEqual({ mode: "key", kind: "v1alpha1", parent: "machine.network", prefix: "ho", from: 24 });
  });

  it("passes over siblings and their children on the way up", () => {
    expect(at("machine:\n  type: worker\n  network:\n    hostname: a\n    |")).toMatchObject({ mode: "key", parent: "machine.network", prefix: "" });
    expect(at("machine:\n  network:\n    hostname: a\n  |")).toMatchObject({ mode: "key", parent: "machine" });
  });

  it("a value after its key", () => {
    expect(at("machine:\n  type: w|")).toEqual({ mode: "value", kind: "v1alpha1", path: "machine.type", prefix: "w", from: 17 });
  });

  it("the first key of a list item, and the keys after it", () => {
    expect(at("machine:\n  network:\n    interfaces:\n      - in|")).toMatchObject({ mode: "key", parent: "machine.network.interfaces[]", prefix: "in" });
    expect(at("machine:\n  network:\n    interfaces:\n      - interface: eth0\n        m|")).toMatchObject({ parent: "machine.network.interfaces[]", prefix: "m" });
    // A list at its key's own indent.
    expect(at("machine:\n  network:\n    interfaces:\n    - interface: eth0\n      m|")).toMatchObject({ parent: "machine.network.interfaces[]" });
    // The second item, past the first one's keys.
    expect(at("machine:\n  network:\n    interfaces:\n    - interface: eth0\n      mtu: 9000\n    - interface: eth1\n      m|")).toMatchObject({ parent: "machine.network.interfaces[]" });
  });

  it("a list inside a list item", () => {
    expect(at("machine:\n  network:\n    interfaces:\n    - interface: eth0\n      vlans:\n      - vl|")).toMatchObject({ parent: "machine.network.interfaces[].vlans[]", prefix: "vl" });
  });

  it("the document is the one between the separators around the cursor", () => {
    expect(at("machine:\n  type: worker\n---\napiVersion: v1alpha1\nkind: HostnameConfig\nau|")).toMatchObject({ kind: "HostnameConfig", parent: "" });
    expect(at("au|\n---\nmachine:\n  type: worker\n")).toMatchObject({ kind: null, parent: "" });
    // A kind above the separator is another document's.
    expect(at("apiVersion: v1alpha1\nkind: HostnameConfig\n---\nmachine:\n  type: worker\n|")).toMatchObject({ kind: "v1alpha1" });
    // The kind may stand below the cursor.
    expect(at("---\nau|\nkind: HostnameConfig\n---\nmachine: {}\n")).toMatchObject({ kind: "HostnameConfig" });
  });

  it("nothing in a comment, a quoted string, a flow collection or a block of text", () => {
    expect(at("machine:\n  # ty|")).toBeNull();
    expect(at('machine:\n  type: "w|')).toBeNull();
    expect(at("machine:\n  certSANs: [a|")).toBeNull();
    expect(at("machine:\n  files:\n  - content: |\n      ab|")).toBeNull();
    expect(at("machine:\n  type: worker x|")).toBeNull();
  });
});

describe("offers", () => {
  it("the keys of the mapping, by prefix, with their sentence", () => {
    expect(labels("machine:\n  network:\n    |")).toEqual(["hostname", "interfaces"]);
    const ho = at("machine:\n  network:\n    ho|");
    expect(ho && offers(ho, docs)).toEqual([{ label: "hostname", type: "string", info: "The host name." }]);
    expect(labels("machine:\n  network:\n    interfaces:\n    - |")).toEqual(["interface", "mtu", "vlans"]);
  });

  it("the values of an enum", () => {
    expect(labels("machine:\n  type: |")).toEqual(["controlplane", "worker"]);
    expect(labels("machine:\n  type: c|")).toEqual(["controlplane"]);
    expect(labels("machine:\n  network:\n    hostname: |")).toEqual([]);
  });

  it("the keys of a document of another kind", () => {
    expect(labels("apiVersion: v1alpha1\nkind: HostnameConfig\n|")).toEqual(["apiVersion", "auto", "hostname", "kind"]);
    expect(labels("kind: HostnameConfig\nauto: |")).toEqual(["stable", "off"]);
  });

  it("a kind's value is any kind but the machine configuration", () => {
    expect(labels("apiVersion: v1alpha1\nkind: |")).toEqual(["HostnameConfig", "KubeSpanConfig"]);
    expect(labels("kind: Ku|")).toEqual(["KubeSpanConfig"]);
  });

  it("a document that names no kind yet: the machine configuration's keys, or a kind", () => {
    expect(labels("|")).toEqual(["cluster", "machine", "version", "apiVersion", "kind"]);
    expect(labels("k|")).toEqual(["kind"]);
  });

  it("nothing for a kind the line does not have", () => {
    expect(labels("kind: Unknown\n|")).toEqual([]);
  });
});
