import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { describe, expect, it } from "vitest";
import {
  bundleFiles,
  capacity,
  pricedCapacity,
  bifrostRecommendations,
  degradedAnalysis,
  inflight,
  serverChart,
  environment,
  snapshot,
  goldenAnalysis,
  histograms,
  kvOffloadAnalysis,
  recommendations,
  timeseries,
} from "../../test/bundles";
import { succeededRun, succeededRunDetail } from "../../test/fixtures";
import { renderApp } from "../../test/render";
import { server, TEST_API_BASE_URL } from "../../test/server";

const RUN = `${TEST_API_BASE_URL}/runs/:runId`;

/** The run as a router's (Bifrost): routers scale out, so their capacity is a replica table. */
function serveRouterRun() {
  server.use(http.get(RUN, () => HttpResponse.json({ ...succeededRunDetail, target_type: "bifrost" })));
}

function serveAnalysed(analysis = degradedAnalysis) {
  server.use(
    http.get(`${RUN}/analysis`, () => HttpResponse.json(analysis)),
    http.get(`${RUN}/charts/client_timeseries`, () => HttpResponse.json(timeseries)),
    http.get(`${RUN}/charts/histograms`, () => HttpResponse.json(histograms)),
    http.get(`${RUN}/recommendations`, () => HttpResponse.json(recommendations)),
    http.get(`${RUN}/capacity`, () => HttpResponse.json(capacity)),
    http.get(`${RUN}/files`, () => HttpResponse.json(bundleFiles)),
    http.get(`${RUN}/environment`, () => HttpResponse.json(environment)),
    http.get(`${RUN}/charts/inflight`, () => HttpResponse.json(inflight)),
    http.get(`${RUN}/charts/server`, () => HttpResponse.json(serverChart)),
    http.get(`${RUN}/snapshot`, () => HttpResponse.json(snapshot)),
  );
}

function serveNotAnalysed() {
  const notYet = () => HttpResponse.json({ detail: "not analysed" }, { status: 404 });
  server.use(
    http.get(`${RUN}/analysis`, notYet),
    http.get(`${RUN}/charts/client_timeseries`, notYet),
    http.get(`${RUN}/charts/histograms`, notYet),
    http.get(`${RUN}/recommendations`, notYet),
    http.get(`${RUN}/capacity`, notYet),
  );
}

describe("run detail tabs", () => {
  it("opens the tab named in the URL and keeps the choice in it", async () => {
    serveAnalysed();
    const { router } = renderApp(`/runs/${succeededRun.id}?tab=capacity`);
    expect(await screen.findByRole("tab", { name: "Capacity", selected: true })).toBeInTheDocument();
    await userEvent.click(screen.getByRole("tab", { name: "Latency" }));
    expect(router.state.location.search).toBe("?tab=latency");
    await userEvent.click(screen.getByRole("tab", { name: "Overview" }));
    expect(router.state.location.search).toBe("");
  });

  it("shows latency with intervals, n/a for too few samples, and validity per stage", async () => {
    serveAnalysed();
    renderApp(`/runs/${succeededRun.id}?tab=latency`);
    expect(
      await screen.findByRole("img", { name: /Time to first token p50, p95 and p99 over time/ }),
    ).toBeInTheDocument();
    const table = (await screen.findByRole("heading", { name: "Per stage, with 95% intervals" })).parentElement!;
    const rows = within(table).getAllByRole("row");
    expect(within(rows[1]!).getByText("Valid")).toBeInTheDocument();
    expect(within(rows[1]!).getByText("400 ms")).toBeInTheDocument();
    expect(within(rows[1]!).getAllByText("n/a (n=600)").length).toBeGreaterThan(0);
    expect(within(rows[3]!).getByText("Excluded")).toBeInTheDocument();
    expect(
      screen.getByRole("img", { name: /p95 time to first token and end-to-end latency against achieved/ }),
    ).toBeInTheDocument();
    expect(screen.getByRole("img", { name: /End-to-end histogram for stage 1/ })).toBeInTheDocument();
  });

  it("reads a golden analysis from bench's own test data", async () => {
    serveAnalysed(goldenAnalysis);
    renderApp(`/runs/${succeededRun.id}?tab=throughput`);
    const table = (await screen.findByRole("heading", { name: "Per stage" })).parentElement!;
    expect(within(table).getAllByRole("row")).toHaveLength(goldenAnalysis.stages.length + 1);
  });

  it("explains a run that has not been analysed yet", async () => {
    serveNotAnalysed();
    renderApp(`/runs/${succeededRun.id}?tab=latency`);
    expect(await screen.findByText("No latency over time yet")).toBeInTheDocument();
    expect(await screen.findByText("No stage statistics yet")).toBeInTheDocument();
  });

  it("says once that there is nothing to chart when no stage completed a request", async () => {
    const empty = structuredClone(degradedAnalysis);
    for (const stage of empty.stages) Object.assign(stage, { requests: 0, errors: 0 });
    serveAnalysed(empty);
    renderApp(`/runs/${succeededRun.id}?tab=latency`);
    expect(await screen.findByText("Nothing to chart")).toBeInTheDocument();
    expect(screen.getByText(/^No stage completed requests, so there is nothing to chart/)).toBeInTheDocument();
    expect(screen.queryByText("Latency over time")).toBeNull();
    await userEvent.click(screen.getByRole("tab", { name: "Config" }));
    expect(screen.queryByText("Nothing to chart")).toBeNull(); // only chart tabs give way
  });

  it("shows recommendation cards with their derivation and only the patches the bundle has", async () => {
    serveAnalysed();
    renderApp(`/runs/${succeededRun.id}?tab=recommendations`);
    expect(await screen.findByText("cpu.request")).toBeInTheDocument();
    expect(screen.getByText("0.35 cores")).toBeInTheDocument();
    expect(screen.getByText("roundup(0.27 × (1 + 0.2), 0.05) = 0.35")).toBeInTheDocument();
    expect(screen.getByText(/Sized for 49.99 RPS per replica at stage 1/)).toBeInTheDocument();
    const patch = await screen.findByRole("link", { name: "Download resources patch" });
    expect(patch).toHaveAttribute("href", `${TEST_API_BASE_URL}/runs/${succeededRun.id}/files/patches/resources.yaml`);
    expect(screen.queryByRole("link", { name: "Download bifrost config patch" })).toBeNull();
  });

  it("says one thing when nothing is sized and nothing calls for a change, with no patch to download", async () => {
    serveAnalysed();
    const document = { ...structuredClone(recommendations), operating_point: undefined, recommendations: [] };
    server.use(http.get(`${RUN}/recommendations`, () => HttpResponse.json(document)));
    renderApp(`/runs/${succeededRun.id}?tab=recommendations`);
    expect(await screen.findByText(/^Nothing to size or change:/)).toBeInTheDocument();
    expect(screen.queryByText(/No recommendations/)).toBeNull();
    expect(screen.queryByText(/advice below/)).toBeNull();
    // The bundle has a resources patch, but it carries no size: no download.
    expect(screen.queryByRole("link", { name: "Download resources patch" })).toBeNull();
  });

  it("keeps advice when nothing is sized, and says it still applies", async () => {
    serveAnalysed();
    const document = { ...structuredClone(recommendations), operating_point: undefined };
    server.use(http.get(`${RUN}/recommendations`, () => HttpResponse.json(document)));
    renderApp(`/runs/${succeededRun.id}?tab=recommendations`);
    expect(await screen.findByText(/nothing is sized\. The advice below still applies\./)).toBeInTheDocument();
    expect(screen.getByText("cpu.request")).toBeInTheDocument();
  });

  it("shows a memory recommendation and its range in binary units", async () => {
    const document = structuredClone(recommendations);
    Object.assign(document.recommendations[0]!, {
      unit: "bytes",
      current: null,
      recommended: 512 * 1024 ** 2,
      min: 256 * 1024 ** 2,
      max: 1.5 * 1024 ** 3,
    });
    serveAnalysed();
    server.use(http.get(`${RUN}/recommendations`, () => HttpResponse.json(document)));
    renderApp(`/runs/${succeededRun.id}?tab=recommendations`);
    expect(await screen.findByText("512 MiB")).toBeInTheDocument();
    expect(screen.getByText("range 256 MiB to 1.5 GiB")).toBeInTheDocument();
  });

  it("says an operating-point caveat once, above the cards", async () => {
    const caveat = "No stage failed the SLOs, so 49.99 RPS is the highest load tested.";
    const document = structuredClone(recommendations);
    document.operating_point.caveats = [caveat];
    document.recommendations[0]!.caveats = [...document.recommendations[0]!.caveats, caveat];
    serveAnalysed();
    server.use(http.get(`${RUN}/recommendations`, () => HttpResponse.json(document)));
    renderApp(`/runs/${succeededRun.id}?tab=recommendations`);
    expect(await screen.findByText("About the load these sizes are for")).toBeInTheDocument();
    expect(screen.getAllByText(caveat)).toHaveLength(1);
    expect(screen.getByText("The CPU peak is a 1-minute average.")).toBeInTheDocument();
  });

  it("prices a router's capacity rows and shows how a replica was priced", async () => {
    serveAnalysed();
    serveRouterRun();
    server.use(http.get(`${RUN}/capacity`, () => HttpResponse.json(pricedCapacity)));
    renderApp(`/runs/${succeededRun.id}?tab=capacity`);
    expect(await screen.findByRole("columnheader", { name: "Cost per hour" })).toBeInTheDocument();
    expect(screen.getByRole("cell", { name: "$4.20" })).toBeInTheDocument();
    expect(screen.getByText(/\$1\.40 per replica-hour from aws prices/)).toBeInTheDocument();
    expect(screen.getByText(/g5\.12xlarge at 5\.6 USD\/h ÷ 4 GPUs/)).toBeInTheDocument();
    expect(screen.getByText(/Tokens cost \$0\.5 per 1k requests and \$4\.00 per 1M output tokens/)).toBeInTheDocument();
    expect(screen.getByText(/Retries and fallbacks added \$0\.1 per 1k requests/)).toBeInTheDocument();
    expect(screen.getByText(/differ by 20\.0%/)).toBeInTheDocument();
  });

  it("says on the overview what the run cost, or why it is unpriced", async () => {
    serveAnalysed();
    server.use(http.get(`${RUN}/capacity`, () => HttpResponse.json(pricedCapacity)));
    const { unmount } = renderApp(`/runs/${succeededRun.id}`);
    expect(await screen.findByText("$1.40 per server-hour (aws prices)")).toBeInTheDocument();
    expect(screen.getByText(/Tokens: \$0\.5 per 1k requests/)).toBeInTheDocument();
    unmount();
    server.use(
      http.get(`${RUN}/capacity`, () =>
        HttpResponse.json({ ...pricedCapacity, infra_cost: undefined, token_cost: undefined }),
      ),
    );
    renderApp(`/runs/${succeededRun.id}`);
    expect(await screen.findByText(/Not priced: the RunSpec names no prices/)).toBeInTheDocument();
  });

  it("highlights the router capacity row that covers the traffic entered", async () => {
    serveAnalysed();
    serveRouterRun();
    renderApp(`/runs/${succeededRun.id}?tab=capacity`);
    await userEvent.type(await screen.findByRole("textbox", { name: /Your traffic/ }), "90");
    const covering = screen.getByRole("row", { current: true });
    expect(within(covering).getByText(/100 RPS/)).toBeInTheDocument();
    await userEvent.type(screen.getByRole("textbox", { name: /Your traffic/ }), "0");
    expect(screen.getByText(/900 RPS is beyond the table/)).toBeInTheDocument();
  });

  it("sizes a model server as one server: what it holds, whether traffic fits, what it costs", async () => {
    serveAnalysed();
    server.use(http.get(`${RUN}/capacity`, () => HttpResponse.json(pricedCapacity)));
    renderApp(`/runs/${succeededRun.id}?tab=capacity`); // a vLLM run
    // 50 RPS per replica with 20% headroom: one server covers 40 RPS.
    expect(
      await screen.findByText("One server holds 50 RPS within its SLOs, or 40 RPS keeping 20% headroom."),
    ).toBeInTheDocument();
    expect(screen.getByText(/takes .* with 1 GPU, at \$1\.40 per hour\./)).toBeInTheDocument();
    expect(screen.getByText(/g5\.12xlarge at 5\.6 USD\/h ÷ 4 GPUs/)).toBeInTheDocument();
    expect(screen.queryByRole("columnheader", { name: "Replicas" })).toBeNull();
    expect(screen.queryByText(/replica-hour/)).toBeNull();
    const traffic = screen.getByRole("textbox", { name: /Your traffic/ });
    await userEvent.type(traffic, "40");
    expect(screen.getByText("40 RPS fits on one server.")).toBeInTheDocument();
    await userEvent.type(traffic, "1");
    expect(screen.getByText(/^401 RPS is more than one server holds/)).toBeInTheDocument();
  });

  it("keeps the replica table for an OpenAI-compatible endpoint, which bench sizes in replicas", async () => {
    serveAnalysed();
    server.use(http.get(RUN, () => HttpResponse.json({ ...succeededRunDetail, target_type: "openai-compatible" })));
    renderApp(`/runs/${succeededRun.id}?tab=capacity`);
    expect(await screen.findByRole("columnheader", { name: "Replicas" })).toBeInTheDocument();
    expect(screen.queryByText(/^One server holds/)).toBeNull();
  });

  it("reads one server's capacity with no workload sized (a server outside Kubernetes)", async () => {
    serveAnalysed();
    server.use(
      http.get(`${RUN}/capacity`, () =>
        HttpResponse.json({
          analyzer_version: "test",
          rows: [],
          caveats: [],
          rps_per_replica: 8.6,
          replica_headroom: 0.2,
          reason: "no container of the target workload was sized, so there are no per-replica requests to scale",
        }),
      ),
    );
    renderApp(`/runs/${succeededRun.id}?tab=capacity`);
    expect(
      await screen.findByText("One server holds 8.6 RPS within its SLOs, or 6.88 RPS keeping 20% headroom."),
    ).toBeInTheDocument();
    expect(screen.queryByText(/no per-replica requests/)).toBeNull();
  });

  it("shows declared against actual knobs, the transport per hop and the target", async () => {
    serveAnalysed();
    renderApp(`/runs/${succeededRun.id}?tab=config`);
    const mismatch = await screen.findByRole("row", { name: /vllm.max_num_seqs/ });
    expect(within(mismatch).getByText("Mismatch")).toBeInTheDocument();
    expect(within(mismatch).getByText("128")).toBeInTheDocument();
    expect(screen.getByRole("row", { name: /vllm.enable_prefix_caching/ })).toHaveTextContent("not exposed");
    expect(screen.getByRole("heading", { name: "Transport per hop" })).toBeInTheDocument();
    expect(await screen.findByText("The target, as captured before the load")).toBeInTheDocument();
    expect(screen.queryByText(/HF_TOKEN=/)).toBeNull();
  });

  it("shows the KV offload layer from the snapshot, with its connector and why its frontend was not read", async () => {
    serveAnalysed();
    const [first, ...rest] = snapshot.workloads;
    server.use(
      http.get(`${RUN}/snapshot`, () =>
        HttpResponse.json({
          ...snapshot,
          workloads: [
            {
              ...first,
              target_info: {
                ...first!.target_info,
                kv_offload: {
                  type: "lmcache",
                  connector: { name: "LMCacheMPConnector", endpoint: "tcp://localhost:6555" },
                  server_absent_reason: "GET /version: connection refused",
                },
              },
            },
            ...rest,
          ],
        }),
      ),
    );
    renderApp(`/runs/${succeededRun.id}?tab=config`);
    const card = await screen.findByLabelText("KV offload");
    expect(within(card).getByText("LMCacheMPConnector")).toBeInTheDocument();
    expect(within(card).getByText(/vLLM's vendored copy/)).toBeInTheDocument();
    expect(within(card).getByText(/not read: GET \/version: connection refused/)).toBeInTheDocument();
  });

  it("shows how each hop was secured", async () => {
    serveAnalysed();
    server.use(
      http.get(`${RUN}/environment`, () =>
        HttpResponse.json({
          ...environment,
          transport: {
            target: { tls: true, client_cert: false },
            prometheus: { tls: false, client_cert: false },
            api: { tls: true, client_cert: true },
          },
        }),
      ),
    );
    renderApp(`/runs/${succeededRun.id}?tab=config`);
    const target = await screen.findByRole("row", { name: /^Target/ });
    expect(within(target).getByText("TLS")).toBeInTheDocument();
    expect(within(screen.getByRole("row", { name: /^Prometheus/ })).getByText("No TLS")).toBeInTheDocument();
    expect(within(screen.getByRole("row", { name: /^API/ })).getByText("TLS + client certificate")).toBeInTheDocument();
  });

  it("puts the model tested first, checked against what the server listed", async () => {
    serveAnalysed();
    const spec = (model: string) =>
      [
        "target:",
        "  type: vllm",
        "  endpoint: https://vllm.llm.svc:8000/v1",
        `  model: ${model}`,
        "workload:",
        "  api: chat",
        "  streaming: true",
        "  dataset: {type: synthetic, input_tokens: {mean: 256, stddev: 32}, output_tokens: {mean: 128}}",
      ].join("\n");
    server.use(http.get(`${RUN}/files/spec.yaml`, () => HttpResponse.text(spec("example/model-8b"))));
    renderApp(`/runs/${succeededRun.id}?tab=config`);
    const card = await screen.findByLabelText("Model tested");
    expect(within(card).getByLabelText("Model example/model-8b")).toBeInTheDocument();
    expect(await within(card).findByText("Listed by the server")).toBeInTheDocument();
    expect(within(card).getByText(/vllm 0\.0\.0 at/)).toBeInTheDocument();
    expect(within(card).getByText("chat, streaming, input 256 ± 32 and output 128 tokens")).toBeInTheDocument();
    // The model also leads the run header, on every tab.
    expect(screen.getAllByLabelText("Model example/model-8b").length).toBeGreaterThan(1);

    server.use(http.get(`${RUN}/files/spec.yaml`, () => HttpResponse.text(spec("other/model"))));
    renderApp(`/runs/${succeededRun.id}?tab=config`);
    expect(await screen.findByText("Not in the server's model list")).toBeInTheDocument();
  });

  it("says so when there is no snapshot", async () => {
    serveAnalysed();
    server.use(http.get(`${RUN}/snapshot`, () => HttpResponse.json({ detail: "none" }, { status: 404 })));
    renderApp(`/runs/${succeededRun.id}?tab=config`);
    expect(await screen.findByText(/No target snapshot/)).toBeInTheDocument();
  });

  it("shows L(t), Little's law per stage and how C and B were sized", async () => {
    serveAnalysed();
    server.use(http.get(`${RUN}/recommendations`, () => HttpResponse.json(bifrostRecommendations)));
    renderApp(`/runs/${succeededRun.id}?tab=queueing`);
    expect(await screen.findByRole("img", { name: /requests in flight over time/ })).toBeInTheDocument();
    const stage0 = screen.getByRole("row", { name: /^0 10\/s/ });
    expect(within(stage0).getByText("2%")).toBeInTheDocument();
    expect(await screen.findByText("Recommended concurrency C")).toBeInTheDocument();
    expect(screen.getByText(/^max\(1, clamp\(/)).toBeInTheDocument();
    expect(
      screen.getByRole("heading", { name: "How concurrency (C) and queue size (B) were sized" }),
    ).toBeInTheDocument();
    const key = screen.getByLabelText("What C and B mean");
    expect(within(key).getByText("C · concurrency")).toBeInTheDocument();
    expect(within(key).getByText("B · queue size")).toBeInTheDocument();
  });

  it("explains C and B on the recommendations that use them", async () => {
    serveAnalysed();
    server.use(http.get(`${RUN}/recommendations`, () => HttpResponse.json(bifrostRecommendations)));
    renderApp(`/runs/${succeededRun.id}?tab=recommendations`);
    expect(await screen.findByLabelText("What C and B mean")).toBeInTheDocument();
    const concurrencyCard = screen.getByText("bifrost.concurrency").closest(".mantine-Paper-root") as HTMLElement;
    expect(within(concurrencyCard).getByText("C · concurrency")).toBeInTheDocument();
    const queueCard = screen.getByText("bifrost.buffer_size").closest(".mantine-Paper-root") as HTMLElement;
    expect(within(queueCard).getByText("B · queue size")).toBeInTheDocument();
  });

  it("shows no C and B key when no recommendation uses them", async () => {
    serveAnalysed();
    renderApp(`/runs/${succeededRun.id}?tab=recommendations`);
    expect(await screen.findByText("cpu.request")).toBeInTheDocument();
    expect(screen.queryByLabelText("What C and B mean")).toBeNull();
  });

  it("draws server series with their definitions, and resources against requests and limits", async () => {
    serveAnalysed();
    renderApp(`/runs/${succeededRun.id}?tab=server`);
    expect(await screen.findByRole("img", { name: "KV cache usage" })).toBeInTheDocument();
    expect(screen.getByText(/kv_cache_usage_perc of the fullest replica/)).toBeInTheDocument();
    expect(screen.queryByRole("img", { name: /CPU, llm\/vllm/ })).toBeNull();
    renderApp(`/runs/${succeededRun.id}?tab=resources`);
    expect(await screen.findByRole("img", { name: "CPU, llm/vllm" })).toBeInTheDocument();
  });

  it("leads the Server tab with where prompt tokens came from and the reused KV cache against the caches", async () => {
    serveAnalysed(kvOffloadAnalysis);
    renderApp(`/runs/${succeededRun.id}?tab=server`);
    const sources = (await screen.findByRole("heading", { name: "Where prompt tokens came from" })).parentElement!;
    // Stage numbers as the chart bands below write them, from 0.
    const firstStage = within(sources).getByRole("row", { name: /^Stage 0/ });
    // 200,000 prompt tokens: a quarter prefilled, 62.5% from vLLM's prefix cache, 12.5% from LMCache (10% + 2.5%).
    for (const cell of ["200,000", "25%", "62.5%", "12.5%", "10% / 2.5%", "6 / 12"]) {
      expect(within(firstStage).getByText(cell)).toBeInTheDocument();
    }
    const run = within(sources).getByRole("row", { name: /^Run/ });
    for (const cell of ["600,000", "25%", "45.8%", "29.2%", "23.3% / 5.83%", "–"]) {
      expect(within(run).getByText(cell)).toBeInTheDocument();
    }
    const fit = screen.getByRole("heading", { name: "Reused KV cache against the caches" }).parentElement!;
    expect(within(fit).getByText("64,000 tokens")).toBeInTheDocument();
    expect(within(fit).getByText("53,248 tokens (the pool is 1.2× this)")).toBeInTheDocument();
    expect(within(fit).getByText("69,905 tokens (the pool is 0.916× this)")).toBeInTheDocument();
  });

  it("keeps the Server tab as it was for a run without the server's breakdown", async () => {
    serveAnalysed();
    renderApp(`/runs/${succeededRun.id}?tab=server`);
    expect(await screen.findByRole("img", { name: "KV cache usage" })).toBeInTheDocument();
    for (const heading of [
      "Where prompt tokens came from",
      "Where end-to-end time went",
      "Reused KV cache against the caches",
    ]) {
      expect(screen.queryByRole("heading", { name: heading })).toBeNull();
    }
  });

  it("shows LMCache's store speed on a cold cache, and a fit without the GPU's capacity", async () => {
    // LMCache stored but served nothing yet, in a stage whose server did not count prompt tokens by source.
    const stage = { ...degradedAnalysis.stages[0]!, kv_offload_transfer: { store_mean_gb_per_second: 6 } };
    serveAnalysed({
      ...degradedAnalysis,
      stages: [stage],
      kv_cache_fit: { reuse: "conversation", reused_pool_tokens: 9000, memory_tier_capacity_tokens: 30000 },
    });
    renderApp(`/runs/${succeededRun.id}?tab=server`);
    const sources = (await screen.findByRole("heading", { name: "Where prompt tokens came from" })).parentElement!;
    expect(within(sources).queryByRole("columnheader", { name: "KV offload" })).toBeNull();
    const row = within(sources).getByRole("row", { name: /^Stage \d/ });
    expect(within(row).getByText("6 / –")).toBeInTheDocument();
    expect(within(sources).getByText(/transfer speeds are means/)).toBeInTheDocument();
    expect(within(sources).queryByText(/tier split/)).toBeNull();
    const fit = screen.getByRole("heading", { name: "Reused KV cache against the caches" }).parentElement!;
    expect(within(fit).getByText("Reused pool (conversations)")).toBeInTheDocument();
    expect(within(fit).getByRole("row", { name: /^GPU KV cache/ })).toHaveTextContent("–");
    expect(within(fit).getByText("30,000 tokens (the pool is 0.3× this)")).toBeInTheDocument();
  });

  it("splits each stage's mean end-to-end time into queue, prefill, decode and other", async () => {
    const stage = { ...degradedAnalysis.stages[0]! };
    stage.response_time_split = {
      e2e_mean_seconds: 0.9,
      queue_mean_seconds: 0.05,
      prefill_mean_seconds: 0.2,
      decode_mean_seconds: 0.68,
      other_mean_seconds: -0.03,
    };
    serveAnalysed({ ...degradedAnalysis, stages: [stage] });
    renderApp(`/runs/${succeededRun.id}?tab=server`);
    const split = (await screen.findByRole("heading", { name: "Where end-to-end time went" })).parentElement!;
    const row = within(split).getByRole("row", { name: /^Stage \d/ });
    for (const cell of ["900 ms", "50 ms", "200 ms", "680 ms", "−30 ms"]) {
      expect(within(row).getByText(cell)).toBeInTheDocument();
    }
    expect(screen.queryByRole("heading", { name: "Where prompt tokens came from" })).toBeNull();
  });

  it("says why a group has no series", async () => {
    serveAnalysed();
    server.use(
      http.get(`${RUN}/charts/server`, () =>
        HttpResponse.json({ ...serverChart, panels: serverChart.panels.filter((panel) => panel.group === "server") }),
      ),
    );
    renderApp(`/runs/${succeededRun.id}?tab=resources`);
    expect(await screen.findByText(/No CPU or memory series/)).toBeInTheDocument();
  });

  it("lists the bundle's files as downloads", async () => {
    serveAnalysed();
    renderApp(`/runs/${succeededRun.id}?tab=files`);
    const link = await screen.findByRole("link", { name: "requests.parquet" });
    expect(link).toHaveAttribute("href", `${TEST_API_BASE_URL}/runs/${succeededRun.id}/files/requests.parquet`);
    expect(screen.getByText("3 MiB")).toBeInTheDocument();
  });
});
