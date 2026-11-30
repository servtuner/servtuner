import { describe, expect, it } from "vitest";
import { secondsAsDuration, slosFromQuery } from "./slos";

describe("a plan's SLOs from a link", () => {
  it("writes seconds as a duration the planner reads", () => {
    expect(secondsAsDuration(0.5)).toBe("500ms");
    expect(secondsAsDuration(0.05)).toBe("50ms");
    expect(secondsAsDuration(1)).toBe("1s");
    expect(secondsAsDuration(2.5)).toBe("2.5s");
  });

  it("reads ?slos=, leaving out names it does not know and values that are not numbers", () => {
    expect(slosFromQuery("ttft_p95:500ms,e2e_p95: 2s,max_error_rate:0.05,ttft_p99:1s")).toEqual({
      ttft_p95: "500ms",
      e2e_p95: "2s",
      max_error_rate: 0.05,
    });
    expect(slosFromQuery("max_error_rate:lots,itl_p95:")).toEqual({});
  });
});
