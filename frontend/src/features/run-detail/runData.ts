import type { AnalysisResult } from "../../api/types";

/** A run with nothing to chart: no stage completed a request (every request failed, or none was sent). */
export function hasNoCompletedRequests(analysis: AnalysisResult | null | undefined): boolean {
  if (!analysis || analysis.stages.length === 0) return false;
  return analysis.stages.every((stage) => stage.requests - stage.errors <= 0);
}

type QualityIssueCode = NonNullable<AnalysisResult["quality"]["issues"]>[number]["code"];

/** Issues that make a stage's numbers less certain but never exclude it on their own. */
const NOT_EXCLUDING: ReadonlySet<QualityIssueCode> = new Set(["low_resolution", "insufficient_samples"]);

/**
 * Why a run measured nothing usable: what excluded its stages (every request failed, the target
 * changed), before any run-level warning, which may exclude nothing; else its first issue.
 */
export function qualityReason(analysis: AnalysisResult | null | undefined): string | undefined {
  const quality = analysis?.quality;
  const stageIssues = quality?.stages?.flatMap((stage) => (stage.is_excluded ? (stage.issues ?? []) : [])) ?? [];
  return (
    stageIssues.find((issue) => !NOT_EXCLUDING.has(issue.code))?.message ??
    quality?.issues?.[0]?.message ??
    quality?.stages?.flatMap((stage) => stage.issues ?? [])[0]?.message
  );
}

/**
 * Every quality issue of a run, run-level first, then each stage's prefixed with its stage index;
 * a message several stages share reads once ("Stages 0, 1, 2: …").
 */
export function qualityIssueLines(analysis: AnalysisResult | null | undefined): string[] {
  const quality = analysis?.quality;
  const stagesOf = new Map<string, number[]>();
  for (const stage of quality?.stages ?? [])
    for (const issue of stage.issues ?? [])
      stagesOf.set(issue.message, [...(stagesOf.get(issue.message) ?? []), stage.stage_index]);
  return [
    ...new Set((quality?.issues ?? []).map((issue) => issue.message)),
    ...[...stagesOf].map(
      ([message, stages]) => `${stages.length === 1 ? "Stage" : "Stages"} ${stages.join(", ")}: ${message}`,
    ),
  ];
}
