// The remove wizard of the Clusters screen, a part of it with its own
// address: /clusters?wizard=remove&cluster=ID. Loaded when first opened
// (src/wizards/).

import { ForCluster } from "../wizards/ForCluster";
import { RemoveWizard } from "../wizards/RemoveWizard";

export default function RemovePanel({ id, onClose, onRemoved }: { id: string; onClose(): void; onRemoved(name: string): void }) {
  return (
    <ForCluster key={id} id={id} verb="Remove" onClose={onClose}>
      {(c) => <RemoveWizard cluster={c} onClose={onClose} onRemoved={onRemoved} />}
    </ForCluster>
  );
}
