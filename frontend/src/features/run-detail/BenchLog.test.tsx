import { screen } from "@testing-library/react";
import { http, HttpResponse } from "msw";
import { describe, expect, it } from "vitest";
import type { RunDetail } from "../../api/types";
import { failedRun, runningRunDetail, succeededRun } from "../../test/fixtures";
import { signedInAs } from "../../test/auth";
import { renderApp } from "../../test/render";
import { server, TEST_API_BASE_URL as API } from "../../test/server";

describe("a run's bench log", () => {
  it("shows while the run is active", async () => {
    server.use(
      http.get(`${API}/runs/:runId`, () => HttpResponse.json<RunDetail>(runningRunDetail)),
      http.get(`${API}/runs/:runId/logs`, () =>
        HttpResponse.json({ source: "bench", lines: ["stage 1 started", "stage 1 done"] }),
      ),
    );
    signedInAs("viewer"); // read is enough, as for bench.log in the bundle
    renderApp(`/runs/${runningRunDetail.id}`);
    const log = await screen.findByLabelText("Bench log");
    expect(log).toHaveTextContent("stage 1 started");
    expect(screen.getByText(/following the run/)).toBeInTheDocument();
  });

  it("is not shown once the run has finished (bench.log is under Files)", async () => {
    renderApp(`/runs/${succeededRun.id}`);
    await screen.findByText(succeededRun.name);
    expect(screen.queryByLabelText("Bench log")).toBeNull();
  });

  it("shows after a failure whose bundle has no bench.log (bench was killed)", async () => {
    server.use(
      http.get(`${API}/runs/:runId`, () => HttpResponse.json<RunDetail>({ ...failedRun })),
      http.get(`${API}/runs/:runId/files`, () => HttpResponse.json([{ path: "spec.yaml", size: 10 }])),
      http.get(`${API}/runs/:runId/logs`, () => HttpResponse.json({ source: "bench", lines: ["OOM soon"] })),
    );
    renderApp(`/runs/${failedRun.id}`);
    expect(await screen.findByLabelText("Bench log")).toHaveTextContent("OOM soon");
    expect(screen.queryByText(/following the run/)).toBeNull();
  });
});
