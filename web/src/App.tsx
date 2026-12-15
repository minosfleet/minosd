// The routes: one stable address per screen. Each screen is its own chunk,
// loaded when it is first opened. Every screen is behind the gate, which
// asks the hub who is signed in first; the page after a sign-out is not.

import { lazy, Suspense } from "react";
import { Link, Navigate, Route, Routes } from "react-router";

import { Gate, SignedOutPage } from "./shell/session";
import { loadPatchText } from "./ui/lazyText";
import { PageHeader } from "./ui/page";

const Overview = lazy(() => import("./screens/Overview"));
const Clusters = lazy(() => import("./screens/Clusters"));
const ClusterSummary = lazy(() => import("./screens/ClusterSummary"));
const ClusterMachines = lazy(() => import("./screens/ClusterMachines"));
const ClusterChanges = lazy(() => import("./screens/ClusterChanges"));
const ClusterAttachment = lazy(() => import("./screens/ClusterAttachment"));
const ClusterIntent = lazy(() => import("./screens/ClusterIntent"));
// The two screens that edit a text fetch the editor beside their own code.
const ClusterIntentEdit = lazy(() => {
  void loadPatchText();
  return import("./screens/ClusterIntentEdit");
});
const ClusterIntentLayer = lazy(() => {
  void loadPatchText();
  return import("./screens/ClusterIntentLayer");
});
const ClusterIntentImport = lazy(() => import("./screens/ClusterIntentImport"));
const ClusterConfigImport = lazy(() => import("./screens/ClusterConfigImport"));
const ClusterApply = lazy(() => import("./screens/ClusterApply"));
const ClusterUpgrades = lazy(() => import("./screens/ClusterUpgrades"));
const ClusterUpgradeNew = lazy(() => import("./screens/ClusterUpgradeNew"));
const ClusterHistory = lazy(() => import("./screens/ClusterHistory"));
const ClusterAccess = lazy(() => import("./screens/ClusterAccess"));
const ClusterSettings = lazy(() => import("./screens/ClusterSettings"));
const Machines = lazy(() => import("./screens/Machines"));
const MachineDetail = lazy(() => import("./screens/MachineDetail"));
const MachinePatches = lazy(() => import("./screens/MachinePatches"));
const Changes = lazy(() => import("./screens/Changes"));
const Access = lazy(() => import("./screens/Access"));
const AccessUser = lazy(() => import("./screens/AccessUser"));
const Settings = lazy(() => import("./screens/Settings"));

export function App() {
  return (
    <Suspense fallback={null}>
      <Routes>
        <Route path="/signed-out" element={<SignedOutPage />} />
        <Route element={<Gate />}>
          <Route path="/" element={<Overview />} />
          <Route path="/clusters" element={<Clusters />} />
          <Route path="/clusters/:id" element={<ClusterSummary />} />
          <Route path="/clusters/:id/machines" element={<ClusterMachines />} />
          <Route path="/clusters/:id/changes" element={<ClusterChanges />} />
          <Route path="/clusters/:id/attachment" element={<ClusterAttachment />} />
          <Route path="/clusters/:id/intent" element={<ClusterIntent />} />
          <Route path="/clusters/:id/intent/edit" element={<ClusterIntentEdit />} />
          <Route path="/clusters/:id/intent/layers/:layerId" element={<ClusterIntentLayer />} />
          <Route path="/clusters/:id/intent/import" element={<ClusterIntentImport />} />
          <Route path="/clusters/:id/intent/config-import" element={<ClusterConfigImport />} />
          <Route path="/clusters/:id/intent/requests" element={<ClusterApply />} />
          <Route path="/clusters/:id/intent/requests/:rid" element={<ClusterApply />} />
          <Route path="/clusters/:id/upgrades" element={<ClusterUpgrades />} />
          <Route path="/clusters/:id/upgrades/new" element={<ClusterUpgradeNew />} />
          <Route path="/clusters/:id/upgrades/:uid" element={<ClusterUpgrades />} />
          <Route path="/clusters/:id/history" element={<ClusterHistory />} />
          <Route path="/clusters/:id/access" element={<ClusterAccess />} />
          <Route path="/clusters/:id/settings" element={<ClusterSettings />} />
          <Route path="/machines" element={<Machines />} />
          <Route path="/machines/:id" element={<MachineDetail />} />
          <Route path="/machines/:id/patches" element={<MachinePatches />} />
          <Route path="/changes" element={<Changes />} />
          {/* Adding and removing clusters moved to the Clusters screen; an old link goes there. */}
          <Route path="/attach" element={<Navigate to="/clusters" replace />} />
          <Route path="/access" element={<Access />} />
          <Route path="/access/people" element={<Access />} />
          <Route path="/access/bindings" element={<Access />} />
          <Route path="/access/users" element={<Access />} />
          <Route path="/access/tokens" element={<Access />} />
          <Route path="/access/audit" element={<Access />} />
          <Route path="/access/users/:id" element={<AccessUser />} />
          <Route path="/settings" element={<Settings />} />
          <Route path="*" element={<NotFound />} />
        </Route>
      </Routes>
    </Suspense>
  );
}

function NotFound() {
  return (
    <>
      <PageHeader title="Not found" />
      <section className="panel">
        <p className="note">
          minosd has no screen at this address. <Link to="/">Go to the fleet overview</Link>.
        </p>
      </section>
    </>
  );
}
