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
