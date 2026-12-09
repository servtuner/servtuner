import { describe, expect, it } from "vitest";
import { peakFromSloMax, secondsAsDuration, slosFromQuery } from "./slos";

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

describe("a plan's peak from a run", () => {
  it("is what one server holds with 20% headroom, rounded down to three digits", () => {
    expect(peakFromSloMax(21.966666666666665)).toBe(17.5); // 17.57: rounding up would need two servers
    expect(peakFromSloMax(100)).toBe(80);
    expect(peakFromSloMax(1234.5)).toBe(987);
  });
});
