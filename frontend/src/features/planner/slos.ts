import type { AnalysisResult, PlanRequest } from "../../api/types";

type Slos = PlanRequest["slos"];

// The SLOs a run can carry, and so a plan can start from (the RunSpec's slos).
const DURATION_SLOS = ["ttft_p95", "e2e_p95", "itl_p95"] as const;
const SECONDS_PER_MILLISECOND = 1e-3;

/** Seconds as a Go duration the planner reads: "500ms" below a second, else "2s" or "1.5s". */
export function secondsAsDuration(seconds: number): string {
  if (seconds < 1) return `${Number((seconds / SECONDS_PER_MILLISECOND).toPrecision(6))}ms`;
  return `${Number(seconds.toPrecision(6))}s`;
}

/** The run's own SLOs, from the thresholds its analysis checked each stage against. */
export function slosFromAnalysis(analysis: AnalysisResult): Slos {
  const slos: Slos = {};
  for (const result of analysis.stages[0]?.slo_results ?? []) {
    if (result.slo === "max_error_rate") slos.max_error_rate = result.threshold;
    else slos[result.slo] = secondsAsDuration(result.threshold);
  }
  return slos;
}

/** ?slos=ttft_p95:500ms,max_error_rate:0.05 as a plan's SLOs; unknown names are left out. */
export function slosFromQuery(text: string): Slos {
  const slos: Slos = {};
  for (const pair of text.split(",")) {
    const [name = "", value = ""] = pair.split(":").map((part) => part.trim());
    if (!value) continue;
    if (name === "max_error_rate" && Number.isFinite(Number(value))) slos.max_error_rate = Number(value);
    else if ((DURATION_SLOS as readonly string[]).includes(name)) slos[name as (typeof DURATION_SLOS)[number]] = value;
  }
  return slos;
}
