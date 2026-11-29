import { QueryClient } from "@tanstack/react-query";
import { ApiError } from "./client";

// TanStack Query's default: a failed query is tried three times in all, with backoff.
const MAX_FAILURES = 3;

/** Retry what can heal (a network error, a 5xx), never what cannot: a 4xx answer (a missing
 * experiment, a refusal) shows at once instead of after seconds of spinning. */
export function shouldRetry(failureCount: number, error: unknown): boolean {
  if (error instanceof ApiError && error.status >= 400 && error.status < 500) return false;
  return failureCount < MAX_FAILURES;
}

export function createQueryClient(): QueryClient {
  return new QueryClient({ defaultOptions: { queries: { retry: shouldRetry } } });
}
