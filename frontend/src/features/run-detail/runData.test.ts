import { describe, expect, it } from "vitest";
import { degradedAnalysis } from "../../test/bundles";
import type { AnalysisResult } from "../../api/types";
import { hasNoCompletedRequests, qualityIssueLines, qualityReason } from "./runData";

describe("a run with nothing to chart", () => {
  it("is one whose stages completed no request, failed requests included", () => {
    expect(hasNoCompletedRequests(degradedAnalysis)).toBe(false);
    const failed = structuredClone(degradedAnalysis);
    for (const stage of failed.stages) Object.assign(stage, { requests: 10, errors: 10 });
    expect(hasNoCompletedRequests(failed)).toBe(true);
    expect(hasNoCompletedRequests(null)).toBe(false); // not analysed yet: the tabs say so themselves
  });

  it("names a reason from the run's quality issues", () => {
    const analysis = structuredClone(degradedAnalysis);
    analysis.quality.issues = [{ code: "catalog_missing", message: "no Prometheus data" }];
    expect(qualityReason(analysis)).toBe("no Prometheus data");
  });
});

describe("qualityIssueLines", () => {
  it("reads a message several stages share once, after the run's own", () => {
    const issue = (message: string) => ({ code: "low_resolution" as const, message });
    const analysis = {
      quality: {
        issues: [issue("dcgm was not collected")],
        stages: [0, 1, 2].map((stage_index) => ({
          stage_index,
          is_valid: true,
          issues: [
            issue("stage shorter than 10 scrape intervals"),
            ...(stage_index === 2 ? [issue("send lag grew")] : []),
          ],
        })),
      },
    } as unknown as AnalysisResult;
    expect(qualityIssueLines(analysis)).toEqual([
      "dcgm was not collected",
      "Stages 0, 1, 2: stage shorter than 10 scrape intervals",
      "Stage 2: send lag grew",
    ]);
  });
});
