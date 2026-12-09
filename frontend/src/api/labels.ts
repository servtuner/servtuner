import { isMap, parseDocument } from "yaml";

// Run labels the api sets, read by the UI to link a run to what made it. The api owns the
// names: managed_targets.MANAGED_TARGET_RUN_LABEL and tuning.SESSION_LABEL.

/** A run of a managed server (Benchmark, or a tuning session): the target's id, lower case. */
export const MANAGED_TARGET_RUN_LABEL = "servtuner.managed-target";
/** Its name beside the id (managed_targets.MANAGED_TARGET_NAME_LABEL), for after it is deleted. */
export const MANAGED_TARGET_NAME_LABEL = "servtuner.managed-target-name";
/** A run a tuning session started: the session's id, lower case. */
export const TUNING_SESSION_LABEL = "servtuner.dev/tuning-session";
/** The prefix of every label a tuning session sets (the session, and servtuner propose's config and ladder). */
const TUNING_LABEL_PREFIX = "servtuner.dev/tuning-";

/** Labels carry ULIDs in lower case; ULIDs are case-insensitive and the routes use upper case. */
export const idFromLabel = (value: string | undefined) => value?.toUpperCase();

/**
 * A session run's spec as the start of a new run or schedule: without the session's labels and
 * its experiment, so the copy neither joins the session nor is ranked among its runs. Any other
 * spec comes back unchanged, comments and all.
 */
export function withoutSessionProvenance(specYaml: string): string {
  const document = parseDocument(specYaml);
  const labels = document.get("labels");
  if (!isMap(labels) || !labels.has(TUNING_SESSION_LABEL)) return specYaml;
  for (const pair of [...labels.items]) {
    if (String(pair.key).startsWith(TUNING_LABEL_PREFIX)) labels.delete(pair.key);
  }
  document.delete("experiment");
  return document.toString();
}
