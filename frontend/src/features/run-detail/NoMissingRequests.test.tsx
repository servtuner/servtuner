import { screen } from "@testing-library/react";
import { http, HttpResponse } from "msw";
import { describe, expect, it } from "vitest";
import type { RunDetail } from "../../api/types";
import { runningRunDetail } from "../../test/fixtures";
import { renderApp } from "../../test/render";
import { server, TEST_API_BASE_URL as API } from "../../test/server";

describe("a run with no analysis yet", () => {
  it("asks for no analysis file, so the console has no 404s", async () => {
    const asked: string[] = [];
    server.use(
      http.get(`${API}/runs/:runId`, () => HttpResponse.json<RunDetail>(runningRunDetail)),
      // Running: bench has written the spec and its first snapshot, nothing analysed.
      http.get(`${API}/runs/:runId/files`, () =>
        HttpResponse.json([
          { path: "spec.yaml", size_bytes: 200 },
          { path: "target/snapshot-pre.json", size_bytes: 900 },
        ]),
      ),
      ...["analysis", "recommendations", "capacity", "charts/client_timeseries", "charts/histograms"].map((path) =>
        http.get(`${API}/runs/:runId/${path}`, () => {
          asked.push(path);
          return HttpResponse.json({ detail: "not analysed" }, { status: 404 });
        }),
      ),
    );
    renderApp(`/runs/${runningRunDetail.id}`);
    expect(await screen.findByText(/Still running/)).toBeInTheDocument();
    await new Promise((resolve) => setTimeout(resolve, 300));
    expect(asked).toEqual([]);
  });
});
