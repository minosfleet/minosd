// A cluster's Access page: who reaches this cluster now and from where, as
// the hub reads it (GET /clusters/{id}/access), for anyone who may see the
// cluster. An admin of the fleet gives access from here in the same side
// panel as on the Access screen, with this cluster chosen.

import { useState } from "react";

import { fleetAdmin, GiveAccess, useMe } from "../ui/access";
import { ClusterFrame } from "../ui/ClusterFrame";
import { PageHead } from "../ui/head";
import { ClusterAccessTable } from "./AccessViews";
import "../styles/access.css";

export default function ClusterAccess() {
  const admin = fleetAdmin(useMe());
  const [giving, setGiving] = useState(false);
  return (
    <ClusterFrame>
      {(c) => (
        <div className="access">
          <PageHead
            facts="who reaches this cluster now, and from where"
            actions={
              admin && (
                <button type="button" className="btn primary" onClick={() => setGiving(true)}>
                  Give access here
                </button>
              )
            }
          />
          <ClusterAccessTable clusterId={c.id} admin={admin} title="Who reaches this cluster" />
          {giving && <GiveAccess cluster={c.id} onClose={() => setGiving(false)} />}
        </div>
      )}
    </ClusterFrame>
  );
}
