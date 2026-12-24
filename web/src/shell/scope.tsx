// The menu of the scope in the top bar: the whole fleet, or one cluster
// found by any part of its name (the list's search, on the server). Loaded
// when the menu first opens.

import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { Link } from "react-router";

import { getListClustersQueryOptions } from "../api/gen/minosd";
import { agentWord, healthTone, healthWord, lastKnown, viewState } from "../lib/tone";
import { useNow } from "../lib/useNow";
import { StateBadge } from "../ui/page";
import { MidName } from "../ui/names";

const SHOWN = 12;

export default function ScopeList({ current, onPick }: { current?: string; onPick(): void }) {
  const [text, setText] = useState("");
  const now = useNow();
  const q = text.trim();
  const list = useQuery({
    ...getListClustersQueryOptions({ pageSize: SHOWN, sort: "name", ...(q ? { q } : {}) }),
    placeholderData: keepPreviousData,
    staleTime: 30_000,
  });
  return (
    <>
      <Link to="/" aria-current={current ? undefined : "true"} onClick={onPick}>
        All clusters
      </Link>
      <input
        className="filter plain"
        type="search"
        aria-label="Find a cluster"
        placeholder="Find a cluster"
        value={text}
        onChange={(e) => setText(e.target.value)}
        autoFocus
      />
      {list.data?.items.map((c) => (
        <Link key={c.id} to={`/clusters/${c.id}`} aria-current={c.id === current ? "true" : undefined} onClick={onPick}>
          <MidName name={c.name} />
          <StateBadge
            tone={c.observed ? healthTone(c.observed.health) : "off"}
            word={c.observed ? healthWord(c.observed.health) : agentWord(c.attachment.state)}
            known={c.observed ? lastKnown(viewState(c.attachment), c.attachment.lastSeenAt, now) : undefined}
          />
        </Link>
      ))}
      {list.data && list.data.items.length === 0 && <p className="dim">No matching clusters</p>}
      {list.data?.nextCursor && <p className="dim">Type to find more clusters</p>}
      {list.isError && <p className="dim">Couldn't load clusters</p>}
    </>
  );
}
