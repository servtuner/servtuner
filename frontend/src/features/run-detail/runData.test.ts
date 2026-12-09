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
    analysis.quality.stages = [];
    expect(qualityReason(analysis)).toBe("no Prometheus data");
  });

  it("names what excluded the stages before a run-level warning", () => {
    const analysis = structuredClone(degradedAnalysis);
    analysis.quality.issues = [{ code: "low_resolution", message: "warmup 5s is shorter than 30s" }];
    analysis.quality.stages = [0, 1].map((stage_index) => ({
      stage_index,
      is_valid: false,
      is_client_bound: false,
      is_excluded: true,
      issues: [
        { code: "low_resolution" as const, message: "stage shorter than 10 scrape intervals" },
        { code: "no_successful_requests" as const, message: `all requests of stage ${stage_index} failed` },
      ],
    }));
    expect(qualityReason(analysis)).toBe("all requests of stage 0 failed");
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
