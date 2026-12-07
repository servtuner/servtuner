// Documents for the analysis tabs, taken from the files bench and the schema
// tests already use (mocks come from the golden bundles).
// A contract change breaks the build here, through the type annotations.
import histogramsJson from "../../../schema/examples/chart-histograms/valid/one-stage.json?raw";
import timeseriesJson from "../../../schema/examples/chart-client-timeseries/valid/two-stages.json?raw";
import capacityJson from "../../../schema/examples/capacity/valid/ladder-with-target.json?raw";
import pricedCapacityJson from "../../../schema/examples/capacity/valid/gpus-and-cost.json?raw";
import degradedAnalysisJson from "../../../schema/examples/analysis/valid/degraded-with-capacity.json?raw";
import unusableAnalysisJson from "../../../schema/examples/analysis/valid/unusable-no-capacity.json?raw";
import recommendationsJson from "../../../schema/examples/recommendations/valid/sizing-slo-max.json?raw";
import winnerComparisonJson from "../../../schema/examples/comparison/valid/winner-with-repeats.json?raw";
import notComparableJson from "../../../schema/examples/comparison/valid/not-comparable-single-samples.json?raw";
import environmentJson from "../../../schema/examples/environment/valid/pod-namespace-knobs.json?raw";
import snapshotJson from "../../../schema/examples/target-snapshot/valid/router-with-upstream-pre.json?raw";
import inflightJson from "../../../schema/examples/chart-inflight/valid/two-stages.json?raw";
import bifrostRecommendationsJson from "../../../bench/testdata/analysis/recommendations/bifrost-concurrency-bound.json?raw";
import planJson from "../../../schema/examples/plan/valid/one-tier.json?raw";
import singleGpuSpaceJson from "../../../schema/examples/search-space-template/valid/minimal.json?raw";
import hostSpaceJson from "../../../schema/examples/search-space-template/valid/host-only.json?raw";
import serverChartJson from "../../../schema/examples/chart-server/valid/kv-and-cpu.json?raw";
import goldenAnalysisJson from "../../../bench/testdata/analysis/bifrost-concurrency-bound.json?raw";
import kvOffloadAnalysisJson from "../../../bench/testdata/analysis/kv-offload-token-sources.json?raw";
import kvOffloadComparisonJson from "../../../bench/testdata/analysis/comparison/kv-offload.json?raw";
import kvOffloadNoReuseComparisonJson from "../../../bench/testdata/analysis/comparison/kv-offload-no-reuse.json?raw";
import kvOffloadMixedLaddersComparisonJson from "../../../bench/testdata/analysis/comparison/kv-offload-mixed-ladders.json?raw";
import kvOffloadPastCapacityComparisonJson from "../../../bench/testdata/analysis/comparison/kv-offload-past-capacity.json?raw";
import coldFirstStageAnalysisJson from "../../../bench/testdata/analysis/kv-offload-cold-first-stage.json?raw";
import type {
  SearchSpaceTemplate,
  AnalysisResult,
  BundleFile,
  CapacityTable,
  ClientTimeseries,
  Comparison,
  Environment,
  InFlightChart,
  LatencyHistograms,
  Plan,
  Recommendations,
  ServerChart,
  TargetSnapshot,
} from "../api/types";

export const goldenAnalysis: AnalysisResult = JSON.parse(goldenAnalysisJson);
// A vLLM with LMCache: prompt token sources, LMCache's transfer speeds and the reused KV cache's fit.
export const kvOffloadAnalysis: AnalysisResult = JSON.parse(kvOffloadAnalysisJson);
// The same server with stage 0's prefix cache still filling: bench excluded that stage alone.
export const coldFirstStageAnalysis: AnalysisResult = JSON.parse(coldFirstStageAnalysisJson);
export const degradedAnalysis: AnalysisResult = JSON.parse(degradedAnalysisJson);
export const unusableAnalysis: AnalysisResult = JSON.parse(unusableAnalysisJson);
export const timeseries: ClientTimeseries = JSON.parse(timeseriesJson);
export const histograms: LatencyHistograms = JSON.parse(histogramsJson);
export const recommendations: Recommendations = JSON.parse(recommendationsJson);
export const capacity: CapacityTable = JSON.parse(capacityJson);
export const pricedCapacity: CapacityTable = JSON.parse(pricedCapacityJson);
// An analysed run's bundle: every document the run page reads, one patch, and the raw records.
export const bundleFiles: BundleFile[] = [
  { path: "analysis.json", size_bytes: 20480 },
  { path: "recommendations.json", size_bytes: 4096 },
  { path: "capacity.json", size_bytes: 2048 },
  { path: "charts/client_timeseries.json", size_bytes: 8192 },
  { path: "charts/histograms.json", size_bytes: 8192 },
  { path: "charts/inflight.json", size_bytes: 4096 },
  { path: "charts/server.json", size_bytes: 8192 },
  { path: "environment.json", size_bytes: 1024 },
  { path: "target/snapshot-pre.json", size_bytes: 2048 },
  { path: "patches/resources.yaml", size_bytes: 412 },
  { path: "requests.parquet", size_bytes: 3 * 1024 * 1024 },
];

export const winnerComparison: Comparison = JSON.parse(winnerComparisonJson);
export const notComparableComparison: Comparison = JSON.parse(notComparableJson);
// Two LMCache configurations against one without a layer, on a shared prefix: repeats (c2), and a single run with
// no split, unnumbered requests and SLOs held at every stage (c3).
export const kvOffloadComparison: Comparison = JSON.parse(kvOffloadComparisonJson);
// One run with LMCache against one without on a workload that reuses nothing; the baseline held its SLOs throughout.
export const kvOffloadNoReuseComparison: Comparison = JSON.parse(kvOffloadNoReuseComparisonJson);
// A tuning session's runs on probe, screening and full ladders, so not comparable: the change pairs the full ladder's
// runs, two with LMCache (c2) against two without (c1).
export const kvOffloadMixedLaddersComparison: Comparison = JSON.parse(kvOffloadMixedLaddersComparisonJson);
// Two runs with LMCache (c2) against two without (c1) that all failed their SLOs at the top stage, the comparison's
// reference stage: the change is read at the stage below, which every run sustained.
export const kvOffloadPastCapacityComparison: Comparison = JSON.parse(kvOffloadPastCapacityComparisonJson);

export const environment: Environment = JSON.parse(environmentJson);
export const snapshot: TargetSnapshot = JSON.parse(snapshotJson);

export const inflight: InFlightChart = JSON.parse(inflightJson);
export const bifrostRecommendations: Recommendations = JSON.parse(bifrostRecommendationsJson);
export const serverChart: ServerChart = JSON.parse(serverChartJson);
export const plan: Plan = JSON.parse(planJson);

/** Two starting search spaces (New session): one GPU (Kubernetes or host), and host only. */
export const searchSpaces: SearchSpaceTemplate[] = [
  JSON.parse(singleGpuSpaceJson) as SearchSpaceTemplate,
  JSON.parse(hostSpaceJson) as SearchSpaceTemplate,
];
