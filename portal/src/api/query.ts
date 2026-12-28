import {
  notifyManager,
  type Query,
  QueryCache,
  QueryClient,
  type QueryKey,
  type UseQueryOptions,
  useQuery,
} from "@tanstack/react-query";
import { ApiError } from "./client.ts";
import { session } from "./session.ts";

declare module "@tanstack/react-query" {
  interface Register {
    queryMeta: {
      /** Tells if something in the data runs now. Then the page reads more often. */
      runs?: (data: never) => boolean;
      /** true: load() does not read it. Its page reads it when it opens and after a change. */
      own?: boolean;
    };
  }
}

// The components hear of new data at once, so a part that waits for load() finds the new page.
notifyManager.setScheduler(queueMicrotask);

/** signOutPage forgets all data of the broker and shows the sign-in form. */
export function signOutPage(error = "") {
  session.set({ status: "out", error });
  client.clear();
}

const lastErrors = new WeakMap<Query, Error>();

export const client: QueryClient = new QueryClient({
  queryCache: new QueryCache({
    onError: (e, query) => {
      lastErrors.set(query as Query, e);
      if (e instanceof ApiError && e.status === 401) signOutPage();
    },
  }),
  defaultOptions: {
    // The broker is on this computer: a browser with no internet can reach it.
    queries: { retry: false, networkMode: "always", staleTime: 0, refetchOnReconnect: false },
  },
});

/**
 * useRead is useQuery with an error that stays until the next answer. TanStack Query
 * forgets the error of a query with no data at the start of the next read: the page would
 * lose its text for each read. first is true before the first answer, good or bad.
 */
export function useRead<T>(options: UseQueryOptions<T, Error, T, QueryKey>) {
  const { data, error, dataUpdatedAt } = useQuery(options);
  const query = client.getQueryCache().find({ queryKey: options.queryKey, exact: true });
  const last = data === undefined && query ? lastErrors.get(query) : null;
  const now = error || last || null;
  return { data, error: now, first: data === undefined && !now, dataUpdatedAt };
}

/** pollTime is the time to the next read: short while a step or a task on this page runs. */
export const pollTime = () =>
  client
    .getQueryCache()
    .findAll({ type: "active" })
    .some((q) => q.state.data !== undefined && q.meta?.runs?.(q.state.data as never))
    ? 2000
    : 5000;

/**
 * load reads the data of the open page again. Its promise ends after a read that
 * started after the call: an answer to an older read can have the old state, and it
 * does not count.
 */
export const load = () => client.refetchQueries({ type: "active", predicate: (q) => !q.meta?.own });
/** reload reads one kind of data again, also when load() does not. */
export const reload = (...key: string[]) => client.refetchQueries({ type: "active", queryKey: key });
