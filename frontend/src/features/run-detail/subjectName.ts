// Advice that is no knob or resource, whose name the reader would not find anywhere: say it in words.
const ADVICE_NAMES: Record<string, string> = {
  client_errors: "Failed requests",
  gpu_underutilized: "GPU underused",
  histogram_buckets: "Histogram buckets",
  kv_offload: "KV offload",
  vllm_logging: "vLLM logging",
};

/** A recommendation's subject as the page names it: knobs and resources keep their own names. */
export const subjectName = (name: string) => ADVICE_NAMES[name] ?? name;
