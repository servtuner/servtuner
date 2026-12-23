import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { describe, expect, it } from "vitest";
import type { PlanCreate, Scenario } from "../../api/types";
import { goldenAnalysis, plan } from "../../test/bundles";
import { succeededRun } from "../../test/fixtures";
import { renderApp } from "../../test/render";
import { signedInAs } from "../../test/auth";
import { server, TEST_API_BASE_URL } from "../../test/server";
import { peakFromSloMax } from "./slos";

const API = TEST_API_BASE_URL;

/** Serves plans: with overrides, bench's answer moves replicas_peak to 9. Runs have no analysis
 * unless a test says so, so plans start from the default SLOs. */
function servePlans(bodies: PlanCreate[] = []) {
  server.use(
    http.get(`${API}/runs/:runId/analysis`, () => HttpResponse.json({ detail: "not analysed" }, { status: 404 })),
    http.get(`${API}/scenarios`, () => HttpResponse.json([])),
    http.post(`${API}/scenarios/evaluate`, async ({ request }) => {
      const body = (await request.json()) as PlanCreate;
      bodies.push(body);
      if (!body.request.overrides?.length) return HttpResponse.json(plan);
      const tier = { ...plan.tiers[0]!, replicas_peak: 9 };
      return HttpResponse.json({ ...plan, tiers: [tier] });
    }),
  );
  return bodies;
}

describe("capacity planner", () => {
  it("plans the runs from the URL through bench, with its checks", async () => {
    const bodies = servePlans();
    renderApp(`/planner?runs=${succeededRun.id}`);
    expect(await screen.findByText(/runs at 44% of its measured SLO-max/)).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: /^bifrost/ })).toBeInTheDocument();
    expect(bodies.at(-1)).toEqual({
      request: {
        peak_rps: 100,
        slos: { ttft_p95: "500ms" },
        availability: { min_replicas: 2, spare: false, zones: 1 },
      },
      run_ids: [succeededRun.id],
    });
  });

  it("keeps the decimals of a headroom", async () => {
    const bodies = servePlans();
    renderApp(`/planner?runs=${succeededRun.id}`);
    const headroom = await screen.findByRole("textbox", { name: "Headroom" });
    await userEvent.type(headroom, "12.5");
    await userEvent.tab();
    expect(headroom).toHaveValue("12.5%");
    await waitFor(() => expect(bodies.at(-1)?.request.replica_headroom).toBe(0.125));
  });

  it("keeps the last plan while a number it needs is empty, and shows that number again once left", async () => {
    const bodies = servePlans();
    renderApp("/planner?runs=01JNOTLISTED00000000000000"); // of no known type, so a router's fields show
    expect(await screen.findByText(/runs at 44% of its measured SLO-max/)).toBeInTheDocument();
    for (const [name, kept] of [
      ["Peak RPS", "100"],
      ["Minimum replicas", "2"],
      ["Zones", "1"],
    ] as const) {
      const field = screen.getByRole("textbox", { name });
      await userEvent.clear(field);
      expect(field).toHaveValue("");
      expect(screen.getByText(/runs at 44% of its measured SLO-max/)).toBeInTheDocument();
      await userEvent.tab();
      expect(field).toHaveValue(kept);
      await userEvent.clear(field);
      await userEvent.type(field, "3");
      expect(field).toHaveValue("3");
    }
    await waitFor(() =>
      expect(bodies.at(-1)?.request).toMatchObject({ peak_rps: 3, availability: { min_replicas: 3, zones: 3 } }),
    );
  });

  it("sends no replicas or zones that are not a count, while they are typed or after", async () => {
    const bodies = servePlans();
    renderApp("/planner?runs=01JNOTLISTED00000000000000"); // of no known type, so a router's fields show
    await screen.findByText(/runs at 44% of its measured SLO-max/);
    for (const [name, typed, sent] of [
      ["Minimum replicas", "3.5", "3"],
      ["Zones", "0", "1"],
    ] as const) {
      const field = screen.getByRole("textbox", { name });
      await userEvent.clear(field);
      await userEvent.type(field, typed);
      await new Promise((resolve) => setTimeout(resolve, 600)); // past the plan's 400 ms wait
      await userEvent.tab();
      expect(field).toHaveValue(sent);
    }
    const counts = bodies.flatMap(({ request }) => [request.availability?.min_replicas, request.availability?.zones]);
    expect(counts.filter((count) => !Number.isInteger(count) || count! < 1)).toEqual([]);
    expect(bodies.at(-1)?.request.availability).toMatchObject({ min_replicas: 3, zones: 1 });
  });

  it("pins a derived value and shows the plan without it crossed out", async () => {
    const bodies = servePlans();
    renderApp(`/planner?runs=${succeededRun.id}`);
    const tree = within(
      (await screen.findByRole("heading", { name: "How the plan is calculated" })).closest("div")!.parentElement!,
    );
    await userEvent.click(tree.getByRole("button", { name: "Pin" }));
    expect(await screen.findByText("9")).toBeInTheDocument();
    expect(bodies.some((body) => body.request.overrides?.[0]?.kind === "pin")).toBe(true);
    const peak = screen.getAllByText("Replicas at peak")[0]!.closest("tr")!; // the tier table, before the tree
    expect(within(peak).getByText(String(plan.tiers[0]!.replicas_peak))).toHaveStyle({
      textDecoration: "line-through",
    });
    await userEvent.click(screen.getByRole("button", { name: /Reset all/ }));
    expect(await within(peak).findByText(String(plan.tiers[0]!.replicas_peak))).not.toHaveStyle({
      textDecoration: "line-through",
    });
  });

  it("shows byte values in binary units and leaves other units alone", async () => {
    const base = plan.derivation.nodes[0]!;
    const workingSet = {
      ...base,
      id: "bifrost.ws",
      kind: "measured" as const,
      label: "Working set",
      unit: "bytes",
      value: 1.5 * 1024 ** 3,
    };
    const rate = { ...workingSet, id: "bifrost.rate", label: "Offered rate", unit: "requests/s", value: 1500 };
    server.use(
      http.get(`${API}/scenarios`, () => HttpResponse.json([])),
      http.post(`${API}/scenarios/evaluate`, () =>
        HttpResponse.json({ ...plan, derivation: { ...plan.derivation, nodes: [base, workingSet, rate] } }),
      ),
    );
    renderApp(`/planner?runs=${succeededRun.id}`);
    const workingSetRow = (await screen.findByText("Working set")).closest("tr")!;
    expect(within(workingSetRow).getByText("1.5")).toBeInTheDocument();
    expect(within(workingSetRow).getByText("GiB")).toBeInTheDocument();
    const rateRow = screen.getByText("Offered rate").closest("tr")!;
    expect(within(rateRow).getByText("1500")).toBeInTheDocument();
    expect(within(rateRow).getByText("requests/s")).toBeInTheDocument();
  });

  it("asks for runs before planning, and shows bench's reason when it cannot plan", async () => {
    servePlans();
    server.use(
      http.post(`${API}/scenarios/evaluate`, () =>
        HttpResponse.json({ detail: "the SLO is stricter than the lightest measured stage" }, { status: 422 }),
      ),
    );
    renderApp("/planner");
    expect(await screen.findByText("To see a plan, choose an analysed run (Configurations).")).toBeInTheDocument();
    renderApp(`/planner?runs=${succeededRun.id}`);
    expect(await screen.findByText(/stricter than the lightest measured stage/)).toBeInTheDocument();
  });

  it("saves a scenario and reopens it from its link", async () => {
    servePlans();
    let saved: Scenario | null = null;
    server.use(
      http.post(`${API}/scenarios`, async ({ request }) => {
        const body = (await request.json()) as { name: string; scenario: PlanCreate };
        saved = {
          id: "01JSCENARIO000000000000000",
          name: body.name,
          created_at: "2026-11-22T10:00:00Z",
          scenario: body.scenario,
        } as Scenario;
        return HttpResponse.json(saved, { status: 201 });
      }),
      http.get(`${API}/scenarios/:id`, () => HttpResponse.json(saved)),
    );
    const { router } = renderApp(`/planner?runs=${succeededRun.id}`);
    await screen.findByText(/runs at 44%/);
    await userEvent.type(screen.getByRole("textbox", { name: "Name" }), "black friday");
    await userEvent.click(screen.getByRole("button", { name: "Save scenario" }));
    expect(await screen.findByRole("heading", { name: "black friday" })).toBeInTheDocument();
    expect(router.state.location.pathname).toBe("/planner/01JSCENARIO000000000000000");
  });

  it("disables Save scenario for a viewer, saying why", async () => {
    signedInAs("viewer");
    servePlans();
    renderApp(`/planner?runs=${succeededRun.id}`);
    await screen.findByText(/runs at 44%/);
    await userEvent.type(screen.getByRole("textbox", { name: "Name" }), "black friday");
    const save = screen.getByRole("button", { name: "Save scenario" });
    expect(save).toBeDisabled();
    expect(save).toHaveAttribute("title", "Not available to you as a viewer");
  });

  it("deletes a saved scenario after asking, and goes back to the planner", async () => {
    servePlans();
    const saved = {
      id: "01JSCENARIO000000000000000",
      name: "black friday",
      created_at: "2026-11-22T10:00:00Z",
      scenario: { request: { peak_rps: 100, slos: { ttft_p95: "500ms" } }, run_ids: [succeededRun.id] },
    } as Scenario;
    let deleted = 0;
    server.use(
      http.get(`${API}/scenarios/:id`, () => HttpResponse.json(saved)),
      http.delete(`${API}/scenarios/:id`, () => {
        deleted += 1;
        return new HttpResponse(null, { status: 204 });
      }),
    );
    const { router } = renderApp(`/planner/${saved.id}`);
    await userEvent.click(await screen.findByRole("button", { name: "Delete scenario" }));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText(/runs it plans from are kept/)).toBeInTheDocument();
    expect(deleted).toBe(0);
    await userEvent.click(within(dialog).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/planner"));
    expect(deleted).toBe(1);
  });

  it("plans from a run's link with the run's own SLOs", async () => {
    const bodies = servePlans();
    server.use(http.get(`${API}/runs/:runId/analysis`, () => HttpResponse.json(goldenAnalysis)));
    renderApp(`/planner?runs=${succeededRun.id}`);
    expect(await screen.findByText(/runs at 44% of its measured SLO-max/)).toBeInTheDocument();
    // bifrost-concurrency-bound's thresholds: TTFT p95 1 s, E2E p95 5 s, 5% errors.
    expect(bodies.at(-1)?.request.slos).toEqual({ ttft_p95: "1s", e2e_p95: "5s", max_error_rate: 0.05 });
    expect(screen.getByRole("textbox", { name: "TTFT p95" })).toHaveValue("1s");
    // The peak starts at what one server holds with the default headroom, rounded down.
    const sloMax = goldenAnalysis.capacity.slo_max!.rps;
    expect(bodies.at(-1)?.request.peak_rps).toBe(peakFromSloMax(sloMax));
    expect(bodies.at(-1)?.request.peak_rps).toBeLessThanOrEqual(sloMax * 0.8);
  });

  it("takes the SLOs a link names over the run's", async () => {
    const bodies = servePlans();
    server.use(http.get(`${API}/runs/:runId/analysis`, () => HttpResponse.json(goldenAnalysis)));
    renderApp(`/planner?runs=${succeededRun.id}&slos=ttft_p95:800ms,bogus:1s`);
    expect(await screen.findByText(/runs at 44% of its measured SLO-max/)).toBeInTheDocument();
    expect(bodies.at(-1)?.request.slos).toEqual({ ttft_p95: "800ms" });
  });

  it("offers recent analysed runs to start from, one click each", async () => {
    const bodies = servePlans();
    server.use(http.get(`${API}/runs`, () => HttpResponse.json([{ ...succeededRun, slo_max_rps: 9.5 }])));
    const { router } = renderApp("/planner");
    expect(await screen.findByText(/^Start from a recent run/)).toBeInTheDocument();
    const start = screen.getByRole("link", { name: `${succeededRun.name} (SLO-max 9.5 RPS)` });
    await userEvent.click(start);
    expect(router.state.location.search).toBe(`?runs=${succeededRun.id}`);
    expect(await screen.findByText(/runs at 44% of its measured SLO-max/)).toBeInTheDocument();
    expect(bodies.at(-1)?.run_ids).toEqual([succeededRun.id]);
  });

  it("offers a router's run only when its replicas were counted", async () => {
    servePlans();
    const router = (id: string, name: string) => ({
      ...succeededRun,
      id,
      name,
      target_type: "bifrost",
      slo_max_rps: 9,
    });
    const counted = router("01JROUTERCOUNTED0000000000", "counted");
    const uncounted = router("01JROUTERUNCOUNTED00000000", "uncounted");
    let values: (number | null)[] = [4.5, null];
    server.use(
      http.get(`${API}/runs`, () => HttpResponse.json([counted, uncounted])),
      http.get(`${API}/compare`, () =>
        HttpResponse.json({
          runs: [counted, uncounted],
          knobs: [],
          metrics: [{ stage: "run", metric: "rps_per_replica", stat: "value", values }],
          unindexed_run_ids: [],
          ladders_match: true,
        }),
      ),
    );
    const { unmount } = renderApp("/planner");
    expect(await screen.findByRole("link", { name: /^counted/ })).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /^uncounted/ })).toBeNull();
    unmount();
    values = [null, null];
    renderApp("/planner");
    expect(await screen.findByText(/^No recent run can be planned/)).toBeInTheDocument();
  });

  it("offers a router's run when it cannot tell whether its replicas were counted", async () => {
    servePlans();
    const run = { ...succeededRun, name: "unknown", target_type: "bifrost", slo_max_rps: 9 };
    server.use(
      http.get(`${API}/runs`, () => HttpResponse.json([run])),
      http.get(`${API}/compare`, () => HttpResponse.json({ detail: "gone" }, { status: 404 })),
    );
    const { unmount } = renderApp("/planner");
    expect(await screen.findByRole("link", { name: /^unknown/ })).toBeInTheDocument();
    unmount();
    server.use(
      http.get(`${API}/compare`, () =>
        HttpResponse.json({ runs: [run], knobs: [], metrics: [], unindexed_run_ids: [run.id], ladders_match: true }),
      ),
    );
    renderApp("/planner");
    expect(await screen.findByRole("link", { name: /^unknown/ })).toBeInTheDocument();
  });

  it("shows a tier's warning once, among the checks", async () => {
    servePlans();
    const warning = "No measured stage failed the SLO.";
    const [first] = plan.tiers;
    server.use(
      http.post(`${API}/scenarios/evaluate`, () =>
        HttpResponse.json({
          ...plan,
          checks: [{ status: "warning", tier: first!.key, text: warning }],
          tiers: [{ ...first!, warnings: [warning] }],
        }),
      ),
    );
    renderApp(`/planner?runs=${succeededRun.id}`);
    expect(await screen.findAllByText(new RegExp(warning))).toHaveLength(1);
  });

  it("plans a model server as one server: no replica rows, no availability inputs", async () => {
    const bodies = servePlans();
    const [first] = plan.tiers;
    const oneServer = { ...first!, target_type: "vllm" as const, replicas_peak: 1 };
    delete oneServer.hpa;
    delete oneServer.sensitivity;
    delete oneServer.replicas_baseline;
    server.use(
      http.post(`${API}/scenarios/evaluate`, async ({ request }) => {
        bodies.push((await request.json()) as PlanCreate);
        return HttpResponse.json({ ...plan, tiers: [oneServer] });
      }),
    );
    renderApp(`/planner?runs=${succeededRun.id}`); // a vLLM run
    const card = (await screen.findByText("RPS per server at the SLO")).closest("table")!;
    for (const row of ["Replicas at peak", "Replicas at baseline", "HPA", "Totals"])
      expect(within(card).queryByText(row)).toBeNull();
    expect(within(card).getByText("Per server")).toBeInTheDocument();
    expect(screen.queryByText(/If traffic grows/)).toBeNull();
    expect(screen.getByRole("heading", { name: "Headroom" })).toBeInTheDocument();
    expect(screen.queryByRole("textbox", { name: "Minimum replicas" })).toBeNull();
    expect(screen.queryByRole("textbox", { name: /^Baseline RPS/ })).toBeNull();
    expect(screen.queryByRole("switch", { name: /N\+1/ })).toBeNull();
  });

  it("keeps the availability inputs for an endpoint that scales out, and for a run it cannot classify", async () => {
    servePlans();
    server.use(
      http.get(`${API}/runs`, () => HttpResponse.json([{ ...succeededRun, target_type: "openai-compatible" }])),
    );
    const { unmount } = renderApp(`/planner?runs=${succeededRun.id}`);
    expect(await screen.findByRole("textbox", { name: "Minimum replicas" })).toBeInTheDocument();
    unmount();
    // A vLLM run plus one the list does not hold (its type unknown): replicas may apply, so they show.
    server.use(http.get(`${API}/runs`, () => HttpResponse.json([succeededRun])));
    renderApp(`/planner?runs=${succeededRun.id},01JUNLISTED000000000000000`);
    expect(await screen.findByRole("textbox", { name: "Minimum replicas" })).toBeInTheDocument();
    expect(screen.getByRole("textbox", { name: /^Baseline RPS/ })).toBeInTheDocument();
  });
});
