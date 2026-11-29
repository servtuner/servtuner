import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { describe, expect, it } from "vitest";
import type { FitEstimate } from "../../api/types";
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
  gpu_memory_needed_bytes: 22 * GIB,
  gpus: 1,
  minimum_cache: "16Gi",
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
  it("sends the model, where its weights come from and the GPUs", () => {
    const state = initialState();
    expect(estimateRequest(state)).toBeNull(); // no model yet: nothing to read
    state.fields.model = "Qwen/Qwen3-8B";
    state.fields.modelSource = "mirror";
    state.fields.mirrorEndpoint = "http://mirror.internal";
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
    expect(screen.queryByText(/can't hold the weights/)).toBeNull(); // 200Gi by default
  });

  it("warns when a host's GPUs are too small, without blocking Save", async () => {
    answer({ ...estimate, gpu_memory_bytes: 8 * GIB, gpu_memory_source: "rtx-box", fits: false });
    renderApp("/managed-targets/new?placement=kubernetes");
    await typeModel("Qwen/Qwen3-8B");
    expect(await screen.findByText(/Does not fit 1 GPU with 8 GiB \(rtx-box\)/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Save managed server" })).toBeEnabled();
  });

  it("says why there is no estimate", async () => {
    answer({
      readable: false,
      reason: "The weights are on the claim weights, which only the server's pod mounts.",
      gpus: 1,
      basis: [],
    });
    renderApp("/managed-targets/new?placement=kubernetes");
    await typeModel("Qwen/Qwen3-8B");
    expect(
      await screen.findByText(/No estimate: The weights are on the claim weights.*The first boot measures it/),
    ).toBeInTheDocument();
  });
});
