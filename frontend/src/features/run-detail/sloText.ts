import type { AnalysisResult } from "../../api/types";
import { formatPercent, formatSeconds } from "../../components/format";

export type SloMax = NonNullable<AnalysisResult["capacity"]["slo_max"]>;

// How the overview names the SLO that ended the ladder.
export const SLO_NAMES: Record<NonNullable<SloMax["limiting_slo"]>, string> = {
  ttft_p95: "TTFT p95",
  e2e_p95: "E2E p95",
  itl_p95: "ITL p95",
  max_error_rate: "the error rate",
};

type SloResult = NonNullable<AnalysisResult["stages"][number]["slo_results"]>[number];

/** An SLO result as people read it: "TTFT p95 620 ms, over its 500 ms SLO". */
function missedSlo(result: SloResult, failed: boolean): string {
  const name = SLO_NAMES[result.slo];
  if (result.observed == null) return `${name} had too few ${failed ? "successful " : ""}samples to measure`;
  const format = result.slo === "max_error_rate" ? formatPercent : formatSeconds;
  return `${name} was ${format(result.observed)}, over its ${format(result.threshold)} SLO`;
}

/** Whether the analysis judged any SLO: a stage lists a result for each one the run sets. */
export function setsNoSlo(analysis: AnalysisResult): boolean {
  return analysis.stages.length > 0 && analysis.stages.every((stage) => (stage.slo_results ?? []).length === 0);
}

/**
 * Why no stage held every SLO, stage by stage: an invalid stage says what made it so, a valid one
 * the SLO it missed. "Stage 0: TTFT p95 was 620 ms, over its 500 ms SLO; stage 1 is not valid: …"
 */
export function noSloMaxReason(analysis: AnalysisResult): string {
  const quality = new Map((analysis.quality?.stages ?? []).map((stage) => [stage.stage_index, stage]));
  const reasons = analysis.stages.map((stage) => {
    const stageQuality = quality.get(stage.stage_index);
    if (stageQuality && !stageQuality.is_valid) {
      const issue = stageQuality.issues?.[0]?.message;
      return `stage ${stage.stage_index} is not valid${issue ? ` (${issue})` : ""}`;
    }
    // Failed requests are not counted, so a stage with too many reads as too few samples: name the failures first.
    const errorRate = stage.requests > 0 ? stage.errors / stage.requests : 0;
    const failed = analysis.error_rate_bound != null && errorRate > analysis.error_rate_bound;
    const missedResults = (stage.slo_results ?? []).filter((result) => !result.is_met);
    // A missed max_error_rate SLO is the bound itself, so it names the failures: it leads instead of a second mention.
    const errorSlo = failed ? missedResults.find((result) => result.slo === "max_error_rate") : undefined;
    const missed = [...(errorSlo ? [errorSlo] : []), ...missedResults.filter((result) => result !== errorSlo)].map(
      (result) => missedSlo(result, failed),
    );
    if (failed && !errorSlo) missed.unshift(`${formatPercent(errorRate)} of requests failed`);
    return missed.length > 0
      ? `stage ${stage.stage_index}: ${missed.join(", ")}`
      : `stage ${stage.stage_index} met them`;
  });
  return reasons.length > 0 ? reasons.join("; ") : "the run has no stages";
}
