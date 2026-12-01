// Server paging for long lists: the API's cursor pages as one growing list.
// Sorting and filtering are parameters of the request, never done here.

import { keepPreviousData, useInfiniteQuery } from "@tanstack/react-query";

export interface Page<T> {
  items: T[];
  nextCursor?: string;
}

export type FetchPage<T> = (cursor: string | undefined, signal: AbortSignal) => Promise<Page<T>>;

/**
 * The pages of one list, loaded one after another as the viewer scrolls.
 * While a new sort or filter loads, the previous rows stay, so the table does
 * not empty and fill again.
 */
export function useServerPages<T>(queryKey: readonly unknown[], fetchPage: FetchPage<T>, enabled = true) {
  const q = useInfiniteQuery({
    queryKey: [...queryKey, "pages"],
    queryFn: ({ pageParam, signal }) => fetchPage(pageParam, signal),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (last: Page<T>) => last.nextCursor,
    placeholderData: keepPreviousData,
    enabled,
  });
  const rows = q.data?.pages.flatMap((p) => p.items) ?? [];
  return { ...q, rows };
}
