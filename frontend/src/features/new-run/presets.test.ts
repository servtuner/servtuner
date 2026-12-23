import { describe, expect, it } from "vitest";
import { workloadPresets } from "../../test/fixtures";
import { customizeChanges, poolChanges, presetChanges, startingLadder, hintBasis } from "./presets";

const rag = workloadPresets[1]!;

describe("preset changes", () => {
  it("names the preset, drops the explicit workload, keeps streaming and fills the SLOs", () => {
    const changes = new Map(
      presetChanges(rag, { streaming: false }, "loadgen").map(([path, value]) => [path.join("."), value]),
    );
    expect(changes.get("workload.preset")).toBe("rag-prefill@1");
    expect(changes.has("workload.dataset") && changes.get("workload.dataset")).toBeUndefined();
    expect(changes.get("workload.streaming")).toBe(false);
    expect(changes.get("slos.ttft_p95")).toBe("2s");
    expect(changes.has("engine.type")).toBe(false);
  });

  it("swaps an engine the preset cannot run on for its first", () => {
    const changes = presetChanges(rag, undefined, "inference-perf");
    expect(changes).toContainEqual([["engine", "type"], "loadgen"]);
    expect(changes).toContainEqual([["workload", "streaming"], true]);
  });

  it("replaces the SLOs the previous preset filled in, and keeps the ones the user set", () => {
    const [chat] = workloadPresets; // ttft_p95 500ms, itl_p95 50ms
    const summarize = { ...rag, slos: { ttft_p95: "4s", e2e_p95: "30s" } };
    const sloChanges = (slos: Record<string, unknown>) =>
      presetChanges(summarize, undefined, "loadgen", slos, chat).filter(([path]) => path[0] === "slos");
    expect(sloChanges({ ttft_p95: "500ms", itl_p95: "50ms" })).toEqual([
      [["slos", "ttft_p95"], "4s"],
      [["slos", "itl_p95"], undefined],
      [["slos", "e2e_p95"], "30s"],
    ]);
    expect(sloChanges({ ttft_p95: "900ms", itl_p95: "50ms", max_error_rate: 0.01 })).toEqual([
      [["slos", "itl_p95"], undefined],
      [["slos", "e2e_p95"], "30s"],
    ]);
  });

  it("customizing writes the preset's workload out and removes its name", () => {
    const changes = new Map(customizeChanges(rag).map(([path, value]) => [path.join("."), value]));
    expect(changes.get("workload.preset")).toBeUndefined();
    expect(changes.get("workload.api")).toBe("chat");
    expect(changes.get("workload.dataset")).toEqual(rag.workload.dataset);
  });

  it("builds a doubling ladder from the hint", () => {
    expect(startingLadder(0.5)).toEqual([
      { rate: 0.5, duration: "100s" },
      { rate: 1, duration: "100s" },
      { rate: 2, duration: "100s" },
      { rate: 4, duration: "100s" },
    ]);
  });
});

describe("where a GPU class's start rate comes from", () => {
  it("says the preset's own, or the classes it was read off", () => {
    expect(hintBasis({ gpu_class: "h100-80gb", start_rps: 20 })).toBe("the preset's own rate for this GPU");
    expect(hintBasis({ gpu_class: "rtx-5080-16gb", start_rps: 9, scaled_from: "rtx-3070-8gb and a100-80gb" })).toMatch(
      /^read off rtx-3070-8gb and a100-80gb by memory bandwidth/,
    );
  });
});

describe("poolChanges", () => {
  const [unsized, , sized] = workloadPresets;
  it("sizes only a sized preset's pool, keeping a factor written by hand; no capacity clears it", () => {
    expect(poolChanges(sized, 131072)).toEqual([
      [["workload", "pool", "groups"], undefined],
      [["workload", "pool", "kv_capacity_tokens"], 131072],
    ]);
    expect(poolChanges(sized, null)).toEqual([[["workload", "pool"], undefined]]);
    expect(poolChanges(unsized, 131072)).toEqual([]);
    expect(poolChanges(undefined, 131072)).toEqual([]);
  });
});
