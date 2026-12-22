import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { describe, expect, it, vi } from "vitest";
import type { FitEstimate, KnobDescription } from "../../api/types";
import { renderApp } from "../../test/render";
import { server, TEST_API_BASE_URL } from "../../test/server";
import { estimateRequest } from "./estimate";
import { initialState } from "./form";

const API = TEST_API_BASE_URL;
const GIB = 1024 ** 3;

const estimate: FitEstimate = {
  readable: true,
  weights_bytes: 16 * GIB,
  max_context: 40960,
  kv_bytes_per_token: 147456,
  context_tokens: 40960,
  gpu_memory_needed_bytes: 22 * GIB,
  gpus_used: 1,
  minimum_cache: "17Gi",
  basis: [],
};

function answer(body: FitEstimate) {
  const sent: unknown[] = [];
  server.use(
    http.post(`${API}/managed-targets/estimate`, async ({ request }) => {
      sent.push(await request.json());
      return HttpResponse.json(body);
    }),
  );
  return sent;
}

async function typeModel(model: string) {
  const user = userEvent.setup();
  await user.type(await screen.findByRole("textbox", { name: /^Model/ }), model);
}

describe("the fit estimate on the managed server form", () => {
  it("reads the tensor-parallel size and context from the flags, by the knob catalog", () => {
    const knob = (name: string, flag: string, aliases: string[] = []) =>
      [name, { name, flag, aliases, negative_flags: [] } as unknown as KnobDescription] as const;
    const catalog = new Map([
      knob("vllm.tensor_parallel_size", "--tensor-parallel-size", ["-tp"]),
      knob("vllm.max_model_len", "--max-model-len"),
    ]);
    const state = initialState();
    state.fields.model = "Qwen/Qwen3-8B";
    state.fields.baseFlags = "-tp 2\n--max-model-len=8192\n--enable-prefix-caching";
    expect(estimateRequest(state, catalog)).toMatchObject({ tensor_parallel_size: 2, max_model_len: 8192 });
    state.fields.baseFlags = "";
    const plain = estimateRequest(state, catalog)!;
    expect(plain).not.toHaveProperty("tensor_parallel_size"); // one GPU unless set
    expect(plain).not.toHaveProperty("max_model_len");
  });

  it("sends the model, where its weights come from and the GPUs", () => {
    const state = initialState();
    expect(estimateRequest(state)).toBeNull(); // no model yet: nothing to read
    state.fields.model = "Qwen/Qwen3-8B";
    state.fields.modelSource = "mirror";
    state.fields.mirrorEndpoint = "http://mirror.internal";
    state.fields.nodeSelector = "nvidia.com/gpu.product=NVIDIA-L4";
    state.fields.tolerations = "- {key: nvidia.com/gpu, operator: Exists, effect: NoSchedule}";
    expect(estimateRequest({ ...state, gpus: 2 })).toMatchObject({
      node_selector: { "nvidia.com/gpu.product": "NVIDIA-L4" },
      tolerations: [{ key: "nvidia.com/gpu", operator: "Exists", effect: "NoSchedule" }],
    });
    expect(estimateRequest({ ...state, gpus: 2 })).toMatchObject({
      model: "Qwen/Qwen3-8B",
      placement: "kubernetes",
      gpus: 2,
      model_source: { kind: "mirror", endpoint: "http://mirror.internal" },
    });
  });

  it("states the least GPU memory the model needs, and a cache too small for it", async () => {
    const sent = answer(estimate);
    renderApp("/managed-targets/new?placement=kubernetes");
    await typeModel("Qwen/Qwen3-8B");
    expect(await screen.findByText(/at least 22 GiB of GPU memory/)).toBeInTheDocument();
    expect(screen.getByText(/one 40,960-token request, plus the server's own overhead/)).toBeInTheDocument();
    await waitFor(() => expect(sent).toHaveLength(1)); // once, after typing stopped
    expect(screen.queryByText(/can't hold the/)).toBeNull(); // 200Gi by default
    expect(screen.queryByText(/^Tight:/)).toBeNull(); // not tight: no line
  });

  it("sets no timer while the form is idle", async () => {
    answer(estimate);
    renderApp("/managed-targets/new?placement=kubernetes");
    await typeModel("Qwen/Qwen3-8B");
    await screen.findByLabelText("Fit estimate");
    const timers = vi.spyOn(window, "setTimeout");
    await new Promise((resolve) => setTimeout(resolve, 1500)); // over two of its 600 ms waits
    const waits = timers.mock.calls.filter(([, delay]) => delay === 600);
    timers.mockRestore();
    expect(waits).toEqual([]);
  });

  it("counts the KV offload tier as it is typed, and says when the memory does not fit", async () => {
    const user = userEvent.setup();
    const sent = answer({
      ...estimate,
      memory_verdict: "does_not_fit",
      memory_reason: "64Gi of memory plus LMCache's 96 GB memory tier is more than any node can give.",
    });
    renderApp("/managed-targets/new?placement=kubernetes");
    await typeModel("Qwen/Qwen3-8B");
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]).not.toHaveProperty("kv_offload_memory_tier_gb");
    await user.click(screen.getByRole("switch", { name: /KV offload with LMCache/ }));
    const tier = screen.getByRole("textbox", { name: /Memory tier \(GB\)/ });
    await user.clear(tier);
    await user.type(tier, "96");
    await waitFor(() => expect(sent.at(-1)).toMatchObject({ kv_offload_memory_tier_gb: 96 }));
    expect(await screen.findByText(/Memory does not fit: .*96 GB memory tier/)).toBeInTheDocument();
    // Kubernetes needs the key's Secret before Save.
    expect(screen.getByText(/Name the Secret holding LMCache's key/)).toBeInTheDocument();
    await user.type(screen.getByRole("textbox", { name: /LMCache key Secret/ }), "lmcache-key");
    expect(screen.queryByText(/Name the Secret holding LMCache's key/)).toBeNull();
    // SGLang has no KV offload: the section goes, and so does the tier from the estimate.
    await user.click(screen.getByRole("radio", { name: "SGLang" }));
    expect(screen.queryByRole("switch", { name: /KV offload/ })).toBeNull();
    await waitFor(() => expect(sent.at(-1)).not.toHaveProperty("kv_offload_memory_tier_gb"));
    await user.clear(screen.getByRole("textbox", { name: /^Image/ }));
    await user.type(screen.getByRole("textbox", { name: /^Image/ }), "lmsysorg/sglang:v0.5.23-runtime");
    expect(screen.getByRole("button", { name: "Save managed server" })).toBeEnabled(); // nothing to turn off
  });

  it("shows the api's refusal of the memory tier under its field, with Advanced left closed", async () => {
    const user = userEvent.setup();
    answer(estimate);
    server.use(
      http.get(`${API}/managed-targets`, () => HttpResponse.json([])),
      http.post(`${API}/managed-targets`, () =>
        HttpResponse.json(
          {
            detail: [
              {
                loc: ["body", "spec", "kubernetes", "kv_offload", "memory_tier_gb"],
                msg: "Input should be less than or equal to 4096",
                type: "less_than_equal",
              },
            ],
          },
          { status: 422 },
        ),
      ),
    );
    renderApp("/managed-targets/new?placement=kubernetes");
    await typeModel("Qwen/Qwen3-8B");
    await user.click(screen.getByRole("switch", { name: /KV offload with LMCache/ }));
    await user.type(screen.getByRole("textbox", { name: /LMCache key Secret/ }), "lmcache-key");
    await user.click(screen.getByRole("button", { name: "Save managed server" }));
    const tier = screen.getByRole("textbox", { name: /Memory tier \(GB\)/ });
    await waitFor(() => expect(tier).toHaveAccessibleDescription(/^Memory tier \(GB\) must be at most 4096/));
    expect(screen.getByRole("button", { name: /^Advanced:/ })).toHaveAttribute("aria-expanded", "false");
  });

  it("warns when a host's GPUs are too small, without blocking Save", async () => {
    answer({
      ...estimate,
      gpu_memory_bytes: 8 * GIB,
      gpu_memory_source: "rtx-box",
      verdict: "does_not_fit",
      basis: ["Weights 16.0 GiB.", "The weights alone are more than the 8.0 GiB of the GPUs used."],
    });
    renderApp("/managed-targets/new?placement=kubernetes");
    await typeModel("Qwen/Qwen3-8B");
    expect(
      await screen.findByText(/Does not fit 1 GPU with 8 GiB \(rtx-box\): The weights alone are more/),
    ).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Save managed server" })).toBeEnabled();
  });

  it("says when it may not fit at full context, and when the cache is too small", async () => {
    const user = userEvent.setup();
    answer({
      ...estimate,
      gpu_memory_bytes: 20 * GIB,
      gpu_memory_source: "rtx-box",
      verdict: "may_not_fit",
      basis: [
        "Weights 16.0 GiB.",
        "The weights fit, but one 40,960-token request's KV cache does not fit after them: some layers keep less than this figure, so the first boot will tell.",
      ],
    });
    renderApp("/managed-targets/new?placement=kubernetes");
    await typeModel("Qwen/Qwen3-8B");
    expect(
      await screen.findByText(/May not fit 1 GPU with 20 GiB \(rtx-box\): The weights fit.*some layers keep less/),
    ).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: /^Advanced/ }));
    const cache = await screen.findByRole("textbox", { name: /^Model cache/ });
    await user.clear(cache);
    await user.type(cache, "10G"); // decimal units count too
    expect(await screen.findByText(/can't hold the model's files: make it at least 17Gi/)).toBeInTheDocument();
  });

  it("marks a fit that leaves less than vLLM's own overhead", async () => {
    const sent = answer({
      ...estimate,
      gpu_memory_bytes: 22.4 * GIB,
      gpu_memory_source: "rtx-box",
      verdict: "fits",
      spare_bytes: 0.4 * GIB,
      is_tight: true,
    });
    renderApp("/managed-targets/new?placement=kubernetes");
    await typeModel("Qwen/Qwen3-8B");
    expect(await screen.findByText(/Tight: that is less than vLLM itself used on the smallest/)).toBeInTheDocument();
    expect(sent[0]).toMatchObject({ server: "vllm" });
  });

  it("says the tight floor is per GPU under tensor parallelism", async () => {
    answer({
      ...estimate,
      gpus_used: 2,
      verdict: "fits",
      spare_bytes: 1.5 * GIB,
      is_tight: true,
      gpu_memory_bytes: 22 * GIB,
      gpu_memory_source: "rtx-box",
    });
    renderApp("/managed-targets/new?placement=kubernetes");
    await typeModel("Qwen/Qwen3-8B");
    expect(await screen.findByText(/vLLM itself used on each GPU/)).toBeInTheDocument();
  });

  it("shows how it is worked out, notes included, on request", async () => {
    const user = userEvent.setup();
    answer({
      ...estimate,
      verdict: "may_not_fit",
      gpu_memory_bytes: 15 * GIB,
      gpu_memory_source: "2 matching node(s), nvidia.com/gpu.memory",
      basis: ["Weights 16.0 GiB.", "The matching nodes mix GPUs (15 to 80 GiB): the scheduler picks one."],
    });
    renderApp("/managed-targets/new?placement=kubernetes");
    await typeModel("Qwen/Qwen3-8B");
    await user.click(await screen.findByRole("button", { name: "How this is worked out" }));
    expect(await screen.findByRole("button", { name: "Hide how this is worked out" })).toBeInTheDocument();
    expect(screen.getAllByText(/The matching nodes mix GPUs/).length).toBeGreaterThan(0);
  });

  it("gives a mixed pool's reason for may not fit, not a sliding window's", async () => {
    answer({
      ...estimate,
      gpu_memory_bytes: 15 * GIB,
      gpu_memory_source: "2 matching node(s), nvidia.com/gpu.memory",
      verdict: "may_not_fit",
      basis: [
        "Weights 16.0 GiB.",
        "It fits the larger matching nodes (79.6 GiB) but not the smaller (15.0 GiB): a node selector for the larger ones makes it certain.",
      ],
    });
    renderApp("/managed-targets/new?placement=kubernetes");
    await typeModel("Qwen/Qwen3-8B");
    expect(await screen.findByText(/May not fit .*: It fits the larger matching nodes/)).toBeInTheDocument();
    expect(screen.queryByText(/some layers keep less/)).toBeNull();
  });

  it("sends a Kubernetes server's memory when it parses, and never a host's", () => {
    const state = initialState();
    state.fields.model = "Qwen/Qwen3-8B";
    expect(estimateRequest(state)).toMatchObject({ memory: "64Gi" });
    state.fields.memory = "lots";
    expect(estimateRequest(state)).not.toHaveProperty("memory");
    state.fields.memory = "64m"; // milli: a typo, never a memory size
    expect(estimateRequest(state)).not.toHaveProperty("memory");
    state.fields.memory = "64Gi";
    expect(estimateRequest({ ...state, placement: "host" })).not.toHaveProperty("memory");
    // An edited target's KV offload tier, on Kubernetes only.
    expect(estimateRequest(state, new Map(), 16)).toMatchObject({ kv_offload_memory_tier_gb: 16 });
    expect(estimateRequest(state)).not.toHaveProperty("kv_offload_memory_tier_gb");
    // A host's tier too (its launcher starts LMCache), but never beside SGLang.
    expect(estimateRequest({ ...state, placement: "host" }, new Map(), 16)).toMatchObject({
      kv_offload_memory_tier_gb: 16,
    });
    expect(estimateRequest({ ...state, server: "sglang" }, new Map(), 16)).not.toHaveProperty(
      "kv_offload_memory_tier_gb",
    );
    // A memory under 1Mi is a typo on the way to a size: the api would refuse it.
    for (const typing of ["64", "100k", "1048575"]) {
      expect(estimateRequest({ ...state, fields: { ...state.fields, memory: typing } })).not.toHaveProperty("memory");
    }
    expect(estimateRequest({ ...state, fields: { ...state.fields, memory: "1Mi" } })).toMatchObject({ memory: "1Mi" });
  });

  it("warns when the container's memory fits no node, beside the GPU fit", async () => {
    answer({
      ...estimate,
      verdict: "fits",
      gpu_memory_bytes: 80 * GIB,
      gpu_memory_source: "1 matching node(s)",
      spare_bytes: 58 * GIB,
      container_memory_bytes: 66 * GIB,
      node_memory_bytes: 64 * GIB,
      memory_verdict: "does_not_fit",
      memory_reason: "The container asks for 66.0 GiB of memory; no matching node can give more than 64.0 GiB.",
    });
    renderApp("/managed-targets/new?placement=kubernetes");
    await typeModel("Qwen/Qwen3-8B");
    expect(
      await screen.findByText(/^Memory does not fit: The container asks for 66.0 GiB of memory/),
    ).toBeInTheDocument();
    expect(screen.getByText(/Fits 1 GPU with 80 GiB/)).toBeInTheDocument();
  });

  it("says why there is no estimate", async () => {
    answer({
      readable: false,
      reason: "The weights are on the claim weights, which only the server's pod mounts.",
      gpus_used: 1,
      basis: [],
    });
    renderApp("/managed-targets/new?placement=kubernetes");
    await typeModel("Qwen/Qwen3-8B");
    expect(
      await screen.findByText(/No estimate: The weights are on the claim weights.*The first boot measures it/),
    ).toBeInTheDocument();
  });

  it("still warns about memory when the model cannot be read", async () => {
    answer({
      readable: false,
      reason: "This install is offline.",
      gpus_used: 1,
      memory_verdict: "may_not_fit",
      memory_reason: "The container's 96.0 GiB of memory fits the larger matching nodes.",
      basis: [],
    });
    renderApp("/managed-targets/new?placement=kubernetes");
    await typeModel("Qwen/Qwen3-8B");
    expect(await screen.findByText(/^Memory may not fit: The container's 96.0 GiB/)).toBeInTheDocument();
  });
});
