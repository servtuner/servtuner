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
  const isClientError = error instanceof ApiError && error.status >= 400 && error.status < 500;
  if (isClientError && !RETRIED_CLIENT_ERRORS.has(error.status)) return false;
  return failureCount < MAX_RETRIES;
}

export function createQueryClient(): QueryClient {
  return new QueryClient({ defaultOptions: { queries: { retry: shouldRetry } } });
}
