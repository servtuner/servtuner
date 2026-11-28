import type { SavedTarget } from "../../api/types";

type Path = (string | number)[];
/** A change to the RunSpec document: the value at a path, or undefined to remove it. */
export type Change = [Path, unknown];

/** Runs made from a saved target carry its id here (api targets.TARGET_LABEL). */
export const TARGET_LABEL = "servtuner.target";

/**
 * What picking a saved target writes into the RunSpec: its target block, its label, and its
 * prices (its hardware is in the target, its price blocks in analysis).
 */
export function savedTargetChanges(picked: SavedTarget): Change[] {
  const prices = picked.run_analysis ?? {};
  return [
    [["target"], picked.run_target],
    [["labels", TARGET_LABEL], picked.id],
    ...(["infra_pricing", "token_pricing"] as const)
      .filter((name) => prices[name] !== undefined)
      .map((name): Change => [["analysis", name], prices[name]]),
  ];
}
