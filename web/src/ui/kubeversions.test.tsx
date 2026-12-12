// A cluster whose API servers and kubelets run more than one Kubernetes
// version shows every one of them, as the Talos column does, and its state
// line says so (night test: a Kubernetes upgrade stopped half way showed
// one version).

import { render } from "@testing-library/react";
import { describe, expect, it } from "vitest";

import type { Cluster } from "../api/gen/minosd.schemas";
import { KubernetesCell, StateCell } from "./clusterCells";

const at = "2026-12-12T10:00:00Z";
const now = Date.parse(at) + 10_000;

function cluster(observed: Partial<NonNullable<Cluster["observed"]>>): Cluster {
  return {
    id: "cl-1",
    name: "one",
    labels: {},
    etag: "1",
    createdAt: at,
    attachment: { state: "connected", mode: "manage", attachedAt: at, lastSeenAt: at },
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
