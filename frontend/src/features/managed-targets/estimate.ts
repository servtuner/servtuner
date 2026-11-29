import type { FitEstimateRequest } from "../../api/types";
import { buildBody, type FormState } from "./form";

/** The estimate request for what the form holds: the model, where its weights come from, the GPUs. */
export function estimateRequest(state: FormState): FitEstimateRequest | null {
  const model = state.fields.model.trim();
  if (!model) return null;
  const spec = buildBody(state).spec as Record<string, unknown>;
  return {
    model,
    placement: state.placement,
    gpus: state.gpus,
    ...(spec.model_source ? { model_source: spec.model_source as FitEstimateRequest["model_source"] } : {}),
    ...(spec.hf_token ? { hf_token: spec.hf_token as FitEstimateRequest["hf_token"] } : {}),
    ...(state.fields.hostId ? { host_id: state.fields.hostId } : {}),
  };
}
