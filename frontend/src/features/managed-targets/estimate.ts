import type { FitEstimateRequest, KnobDescription } from "../../api/types";
import { overriddenLine } from "../knobs/baseFlags";
import { hfTokenOf, modelSourceOf, parseKeyValues, parseTolerations, type FormState, type ModelServer } from "./form";

// The knobs that set how many GPUs the weights spread over and the longest request, per server
// (bench's knob tables: vllm.tensor_parallel_size, sglang.tp_size, ...).
const SIZE_KNOBS: Record<ModelServer, { tensorParallel: string; context: string }> = {
  vllm: { tensorParallel: "vllm.tensor_parallel_size", context: "vllm.max_model_len" },
  sglang: { tensorParallel: "sglang.tp_size", context: "sglang.context_length" },
};

/** A whole number a base flag line sets for a knob ("--tensor-parallel-size=2", "-tp 2"), if any. */
export function flagNumber(lines: string[], knob: KnobDescription | undefined): number | null {
  if (!knob) return null;
  const line = overriddenLine(lines, knob);
  if (!line) return null;
  const [first = "", second = ""] = line.trim().split(/\s+/);
  const value = first.includes("=") ? first.slice(first.indexOf("=") + 1) : second;
  return /^\d+$/.test(value) && Number(value) > 0 ? Number(value) : null;
}

// A memory quantity, as the api's managed-target spec takes one (spec.QUANTITY), without the
// milli suffix: "64m" is a typo for 64M or 64Mi, never a memory size.
const MEMORY_QUANTITY = /^[0-9]+(\.[0-9]+)?(k|M|G|T|P|E|Ki|Mi|Gi|Ti|Pi|Ei)?$/;

/** The estimate request for what the form holds: the model, where its weights come from, the GPUs,
 * and the tensor-parallel size and context its flags set (read with the knob catalog). On
 * Kubernetes also the container's memory and, for a target with KV offload, its memory tier. */
export function estimateRequest(
  state: FormState,
  catalog: Map<string, KnobDescription> = new Map(),
  memoryTierGb?: number,
): FitEstimateRequest | null {
  const model = state.fields.model.trim();
  if (!model) return null;
  const lines = state.fields.baseFlags.split("\n").filter((line) => line.trim());
  const knobs = SIZE_KNOBS[state.server];
  const tensorParallel = flagNumber(lines, catalog.get(knobs.tensorParallel));
  const context = flagNumber(lines, catalog.get(knobs.context));
  const isKubernetes = state.placement === "kubernetes";
  const source = isKubernetes ? modelSourceOf(state.fields) : undefined;
  const token = isKubernetes ? hfTokenOf(state.fields) : undefined;
  // Where the server may run picks the nodes whose GPUs count; text that does not parse sends none.
  const selector = isKubernetes ? parseKeyValues(state.fields.nodeSelector) : null;
  const tolerations = isKubernetes ? parseTolerations(state.fields.tolerations) : null;
  // The container's memory, checked against the nodes' allocatable memory; text that does not
  // parse is not sent.
  const memory = isKubernetes ? state.fields.memory.trim() : "";
  return {
    model,
    server: state.server,
    placement: state.placement,
    gpus: state.gpus,
    ...(source ? { model_source: source as FitEstimateRequest["model_source"] } : {}),
    ...(token ? { hf_token: token } : {}),
    ...(state.fields.hostId ? { host_id: state.fields.hostId } : {}),
    ...(tensorParallel ? { tensor_parallel_size: tensorParallel } : {}),
    ...(context ? { max_model_len: context } : {}),
    ...(MEMORY_QUANTITY.test(memory) ? { memory } : {}),
    ...(isKubernetes && memoryTierGb ? { kv_offload_memory_tier_gb: memoryTierGb } : {}),
    ...(selector && "pairs" in selector && Object.keys(selector.pairs).length > 0
      ? { node_selector: selector.pairs }
      : {}),
    ...(tolerations && "tolerations" in tolerations && tolerations.tolerations.length > 0
      ? { tolerations: tolerations.tolerations as FitEstimateRequest["tolerations"] }
      : {}),
  };
}
