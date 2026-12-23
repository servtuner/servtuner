import { isSeq, parseDocument, stringify } from "yaml";
import { goDurationSeconds } from "../../components/format";
import { LADDER_FACTORS } from "../new-run/presets";
import type { ManagedTarget, SearchSpaceTemplate } from "../../api/types";

/** What a starting space is matched on: a saved managed server, or one about to be added. */
export type SpaceFit = {
  spec: {
    placement?: ManagedTarget["spec"]["placement"];
    server?: ManagedTarget["spec"]["server"];
    gpus?: number;
    kv_offload?: unknown;
  };
};

/** Whether a starting space tunes the target's server: the first deploy refuses another server's knobs. A space
 * that names no servers is vLLM's. */
function tunesServerOf(template: SearchSpaceTemplate, target: SpaceFit): boolean {
  return (template.fits.servers ?? ["vllm"]).includes(target.spec.server ?? "vllm");
}

/** Whether a starting space suits the target: its server, its placement, KV offload (a space with
 * LMCache's knobs for a target with it, only), and a Kubernetes target's GPUs. */
export function fitsTarget(template: SearchSpaceTemplate, target: SpaceFit): boolean {
  const { fits } = template;
  if (Boolean(fits.kv_offload) !== Boolean(target.spec.kv_offload)) return false;
  if (!tunesServerOf(template, target)) return false;
  if (!fits.placements.includes(target.spec.placement ?? "kubernetes")) return false;
  if (target.spec.placement === "host") return true; // a host declares no GPU count
  const gpus = target.spec.gpus ?? 0;
  return (fits.min_gpus == null || gpus >= fits.min_gpus) && (fits.max_gpus == null || gpus <= fits.max_gpus);
}

/** The templates of the target's server, those that fit it first, each group in the catalog's order. */
export function rankForTarget(templates: SearchSpaceTemplate[], target: SpaceFit | undefined) {
  if (!target) return { fitting: [], others: templates };
  const ofServer = templates.filter((template) => tunesServerOf(template, target));
  return {
    fitting: ofServer.filter((template) => fitsTarget(template, target)),
    others: ofServer.filter((template) => !fitsTarget(template, target)),
  };
}

/** The space to start from when none fits the target: the first of the others whose KV offload
 * matches it, since the api refuses LMCache's knobs on a target without kv_offload. */
export function fallbackSpace(others: SearchSpaceTemplate[], target: SpaceFit | undefined) {
  const offloaded = Boolean(target?.spec.kv_offload);
  return others.find((template) => Boolean(template.fits.kv_offload) === offloaded);
}

/** Said beside fallbackSpace's answer. */
export const NO_SPACE_FITS = "No starting space is made for this server's setup, so this is the closest one.";

export const templateKey = (template: SearchSpaceTemplate) => `${template.name}@${template.version}`;

/** The search space box's text for a template: where it came from, then its space as YAML. */
export function templateText(template: SearchSpaceTemplate): string {
  return `# Starting space ${templateKey(template)}: ${template.title}. Edit freely; servtuner propose checks it.\n${stringify(template.space)}`;
}

// Start near half the measured SLO-max, then up to just past it, where the knee is.
const MEASURED_PROBE_FACTORS = [0.5, 0.75, 1, 1.25];

const roundRate = (rps: number) => Math.max(0.1, Math.round(rps * 10) / 10);

/** Probe rates around a target's measured SLO-max for the preset (the measurement comes first). */
export function measuredProbeRates(sloMaxRps: number): number[] {
  return MEASURED_PROBE_FACTORS.map((factor) => roundRate(sloMaxRps * factor));
}

/** Probe rates from a preset's hand-written hint: its start rate, doubling (New run's ladder). */
export function hintProbeRates(startRps: number): number[] {
  return LADDER_FACTORS.map((factor) => roundRate(startRps * factor));
}

/** The space text with ladder.probe_rps set, its comments and other edits kept. */
export function withProbeRates(text: string, rates: number[]): string {
  const document = parseDocument(text);
  if (document.errors.length > 0) return text;
  document.setIn(["ladder", "probe_rps"], document.createNode(rates, { flow: true }));
  return document.toString();
}

/** The space text with its objective set, its comments and other edits kept. */
export function withObjective(text: string, objective: string): string {
  const document = parseDocument(text);
  if (document.errors.length > 0) return text;
  document.set("objective", objective);
  return document.toString();
}

// bench's sample rule (analyze/aggregate/bootstrap.go): a stage judges a p95 SLO only with at
// least this many requests; a session's SLOs are all p95.
const P95_MIN_REQUESTS = 200;
/** The api's stage_duration when the form leaves it empty. */
export const DEFAULT_STAGE_DURATION = "100s";

/**
 * Why the probe ladder could judge too little, or null: no probe stage reaches the requests a
 * p95 needs, or only the top one of several does, so if it misses the SLOs no stage can count as meeting
 * them (servtuner propose then ends the session). Null when the space sets no probe rates.
 */
export function shortStageWarning(spaceText: string, stageDuration: string): string | null {
  const duration = stageDuration.trim() || DEFAULT_STAGE_DURATION;
  const seconds = goDurationSeconds(duration);
  const rates = parseDocument(spaceText).getIn(["ladder", "probe_rps"]);
  const probe = isSeq(rates)
    ? (rates.toJSON() as unknown[]).filter((rate): rate is number => typeof rate === "number")
    : [];
  if (seconds === null || probe.length === 0) return null;
  const [top = 0, next = top] = [...probe].sort((a, b) => b - a);
  const judged = probe.filter((rate) => rate * seconds >= P95_MIN_REQUESTS).length;
  // Two judged stages, or the only stage a one-rate ladder has: lengthening cannot help more.
  if (judged >= Math.min(2, probe.length)) return null;
  const needed = (rate: number) => `${Math.ceil(P95_MIN_REQUESTS / rate)}s`;
  return judged === 0
    ? `At ${duration} a stage, no probe stage reaches the ${P95_MIN_REQUESTS} requests a p95 needs, so no SLO can be judged. Lengthen the stages to at least ${needed(next)}, or raise the probe rates.`
    : `At ${duration} a stage, only the ${top} RPS stage reaches the ${P95_MIN_REQUESTS} requests a p95 needs: if it misses the SLOs, no stage can count as meeting them. Lengthen the stages to at least ${needed(next)}, or raise the probe rates.`;
}
