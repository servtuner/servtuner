import { describe, expect, it } from "vitest";
import { degradedAnalysis } from "../../test/bundles";
import { hasNoCompletedRequests, qualityReason } from "./runData";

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
