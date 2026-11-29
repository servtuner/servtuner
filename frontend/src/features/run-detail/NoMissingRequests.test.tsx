import { renderHook, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { delay, http, HttpResponse } from "msw";
import { describe, expect, it, vi } from "vitest";
import { createApiClient } from "../../api/client";
import { ApiClientContext, useRunDocument } from "../../api/hooks";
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

describe("a run the api can't list (its files answer 404)", () => {
  it("asks for no document when its file list is a 404", async () => {
    const asked: string[] = [];
    server.use(
      http.get(`${API}/runs/:runId`, () =>
        HttpResponse.json<RunDetail>({ ...runningRunDetail, status: "awaiting_config" }),
      ),
      http.get(`${API}/runs/:runId/files`, () => HttpResponse.json({ detail: "no bundle" }, { status: 404 })),
      ...["analysis", "recommendations", "capacity"].map((path) =>
        http.get(`${API}/runs/:runId/${path}`, () => {
          asked.push(path);
          return HttpResponse.json({ detail: "not analysed" }, { status: 404 });
        }),
      ),
    );
    renderApp(`/runs/${runningRunDetail.id}`);
    await screen.findByText(runningRunDetail.name);
    await new Promise((resolve) => setTimeout(resolve, 300));
    expect(asked).toEqual([]);
  });
});

describe("a document bench writes while the run keeps its status", () => {
  it("is found once the run's file listing is older than a poll", async () => {
    let files = [{ path: "spec.yaml", size_bytes: 200 }];
    server.use(
      http.get(`${API}/runs/:runId/files`, () => HttpResponse.json(files)),
      http.get(`${API}/runs/:runId/environment`, () => HttpResponse.json({ written: true })),
    );
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const wrapper = ({ children }: { children: ReactNode }) => (
      <ApiClientContext.Provider value={createApiClient(API)}>
        <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
      </ApiClientContext.Provider>
    );
    const first = renderHook(() => useRunDocument("getEnvironment", runningRunDetail.id, "running"), { wrapper });
    await waitFor(() => expect(first.result.current.isSuccess).toBe(true));
    expect(first.result.current.data).toBeNull(); // not written yet
    first.unmount();

    files = [...files, { path: "environment.json", size_bytes: 300 }];
    const now = Date.now();
    vi.spyOn(Date, "now").mockReturnValue(now + 10_000); // the listing is now stale
    queryClient.removeQueries({ queryKey: ["run", runningRunDetail.id, "getEnvironment"] });
    const again = renderHook(() => useRunDocument("getEnvironment", runningRunDetail.id, "running"), { wrapper });
    await waitFor(() => expect(again.result.current.data).toEqual({ written: true }));
    vi.restoreAllMocks();
  });
});

// Long enough for the test to cancel the listing while it is in flight.
const LISTING_DELAY_MS = 200;

describe("a file listing cancelled mid-flight (the run's status changed)", () => {
  it("cancels the document's query too, instead of asking for the document anyway", async () => {
    const asked: string[] = [];
    server.use(
      http.get(`${API}/runs/:runId/files`, async () => {
        await delay(LISTING_DELAY_MS);
        return HttpResponse.json([]);
      }),
      http.get(`${API}/runs/:runId/recommendations`, () => {
        asked.push("recommendations");
        return HttpResponse.json({ detail: "not analysed" }, { status: 404 });
      }),
    );
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const wrapper = ({ children }: { children: ReactNode }) => (
      <ApiClientContext.Provider value={createApiClient(API)}>
        <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
      </ApiClientContext.Provider>
    );
    renderHook(() => useRunDocument("getRecommendations", runningRunDetail.id, "running"), { wrapper });
    // The run's file listing, as useRunDocument keys it, cancelled while it is still on the wire.
    await waitFor(() => expect(queryClient.isFetching({ queryKey: ["run", runningRunDetail.id, "files"] })).toBe(1));
    await queryClient.cancelQueries({ queryKey: ["run", runningRunDetail.id, "files"] });
    await new Promise((resolve) => setTimeout(resolve, LISTING_DELAY_MS * 2));
    expect(asked).toEqual([]);
  });
});
