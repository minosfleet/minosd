// The console's one query client: its retry rule, and what a 401 means.

import { MutationCache, QueryCache, QueryClient } from "@tanstack/react-query";

import { ApiError } from "./fetcher";
import { getGetMeQueryKey } from "./gen/minosd";

/**
 * How long after a read failed a part of the screen that mounts with the same
 * read takes the failure as its answer. Without it the part starts the read
 * again, and a screen that draws nothing while the read is on its way takes
 * the part away and brings it back when the read fails, without end. A
 * screen opened later than this reads again.
 */
const JUST_FAILED = 5_000;

/**
 * A new client. A 401 of any read or write but GET /me means the session
 * has ended: GET /me is asked again, and the console shows the sign-in when
 * it says so too. A burst of 401s (the screen's reads and the top bar's)
 * asks it once while it is in flight.
 */
export function newQueryClient(): QueryClient {
  const me = getGetMeQueryKey();
  const onError = (err: unknown, key?: readonly unknown[]) => {
    if (err instanceof ApiError && err.status === 401 && key?.[0] !== me[0]) {
      // Several reads refused at once ask once: a GET /me in flight is not started again.
      void client.invalidateQueries({ queryKey: me }, { cancelRefetch: false });
    }
  };
  const client: QueryClient = new QueryClient({
    queryCache: new QueryCache({ onError: (err, query) => onError(err, query.queryKey) }),
    mutationCache: new MutationCache({ onError: (err) => onError(err) }),
    defaultOptions: {
      queries: {
        // Live updates mark data stale; there is no polling.
        staleTime: 30_000,
        refetchOnWindowFocus: false,
        retryOnMount: (query) => Date.now() - query.state.errorUpdatedAt > JUST_FAILED,
        // A refusal (4xx) is not retried; a failure of the hub is, twice.
        retry: (n, err) => !(err instanceof ApiError && err.status < 500) && n < 2,
      },
    },
  });
  return client;
}
