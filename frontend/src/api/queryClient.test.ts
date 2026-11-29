import { describe, expect, it } from "vitest";
import { ApiError } from "./client";
import { shouldRetry } from "./queryClient";

describe("query retries", () => {
  it("never retries an answer that cannot change, such as a missing experiment", () => {
    for (const status of [400, 401, 403, 404, 409, 422]) expect(shouldRetry(0, new ApiError(status, "/x"))).toBe(false);
  });

  it("retries a timeout and rate limiting, which can heal", () => {
    expect(shouldRetry(0, new ApiError(408, "/x"))).toBe(true);
    expect(shouldRetry(0, new ApiError(429, "/x"))).toBe(true);
  });

  it("retries a network error or a 5xx, up to three retries", () => {
    expect(shouldRetry(0, new TypeError("Failed to fetch"))).toBe(true);
    expect(shouldRetry(2, new ApiError(503, "/x"))).toBe(true);
    expect(shouldRetry(3, new ApiError(503, "/x"))).toBe(false);
  });
});
