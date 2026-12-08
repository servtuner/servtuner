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
});
