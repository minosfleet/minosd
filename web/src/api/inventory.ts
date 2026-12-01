// The attach inventory as data: the wizards read the generated file
// (src/lib/attach-inventory.gen.json) when they open, as a file of the
// console's own build, the way they read the API. It is not part of their
// scripts: it is data, like an answer of the hub.

import { useQuery } from "@tanstack/react-query";

import url from "../lib/attach-inventory.gen.json?url";
import type { Inventory } from "../lib/inventory";

async function fetchInventory(signal: AbortSignal): Promise<Inventory> {
  const res = await fetch(url, { signal, credentials: "same-origin", headers: { Accept: "application/json" } });
  if (!res.ok) {
    throw new Error(`the console's inventory file answered ${res.status}`);
  }
  return (await res.json()) as Inventory;
}

/** The inventory, read once per page: it is the same for every cluster and changes only with the build. */
export function useInventory() {
  return useQuery({ queryKey: ["console", "attach-inventory"], queryFn: ({ signal }) => fetchInventory(signal), staleTime: Infinity, gcTime: Infinity });
}
