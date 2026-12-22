import { QueryClient } from "@tanstack/react-query";
import { ApiError } from "./client";

// TanStack Query's default: up to three retries after the first failure (four tries), with backoff.
const MAX_RETRIES = 3;
// The 4xx answers that can heal by themselves: a request timeout and rate limiting.
const RETRIED_CLIENT_ERRORS = new Set([408, 429]);

/** Retry what can heal (a network error, a 5xx, a timeout, rate limiting), never what cannot:
 * any other 4xx answer (a missing experiment, a refusal) shows at once instead of after seconds
 * of spinning. */
export function shouldRetry(failureCount: number, error: unknown): boolean {
  if (isPermanentError(error)) return false;
  return failureCount < MAX_RETRIES;
}

/** An answer that won't change by trying again: a 4xx other than a timeout or rate limiting (a deleted object, a
 * refusal). A page shows it even over data it loaded before; any other failed refetch keeps the page. */
export function isPermanentError(error: unknown): boolean {
  return (
    error instanceof ApiError && error.status >= 400 && error.status < 500 && !RETRIED_CLIENT_ERRORS.has(error.status)
  );
}

export function createQueryClient(): QueryClient {
  return new QueryClient({ defaultOptions: { queries: { retry: shouldRetry } } });
}

/** The parts of a query's state that say what a page shows when it fails. */
export interface QueryState {
  data: unknown;
  error: Error | null;
  isError: boolean;
  isLoadingError: boolean;
  isRefetchError: boolean;
}

/** The query's error replaces its content: the first load failed, or the answer is permanent. */
export function failedToLoad(query: QueryState): boolean {
  return query.isLoadingError || (query.isError && isPermanentError(query.error));
}

/** A background refresh failed in a way that can heal: the content stays as last loaded, with a notice. */
export function failedToRefresh(query: QueryState): boolean {
  return query.isRefetchError && !isPermanentError(query.error);
}

/** The query has content to show: it loaded, or it keeps what it loaded over a refresh that failed. */
export function showsData<T extends QueryState>(query: T): query is T & { data: NonNullable<T["data"]> } {
  return query.data !== undefined && query.data !== null && !failedToLoad(query);
}

/** Whether a form that starts from the query's answer must still wait. The form keeps its own copy, so an answer
 * that arrives later is lost: it waits for one read since the page opened, not a cached one being read again. */
export function awaitsAnswer(query: {
  isPending: boolean;
  isFetching: boolean;
  isFetchedAfterMount: boolean;
}): boolean {
  return query.isPending || (query.isFetching && !query.isFetchedAfterMount);
}
