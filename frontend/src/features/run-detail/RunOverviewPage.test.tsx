import { act, screen, within } from "@testing-library/react";
import { focusManager } from "@tanstack/react-query";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { describe, expect, it } from "vitest";
import { managedTarget, runningRun, succeededRun, succeededRunDetail } from "../../test/fixtures";
import { degradedAnalysis, goldenAnalysis, recommendations, unusableAnalysis } from "../../test/bundles";
import { signedInAs } from "../../test/auth";
import { renderApp } from "../../test/render";
import { server, TEST_API_BASE_URL } from "../../test/server";

// The analysis documents the overview's answer reads.
function serveAnalysis(analysis = goldenAnalysis) {
  server.use(
    http.get(`${TEST_API_BASE_URL}/runs/:runId/analysis`, () => HttpResponse.json(analysis)),
    http.get(`${TEST_API_BASE_URL}/runs/:runId/recommendations`, () => HttpResponse.json(recommendations)),
  );
}

describe("run overview", () => {
  it("answers first: the verdict, the top recommendation and what next, then the stages", async () => {
    serveAnalysis();
    renderApp(`/runs/${succeededRun.id}`);
    expect(await screen.findByRole("heading", { name: succeededRun.name })).toBeInTheDocument();
    const verdict = await screen.findByText("the most load it held within its SLOs");
    expect(verdict.previousElementSibling).toHaveTextContent(/^\d[\d.]* RPS$/);
    expect(screen.getByText(/^Stage \d+ \(.* RPS\) met every SLO and was the heaviest stage/)).toBeInTheDocument();
    expect(await screen.findByText(/^(Top recommendation|Urgent \(\w+ confidence\)):$/)).toBeInTheDocument();
    expect(screen.getByRole("link", { name: `Compare in ${succeededRun.experiment}` })).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Plan capacity" })).toBeNull(); // single-server deployments
    expect(screen.queryByRole("link", { name: "Tune this server" })).toBeNull(); // not a managed server's run
    // The answer comes before the stages, which come before the record.
    const order = [
      "the most load it held within its SLOs",
      "Stages",
      "Run details: ID, spec hash, labels, times and status timeline",
    ];
    const nodes = order.map((text) => screen.getByText(text));
    for (const [before, after] of nodes.slice(0, -1).map((node, index) => [node, nodes[index + 1]!] as const))
      expect(before.compareDocumentPosition(after) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    // An analysed run's stages come from its analysis: p95s with intervals, no early-summary figure.
    expect(screen.queryByText(/^Max sustainable RPS/)).toBeNull();
    const lastStage = screen.getByRole("row", { name: /^3 80 / });
    expect(within(lastStage).getByText(/^146 ms/)).toBeInTheDocument();
    expect(within(lastStage).getByText("valid")).toBeInTheDocument();
    expect(screen.getByText("max_num_seqs=128")).toBeVisible(); // what it measured stays in view
  });

  it("says a run is gone when it was deleted elsewhere, instead of showing it as last loaded", async () => {
    let deleted = false;
    server.use(
      http.get(`${TEST_API_BASE_URL}/runs/${succeededRun.id}`, () =>
        deleted
          ? HttpResponse.json({ detail: { code: "not_found", message: "no such run" } }, { status: 404 })
          : HttpResponse.json(succeededRunDetail),
      ),
    );
    renderApp(`/runs/${succeededRun.id}`);
    expect(await screen.findByRole("heading", { name: succeededRun.name })).toBeInTheDocument();
    deleted = true;
    try {
      act(() => focusManager.setFocused(false));
      act(() => focusManager.setFocused(true));
      expect(await screen.findByText("Run not found")).toBeInTheDocument();
    } finally {
      act(() => focusManager.setFocused(undefined));
    }
  });

  it("shows bench's early summary until the run is analysed", async () => {
    server.use(
      http.get(`${TEST_API_BASE_URL}/runs/:runId/analysis`, () =>
        HttpResponse.json({ detail: "not yet" }, { status: 404 }),
      ),
    );
    renderApp(`/runs/${succeededRun.id}`);
    expect(await screen.findByText("Max sustainable RPS: 10 req/s")).toBeInTheDocument();
    const invalidStage = screen.getByRole("row", { name: /invalid, client-bound/ });
    expect(within(invalidStage).getAllByText("n/a")).toHaveLength(2);
  });

  it("names the stage that missed an SLO when one brackets the SLO-max", async () => {
    const [held, missed] = goldenAnalysis.stages.slice(-2);
    serveAnalysis({
      ...goldenAnalysis,
      capacity: {
        ...goldenAnalysis.capacity,
        slo_max: {
          rps: 7.8,
          is_interpolated: true,
          valid_stage_index: held!.stage_index,
          failed_stage_index: missed!.stage_index,
          limiting_slo: "ttft_p95",
        },
      },
    });
    renderApp(`/runs/${succeededRun.id}`);
    expect(await screen.findByText("7.8 RPS")).toBeInTheDocument();
    expect(
      screen.getByText(
        `Stage ${held!.stage_index} (${held!.offered_rps} RPS) met every SLO; stage ${missed!.stage_index} (${missed!.offered_rps} RPS) missed TTFT p95.`,
      ),
    ).toBeInTheDocument();
  });

  it("says a run's answer is still to come, or why a failed run has none", async () => {
    renderApp(`/runs/${runningRun.id}`);
    expect(
      await screen.findByText(/^Still running.*: the answer appears here when it finishes\.$/),
    ).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Plan capacity" })).toBeNull();
    server.use(
      http.get(`${TEST_API_BASE_URL}/runs/:runId`, () =>
        HttpResponse.json({ ...succeededRunDetail, status: "failed", failure_message: "bench exited", exit_code: 2 }),
      ),
    );
    renderApp(`/runs/${succeededRun.id}`);
    expect(await screen.findByText("Failed: bench exited (exit code 2)")).toBeInTheDocument();
    server.use(
      http.get(`${TEST_API_BASE_URL}/runs/:runId`, () =>
        HttpResponse.json({
          ...succeededRunDetail,
          status: "failed",
          failure_message: "Error (exit code 4)",
          exit_code: 4,
        }),
      ),
    );
    renderApp(`/runs/${succeededRun.id}`);
    expect(await screen.findByText("Failed: Error (exit code 4)")).toBeInTheDocument();
  });

  it("says which run a pending run waits for", async () => {
    const ahead = { id: runningRun.id, name: "ahead" };
    server.use(
      http.get(`${TEST_API_BASE_URL}/runs/:runId`, () =>
        HttpResponse.json({ ...succeededRunDetail, status: "pending", waits_for: ahead }),
      ),
    );
    renderApp(`/runs/${succeededRun.id}`);
    expect(await screen.findByRole("link", { name: "ahead" })).toHaveAttribute("href", `/runs/${ahead.id}`);
    expect(screen.getByText(/to finish: both send load to the same server/)).toBeInTheDocument();
  });

  it("offers Clone this run and Schedule this spec only to roles that can create runs", async () => {
    renderApp(`/runs/${succeededRun.id}`);
    expect(await screen.findByRole("link", { name: "Clone this run" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Schedule this spec" })).toBeInTheDocument();
  });

  it("hides Clone this run and Schedule this spec from a viewer", async () => {
    signedInAs("viewer");
    renderApp(`/runs/${succeededRun.id}`);
    expect(await screen.findByRole("heading", { name: succeededRun.name })).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Clone this run" })).toBeNull();
    expect(screen.queryByRole("link", { name: "Schedule this spec" })).toBeNull();
  });

  it("keeps the ID, labels and status timeline under Run details until opened", async () => {
    renderApp(`/runs/${succeededRun.id}`);
    const details = await screen.findByRole("button", { name: /^Run details/ });
    expect(details).toHaveAttribute("aria-expanded", "false");
    await userEvent.click(details);
    expect(details).toHaveAttribute("aria-expanded", "true");
    expect(screen.getByText("team=serving")).toBeInTheDocument();
    const titles = (await screen.findAllByText(/^(resolve|load|finalize): /)).map((node) => node.textContent);
    expect(titles).toEqual(["resolve: running", "load: running (stage-1)", "finalize: succeeded"]);
    expect(screen.getByText("bundle written")).toBeInTheDocument();
  });

  it("links the run to its managed server and tuning session, from its labels", async () => {
    const labelled = {
      ...succeededRunDetail,
      labels: {
        "servtuner.managed-target": managedTarget.id.toLowerCase(),
        "servtuner.dev/tuning-session": "01jsession0000000000000000a",
      },
    };
    server.use(http.get(`${TEST_API_BASE_URL}/runs/:runId`, () => HttpResponse.json(labelled)));
    renderApp(`/runs/${succeededRun.id}`);
    expect(await screen.findByRole("link", { name: managedTarget.name })).toHaveAttribute(
      "href",
      `/managed-targets/${managedTarget.id}`,
    );
    expect(screen.getByRole("link", { name: "01JSESSION0000000000000000A" })).toHaveAttribute(
      "href",
      "/tuning/01JSESSION0000000000000000A",
    );
    expect(screen.getByRole("link", { name: "Tune this server" })).toHaveAttribute(
      "href",
      `/tuning/new?target=${managedTarget.id}`,
    );
    expect(screen.getByRole("link", { name: succeededRun.experiment! })).toHaveAttribute(
      "href",
      `/experiments/${succeededRun.experiment}`,
    );
  });

  it("omits the summary when the run has none", async () => {
    renderApp(`/runs/${runningRun.id}`);
    expect(await screen.findByRole("heading", { name: runningRun.name })).toBeInTheDocument();
    expect(await screen.findByText("No events reported yet.")).toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "Summary" })).toBeNull();
  });

  it("reports an unknown run", async () => {
    renderApp("/runs/does-not-exist");
    expect(await screen.findByRole("alert")).toHaveTextContent("No run has the ID does-not-exist.");
  });

  it("shows an error when the API fails", async () => {
    server.use(http.get(`${TEST_API_BASE_URL}/runs/:runId`, () => new HttpResponse(null, { status: 500 })));
    renderApp(`/runs/${succeededRun.id}`);
    expect(await screen.findByRole("alert")).toHaveTextContent("The server failed (HTTP 500).");
  });

  it("lists a degraded run's quality issues under its title", async () => {
    server.use(
      http.get(`${TEST_API_BASE_URL}/runs/:runId`, () =>
        HttpResponse.json({ ...succeededRunDetail, quality_grade: "degraded" }),
      ),
      http.get(`${TEST_API_BASE_URL}/runs/:runId/analysis`, () => HttpResponse.json(degradedAnalysis)),
    );
    renderApp(`/runs/${succeededRun.id}`);
    expect(await screen.findByText("Degraded: some measurements are less certain")).toBeInTheDocument();
    expect(screen.getByText("dcgm was not collected")).toBeInTheDocument();
    expect(screen.getByText("Stage 2: send lag grew across the stage")).toBeInTheDocument();
    // The other tabs point back to the list instead of repeating it.
    await userEvent.click(screen.getByRole("tab", { name: "Files" }));
    expect(screen.getByText(/^Degraded: .* on the Overview tab/)).toBeInTheDocument();
    expect(screen.queryByText("dcgm was not collected")).toBeNull();
  });

  it("says a run without SLOs has none, not that its stages missed them", async () => {
    serveAnalysis({
      ...goldenAnalysis,
      capacity: {},
      stages: goldenAnalysis.stages.map((stage) => ({ ...stage, slo_results: undefined })),
    });
    renderApp(`/runs/${succeededRun.id}`);
    expect(await screen.findByText(/^This run sets no SLO, so there is no SLO-max/)).toBeInTheDocument();
    expect(screen.queryByText(/met them/)).toBeNull();
  });

  it("doesn't offer to tune a server that was deleted", async () => {
    serveAnalysis();
    server.use(
      http.get(`${TEST_API_BASE_URL}/runs/:runId`, () =>
        HttpResponse.json({
          ...succeededRunDetail,
          labels: {
            "servtuner.managed-target": managedTarget.id.toLowerCase(),
            "servtuner.managed-target-name": "gone",
          },
        }),
      ),
      http.get(`${TEST_API_BASE_URL}/managed-targets`, () => HttpResponse.json([])),
    );
    renderApp(`/runs/${succeededRun.id}`);
    expect(await screen.findByText("gone (deleted)")).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Tune this server" })).toBeNull();
  });

  it("shows no quality notice on a good run", async () => {
    server.use(
      http.get(`${TEST_API_BASE_URL}/runs/:runId`, () =>
        HttpResponse.json({ ...succeededRunDetail, quality_grade: "good" }),
      ),
      http.get(`${TEST_API_BASE_URL}/runs/:runId/analysis`, () => HttpResponse.json(degradedAnalysis)),
    );
    renderApp(`/runs/${succeededRun.id}`);
    expect(await screen.findByText("Succeeded")).toBeInTheDocument();
    expect(screen.queryByText(/^Degraded/)).toBeNull();
  });

  it("says when a finished run measured nothing usable, and why", async () => {
    server.use(
      http.get(`${TEST_API_BASE_URL}/runs/:runId`, () =>
        HttpResponse.json({ ...succeededRunDetail, quality_grade: "unusable" }),
      ),
      http.get(`${TEST_API_BASE_URL}/runs/:runId/analysis`, () =>
        HttpResponse.json({
          ...unusableAnalysis,
          stages: unusableAnalysis.stages.map((stage) => ({
            ...stage,
            slo_results: [{ slo: "ttft_p95", threshold: 0.5, is_met: false }],
          })),
        }),
      ),
    );
    renderApp(`/runs/${succeededRun.id}`);
    expect(await screen.findByText("No usable result: bench CPU at its limit")).toBeInTheDocument();
    expect(screen.getAllByText("No usable result").length).toBeGreaterThan(0); // the badges
    expect(screen.queryByText("Succeeded")).toBeNull();
    // The verdict doesn't repeat the reason, and there is nothing to plan capacity from.
    expect(await screen.findByText("No stage held every SLO, so there is no SLO-max.")).toBeInTheDocument();
    expect(screen.getAllByText(/bench CPU at its limit/)).toHaveLength(1);
    expect(screen.queryByRole("link", { name: "Plan capacity" })).toBeNull();
  });
});
