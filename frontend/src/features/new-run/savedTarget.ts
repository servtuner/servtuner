import { type Document, isCollection, parseDocument } from "yaml";
import type { RunDefaults, SavedTarget } from "../../api/types";

type Path = (string | number)[];
/** A change to the RunSpec document: the value at a path, or undefined to remove it. */
export type Change = [Path, unknown];

/** text with changes applied (a value of undefined or "" deletes), or unchanged when it does not
 * parse; the changes may depend on the document as it then is. */
export function withChanges(text: string, changesOf: (document: Document) => Change[]): string {
  const next = parseDocument(text);
  if (next.errors.length > 0) return text;
  const changes = changesOf(next);
  if (changes.length === 0) return text;
  for (const [path, value] of changes) {
    if (value === undefined || value === "") {
      if (next.hasIn(path)) next.deleteIn(path); // nothing there is nothing to delete
      continue;
    }
    // A value on the way that is not a map or list (a bare `pool:`) cannot hold the path: it goes.
    for (let depth = 1; depth < path.length; depth++) {
      const prefix = path.slice(0, depth);
      if (next.hasIn(prefix) && !isCollection(next.getIn(prefix))) next.deleteIn(prefix);
    }
    next.setIn(path, value);
  }
  return next.toString();
}

/** Runs made from a saved target carry its id here (api targets.TARGET_LABEL). */
export const TARGET_LABEL = "servtuner.target";

/**
 * What picking a saved target writes into the RunSpec: its target block, its label, and its
 * prices (its hardware is in the target, its price blocks in analysis). Both prices are written
 * every time, so none of the target picked before stays: one without an hourly price has the price
 * book's, as a new run does, and one without token prices has none.
 */
export function savedTargetChanges(picked: SavedTarget, defaults: Partial<RunDefaults> | undefined): Change[] {
  const prices = picked.run_analysis;
  return [
    [["target"], picked.run_target],
    [["labels", TARGET_LABEL], picked.id],
    [["analysis", "infra_pricing"], prices?.infra_pricing ?? defaults?.infra_pricing],
    [["analysis", "token_pricing"], prices?.token_pricing],
  ];
}
