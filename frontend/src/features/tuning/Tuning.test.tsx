import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { describe, expect, it } from "vitest";
import type { ManagedTarget, TuningSession, TuningSessionCreate } from "../../api/types";
import { searchSpaces } from "../../test/bundles";
import { managedTarget as target, succeededRun } from "../../test/fixtures";
import { signedInAs } from "../../test/auth";
import { renderApp } from "../../test/render";
import { server, TEST_API_BASE_URL } from "../../test/server";

const API = TEST_API_BASE_URL;

const session: TuningSession = {
  id: "01JSESSION0000000000000000A",
  managed_target_id: target.id,
  status: "awaiting_approval",
  experiment: "tune-qwen-00000a",
  request: {
    managed_target_id: target.id,
    preset: "chat-short@1",
    streaming: true,
    slos: { ttft_p95: "500ms" },
    space: {},
    budget: { max_runs: 40, max_hours: 8 },
    mode: "manual",
    stage_duration: "90s",
    warmup: "30s",
    experiment: null,
    pool: null,
    reuse_from: [],
  },
  step: {
    phase: "approval",
    proposed: { action: "boot_probe", config_id: "c-0000aaaa" },
  },
  boot_results: [],
  history: [],
  runs_started: 0,
  created_at: "2026-11-23T10:00:00Z",
  updated_at: "2026-11-23T10:00:00Z",
};

const done: TuningSession = {
  ...session,
  status: "done",
  step: null,
  runs_started: 6,
  history: [
    {
      action: "boot_probe",
      config_id: "c-0000aaaa",
      knobs: { "vllm.tensor_parallel_size": 1 },
      rationale: { kind: "feasibility", text: "boot with no load" },
      boot_result: {
        outcome: "infeasible",
        reason: "no-kv-blocks: no memory left for KV cache blocks",
      },
    },
    {
      action: "run",
      config_id: "c-0000bbbb",
      knobs: { "vllm.tensor_parallel_size": 2 },
      rationale: { kind: "baseline", text: "first run" },
      run_ids: ["r1", "r2", "r3"],
    },
  ],
  outcome: {
    outcome: "converged",
    recommendation: {
      command: "vllm serve Qwen/Qwen3-32B --tensor-parallel-size=2",
      knobs: { "vllm.tensor_parallel_size": 2 },
      confirmed: true,
      evidence: { confidence: "high", is_significant: true },
      infeasible: [{ knobs: { "vllm.tensor_parallel_size": 1 }, outcome: "infeasible" }],
      notes: ["vllm.gpu_memory_utilization=0.95 booted with the same KV cache as vllm.gpu_memory_utilization=0.75"],
      kv_sizing: { bound: "memory", kv_cache_gib: 3.89, requested_gib: 6 },
      measured_for: {
        model: "Qwen/Qwen3-32B",
        image: "vllm/vllm-openai:v0.34.0",
        gpus: 2,
        preset: "chat-short@1",
        slos: { ttft_p95: "500ms" },
      },
      resources: {
        gpus: 2,
        shm_size: "8Gi",
        cpu: { request: "2500m" },
        memory: { request: "20Gi", limit: "26Gi" },
        confidence: "medium",
        sized_from: ["r1", "r2"],
        reason: null,
      },
      deployment_patch: { spec: { template: { spec: { containers: [{ name: "vllm", args: [] }] } } } },
      summary_markdown: "## Tuned configuration (confirmed, high confidence)\n",
    },
  },
};

describe("for a viewer", () => {
  it("disables approving, cancelling and starting a session, saying why", async () => {
    signedInAs("viewer");
    server.use(http.get(`${API}/tuning-sessions/:id`, () => HttpResponse.json(session)));
    const { unmount } = renderApp(`/tuning/${session.id}`);
    for (const name of ["Run this step", "Cancel session"]) {
      const button = await screen.findByRole("button", { name });
      expect(button).toBeDisabled();
      expect(button).toHaveAttribute("title", "Not available to you as a viewer");
    }
    unmount();
    renderApp("/tuning/new");
    const start = await screen.findByRole("button", { name: "Start session" });
    expect(start).toBeDisabled();
    expect(start).toHaveAttribute("title", "Not available to you as a viewer");
  });
});

describe("a cancelled session", () => {
  it("says Cancelled, skips the alert that repeats it, and points to the run it started", async () => {
    const cancelled: TuningSession = {
      ...session,
      status: "cancelled",
      step: null,
      runs_started: 1,
      history: [],
      outcome: { outcome: "cancelled", reason: "cancelled" },
    };
    server.use(http.get(`${API}/tuning-sessions/:id`, () => HttpResponse.json(cancelled)));
    renderApp(`/tuning/${cancelled.id}`);
    expect(await screen.findByText(/Cancelled\. 1 of 40 runs used/)).toBeInTheDocument();
    expect(screen.queryByText(/Finished/)).toBeNull();
    expect(screen.queryByRole("alert", { name: "Ended" })).toBeNull();
    expect(screen.getByText(/No step finished\. The run it started is in/)).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "its experiment" })).toBeInTheDocument();
  });
});

describe("tuning", () => {
  it("lists sessions with their managed target", async () => {
    server.use(
      http.get(`${API}/tuning-sessions`, () => HttpResponse.json([done])),
      http.get(`${API}/managed-targets`, () => HttpResponse.json([target])),
    );
    renderApp("/tuning");
    const row = (await screen.findByRole("link", { name: done.experiment })).closest("tr")!;
    expect(within(row).getByText("Done")).toBeInTheDocument();
    expect(within(row).getByText("qwen")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "New session" })).not.toHaveAttribute("data-disabled");
  });

  it("sends a user with no managed server to add one first", async () => {
    server.use(
      http.get(`${API}/tuning-sessions`, () => HttpResponse.json([])),
      http.get(`${API}/managed-targets`, () => HttpResponse.json([])),
    );
    renderApp("/tuning");
    expect(await screen.findByRole("link", { name: "add one first" })).toHaveAttribute("href", "/managed-targets");
    const newSession = screen.getByRole("button", { name: "New session" });
    expect(newSession).toBeDisabled();
    expect(newSession).toHaveAttribute("title", "Add a managed server first");
  });

  it("disables adding a host and New session for a viewer, saying why", async () => {
    signedInAs("viewer");
    server.use(http.get(`${API}/managed-targets`, () => HttpResponse.json([target])));
    renderApp("/tuning");
    for (const name of ["Add a host server", "New session"]) {
      const button = await screen.findByRole("button", { name });
      expect(button).toBeDisabled();
      expect(button).toHaveAttribute("title", "Not available to you as a viewer");
    }
    expect(screen.queryByRole("link", { name: "Tune a model" })).toBeNull();
  });

  it("adds a vLLM host from Tuning and comes back to tune it", async () => {
    const user = userEvent.setup();
    const host = { ...target, id: "01JMANAGEDHOST000000000000A", name: "rtx" };
    let saved = false;
    server.use(
      http.get(`${API}/tuning-sessions`, () => HttpResponse.json([])),
      http.get(`${API}/managed-targets`, () => HttpResponse.json(saved ? [host] : [])),
      http.post(`${API}/managed-targets`, () => {
        saved = true;
        return HttpResponse.json(host, { status: 201 });
      }),
    );
    const { router } = renderApp("/tuning");
    await user.click(await screen.findByRole("link", { name: "Add a host server" }));
    // The form opens in host mode: the launcher's fields, not the image.
    expect(await screen.findByLabelText(/^Launcher URL/)).toBeInTheDocument();
    expect(screen.queryByLabelText(/^Image/)).toBeNull();
    await user.type(screen.getByLabelText(/^Name(?!space)/), "rtx");
    await user.type(screen.getByLabelText(/^Model/), "Qwen/Qwen2.5-0.5B-Instruct");
    await user.type(screen.getByLabelText(/^Launcher URL/), "http://gpu-host.localtest.me:9123");
    await user.click(screen.getByRole("button", { name: "Save and tune it" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/tuning/new"));
    expect(router.state.location.search).toBe(`?target=${host.id}`);
    await waitFor(() =>
      expect(screen.getByRole("combobox", { name: /^Managed server/ })).toHaveValue("rtx (Qwen/Qwen3-32B)"),
    );
  });

  it("starts from the only server and the first preset, with its SLOs", async () => {
    server.use(http.get(`${API}/managed-targets`, () => HttpResponse.json([target])));
    renderApp("/tuning/new");
    const picked = (await screen.findByRole("combobox", { name: /^Managed server/ })) as HTMLInputElement;
    await waitFor(() => expect(picked.value).toMatch(/^qwen /));
    expect(screen.getByRole("combobox", { name: /^Workload preset/ })).toHaveValue("chat-short@1");
    expect(screen.getByLabelText("TTFT p95")).toHaveValue("500ms");
    expect(screen.queryByText(/^To start,/)).toBeNull();
  });

  it("says what is missing when Start session can't start", async () => {
    server.use(http.get(`${API}/managed-targets`, () => HttpResponse.json([])));
    renderApp("/tuning/new");
    expect(await screen.findByText("To start, choose a managed server.")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Start session" })).toBeDisabled();
  });

  it("starts a session with the preset's SLOs and opens it", async () => {
    let created: TuningSessionCreate | undefined;
    server.use(
      http.get(`${API}/managed-targets`, () => HttpResponse.json([target])),
      http.post(`${API}/tuning-sessions`, async ({ request }) => {
        created = (await request.json()) as TuningSessionCreate;
        return HttpResponse.json(session, { status: 201 });
      }),
      http.get(`${API}/tuning-sessions/:id`, () => HttpResponse.json(session)),
    );
    const { router } = renderApp("/tuning/new");
    await userEvent.click(await screen.findByRole("combobox", { name: /^Managed server/ }));
    await userEvent.click(await screen.findByRole("option", { name: /qwen/, hidden: true }));
    const presets = screen.getByRole("combobox", { name: /^Workload preset/ });
    await waitFor(() => expect(presets).toBeEnabled());
    await userEvent.click(presets);
    await userEvent.click(
      await screen.findByRole("option", {
        name: "rag-prefill@1",
        hidden: true,
      }),
    );
    expect(screen.getByLabelText("TTFT p95")).toHaveValue("2s");
    await userEvent.click(screen.getByText("Wait for my approval"));
    // A quick check: short stages and warmup.
    await userEvent.type(screen.getByRole("textbox", { name: /^Stage duration/ }), "30s");
    await userEvent.type(screen.getByRole("textbox", { name: /^Warmup/ }), "15s");
    const maxHours = screen.getByRole("textbox", { name: "Max hours" });
    await userEvent.clear(maxHours);
    expect(screen.getByText("To start, set the max hours.")).toBeInTheDocument();
    const maxRuns = screen.getByRole("textbox", { name: "Max runs" });
    await userEvent.clear(maxRuns);
    expect(maxRuns).toHaveValue("");
    expect(screen.getByText("To start, set the max runs and set the max hours.")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Start session" })).toBeDisabled();
    await userEvent.type(maxRuns, "25");
    await userEvent.type(maxHours, "0.5");
    expect(maxHours).toHaveValue("0.5");
    await userEvent.click(screen.getByRole("button", { name: "Start session" }));
    await waitFor(() => expect(router.state.location.pathname).toBe(`/tuning/${session.id}`));
    expect(created).toMatchObject({
      managed_target_id: target.id,
      preset: "rag-prefill@1",
      slos: { ttft_p95: "2s", itl_p95: "60ms" },
      mode: "manual",
      budget: { max_runs: 25, max_hours: 0.5 },
      stage_duration: "30s",
      warmup: "15s",
    });
    // No fixture space fits a 2-GPU target, so the first of the catalog starts it.
    expect(created?.space).toEqual(searchSpaces[0]!.space);
  });

  it("starts from a space that fits the target, kept until the user picks another", async () => {
    const user = userEvent.setup();
    const oneGpu = { ...target, spec: { ...target.spec, gpus: 1 } } as ManagedTarget;
    server.use(http.get(`${API}/managed-targets`, () => HttpResponse.json([oneGpu])));
    renderApp(`/tuning/new?target=${oneGpu.id}`);
    const startFrom = await screen.findByRole("combobox", { name: /^Start from/ });
    await waitFor(() => expect(startFrom).toHaveValue("One GPU"));
    // Its knobs as chips; the YAML on request.
    const tuned = await screen.findByRole("list", { name: "Tuned knobs" });
    await waitFor(() => expect(tuned).toHaveTextContent("Max sequences 16–512"));
    await user.click(screen.getByRole("button", { name: "Edit as YAML" }));
    const space = screen.getByRole("textbox", { name: /^Search space/ });
    expect((space as HTMLTextAreaElement).value).toContain("Starting space single-gpu@1");
    await user.click(startFrom);
    expect(await screen.findByText("Fits qwen")).toBeInTheDocument();
    expect(screen.getByText("Other starting spaces")).toBeInTheDocument();
    // An edit stays; picking another start replaces it.
    await user.clear(space);
    await user.type(space, "objective: slo_max_rps");
    expect(space).toHaveValue("objective: slo_max_rps");
    await user.click(startFrom);
    await user.click(await screen.findByRole("option", { name: searchSpaces[1]!.title, hidden: true }));
    expect((space as HTMLTextAreaElement).value).toContain("Starting space host-scheduler@1");
  });

  it("offers LMCache's knobs, grouped apart from vLLM's, for a server with KV offload", async () => {
    const user = userEvent.setup();
    const offloaded = {
      ...target,
      spec: { ...target.spec, gpus: 1, kv_offload: { kind: "lmcache", memory_tier_gb: 16 } },
    } as ManagedTarget;
    // A slice of servtuner's LMCache starting space (schema/search-spaces/lmcache-offload.v1.yaml).
    const lmcacheSpace = {
      ...searchSpaces[0]!,
      name: "lmcache-offload",
      title: "One GPU with LMCache KV offload",
      fits: { placements: ["kubernetes"], min_gpus: 1, max_gpus: 1, kv_offload: true },
      space: {
        min_concurrency: 16,
        knobs: [
          { name: "kv_offload", tier: "structural", values: ["lmcache", "none"], default: "lmcache" },
          { name: "lmcache.l1_size_gb", tier: "scheduler", min: 4, max: 64, default: 16 },
          { name: "lmcache.mp.lazy_offload", tier: "scheduler", values: [false, true], default: false },
        ],
      },
    };
    server.use(
      http.get(`${API}/managed-targets`, () => HttpResponse.json([offloaded])),
      http.get(`${API}/search-spaces`, () => HttpResponse.json([...searchSpaces, lmcacheSpace])),
    );
    renderApp(`/tuning/new?target=${offloaded.id}`);
    const startFrom = await screen.findByRole("combobox", { name: /^Start from/ });
    await waitFor(() => expect(startFrom).toHaveValue("One GPU with LMCache KV offload"));
    // LMCache's knobs read by their labels, as vLLM's do, and the A/B knob says what it switches.
    const tuned = await screen.findByRole("list", { name: "Tuned knobs" });
    await waitFor(() => expect(tuned).toHaveTextContent("Memory tier (GB) 4–64"));
    expect(tuned).toHaveTextContent("KV offload lmcache or none");
    expect(tuned).toHaveTextContent("Lazy offload off or on");
    // The picker groups the two servers' knobs.
    const fixed = screen.getByRole("list", { name: "Fixed knobs" });
    const add = within(fixed).getByRole("combobox", { name: "Add a knob" });
    await waitFor(() => expect(add).toBeEnabled());
    await user.click(add);
    const listbox = await within(fixed).findByRole("listbox", { hidden: true });
    expect(within(listbox).getByText("vLLM")).toBeInTheDocument();
    expect(within(listbox).getByText("LMCache")).toBeInTheDocument();
    expect(within(listbox).getByText("Chunk size (tokens)")).toBeInTheDocument();
    // Search reaches into a group.
    await user.type(add, "gpu memory");
    expect(
      await within(fixed).findByRole("option", { name: /GPU memory utilization/, hidden: true }),
    ).toBeInTheDocument();
    expect(within(listbox).queryByText("LMCache")).toBeNull(); // a group with no match goes
  });

  it("shows no LMCache knobs for a server without KV offload", async () => {
    const user = userEvent.setup();
    const oneGpu = { ...target, spec: { ...target.spec, gpus: 1 } } as ManagedTarget;
    server.use(http.get(`${API}/managed-targets`, () => HttpResponse.json([oneGpu])));
    renderApp(`/tuning/new?target=${oneGpu.id}`);
    const fixed = await screen.findByRole("list", { name: "Fixed knobs" });
    const add = within(fixed).getByRole("combobox", { name: "Add a knob" });
    await waitFor(() => expect(add).toBeEnabled());
    await user.type(add, "lazy");
    expect(await within(fixed).findByText("No knob by that name or flag")).toBeInTheDocument();
  });

  it("edits the space's knobs as chips and sends them in the space", async () => {
    const user = userEvent.setup();
    let created: TuningSessionCreate | undefined;
    const oneGpu = { ...target, spec: { ...target.spec, gpus: 1 } } as ManagedTarget;
    server.use(
      http.get(`${API}/managed-targets`, () => HttpResponse.json([oneGpu])),
      http.post(`${API}/tuning-sessions`, async ({ request }) => {
        created = (await request.json()) as TuningSessionCreate;
        return HttpResponse.json(session, { status: 201 });
      }),
      http.get(`${API}/tuning-sessions/:id`, () => HttpResponse.json(session)),
    );
    renderApp(`/tuning/new?target=${oneGpu.id}`);
    const presets = await screen.findByRole("combobox", { name: /^Workload preset/ });
    await waitFor(() => expect(presets).toBeEnabled());
    await user.click(presets);
    await user.click(await screen.findByRole("option", { name: "rag-prefill@1", hidden: true }));
    const tuned = await screen.findByRole("list", { name: "Tuned knobs" });
    await waitFor(() => expect(tuned).toHaveTextContent("Max sequences 16–512"));

    // Narrow a range.
    await user.click(within(tuned).getByRole("button", { name: /^Max sequences/ }));
    expect(screen.getByText("Range")).toBeInTheDocument(); // the catalog says it takes bounds
    const to = screen.getByRole("textbox", { name: "To" });
    await user.clear(to);
    await user.type(to, "256");
    await user.click(screen.getByRole("button", { name: "Done" }));
    expect(tuned).toHaveTextContent("Max sequences 16–256");

    // Tune a knob outside the starting space: a boolean starts with both states.
    const addTuned = within(tuned).getByRole("combobox", { name: "Add a knob" });
    await waitFor(() => expect(addTuned).toBeEnabled());
    await user.type(addTuned, "prefix caching");
    await user.click(await within(tuned).findByRole("option", { name: /Prefix caching/, hidden: true }));
    expect(screen.getByRole("combobox", { name: "Stage" })).toHaveValue("Fine tuning");
    expect(screen.queryByText("Range")).toBeNull();
    await user.click(screen.getByRole("button", { name: "Done" }));
    expect(tuned).toHaveTextContent("Prefix caching off or on");

    // Fix one for every configuration; a tuned knob is not offered there.
    const fixed = screen.getByRole("list", { name: "Fixed knobs" });
    await user.type(within(fixed).getByRole("combobox", { name: "Add a knob" }), "gpu memory");
    await user.click(await within(fixed).findByRole("option", { name: /GPU memory utilization/, hidden: true }));
    expect(screen.getByRole("button", { name: "Start session" })).toBeDisabled(); // no value yet
    await user.type(screen.getByRole("textbox", { name: "Value" }), "0.85");
    await user.click(screen.getByRole("button", { name: "Done" }));

    await user.click(screen.getByRole("button", { name: "Start session" }));
    await waitFor(() => expect(created).toBeDefined());
    expect(created?.space).toEqual({
      base: { "vllm.gpu_memory_utilization": 0.85 },
      knobs: [
        { name: "vllm.max_num_seqs", tier: "scheduler", min: 16, max: 256, default: 128 },
        { name: "vllm.enable_prefix_caching", tier: "fine_tuning", values: [false, true] },
      ],
    });
  });

  it("ranks by what the target can compute, cost included when it is priced", async () => {
    const user = userEvent.setup();
    let created: TuningSessionCreate | undefined;
    const priced = {
      ...target,
      spec: { ...target.spec, gpus: 1 },
      session_objectives: ["slo_max_rps", "slo_rps_per_gpu", "infra_cost_per_1k_requests"],
    } as ManagedTarget;
    server.use(
      http.get(`${API}/managed-targets`, () => HttpResponse.json([priced])),
      http.post(`${API}/tuning-sessions`, async ({ request }) => {
        created = (await request.json()) as TuningSessionCreate;
        return HttpResponse.json(session, { status: 201 });
      }),
      http.get(`${API}/tuning-sessions/:id`, () => HttpResponse.json(session)),
    );
    renderApp(`/tuning/new?target=${priced.id}`);
    const rankBy = await screen.findByRole("combobox", { name: /^Rank by/ });
    expect(rankBy).toHaveValue("SLO-max RPS"); // the target's default
    await user.click(rankBy);
    await user.click(await screen.findByRole("option", { name: "Infrastructure cost per 1k requests", hidden: true }));
    const presets = screen.getByRole("combobox", { name: /^Workload preset/ });
    await waitFor(() => expect(presets).toBeEnabled());
    await user.click(presets);
    await user.click(await screen.findByRole("option", { name: "rag-prefill@1", hidden: true }));
    await user.click(screen.getByRole("button", { name: "Start session" }));
    await waitFor(() => expect(created).toBeDefined());
    expect(created?.space).toMatchObject({ objective: "infra_cost_per_1k_requests" });
    // Left empty, stage duration and warmup are not sent: the api's defaults apply.
    expect(created).not.toHaveProperty("stage_duration");
    expect(created).not.toHaveProperty("warmup");
  });

  it("starts the probes from the target's own SLO-max for the preset, else the preset's hint", async () => {
    const user = userEvent.setup();
    let created: TuningSessionCreate | undefined;
    let measured = true;
    server.use(
      http.get(`${API}/managed-targets`, () => HttpResponse.json([target])),
      http.get(`${API}/runs`, () =>
        HttpResponse.json(
          measured
            ? [
                { ...succeededRun, workload_preset: "rag-prefill@1", slo_max_rps: 20 },
                { ...succeededRun, id: "old", workload_preset: "rag-prefill@1", slo_max_rps: 5 },
              ]
            : [{ ...succeededRun, workload_preset: "chat-short@1", slo_max_rps: 20 }],
        ),
      ),
      http.post(`${API}/tuning-sessions`, async ({ request }) => {
        created = (await request.json()) as TuningSessionCreate;
        return HttpResponse.json(session, { status: 201 });
      }),
      http.get(`${API}/tuning-sessions/:id`, () => HttpResponse.json(session)),
    );
    const { unmount } = renderApp(`/tuning/new?target=${target.id}`);
    const presets = await screen.findByRole("combobox", { name: /^Workload preset/ });
    await waitFor(() => expect(presets).toBeEnabled());
    await user.click(presets);
    await user.click(await screen.findByRole("option", { name: "rag-prefill@1", hidden: true }));
    expect(await screen.findByText(/SLO-max 20 RPS with rag-prefill@1/)).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Use these probe rates" }));
    await user.click(screen.getByRole("button", { name: "Start session" }));
    await waitFor(() => expect(created).toBeDefined());
    expect((created!.space as { ladder: unknown }).ladder).toMatchObject({ probe_rps: [10, 15, 20, 25] });
    unmount();

    // Another preset's runs do not count: the hand-written hint is offered, with its source.
    measured = false;
    renderApp(`/tuning/new?target=${target.id}`);
    const again = await screen.findByRole("combobox", { name: /^Workload preset/ });
    await waitFor(() => expect(again).toBeEnabled());
    await user.click(again);
    await user.click(await screen.findByRole("option", { name: "rag-prefill@1", hidden: true }));
    expect(await screen.findByText(/No run of qwen measured rag-prefill@1 yet/)).toBeInTheDocument();
  });

  it("says why a comparison placed no configuration on the Pareto set, with no empty table", async () => {
    const empty: TuningSession = {
      ...done,
      outcome: { ...(done.outcome as object), comparison: { analysis_id: "a1", objective: "slo_max_rps" }, pareto: [] },
    };
    server.use(http.get(`${API}/tuning-sessions/:id`, () => HttpResponse.json(empty)));
    renderApp(`/tuning/${done.id}`);
    expect(
      await screen.findByText(
        /No Pareto set: the configurations cannot all be placed on both SLO-max RPS and p95 TTFT at a stage valid in every run/,
      ),
    ).toBeInTheDocument();
    expect(screen.queryByRole("columnheader", { name: "p95 TTFT" })).toBeNull();
    expect(screen.queryByText(/No other configuration was better/)).toBeNull();
  });

  it("keeps the steps table inside its own scrolling box, so a phone page never scrolls sideways", async () => {
    server.use(http.get(`${API}/tuning-sessions/:id`, () => HttpResponse.json(done)));
    renderApp(`/tuning/${done.id}`);
    const why = await screen.findByRole("columnheader", { name: "Why" });
    expect(why.closest('[class*="scrollContainer"]')).not.toBeNull();
  });

  it("shows the session's Pareto set, or why there is none", async () => {
    const withPareto: TuningSession = {
      ...done,
      outcome: {
        ...(done.outcome as object),
        comparison: { analysis_id: "a1", objective: "slo_rps_per_gpu" },
        pareto: [
          {
            knobs: { "vllm.tensor_parallel_size": 2, "vllm.max_num_seqs": 128 },
            run_ids: ["r1", "r2", "r3"],
            objective_value: 18.4,
            ttft_p95_seconds: 0.21,
          },
        ],
      },
    };
    server.use(http.get(`${API}/tuning-sessions/:id`, () => HttpResponse.json(withPareto)));
    const { unmount } = renderApp(`/tuning/${done.id}`);
    expect(await screen.findByRole("heading", { name: "Pareto set" })).toBeInTheDocument();
    // Knobs by the catalog's labels once GET /knobs answers; one it lacks keeps its name.
    const row = await waitFor(() => {
      const found = screen
        .getAllByRole("row")
        .find((candidate) => candidate.textContent?.includes("vllm.tensor_parallel_size 2, Max sequences 128"));
      expect(found).toBeDefined();
      return found!;
    });
    expect(within(row).getByText("18.4")).toBeInTheDocument();
    expect(within(row).getByText("210 ms")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "the full comparison" })).toHaveAttribute(
      "href",
      `/experiments/${done.experiment}`,
    );
    unmount();

    const noComparison = { ...done, outcome: { ...(done.outcome as object), pareto_error: "no bench binary" } };
    server.use(http.get(`${API}/tuning-sessions/:id`, () => HttpResponse.json(noComparison)));
    renderApp(`/tuning/${done.id}`);
    expect(await screen.findByText(/No comparison of this session's runs \(no bench binary\)/)).toBeInTheDocument();
  });

  it("reuses an earlier session of the same target and preset", async () => {
    const user = userEvent.setup();
    const host = {
      ...target,
      spec: {
        placement: "host",
        launcher_url: "http://gpu-host.localtest.me:9123",
        endpoint: "http://gpu-host.localtest.me:8000/v1",
        model: "Qwen/Qwen2.5-0.5B-Instruct",
        metrics: { job: "servtuner-external", pod: "rtx" },
      },
    } as ManagedTarget;
    const earlier = { ...done, request: { ...done.request, preset: "rag-prefill@1" } };
    let created: TuningSessionCreate | undefined;
    server.use(
      http.get(`${API}/managed-targets`, () => HttpResponse.json([host])),
      http.get(`${API}/tuning-sessions`, () => HttpResponse.json([earlier])),
      http.post(`${API}/tuning-sessions`, async ({ request }) => {
        created = (await request.json()) as TuningSessionCreate;
        return HttpResponse.json(session, { status: 201 });
      }),
      http.get(`${API}/tuning-sessions/:id`, () => HttpResponse.json(session)),
    );
    renderApp(`/tuning/new?target=${host.id}`);
    const presets = await screen.findByRole("combobox", { name: /^Workload preset/ });
    await waitFor(() => expect(presets).toBeEnabled());
    await user.click(presets);
    await user.click(await screen.findByRole("option", { name: "rag-prefill@1", hidden: true }));
    // The dropdown's listbox carries the field's label too: the input comes first.
    await user.click((await screen.findAllByLabelText(/^Reuse earlier sessions/))[0]!);
    await user.click(await screen.findByRole("option", { name: /tune-qwen-00000a/, hidden: true }));
    // On a host the api checks the vLLM version: the page says so, and asks for nothing more.
    expect(screen.getByText(/if the host still runs the server version they measured/)).toBeInTheDocument();
    expect(screen.queryByRole("checkbox")).toBeNull();
    await user.click(screen.getByRole("button", { name: "Start session" }));
    await waitFor(() => expect(created).toBeDefined());
    expect(created).toMatchObject({ reuse_from: [done.id] });
    expect(created).not.toHaveProperty("confirm_same_vllm");
  });

  it("says when the repeats found no significant winner", async () => {
    // The RTX 3070 confirmation of 2026-11-24: 1024 and 2048 batched tokens overlapped.
    const outcome = done.outcome as {
      recommendation: { evidence: Record<string, unknown> };
    };
    const tied: TuningSession = {
      ...done,
      outcome: {
        ...outcome,
        recommendation: {
          ...outcome.recommendation,
          evidence: { confidence: "low", is_significant: false },
        },
      },
    };
    server.use(http.get(`${API}/tuning-sessions/:id`, () => HttpResponse.json(tied)));
    renderApp(`/tuning/${done.id}`);
    expect(await screen.findByText(/Repeated, no significant winner/)).toBeInTheDocument();
    expect(screen.queryByText(/^Confirmed/)).not.toBeInTheDocument();
  });

  it("shows what a run step would do before it is approved", async () => {
    const proposed = {
      action: "run",
      config_id: "c-97661ad8",
      knobs: { "vllm.max_num_seqs": 8 },
      ladder: { kind: "probe", rps: [2, 4, 8] },
      repeats: 1,
      rationale: { kind: "baseline", text: "the server's defaults, to measure first" },
    };
    server.use(
      http.get(`${API}/tuning-sessions/:id`, () =>
        HttpResponse.json({ ...session, step: { phase: "approval", proposed } }),
      ),
    );
    renderApp(`/tuning/${session.id}`);
    expect(await screen.findByText("Proposed: c-97661ad8")).toBeInTheDocument();
    expect(screen.getByText("the server's defaults, to measure first")).toBeInTheDocument();
    expect(screen.getByText("1 run of the probe ladder: 2, 4, 8 RPS.")).toBeInTheDocument();
    expect(screen.getByText(/^Knobs:/)).toHaveTextContent(/8$/);
  });

  it("says a configuration that booted and whose runs failed was ruled out, not that it did not boot", async () => {
    const entry = {
      ...done.history[0],
      action: "run",
      run_ids: ["r1", "r2"],
      boot_result: { knobs: {}, outcome: "infeasible", reason: "its runs failed: connection refused" },
    };
    server.use(http.get(`${API}/tuning-sessions/:id`, () => HttpResponse.json({ ...done, history: [entry] })));
    renderApp(`/tuning/${session.id}`);
    expect(await screen.findByText("Ruled out: its runs failed: connection refused")).toBeInTheDocument();
    expect(screen.queryByText(/Did not boot/)).toBeNull();
  });

  it("asks to approve a step, then shows the recommended command line", async () => {
    let approved = false;
    server.use(
      http.get(`${API}/tuning-sessions/:id`, () => HttpResponse.json(approved ? done : session)),
      http.get(`${API}/managed-targets`, () => HttpResponse.json([target])),
      http.post(`${API}/tuning-sessions/:id/approve`, () => {
        approved = true;
        return HttpResponse.json(done);
      }),
    );
    renderApp(`/tuning/${session.id}`);
    expect(await screen.findByText(/Waiting for approval: boot probe of c-0000aaaa/)).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Run this step" }));
    expect(await screen.findByText("vllm serve Qwen/Qwen3-32B --tensor-parallel-size=2")).toBeInTheDocument();
    expect(screen.getByText("Confirmed, high confidence")).toBeInTheDocument();
    expect(screen.getByText(/sized by the memory free after warmup, below the 6 GiB/)).toBeInTheDocument();
    expect(screen.getByText(/0.95 booted with the same KV cache as/)).toBeInTheDocument();
    expect(screen.getByText(/Did not boot: no-kv-blocks/)).toBeInTheDocument();
    expect(screen.getByText("3 runs")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "qwen" })).toHaveAttribute("href", `/managed-targets/${target.id}`);
    expect(screen.queryByRole("button", { name: "Cancel session" })).toBeNull();
  });

  it("gives the arguments, the sizes and what they were measured on", async () => {
    server.use(http.get(`${API}/tuning-sessions/:id`, () => HttpResponse.json(done)));
    renderApp(`/tuning/${done.id}`);
    const sizes = await screen.findByRole("table", { name: "Resources to give the server" });
    const row = (name: string) => within(within(sizes).getByText(name).closest("tr")!);
    expect(row("GPUs").getAllByText("2")).toHaveLength(2);
    expect(row("CPU").getByText("2500m")).toBeInTheDocument();
    expect(row("Memory").getByText("26Gi")).toBeInTheDocument();
    expect(row("/dev/shm").getByText("As set on the server, not measured")).toBeInTheDocument();
    expect(screen.getByText(/CPU and memory from 2 runs, medium confidence/)).toBeInTheDocument();
    expect(
      screen.getByText(
        /Qwen\/Qwen3-32B, 2 GPUs with vllm\/vllm-openai:v0.34.0, workload chat-short@1, SLOs ttft_p95 500ms/,
      ),
    ).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Copy as Markdown" })).toBeInTheDocument();
    const patch = screen.getByRole("link", { name: "Download patch" });
    expect(patch).toHaveAttribute("download", `${done.experiment}-patch.json`);
    expect(decodeURIComponent(patch.getAttribute("href")!)).toContain('"name": "vllm"');
  });

  it("says what the configuration reached, and from where the session started", async () => {
    const reached: TuningSession = {
      ...done,
      outcome: {
        ...done.outcome,
        progress: {
          objective: "slo_max_rps",
          reached: { value: 24.42, is_lower_bound: false },
          baseline: { config_id: "c-0e8dadb0", value: 4.68, is_lower_bound: false },
        },
      },
    };
    server.use(http.get(`${API}/tuning-sessions/:id`, () => HttpResponse.json(reached)));
    renderApp(`/tuning/${done.id}`);
    expect(await screen.findByText("Reached 24.4 RPS")).toBeInTheDocument();
    expect(screen.getByText(/from 4.68 RPS for the first configuration run \(5.2×\)/)).toBeInTheDocument();
  });

  it("marks the configurations run without LMCache as the no-offload baseline", async () => {
    const offloadSession: TuningSession = {
      ...done,
      history: [
        {
          action: "run",
          config_id: "c-0000cccc",
          knobs: { kv_offload: "lmcache", "lmcache.l1_size_gb": 16 },
          rationale: { kind: "baseline", text: "first run" },
          run_ids: ["r1"],
        },
        {
          action: "run",
          config_id: "c-0000dddd",
          knobs: { kv_offload: "none", "lmcache.l1_size_gb": 16 },
          rationale: { kind: "grid", text: "the same server without LMCache" },
          run_ids: ["r2"],
        },
      ],
    };
    server.use(http.get(`${API}/tuning-sessions/:id`, () => HttpResponse.json(offloadSession)));
    renderApp(`/tuning/${session.id}`);
    const offloaded = (await screen.findByText("c-0000cccc")).closest("tr")!;
    const without = screen.getByText("c-0000dddd").closest("tr")!;
    await waitFor(() => expect(offloaded).toHaveTextContent("KV offload lmcache, Memory tier (GB) 16"));
    expect(within(offloaded).queryByText("No-offload baseline")).toBeNull();
    expect(within(without).getByText("No-offload baseline")).toBeInTheDocument();
  });

  it("hedges a lower-bound baseline and gives no ratio over it", async () => {
    const hedged: TuningSession = {
      ...done,
      outcome: {
        ...done.outcome,
        progress: {
          objective: "slo_max_rps",
          reached: { value: 24.42, is_lower_bound: false },
          baseline: { config_id: "c-0e8dadb0", value: 4, is_lower_bound: true },
        },
      },
    };
    server.use(http.get(`${API}/tuning-sessions/:id`, () => HttpResponse.json(hedged)));
    renderApp(`/tuning/${done.id}`);
    expect(await screen.findByText(/from at least 4 RPS for the first configuration run\.$/)).toBeInTheDocument();
    expect(screen.queryByText(/×\)/)).toBeNull();
  });

  it("shows a host server's GPUs from its host record", async () => {
    const outcome = done.outcome as { recommendation: Record<string, unknown> };
    const host: TuningSession = {
      ...done,
      outcome: {
        ...outcome,
        recommendation: {
          ...outcome.recommendation,
          resources: {
            gpus: 1,
            gpu_model: "NVIDIA GeForce RTX 3070",
            gpu_memory_bytes: 8 * 1024 ** 3,
            shm_size: null,
            cpu: null,
            memory: null,
            confidence: null,
            sized_from: [],
            reason: "CPU and memory are not measured on a host server: its runs have no container to measure.",
            gpu_warning:
              "The command uses 2 GPUs (its parallel sizes) but the host's record lists 1: the server will not start there.",
          },
        },
      },
    };
    server.use(http.get(`${API}/tuning-sessions/:id`, () => HttpResponse.json(host)));
    renderApp(`/tuning/${done.id}`);
    const sizes = await screen.findByRole("table", { name: "Resources to give the server" });
    const row = within(within(sizes).getByText("GPUs").closest("tr")!);
    expect(row.getByText("1 × NVIDIA GeForce RTX 3070")).toBeInTheDocument();
    expect(row.getByText("8 GiB each, from the host's record")).toBeInTheDocument();
    expect(screen.getByText(/The command uses 2 GPUs .* the server will not start there/)).toBeInTheDocument();
  });

  it("says why CPU and memory are not sized", async () => {
    const outcome = done.outcome as { recommendation: Record<string, unknown> };
    const unsized: TuningSession = {
      ...done,
      outcome: {
        ...outcome,
        recommendation: {
          ...outcome.recommendation,
          measured_for: {
            model: "Qwen/Qwen2.5-0.5B-Instruct",
            host_endpoint: "http://rtx:8080/v1",
            preset: "prefix-overflow@1",
            pool: "pool sized to a 131,072-token KV cache",
            slos: {},
          },
          resources: {
            gpus: null,
            shm_size: null,
            cpu: null,
            memory: null,
            confidence: null,
            sized_from: [],
            reason: "CPU and memory are not measured on a host server: its runs have no container to measure.",
          },
        },
      },
    };
    server.use(http.get(`${API}/tuning-sessions/:id`, () => HttpResponse.json(unsized)));
    renderApp(`/tuning/${done.id}`);
    expect(await screen.findByText(/not measured on a host server/)).toBeInTheDocument();
    expect(screen.getAllByText("Not sized")).toHaveLength(2);
    expect(
      screen.getByText(
        /the host at http:\/\/rtx:8080\/v1, workload prefix-overflow@1 \(pool sized to a 131,072-token KV cache\)\./,
      ),
    ).toBeInTheDocument();
  });

  it("shows a session from before sizing with its command line only", async () => {
    const outcome = done.outcome as { recommendation: Record<string, unknown> };
    // Without the fields a session got once servtuner sized its answer.
    const old = { ...outcome.recommendation };
    for (const field of ["resources", "measured_for", "summary_markdown", "deployment_patch", "kv_sizing"])
      delete old[field];
    server.use(
      http.get(`${API}/tuning-sessions/:id`, () =>
        HttpResponse.json({ ...done, outcome: { ...outcome, recommendation: old } }),
      ),
    );
    renderApp(`/tuning/${done.id}`);
    expect(await screen.findByText("vllm serve Qwen/Qwen3-32B --tensor-parallel-size=2")).toBeInTheDocument();
    expect(screen.queryByRole("table", { name: "Resources to give the server" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Copy as Markdown" })).toBeNull();
  });

  it("links to its experiment only once a run has started", async () => {
    server.use(http.get(`${API}/tuning-sessions/:id`, () => HttpResponse.json({ ...session, runs_started: 0 })));
    const { unmount } = renderApp(`/tuning/${session.id}`);
    expect(await screen.findByText(/Its experiment appears with the first run/)).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Its experiment" })).toBeNull();
    unmount();
    server.use(http.get(`${API}/tuning-sessions/:id`, () => HttpResponse.json({ ...session, runs_started: 1 })));
    renderApp(`/tuning/${session.id}`);
    expect(await screen.findByRole("link", { name: "Its experiment" })).toHaveAttribute(
      "href",
      `/experiments/${session.experiment}`,
    );
  });

  it("says a session that ended before any run has no experiment", async () => {
    const ended = { ...session, status: "failed", runs_started: 0, step: null };
    server.use(http.get(`${API}/tuning-sessions/:id`, () => HttpResponse.json(ended)));
    renderApp(`/tuning/${session.id}`);
    expect(await screen.findByText(/No run started, so it has no experiment/)).toBeInTheDocument();
  });

  it("deploys the recommended configuration once the session has ended", async () => {
    let deployed: unknown;
    server.use(
      http.get(`${API}/tuning-sessions/:id`, () => HttpResponse.json(done)),
      http.post(`${API}/managed-targets/:id/deploy`, async ({ request, params }) => {
        expect(params.id).toBe(target.id);
        deployed = await request.json();
        return HttpResponse.json({ ...target, deployment: { ...(deployed as object), args: [], deployed_at: "" } });
      }),
      http.get(`${API}/managed-targets/:id`, () => HttpResponse.json(target)),
      http.get(`${API}/managed-targets/:id/readiness`, () =>
        HttpResponse.json({ state: "pending", reason: "starting" }),
      ),
      http.get(`${API}/managed-targets/:id/logs`, () => HttpResponse.json({ source: "pod qwen-1", lines: [] })),
    );
    const { router } = renderApp(`/tuning/${done.id}`);
    await userEvent.click(await screen.findByRole("button", { name: "Deploy this configuration" }));
    await waitFor(() => expect(router.state.location.pathname).toBe(`/managed-targets/${target.id}`));
    expect(deployed).toEqual({ knobs: { "vllm.tensor_parallel_size": 2 } });
    // Its page has loaded, so none of its requests reaches the next test's handlers.
    expect(await screen.findByRole("heading", { name: target.name })).toBeInTheDocument();
  });

  it("knows its deleted server from the list, with no request for it", async () => {
    const asked: string[] = [];
    server.use(
      http.get(`${API}/tuning-sessions/:id`, () => HttpResponse.json(done)),
      http.get(`${API}/managed-targets`, () => HttpResponse.json([])),
      http.get(`${API}/managed-targets/:id`, ({ params }) => {
        asked.push(String(params.id));
        return HttpResponse.json({ detail: "not found" }, { status: 404 });
      }),
    );
    renderApp(`/tuning/${done.id}`);
    const deploy = await screen.findByRole("button", { name: "Deploy this configuration" });
    await waitFor(() => expect(deploy).toBeDisabled());
    expect(deploy).toHaveAttribute("title", "Its managed server was deleted");
    expect(asked).toEqual([]);
  });

  it("offers no deploy while the session still holds the target", async () => {
    const running: TuningSession = { ...done, status: "running", step: { phase: "propose" } };
    server.use(http.get(`${API}/tuning-sessions/:id`, () => HttpResponse.json(running)));
    renderApp(`/tuning/${done.id}`);
    expect(await screen.findByText("Tuned configuration")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Deploy this configuration" })).toBeNull();
  });
});

describe("cancelling a session", () => {
  it("asks first", async () => {
    const running: TuningSession = { ...session, status: "running" };
    let cancelled = 0;
    server.use(
      http.get(`${API}/tuning-sessions/:id`, () => HttpResponse.json(running)),
      http.post(`${API}/tuning-sessions/:id/cancel`, () => {
        cancelled += 1;
        return HttpResponse.json({ ...running, status: "cancelled" });
      }),
    );
    renderApp(`/tuning/${running.id}`);
    await userEvent.click(await screen.findByRole("button", { name: "Cancel session" }));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText(/Finished steps and their runs are kept/)).toBeInTheDocument();
    expect(cancelled).toBe(0);
    await userEvent.click(within(dialog).getByRole("button", { name: "Cancel session" }));
    await waitFor(() => expect(cancelled).toBe(1));
  });
});
