// The add wizard of the Clusters screen, a part of it with its own address:
// /clusters?wizard=add adds a cluster, /clusters?wizard=connect&cluster=ID
// opens the commands again for a cluster that waits for its agent. Loaded
// when first opened (src/wizards/).

import { useState } from "react";

import { Dialog } from "../ui/Dialog";
import { AddWizard } from "../wizards/AddWizard";
import { ForCluster } from "../wizards/ForCluster";

export default function AddPanel({ id, onClose }: { id?: string; onClose(): void }) {
  // What closing the panel would lose (typed data, a link nothing has
  // fetched): while there is something, only its close button closes it.
  const [keep, setKeep] = useState("");
  if (id === undefined) {
    return (
      <Dialog title="Attach a cluster" onClose={onClose} panel keep={keep}>
        <AddWizard onClose={onClose} onKeep={setKeep} />
      </Dialog>
    );
  }
  return (
    <ForCluster key={id} id={id} verb="Attach" onClose={onClose} keep={keep}>
      {(c) => <AddWizard start={c} onClose={onClose} onKeep={setKeep} />}
    </ForCluster>
  );
}
