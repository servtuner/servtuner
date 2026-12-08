import { useMemo } from "react";
import { useKnobsByName } from "../../api/hooks";
import {
  KV_OFFLOAD_KNOB,
  KV_OFFLOAD_PLACEMENT_KNOB,
  KV_OFFLOAD_STORAGE_KNOB,
  LMCACHE_PLACEMENT_LABEL,
} from "../../api/kvOffload";
import type { KnobDescription } from "../../api/types";
import { displayValue, type KnobValue } from "./knobValues";

/** How a knob reads to people: the catalog's label and value spelling, the flag for hover. A knob
 * the catalog lacks (bifrost.*, or before GET /knobs answers) reads as its name. */
export type KnobText = {
  label: (name: string) => string;
  flag: (name: string) => string;
  value: (name: string, value: unknown) => string;
};

// Values that read better as words than as their spelling: LMCache's placement, "In a sidecar" for sidecar.
const VALUE_LABELS = new Map<string, Map<string, string>>([
  [KV_OFFLOAD_PLACEMENT_KNOB.name, new Map(Object.entries(LMCACHE_PLACEMENT_LABEL))],
]);

export function knobTextOf(catalog: Map<string, KnobDescription>): KnobText {
  return {
    label: (name) => catalog.get(name)?.label ?? name,
    flag: (name) => catalog.get(name)?.flag || name,
    value: (name, value) =>
      VALUE_LABELS.get(name)?.get(String(value)) ??
      (value === undefined
        ? "unset"
        : typeof value === "object" && value !== null
          ? JSON.stringify(value)
          : displayValue({ name, value: value as KnobValue | null }, catalog.get(name))),
  };
}

/** Knob text for vLLM's knobs and LMCache's (their names never collide: lmcache.*), kv_offload, and the storage
 * tiers and placement a comparison varies. */
export function useKnobText(): KnobText {
  const { catalog: vllm } = useKnobsByName();
  const { catalog: lmcache } = useKnobsByName("lmcache");
  return useMemo(
    () =>
      knobTextOf(
        new Map([
          ...vllm,
          ...lmcache,
          [KV_OFFLOAD_KNOB.name, KV_OFFLOAD_KNOB],
          [KV_OFFLOAD_STORAGE_KNOB.name, KV_OFFLOAD_STORAGE_KNOB],
          [KV_OFFLOAD_PLACEMENT_KNOB.name, KV_OFFLOAD_PLACEMENT_KNOB],
        ]),
      ),
    [vllm, lmcache],
  );
}

/** Knob values as "Max sequences 128, Prefix caching on", for the given names (else all). */
export function describeKnobs(text: KnobText, knobs: Record<string, unknown>, names?: string[]): string {
  const shown = names && names.length > 0 ? names : Object.keys(knobs);
  return shown.map((name) => `${text.label(name)} ${text.value(name, knobs[name])}`).join(", ") || "no knobs";
}
