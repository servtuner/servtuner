import { describe, expect, it } from "vitest";
import type { AnalysisResult } from "../../api/types";
import { noSloMaxReason } from "./sloText";

describe("noSloMaxReason", () => {
  it("says, stage by stage, which SLO each missed or why it is not valid", () => {
    const analysis = {
      stages: [
        {
          stage_index: 0,
          slo_results: [
            { slo: "ttft_p95", threshold: 0.5, observed: 0.62, is_met: false },
            { slo: "itl_p95", threshold: 0.05, observed: null, is_met: false },
          ],
        },
        { stage_index: 1, slo_results: [] },
      ],
      quality: {
        stages: [
          { stage_index: 0, is_valid: true },
          { stage_index: 1, is_valid: false, issues: [{ message: "the client fell behind" }] },
        ],
      },
    } as unknown as AnalysisResult;
    expect(noSloMaxReason(analysis)).toBe(
      "stage 0: TTFT p95 was 620 ms, over its 500 ms SLO, ITL p95 had too few samples to measure; " +
        "stage 1 is not valid (the client fell behind)",
    );
  });

  describe("with failed requests", () => {
    const withErrors = (errors: number, bound?: number) =>
      ({
        error_rate_bound: bound,
        stages: [
          {
            stage_index: 0,
            requests: 120,
            errors,
            slo_results: [{ slo: "ttft_p95", threshold: 0.5, observed: null, is_met: false }],
          },
        ],
        quality: { stages: [{ stage_index: 0, is_valid: true }] },
      }) as unknown as AnalysisResult;

    it("names the failures first when they are above the run's bound", () => {
      expect(noSloMaxReason(withErrors(60, 0.01))).toBe(
        "stage 0: 50% of requests failed, TTFT p95 had too few successful samples to measure",
      );
    });

    it("leads with a missed error rate SLO, in bench's order last, instead of repeating it", () => {
      const analysis = withErrors(60, 0.01);
      analysis.stages[0]!.slo_results!.push({
        slo: "max_error_rate",
        threshold: 0.01,
        observed: 0.5,
        is_met: false,
      });
      expect(noSloMaxReason(analysis)).toBe(
        "stage 0: the error rate was 50%, over its 1% SLO, TTFT p95 had too few successful samples to measure",
      );
    });

    it("reads as before when the failures are within the bound", () => {
      expect(noSloMaxReason(withErrors(1, 0.01))).toBe("stage 0: TTFT p95 had too few samples to measure");
    });

    it("reads as before with no failures, or an analysis that carries no bound", () => {
      expect(noSloMaxReason(withErrors(0, 0.01))).toBe("stage 0: TTFT p95 had too few samples to measure");
      expect(noSloMaxReason(withErrors(60))).toBe("stage 0: TTFT p95 had too few samples to measure");
    });
  });
});
