// The remove wizard's fold: what detach removes and what stays, from the
// generated inventory, which the wizard reads with its commands.

import type { Inventory } from "../lib/inventory";
import { Remains } from "./parts";

/** What detach removes and what stays, from the same inventory. */
export function GoesAndStays({ inventory }: { inventory: Inventory }) {
  const byAttach = inventory.objects.filter((o) => o.by === "attach");
  // What attach or the manage switch creates outside its namespace, in another one or in none (a
  // ClusterRole): deleting the namespace does not take it.
  const outside = byAttach.filter((o) => o.kind !== "Namespace" && o.namespace !== inventory.namespace);
  return (
    <details className="fold">
      <summary>What goes and what stays</summary>
      <div className="in">
        <table className="inv" aria-label="What goes and what stays">
          <tbody>
            <tr>
              <th scope="row">Goes</th>
              <td>
                what attach made in <code>{inventory.namespace}</code>; the Talos setting; the namespace, if nothing of yours is in it
              </td>
            </tr>
            {outside.length > 0 && (
              <tr>
                <th scope="row">Goes too</th>
                <td>
                  <ul className="ls">
                    {outside.map((o) => (
                      <li key={o.ref}>
                        {o.ref}
                        {o.why.startsWith("in the manage mode") && <span className="dim"> · manage only</span>}
                      </li>
                    ))}
                  </ul>
                </td>
              </tr>
            )}
            <tr>
              <th scope="row">Stays</th>
              <td>
                made by Talos, removed by nothing:
                <Remains inventory={inventory} />
              </td>
            </tr>
            <tr>
              <th scope="row">In the hub</th>
              <td>the cluster, as detached, until you remove it</td>
            </tr>
          </tbody>
        </table>
      </div>
    </details>
  );
}
