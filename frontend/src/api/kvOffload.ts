import type { components } from "./schema";
import type { KnobDescription } from "./types";

// kv_offload's two values (the api's KV_OFFLOAD_ON and KV_OFFLOAD_OFF): LMCache, or none.
export const KV_OFFLOAD_ON = "lmcache";
export const KV_OFFLOAD_OFF = "none";

// Where LMCache runs beside a Kubernetes vLLM (kv_offload.placement): in vLLM's own container, or in a
// container of its own in vLLM's pod, sharing vLLM's GPUs. Absent on a stored spec: container.
export type LMCachePlacement = components["schemas"]["KvOffloadSpec"]["placement"];
export const LMCACHE_PLACEMENT_LABEL: Record<LMCachePlacement, string> = {
  container: "In vLLM's container",
  sidecar: "In a sidecar",
};
// The container a sidecar's LMCache runs in, as a log choice names it.
export const LMCACHE_SIDECAR_LABEL = "LMCache sidecar";

// The structural knob that turns a configuration's KV offload layer on or off (bench target.KnobKVOffload,
// the api's KV_OFFLOAD_KNOB): no server's catalog has it, as it picks whether LMCache runs at all.
export const KV_OFFLOAD_KNOB: KnobDescription = {
  name: "kv_offload",
  label: "KV offload",
  flag: "kv_offload",
  kind: "choice",
  choices: [KV_OFFLOAD_ON, KV_OFFLOAD_OFF],
  default: KV_OFFLOAD_ON,
  group: "LMCache",
  help: "lmcache runs the target's LMCache server beside vLLM; none runs the same vLLM without it, the A/B that answers whether offload helps.",
  built_in: true,
  tuned_as_range: false,
  aliases: [],
  negative_flags: [],
};

// bench's pseudo knob for the storage tiers LMCache's frontend reported (compare's kvOffloadStorageKnob): their
// types in cascade order, comma-joined, or none. It names configurations in a comparison; no knob sets it, so no
// catalog has it and nothing edits it.
export const KV_OFFLOAD_STORAGE_KNOB: KnobDescription = {
  ...KV_OFFLOAD_KNOB,
  name: "kv_offload.storage_tiers",
  label: "Storage tiers",
  flag: "kv_offload.storage_tiers",
  kind: "text",
  choices: null,
  default: null,
  help: "The storage tiers LMCache's frontend reported, below its memory tier.",
};

// bench's pseudo knob for where LMCache's server ran beside vLLM (compare's kvOffloadPlacementKnob), as the snapshot
// found it or the RunSpec stated it: the same LMCache in each placement is two configurations in a comparison.
export const KV_OFFLOAD_PLACEMENT_KNOB: KnobDescription = {
  ...KV_OFFLOAD_KNOB,
  name: "kv_offload.placement",
  label: "LMCache placement",
  flag: "kv_offload.placement",
  choices: ["container", "sidecar"],
  default: null,
  help: "Where LMCache's server ran: container, a second process in vLLM's own container; sidecar, a container of its own in vLLM's pod.",
};

// LMCache's knobs (servtuner knobs --server lmcache): its server flags and connector settings.
const LMCACHE_KNOB_PREFIX = "lmcache.";

/** A knob of the KV offload layer beside the server: LMCache's, or kv_offload, which turns it on or off. */
export const isLMCacheKnob = (name: string) => name === KV_OFFLOAD_KNOB.name || name.startsWith(LMCACHE_KNOB_PREFIX);
