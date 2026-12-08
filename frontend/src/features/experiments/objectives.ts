import { describeKnobs, type KnobText } from "../knobs/knobText";
import type { Comparison, ObjectiveName } from "../../api/types";
import { formatNumber, formatSeconds, formatSecondsRange, formatUsd, plural } from "../../components/format";

// Plain names for the comparison objectives.
export const OBJECTIVE_LABELS: Record<ObjectiveName, string> = {
  slo_max_rps: "SLO-max RPS",
  slo_rps_per_replica: "SLO RPS per replica",
  slo_rps_per_core: "SLO RPS per CPU core",
  slo_rps_per_gpu: "SLO RPS per GPU",
  tokens_per_s_per_gpu: "Output tokens/s per GPU",
  p95_ttft_at_target_rps: "p95 TTFT at the target RPS",
  infra_cost_per_1k_requests: "Infrastructure cost per 1k requests",
  infra_cost_per_1m_output_tokens: "Infrastructure cost per 1M output tokens",
  cost_per_1k_requests: "Token cost per 1k requests",
  cost_per_1m_output_tokens: "Token cost per 1M output tokens",
};

type Configuration = Comparison["configurations"][number];
export type Estimate = Configuration["objectives"][number]["estimate"];

export function estimateOf(configuration: Configuration, objective: ObjectiveName): Estimate | undefined {
  return configuration.objectives.find((entry) => entry.objective === objective)?.estimate;
}

/**
 * How an estimate was found, for its tooltip: the method and what it pooled, the floors it left out
 * (runs that never failed their SLOs, at or below the measured runs' mean), and whether it is a bound.
 * A run that never failed its SLOs is censored: better than measured, so a lower bound when more is
 * better and an upper bound for a cost per unit.
 */
export function estimateHow(estimate: Estimate): string {
  let how =
    estimate.method === "repeats"
      ? `mean of ${estimate.samples} runs, Student t 95% interval`
      : estimate.method === "bootstrap"
        ? `bootstrap 95% interval over ${estimate.samples} requests`
        : "one run: no interval";
  if (estimate.floors_left_out > 0)
    how += `; ${plural(estimate.floors_left_out, "floor")} left out (an SLO-max at the ladder's top, at or below the measured runs' mean)`;
  if (estimate.is_lower_bound) return `${how}. A lower bound: some run never failed its SLOs.`;
  if (estimate.is_upper_bound)
    return `${how}. An upper bound: some run never failed its SLOs, so the cost may be lower.`;
  return how;
}

// The objectives measured in seconds, written as times.
const isTimeObjective = (objective: ObjectiveName) => objective === "p95_ttft_at_target_rps";

export function formatObjective(objective: ObjectiveName, value: number | null | undefined): string {
  if (isTimeObjective(objective)) return formatSeconds(value);
  if (objective.startsWith("infra_cost_") || objective.startsWith("cost_")) return formatUsd(value);
  return formatNumber(value);
}

/** An estimate's interval: a time once, after both ends ("401–458 ms"), as on the run page; other objectives per end. */
export function formatObjectiveRange(objective: ObjectiveName, low: number, high: number): string {
  if (isTimeObjective(objective)) return formatSecondsRange(low, high);
  return `${formatObjective(objective, low)}–${formatObjective(objective, high)}`;
}

/** A configuration's name for charts and tables: its varied knobs' values ("Max sequences 128"). */
export function knobLabel(text: KnobText, knobs: Record<string, unknown>, varied: string[]): string {
  return describeKnobs(text, knobs, varied);
}
