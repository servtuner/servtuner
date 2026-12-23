import { screen, waitForElementToBeRemoved, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { describe, expect, it } from "vitest";
import type { Comparison, ExperimentAnalysis, ExperimentDetail, ExperimentResource } from "../../api/types";
import {
  kvOffloadComparison,
  kvOffloadMixedLaddersComparison,
  kvOffloadNoReuseComparison,
  kvOffloadPastCapacityComparison,
  notComparableComparison,
  winnerComparison,
} from "../../test/bundles";
import { succeededRun } from "../../test/fixtures";
import { renderApp } from "../../test/render";
import { signedInAs } from "../../test/auth";
import { server, TEST_API_BASE_URL } from "../../test/server";
import { RUN_POLL_INTERVAL_MILLISECONDS } from "../../api/runStatus";
import { OBJECTIVE_LABELS } from "./objectives";

const NAME = "bifrost-concurrency";

function analysisOf(comparison: Comparison): ExperimentAnalysis {
  return {
    id: "01JANALYSIS0000000000000000",
    experiment: NAME,
    created_at: "2026-11-21T10:00:00Z",
    objective: comparison.objective,
    run_ids: comparison.configurations.flatMap((configuration) => configuration.run_ids),
    comparison,
  };
}

function detailWith(analysis: ExperimentAnalysis | null): ExperimentDetail {
  return {
    name: NAME,
    created_at: "2026-11-21T09:00:00Z",
    run_count: 1,
    latest_run_at: "2026-11-21T09:30:00Z",
    varied_knobs: ["bifrost.concurrency"],
    comparison: {
      // The run the analysis compared, when there is one, so the comparison is current.
      runs: [
        {
          ...succeededRun,
          id: analysis?.run_ids[0] ?? succeededRun.id,
          experiment: NAME,
          knobs: { "bifrost.concurrency": 400 },
        },
      ],
      knobs: [],
      metrics: [],
      unindexed_run_ids: [],
      ladders_match: true,
    },
    latest_analysis: analysis,
  };
}

function serveExperiment(analysis: ExperimentAnalysis | null) {
  server.use(
    http.get(`${TEST_API_BASE_URL}/experiments/:name`, () => HttpResponse.json<ExperimentDetail>(detailWith(analysis))),
  );
}

describe("experiments", () => {
  it("lists experiments with links", async () => {
    const listing: ExperimentResource[] = [{ name: NAME, created_at: "2026-11-21T09:00:00Z", run_count: 6 }];
    server.use(http.get(`${TEST_API_BASE_URL}/experiments`, () => HttpResponse.json(listing)));
    renderApp("/experiments");
    const link = await screen.findByRole("link", { name: NAME });
    expect(link).toHaveAttribute("href", `/experiments/${NAME}`);
    expect(screen.getByRole("cell", { name: "6" })).toBeInTheDocument();
  });

  it("leads with the knob values to apply, then the configurations", async () => {
    serveExperiment(analysisOf(winnerComparison));
    renderApp(`/experiments/${NAME}`);
    expect(await screen.findByText("High confidence")).toBeInTheDocument();
    expect(screen.getByText(/Best on/).previousElementSibling).toHaveTextContent("bifrost.concurrency 400");
    expect(screen.getByText("High confidence")).toBeInTheDocument();
    const table = screen.getByRole("heading", { name: "Configurations" }).parentElement!;
    const rows = within(table).getAllByRole("row");
    expect(rows[2]).toHaveTextContent("bifrost.concurrency 400");
    expect(within(rows[2]!).getByText("318–342")).toBeInTheDocument();
    expect(
      screen.getByRole("img", { name: /SLO RPS per CPU core against p95 time to first token/ }),
    ).toBeInTheDocument();
    expect(screen.getByText(/Left out/)).toBeInTheDocument();
    // Nothing varied a KV offload layer, so there are no changes to show.
    expect(screen.queryByRole("heading", { name: "With and without KV offload" })).not.toBeInTheDocument();
  });

  it("names the workload preset every run used", async () => {
    const comparison = {
      ...winnerComparison,
      comparability: { ...winnerComparison.comparability, workload_preset: { name: "rag-prefill", version: 1 } },
    };
    serveExperiment(analysisOf(comparison));
    renderApp(`/experiments/${NAME}`);
    expect(await screen.findByLabelText("Workload preset rag-prefill@1")).toBeInTheDocument();
  });

  it("says why nothing wins when the runs are not comparable", async () => {
    serveExperiment(analysisOf(notComparableComparison));
    renderApp(`/experiments/${NAME}`);
    expect(await screen.findByText("No configuration wins on SLO-max RPS")).toBeInTheDocument();
    expect(screen.getByText("These runs are not comparable")).toBeInTheDocument();
    expect(screen.getAllByText("single run").length).toBeGreaterThan(0);
  });

  it("says a comparison leaves out runs that finished after it, and shows the objective it used", async () => {
    const analysis = analysisOf(winnerComparison);
    // One finished after the comparison though it started before it; the others cannot be compared.
    const finished = { ...succeededRun, id: "01JFINISHED000000000000000", created_at: "2026-11-21T09:45:00Z" };
    const running = { ...succeededRun, id: "01JRUNNING0000000000000000", status: "running" as const };
    const unindexed = { ...succeededRun, id: "01JUNINDEXED00000000000000" };
    const detail = detailWith(analysis);
    detail.comparison.runs = [...detail.comparison.runs, finished, running, unindexed];
    detail.comparison.unindexed_run_ids = [unindexed.id];
    server.use(http.get(`${TEST_API_BASE_URL}/experiments/:name`, () => HttpResponse.json<ExperimentDetail>(detail)));
    renderApp(`/experiments/${NAME}`);
    expect(await screen.findByText("This comparison is out of date")).toBeInTheDocument();
    expect(screen.getByText(/^1 run finished after it: .* to include it\.$/)).toBeInTheDocument();
    expect(screen.getByRole("combobox", { name: "Objective" })).toHaveValue(
      OBJECTIVE_LABELS[winnerComparison.objective],
    );
  });

  it("follows its runs while one is unfinished, then stops asking", async () => {
    let asked = 0;
    const statuses = ["running", "succeeded"] as const;
    server.use(
      http.get(`${TEST_API_BASE_URL}/experiments/:name`, () => {
        const detail = detailWith(null);
        const status = statuses[Math.min(asked++, 1)]!;
        detail.comparison.runs = [{ ...succeededRun, status }];
        return HttpResponse.json<ExperimentDetail>(detail);
      }),
    );
    renderApp(`/experiments/${NAME}`);
    expect(await screen.findByText("Running")).toBeInTheDocument();
    expect(await screen.findByText("Succeeded")).toBeInTheDocument();
    await new Promise((resolve) => setTimeout(resolve, RUN_POLL_INTERVAL_MILLISECONDS * 1.5));
    expect(asked).toBe(2);
  });

  it("says once that one configuration leaves nothing to compare", async () => {
    const reason = "fewer than two ranked configurations: there is nothing to compare";
    const ranking = { ...winnerComparison.rankings[0]!, is_significant: false, winner_id: undefined, reason };
    const comparison = {
      ...structuredClone(winnerComparison),
      recommendation: null,
      excluded_runs: [],
      comparability: { is_comparable: true, issues: [{ code: "too_few_configurations" as const, message: reason }] },
      rankings: [
        { ...ranking, objective: winnerComparison.objective },
        { ...ranking, objective: "p95_ttft_at_target_rps" as const },
      ],
    };
    serveExperiment(analysisOf(comparison));
    renderApp(`/experiments/${NAME}`);
    expect(await screen.findAllByText(reason)).toHaveLength(1);
    expect(screen.queryByText("Read with care")).toBeNull();
    expect(screen.getByRole("heading", { name: "Other objectives" })).toBeInTheDocument();
  });

  it("lists why the objective is unavailable when nothing could be ranked on it", async () => {
    const comparison = structuredClone(winnerComparison);
    comparison.recommendation = null;
    comparison.rankings = comparison.rankings.filter((ranking) => ranking.objective !== comparison.objective);
    for (const configuration of comparison.configurations)
      for (const entry of configuration.objectives)
        if (entry.objective === comparison.objective)
          entry.estimate = { ...entry.estimate, value: null, unavailable_reason: "no stage met the SLOs" };
    serveExperiment(analysisOf(comparison));
    renderApp(`/experiments/${NAME}`);
    expect(await screen.findByText(/could not be computed for every configuration/)).toBeInTheDocument();
    // Once, though every configuration gives it.
    const items = screen.getAllByRole("listitem").filter((item) => item.textContent === "no stage met the SLOs");
    expect(items).toHaveLength(1);
  });

  it("compares on the chosen objective and shows bench's refusal", async () => {
    serveExperiment(null);
    let received: unknown = null;
    server.use(
      http.post(`${TEST_API_BASE_URL}/experiments/:name/analyze`, async ({ request }) => {
        received = await request.json();
        return HttpResponse.json(
          { detail: "experiment bifrost-concurrency has no succeeded run with an analysis.json to compare" },
          { status: 409 },
        );
      }),
    );
    renderApp(`/experiments/${NAME}`);
    expect(await screen.findByText(/Not compared yet/)).toBeInTheDocument();
    await userEvent.click(screen.getByRole("combobox", { name: "Objective" }));
    await userEvent.click(await screen.findByRole("option", { name: "SLO-max RPS", hidden: true }));
    await userEvent.click(screen.getByRole("button", { name: "Compare configurations" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("has no succeeded run with an analysis.json");
    expect(received).toEqual({ objective: "slo_max_rps" });
  });

  it("disables Compare configurations for a viewer, saying why", async () => {
    signedInAs("viewer");
    serveExperiment(null);
    renderApp(`/experiments/${NAME}`);
    const button = await screen.findByRole("button", { name: "Compare configurations" });
    expect(button).toBeDisabled();
    expect(button).toHaveAttribute("title", "Not available to you as a viewer");
  });
});

// One block of the KV offload section, by its configuration's id, and a row of it by its first cell.
function changeBlock(id: string) {
  return screen.getByLabelText(`KV offload change of ${id}`);
}
function rowOf(block: HTMLElement, label: string) {
  return within(block)
    .getAllByRole("row")
    .find((row) => row.firstElementChild?.textContent === label)!;
}
const SPLIT = ["End-to-end", "Queue", "Prefill", "Decode", "Other"]; // the mean end-to-end change and its parts
const PAIRED = ["TTFT, paired by request", "End-to-end, paired by request"];

describe("experiments with and without KV offload", () => {
  it("shows each LMCache configuration against its baseline, with intervals from repeats", async () => {
    serveExperiment(analysisOf(kvOffloadComparison));
    renderApp(`/experiments/${NAME}`);
    expect(await screen.findByRole("heading", { name: "With and without KV offload" })).toBeInTheDocument();
    expect(screen.getAllByLabelText(/^KV offload change of/)).toHaveLength(2);
    expect(screen.queryByText("This workload reuses no KV cache")).not.toBeInTheDocument();
    const block = changeBlock("c2");
    // The baseline has no LMCache settings, so its name is its layer alone.
    expect(block).toHaveTextContent(
      "KV offload lmcache, Storage tiers none, Memory tier (GB) 20 c2 against KV offload none c1",
    );
    // c2's end-to-end change in the golden, faster with LMCache.
    expect(rowOf(block, "End-to-end")).toHaveTextContent("−375 ms −755 ms to +5.34 ms");
    expect(rowOf(block, "Prefill")).toHaveTextContent(/ to /);
    // Queue, decode and other did not move on any run: an interval with no width shows the value alone, and still
    // says how it was found.
    for (const part of ["Queue", "Decode", "Other"])
      expect(rowOf(block, part).lastElementChild).toHaveTextContent(/^0 ms$/);
    const repeats = "Mean of 2 runs against 2, Welch 95% interval.";
    await userEvent.hover(within(rowOf(block, "Queue")).getByText("0 ms"));
    expect(await screen.findByText(repeats)).toBeInTheDocument();
    // The rate's tooltip has the same words, so this one must be gone before its hover proves anything.
    await userEvent.unhover(within(rowOf(block, "Queue")).getByText("0 ms"));
    await waitForElementToBeRemoved(() => screen.queryByText(repeats));
    // The golden's bursts slow neighbouring requests together, so batch means give the paired intervals their width.
    expect(rowOf(block, PAIRED[0]!)).toHaveTextContent("−373 ms −374 ms to −372 ms, 100 pairs");
    expect(rowOf(block, PAIRED[1]!)).toHaveTextContent("−355 ms −365 ms to −345 ms, 100 pairs");
    await userEvent.hover(within(rowOf(block, PAIRED[1]!)).getByText("−355 ms", { exact: false }));
    expect(
      await screen.findByText(
        "Mean difference over 100 pairs of requests, 95% interval from 20 batch means in schedule order.",
      ),
    ).toBeInTheDocument();
    expect(rowOf(block, "SLO-max rate")).toHaveTextContent("+40 RPS +27.8 RPS to +52.2 RPS");
    await userEvent.hover(within(rowOf(block, "SLO-max rate")).getByText("+40 RPS", { exact: false }));
    expect(await screen.findByText(repeats)).toBeInTheDocument();
  });

  it("says single run, unavailable with its reason, and a lower bound with no interval", async () => {
    serveExperiment(analysisOf(kvOffloadComparison));
    renderApp(`/experiments/${NAME}`);
    await screen.findByRole("heading", { name: "With and without KV offload" });
    const block = changeBlock("c3");
    expect(block).toHaveTextContent("Storage tiers fs_native, Memory tier (GB) 40 c3 against");
    expect(rowOf(block, "End-to-end")).toHaveTextContent("−500 ms single run");
    for (const part of SPLIT.slice(1)) expect(rowOf(block, part)).toHaveTextContent("unavailable");
    await userEvent.hover(within(rowOf(block, "Queue")).getByText("unavailable"));
    expect(await screen.findByText("run C1: no response time split at stage 1")).toBeInTheDocument();
    for (const row of PAIRED) expect(rowOf(block, row)).toHaveTextContent("unavailable");
    await userEvent.hover(within(rowOf(block, PAIRED[0]!)).getByText("unavailable"));
    expect(await screen.findByText("run C1 does not number its requests")).toBeInTheDocument();
    const rate = rowOf(block, "SLO-max rate");
    expect(rate.lastElementChild).toHaveTextContent(/^at least \+48 RPS$/);
    await userEvent.hover(within(rate).getByText("at least +48 RPS"));
    expect(
      await screen.findByText("1 run against 2. A lower bound: a run with LMCache held its SLOs at every stage."),
    ).toBeInTheDocument();
  });

  it("shows a bound from repeats without the interval bench computed before it knew", async () => {
    // bench marks a bound after its Welch interval, so a bound from two runs a side keeps one; c2 with a run that
    // held its SLOs throughout would be this.
    const bounded = structuredClone(kvOffloadComparison);
    const rate = bounded.kv_offload_changes!.find((change) => change.configuration_id === "c2")!.slo_max_rps;
    rate.is_lower_bound = true;
    serveExperiment(analysisOf(bounded));
    renderApp(`/experiments/${NAME}`);
    await screen.findByRole("heading", { name: "With and without KV offload" });
    const row = rowOf(changeBlock("c2"), "SLO-max rate");
    expect(row.lastElementChild).toHaveTextContent(/^at least \+40 RPS$/);
    await userEvent.hover(within(row).getByText("at least +40 RPS"));
    expect(
      await screen.findByText(
        "Mean of 2 runs against 2. A lower bound: a run with LMCache held its SLOs at every stage.",
      ),
    ).toBeInTheDocument();
  });

  it("calls the changes LMCache's cost on a workload that reuses nothing, and shows an upper bound", async () => {
    serveExperiment(analysisOf(kvOffloadNoReuseComparison));
    renderApp(`/experiments/${NAME}`);
    expect(await screen.findByText("This workload reuses no KV cache")).toBeInTheDocument();
    const block = changeBlock("c2");
    expect(rowOf(block, "End-to-end")).toHaveTextContent("+62.5 ms single run");
    expect(rowOf(block, "SLO-max rate").lastElementChild).toHaveTextContent(/^at most −10 RPS$/);
  });

  it("says which runs and stage each change was measured on", async () => {
    serveExperiment(analysisOf(kvOffloadMixedLaddersComparison));
    renderApp(`/experiments/${NAME}`);
    await screen.findByRole("heading", { name: "With and without KV offload" });
    const block = changeBlock("c2");
    const measured = within(block).getByText(/^At stage/);
    expect(measured).toHaveTextContent(
      "At stage 4, 140 RPS offered, the highest valid in every run, on 2 runs against 2 with the same load steps",
    );
    await userEvent.hover(measured);
    expect(await screen.findByText("Runs F3, F4 against F1, F2.")).toBeInTheDocument();
    expect(rowOf(block, "End-to-end")).toHaveTextContent("−375 ms −755 ms to +5.34 ms");
  });

  it("reads the changes at the highest stage where every run met its SLOs, below the comparison's reference stage", async () => {
    expect(kvOffloadPastCapacityComparison.reference_stage_index).toBe(2);
    serveExperiment(analysisOf(kvOffloadPastCapacityComparison));
    renderApp(`/experiments/${NAME}`);
    await screen.findByRole("heading", { name: "With and without KV offload" });
    const block = changeBlock("c2");
    expect(within(block).getByText(/^At stage/)).toHaveTextContent(
      "At stage 1, 100 RPS offered, the highest where every run met its SLOs, on 2 runs against 2 with the same load steps",
    );
    await userEvent.hover(within(block).getByText(/^At stage/));
    expect(
      await screen.findByText(
        "Runs B1, B2 against A1, A2. An SLO that could not be measured, with too few requests, counts as missed.",
      ),
    ).toBeInTheDocument();
    expect(rowOf(block, "End-to-end")).toHaveTextContent("−375 ms −755 ms to +5.34 ms");
  });

  it("says no stage had every run meet its SLOs when none did, and why the changes are unavailable", async () => {
    // What bench writes when no stage was valid with its SLOs met in every run: runs, no stage, and a reason.
    const unsustained = structuredClone(kvOffloadPastCapacityComparison);
    const change = unsustained.kv_offload_changes![0]!;
    const reason =
      "no stage where every run met its SLOs: an SLO that could not be measured, with too few requests, counts as missed";
    delete change.reference_stage_index;
    delete change.offered_rps;
    for (const part of [change.e2e, change.queue, change.prefill, change.decode, change.other]) {
      for (const key of ["value", "ci_low", "ci_high", "method"] as const) delete part[key];
      part.unavailable_reason = reason;
    }
    change.paired_ttft = change.paired_e2e = { pairs: 0, unavailable_reason: reason };
    serveExperiment(analysisOf(unsustained));
    renderApp(`/experiments/${NAME}`);
    await screen.findByRole("heading", { name: "With and without KV offload" });
    const block = changeBlock("c2");
    expect(
      within(block).getByText("On 2 runs against 2 with the same load steps; no stage where every run met its SLOs"),
    ).toBeInTheDocument();
    await userEvent.hover(within(rowOf(block, "End-to-end")).getByText("unavailable"));
    expect(await screen.findByText(reason)).toBeInTheDocument();
    expect(rowOf(block, "SLO-max rate")).toHaveTextContent("+40 RPS +27.8 RPS to +52.2 RPS");
  });

  it("says nothing of what a change was measured on in a comparison from before bench recorded it", async () => {
    const older = structuredClone(kvOffloadComparison);
    for (const change of older.kv_offload_changes!) {
      delete change.run_ids;
      delete change.baseline_run_ids;
      delete change.reference_stage_index;
      delete change.offered_rps;
      delete change.slos_judged;
      delete change.paired_e2e.batches;
    }
    serveExperiment(analysisOf(older));
    renderApp(`/experiments/${NAME}`);
    await screen.findByRole("heading", { name: "With and without KV offload" });
    const block = changeBlock("c2");
    expect(within(block).queryByText(/^At stage/)).not.toBeInTheDocument();
    expect(rowOf(block, "End-to-end")).toHaveTextContent("−375 ms −755 ms to +5.34 ms");
    // Its paired interval was a Student t interval over the pairs, with no batches.
    await userEvent.hover(within(rowOf(block, PAIRED[1]!)).getByText("−355 ms", { exact: false }));
    expect(
      await screen.findByText("Mean difference over 100 pairs of requests, Student t 95% interval."),
    ).toBeInTheDocument();
  });

  it("lists a session's configuration that is not ranked, with why", async () => {
    const reason = "only probe or screening runs: the session ranks the configurations it confirmed on its full ladder";
    const [first, ...rest] = winnerComparison.configurations;
    const unranked = { ...first!, is_pareto: false, reference_ttft_p95_seconds: undefined, unranked_reason: reason };
    serveExperiment(analysisOf({ ...winnerComparison, configurations: [unranked, ...rest] }));
    renderApp(`/experiments/${NAME}`);
    expect(await screen.findByText(`Not ranked: ${reason}`)).toBeInTheDocument();
  });

  it("labels the KV offload knobs in the configurations table", async () => {
    serveExperiment(analysisOf(kvOffloadComparison));
    renderApp(`/experiments/${NAME}`);
    const table = (await screen.findByRole("heading", { name: "Configurations" })).parentElement!;
    const rows = within(table).getAllByRole("row");
    expect(rows[3]).toHaveTextContent("KV offload lmcache, Storage tiers fs_native, Memory tier (GB) 40");
  });

  it("shows each run's KV offload in the runs table when the experiment varies it", async () => {
    const detail = detailWith(null);
    const run = (id: string, kvOffload: string) => ({
      ...succeededRun,
      id,
      name: `kv-${kvOffload}`,
      experiment: NAME,
      knobs: { kv_offload: kvOffload },
    });
    server.use(
      http.get(`${TEST_API_BASE_URL}/experiments/:name`, () =>
        HttpResponse.json<ExperimentDetail>({
          ...detail,
          run_count: 2,
          varied_knobs: ["kv_offload"],
          comparison: {
            ...detail.comparison,
            runs: [run("01JKVOFFLOADON000000000000", "lmcache"), run("01JKVOFFLOADOFF00000000000", "none")],
            knobs: [{ name: "kv_offload", values: ["lmcache", "none"], differs: true }],
          },
        }),
      ),
    );
    renderApp(`/experiments/${NAME}`);
    const table = (await screen.findByRole("heading", { name: "Runs" })).parentElement!;
    expect(within(table).getByRole("row", { name: /kv-lmcache/ })).toHaveTextContent("KV offload lmcache");
    expect(within(table).getByRole("row", { name: /kv-none/ })).toHaveTextContent("KV offload none");
  });

  it("names each run's LMCache placement in the runs table when the experiment varies it", async () => {
    const detail = detailWith(null);
    const run = (id: string, placement: string) => ({
      ...succeededRun,
      id,
      name: `lmcache-${placement}`,
      experiment: NAME,
      knobs: { "kv_offload.placement": placement },
    });
    server.use(
      http.get(`${TEST_API_BASE_URL}/experiments/:name`, () =>
        HttpResponse.json<ExperimentDetail>({
          ...detail,
          run_count: 2,
          varied_knobs: ["kv_offload.placement"],
          comparison: {
            ...detail.comparison,
            runs: [run("01JPLACEMENTCONTAINER00000", "container"), run("01JPLACEMENTSIDECAR0000000", "sidecar")],
            knobs: [{ name: "kv_offload.placement", values: ["container", "sidecar"], differs: true }],
          },
        }),
      ),
    );
    renderApp(`/experiments/${NAME}`);
    expect(await screen.findByText(/varying LMCache placement/)).toBeInTheDocument();
    const table = screen.getByRole("heading", { name: "Runs" }).parentElement!;
    expect(within(table).getByRole("row", { name: /lmcache-container/ })).toHaveTextContent(
      "LMCache placement In vLLM's container",
    );
    expect(within(table).getByRole("row", { name: /lmcache-sidecar/ })).toHaveTextContent(
      "LMCache placement In a sidecar",
    );
  });
});
