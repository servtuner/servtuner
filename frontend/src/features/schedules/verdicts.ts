import { plural } from "../../components/format";
import { NO_USABLE_RESULT } from "../../api/runStatus";
import type { Verdict } from "../../api/types";

// How each verdict of api/schedules.py reads on screen.
export const VERDICT_META: Record<Verdict, { label: string; color: string }> = {
  regressed: { label: "Regressed", color: "red" },
  improved: { label: "Improved", color: "teal" },
  steady: { label: "Steady", color: "gray" },
  baseline: { label: "Baseline", color: "blue" },
  pending: { label: "Running", color: "yellow" },
  failed: { label: "Failed", color: "orange" },
  unusable: { label: NO_USABLE_RESULT, color: "orange" },
  unmeasured: { label: "No SLO-max", color: "gray" },
  no_baseline: { label: "No baseline", color: "gray" },
};

/** "every 24 hours", "every 7 days" */
export function describeInterval(hours: number): string {
  const HOURS_PER_DAY = 24;
  if (hours % HOURS_PER_DAY === 0) {
    const days = hours / HOURS_PER_DAY;
    return days === 1 ? "every day" : `every ${days} days`;
  }
  return hours === 1 ? "every hour" : `every ${hours} hours`;
}

/** The schedule's runs at a glance: "3 runs; 1 regressed, 1 no usable result." */
export function describeRuns(verdicts: Verdict[]): string {
  const flagged = (["regressed", "unusable", "failed"] as const)
    .map((verdict) => [verdicts.filter((each) => each === verdict).length, VERDICT_META[verdict].label] as const)
    .filter(([count]) => count > 0)
    .map(([count, label]) => `${count} ${label.toLowerCase()}`);
  return `${plural(verdicts.length, "run")}; ${flagged.length > 0 ? flagged.join(", ") : "no regressions"}.`;
}
