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
function missedSlo(result: SloResult): string {
  const name = SLO_NAMES[result.slo];
  if (result.observed == null) return `${name} had too few samples to measure`;
  const format = result.slo === "max_error_rate" ? formatPercent : formatSeconds;
  return `${name} was ${format(result.observed)}, over its ${format(result.threshold)} SLO`;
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
    const missed = (stage.slo_results ?? []).filter((result) => !result.is_met).map(missedSlo);
    return missed.length > 0
      ? `stage ${stage.stage_index}: ${missed.join(", ")}`
      : `stage ${stage.stage_index} met them`;
  });
  return reasons.length > 0 ? reasons.join("; ") : "the run has no stages";
}
