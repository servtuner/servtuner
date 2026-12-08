import { describe, expect, it } from "vitest";
import { estimateHow, formatObjectiveRange, type Estimate } from "./objectives";

describe("estimateHow", () => {
  const measured: Estimate = {
    value: 16.96,
    ci_low: 0,
    ci_high: 34.24,
    method: "repeats",
    samples: 2,
    floors_left_out: 0,
    is_lower_bound: false,
    is_upper_bound: false,
  };

  it("says how many floors an estimate left out beside its sample count", () => {
    expect(estimateHow({ ...measured, floors_left_out: 1 })).toBe(
      "mean of 2 runs, Student t 95% interval; 1 floor left out (an SLO-max at the ladder's top, at or below the measured runs' mean)",
    );
    expect(estimateHow({ ...measured, floors_left_out: 2 })).toContain("; 2 floors left out");
  });

  it("says nothing of floors when none was left out", () => {
    expect(estimateHow(measured)).toBe("mean of 2 runs, Student t 95% interval");
    expect(estimateHow({ ...measured, samples: 3, is_lower_bound: true })).toBe(
      "mean of 3 runs, Student t 95% interval. A lower bound: some run never failed its SLOs.",
    );
  });
});

describe("formatObjectiveRange", () => {
  it("writes a time interval's unit once, after both ends", () => {
    expect(formatObjectiveRange("p95_ttft_at_target_rps", 0.401, 0.458)).toBe("401–458 ms");
    expect(formatObjectiveRange("p95_ttft_at_target_rps", 1.2, 1.5)).toBe("1.2–1.5 s");
  });

  it("leaves rates per end", () => {
    expect(formatObjectiveRange("slo_max_rps", 318, 342)).toBe("318–342");
  });
});
