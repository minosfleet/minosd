// A cluster whose API servers and kubelets run more than one Kubernetes
// version shows every one of them, as the Talos column does, and its state
// line says so: a Kubernetes upgrade stopped half way runs more than one.

import { render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { describe, expect, it } from "vitest";

import type { Cluster } from "../api/gen/minosd.schemas";
import { KubernetesCell, StateCell, TalosCell } from "./clusterCells";

const at = "2026-12-12T10:00:00Z";
const now = Date.parse(at) + 10_000;

function cluster(observed: Partial<NonNullable<Cluster["observed"]>>): Cluster {
  return {
    id: "cl-1",
    name: "one",
    labels: {},
    etag: "1",
    createdAt: at,
    leadBy: "hub", attachment: { state: "connected", mode: "manage", attachedAt: at, lastSeenAt: at },
    observed: {
      observedAt: at,
      talosVersions: ["v1.14.5"],
      health: "healthy",
      machines: { total: 3, controlPlane: 1, worker: 2, ready: 3 },
      ...observed,
    },
  } as Cluster;
}

describe("Kubernetes versions of a cluster", () => {
  it("lists every version and says mixed", () => {
    const c = cluster({ kubernetesVersion: "v1.37.3", kubernetesVersions: ["v1.36.3", "v1.37.3"] });
    expect(render(<KubernetesCell c={c} now={now} />).container.textContent).toBe("v1.36.3, v1.37.3");
    expect(render(<StateCell c={c} now={now} />).container.textContent).toContain("mixed Kubernetes versions");
  });

  it("shows one version without a mark", () => {
    const c = cluster({ kubernetesVersion: "v1.37.3", kubernetesVersions: ["v1.37.3"] });
    expect(render(<KubernetesCell c={c} now={now} />).container.textContent).toBe("v1.37.3");
    expect(render(<StateCell c={c} now={now} />).container.textContent).not.toContain("mixed");
  });

  it("reads the one version of a hub that does not list them", () => {
    const c = cluster({ kubernetesVersion: "v1.37.3" });
    expect(render(<KubernetesCell c={c} now={now} />).container.textContent).toBe("v1.37.3");
  });
});

describe("what stands beneath a cluster's state and versions", () => {
  const intent = { matches: 1, differs: 2, absent: 0, invalid: 0, notCompared: 0, cannotCompare: 0, notImported: 0, changedOnMachine: 0, version: 7 };
  const beneath = (observed: Partial<NonNullable<Cluster["observed"]>>) =>
    render(
      <MemoryRouter>
        <StateCell c={cluster({ kubernetesVersion: "v1.36.8", ...observed })} now={now} />
        <KubernetesCell c={cluster({ kubernetesVersion: "v1.36.8", ...observed })} now={now} />
        <TalosCell c={cluster({ kubernetesVersion: "v1.36.8", ...observed })} now={now} />
      </MemoryRouter>,
    );

  it("says a version was not applied, and machines out of sync once one was changed outside minosd", () => {
    const one = beneath({ intent });
    expect(screen.getByRole("link", { name: "Version 7 not applied" }).getAttribute("href")).toBe("/clusters/cl-1/intent");
    one.unmount();
    beneath({ intent: { ...intent, changedOnMachine: 1 } });
    expect(screen.getByRole("link", { name: "2 machines out of sync" }).className).toBe("wl");
  });

  it("says the version asked for beneath the version it is asked for", () => {
    const { container } = beneath({ requestedUpgrades: [{ kind: "kubernetes", fromVersion: "v1.36.8", toVersion: "v1.37.2", file: "cluster.yaml", savedAt: at }] });
    expect(screen.getByRole("link", { name: "v1.37.2 requested" }).getAttribute("href")).toBe("/clusters/cl-1/upgrades");
    expect(container.textContent).toBe("Healthyv1.36.8v1.37.2 requestedv1.14.5");
  });
});
