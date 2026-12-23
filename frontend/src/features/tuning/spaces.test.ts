import { parse } from "yaml";
import { describe, expect, it } from "vitest";
import type { ManagedTarget } from "../../api/types";
import { searchSpaces } from "../../test/bundles";
import { managedTarget } from "../../test/fixtures";
import {
  shortStageWarning,
  fallbackSpace,
  fitsTarget,
  hintProbeRates,
  measuredProbeRates,
  rankForTarget,
  templateText,
  withProbeRates,
} from "./spaces";

const [oneGpu, hostOnly] = searchSpaces as [(typeof searchSpaces)[0], (typeof searchSpaces)[0]];
const withGpus = (gpus: number) => ({ ...managedTarget, spec: { ...managedTarget.spec, gpus } }) as ManagedTarget;
const host = { ...managedTarget, spec: { placement: "host" } } as ManagedTarget;
const sglangSpace = {
  ...oneGpu,
  name: "sglang-single-gpu",
  fits: { ...oneGpu.fits, placements: ["kubernetes" as const], servers: ["sglang" as const] },
};

describe("starting search spaces", () => {
  it("fit by placement, and by a Kubernetes target's GPU count", () => {
    expect(fitsTarget(oneGpu, withGpus(1))).toBe(true);
    expect(fitsTarget(oneGpu, withGpus(2))).toBe(false);
    expect(fitsTarget(oneGpu, host)).toBe(true); // a host declares no GPU count
    expect(fitsTarget(hostOnly, withGpus(1))).toBe(false);
    expect(fitsTarget(hostOnly, host)).toBe(true);
  });

  it("fit by server: an SGLang space suits an SGLang target only, and a space without servers is vLLM's", () => {
    const sglangTarget = { ...withGpus(1), spec: { ...withGpus(1).spec, server: "sglang" } } as ManagedTarget;
    expect(fitsTarget(sglangSpace, sglangTarget)).toBe(true);
    expect(fitsTarget(sglangSpace, withGpus(1))).toBe(false);
    expect(fitsTarget(oneGpu, sglangTarget)).toBe(false);
  });

  it("fit by KV offload: an LMCache space suits a target with kv_offload only, and the others one without", () => {
    const lmcacheSpace = { ...oneGpu, fits: { ...oneGpu.fits, kv_offload: true } };
    const offloaded = {
      ...withGpus(1),
      spec: { ...withGpus(1).spec, kv_offload: { kind: "lmcache", memory_tier_gb: 16 } },
    } as ManagedTarget;
    expect(fitsTarget(lmcacheSpace, offloaded)).toBe(true);
    expect(fitsTarget(lmcacheSpace, withGpus(1))).toBe(false);
    expect(fitsTarget(oneGpu, offloaded)).toBe(false);
  });

  it("fall back, when none fits, to the first whose KV offload matches the target's", () => {
    const lmcacheSpace = { ...oneGpu, name: "lmcache-offload", fits: { ...oneGpu.fits, kv_offload: true } };
    const plain = withGpus(4); // three GPUs or more: no template fits
    expect(fallbackSpace([lmcacheSpace, hostOnly], plain)).toBe(hostOnly);
    const offloaded = {
      ...plain,
      spec: { ...plain.spec, kv_offload: { kind: "lmcache", memory_tier_gb: 16 } },
    } as ManagedTarget;
    expect(fallbackSpace([lmcacheSpace, hostOnly], offloaded)).toBe(lmcacheSpace);
  });

  it("offer an SGLang host SGLang's spaces only, though none is made for a host", () => {
    const sglangHost = { spec: { placement: "host" as const, server: "sglang" as const } };
    const ranked = rankForTarget([...searchSpaces, sglangSpace], sglangHost);
    expect(ranked).toEqual({ fitting: [], others: [sglangSpace] });
    expect(fallbackSpace(ranked.others, sglangHost)).toBe(sglangSpace);
  });

  it("list the fitting ones first", () => {
    expect(rankForTarget(searchSpaces, host)).toEqual({ fitting: [oneGpu, hostOnly], others: [] });
    expect(rankForTarget(searchSpaces, withGpus(1))).toEqual({ fitting: [oneGpu], others: [hostOnly] });
    expect(rankForTarget(searchSpaces, undefined)).toEqual({ fitting: [], others: searchSpaces });
  });

  it("become YAML that says where it came from and parses back to the space", () => {
    const text = templateText(oneGpu);
    expect(text.startsWith("# Starting space single-gpu@1: One GPU.")).toBe(true);
    expect(parse(text)).toEqual(oneGpu.space);
  });

  it("probe around a measured SLO-max, or double from a hand-written hint", () => {
    expect(measuredProbeRates(20)).toEqual([10, 15, 20, 25]);
    expect(measuredProbeRates(0.1)).toEqual([0.1, 0.1, 0.1, 0.1]);
    expect(hintProbeRates(8)).toEqual([8, 16, 32, 64]);
  });

  it("set ladder.probe_rps in the space, keeping its comments and edits", () => {
    const text = "# mine\nmin_concurrency: 4\nladder:\n  full_factors: [1]\n";
    const updated = withProbeRates(text, [2, 4]);
    expect(updated).toContain("# mine");
    expect(parse(updated)).toEqual({ min_concurrency: 4, ladder: { full_factors: [1], probe_rps: [2, 4] } });
    expect(withProbeRates("knobs: [", [2])).toBe("knobs: ["); // unparsable: left for the user to fix
  });
});

describe("shortStageWarning", () => {
  const space = (rates: string) => `knobs: {}\nladder:\n  probe_rps: ${rates}\n`;

  it("says nothing while two probe stages reach the requests a p95 needs", () => {
    expect(shortStageWarning(space("[2, 4, 8]"), "")).toBeNull(); // 100s: 400 and 800
    expect(shortStageWarning("knobs: {}\n", "10s")).toBeNull(); // bench's own ladder
  });

  it("warns when only the top stage can judge, naming the length the next one needs", () => {
    expect(shortStageWarning(space("[2, 4, 8]"), "30s")).toBe(
      "At 30s a stage, only the 8 RPS stage reaches the 200 requests a p95 needs: if it misses the SLOs, no stage can count as meeting them. Lengthen the stages to at least 50s, or raise the probe rates.",
    );
  });

  it("warns when no stage can judge", () => {
    // At least the length that lets two stages judge, so one edit clears the warning.
    expect(shortStageWarning(space("[1, 2]"), "1m")).toMatch(/^At 1m a stage, no probe stage reaches .* at least 200s/);
    expect(shortStageWarning(space("[5]"), "30s")).toMatch(/at least 40s/);
  });

  it("says nothing of a one-rate ladder whose stage can judge", () => {
    expect(shortStageWarning(space("[5]"), "")).toBeNull(); // 500 requests at 100s
  });
});
