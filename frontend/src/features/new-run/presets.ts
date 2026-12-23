import type { WorkloadPreset } from "../../api/types";
import type { Change } from "./savedTarget";

/** Offered RPS of each stage of a starting ladder, as multiples of the preset's hint. */
export const LADDER_FACTORS = [1, 2, 4, 8];
/** Each starting stage lasts ten scrapes at a 10 s interval, the least that counts fully. */
export const LADDER_STAGE_DURATION = "100s";

export function presetReference(preset: WorkloadPreset): string {
  return `${preset.name}@${preset.version}`;
}

export type Workload =
  { preset?: string; streaming?: boolean; pool?: { kv_capacity_tokens?: number | null } | null } | undefined;

/** The preset a workload names, from the catalog. */
export function selectedPreset(presets: WorkloadPreset[] | undefined, reference: unknown): WorkloadPreset | undefined {
  return presets?.find((candidate) => presetReference(candidate) === reference);
}

/** A sized preset's pool against a KV cache in tokens, keeping an overflow_factor written by
 * hand; no capacity removes the pool (the preset's own groups then apply). Nothing for a preset
 * that is not sized. */
export function poolChanges(preset: WorkloadPreset | undefined, kvTokens: number | null | undefined): Change[] {
  if (!preset?.pool_sizing) return [];
  if (!kvTokens) return [[["workload", "pool"], undefined]];
  return [
    [["workload", "pool", "groups"], undefined],
    [["workload", "pool", "kv_capacity_tokens"], kvTokens],
  ];
}

type Slos = Record<string, unknown>;

/**
 * The SLOs a preset fills in, in place of the previous preset's: those go, also the ones the new preset does
 * not name. An SLO that is not what the previous preset filled in is the user's, and stays.
 */
function sloChanges(preset: WorkloadPreset, slos: Slos, previous: WorkloadPreset | undefined): Change[] {
  const next: Slos = preset.slos;
  const filled: Slos = previous?.slos ?? {};
  const isUsers = (name: string) => previous !== undefined && slos[name] != null && slos[name] !== filled[name];
  return [...new Set([...Object.keys(filled), ...Object.keys(next)])]
    .filter((name) => !isUsers(name))
    .map((name) => [["slos", name], next[name] ?? undefined]);
}

/**
 * Choosing a preset: the workload becomes the
 * preset's name, with no explicit dataset, api or conversation (a preset is
 * never partly overridden); streaming stays the RunSpec's; the preset's SLOs
 * replace the previous preset's; and an engine the preset cannot run on is
 * swapped for its first one.
 */
export function presetChanges(
  preset: WorkloadPreset,
  workload: Workload,
  engine: string,
  slos: Slos = {},
  previous?: WorkloadPreset,
): Change[] {
  const changes: Change[] = [
    [["workload", "preset"], presetReference(preset)],
    [["workload", "dataset"], undefined],
    [["workload", "conversation"], undefined],
    [["workload", "api"], undefined],
    [["workload", "pool"], undefined],
    [["workload", "streaming"], workload?.streaming ?? true],
    ...sloChanges(preset, slos, previous),
  ];
  if (!preset.engines.includes(engine as WorkloadPreset["engines"][number])) {
    changes.push([["engine", "type"], preset.engines[0]]);
  }
  return changes;
}

/** Customize: the preset's workload written out, so it can be edited; the name goes, so the hash says it is custom. */
export function customizeChanges(preset: WorkloadPreset): Change[] {
  return [
    [["workload", "preset"], undefined],
    [["workload", "pool"], undefined],
    [["workload", "api"], preset.workload.api ?? "chat"],
    [["workload", "dataset"], preset.workload.dataset],
    [["workload", "conversation"], preset.workload.conversation ?? undefined],
  ];
}

export function startingLadder(startRps: number): { rate: number; duration: string }[] {
  return LADDER_FACTORS.map((factor) => ({ rate: startRps * factor, duration: LADDER_STAGE_DURATION }));
}

type RpsHint = WorkloadPreset["rps_hint"][number];

/** Where a GPU class's start rate comes from, in a phrase: the preset's own, or read off the
 * classes it gives by memory bandwidth (servtuner presets does that from its GPU catalog). */
export function hintBasis(hint: RpsHint): string {
  return hint.scaled_from
    ? `read off ${hint.scaled_from} by memory bandwidth: a rough start, which the ladder corrects`
    : "the preset's own rate for this GPU";
}
