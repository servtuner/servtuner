import type { AnalysisResult } from "../../api/types";

/** A run with nothing to chart: no stage completed a request (every request failed, or none was sent). */
export function hasNoCompletedRequests(analysis: AnalysisResult | null | undefined): boolean {
  if (!analysis || analysis.stages.length === 0) return false;
  return analysis.stages.every((stage) => stage.requests - stage.errors <= 0);
}

/** Why a run measured nothing usable: its first run-level quality issue, else its first stage's. */
export function qualityReason(analysis: AnalysisResult | null | undefined): string | undefined {
  const quality = analysis?.quality;
  return quality?.issues?.[0]?.message ?? quality?.stages?.flatMap((stage) => stage.issues ?? [])[0]?.message;
}
