import { describe, expect, it } from "vitest";
import { parse } from "yaml";
import type { RunDefaults } from "../../api/types";
import { managedTarget, workloadPresets } from "../../test/fixtures";
import { newRunStarter, STARTER_SPEC, starterForManagedTarget, withRunDefaults } from "./starter";

describe("New run for a managed server", () => {
  it("points the template at the target and declares its deployed knobs", () => {
    const spec = parse(
      starterForManagedTarget({
        ...managedTarget,
        deployment: { knobs: { "vllm.max_num_seqs": 64 }, args: [], deployed_at: "2026-11-24T09:00:00Z" },
      }),
    );
    expect(spec.name).toBe("qwen-bench");
    expect(spec.target).toEqual(managedTarget.run_target);
    expect(spec.knobs).toEqual({ "vllm.max_num_seqs": 64 });
    expect(spec.labels).toEqual(managedTarget.run_labels);
    // Everything else is the template's, so the run is valid as bench's test of it says.
    expect(spec.load).toEqual(parse(STARTER_SPEC).load);
    expect(spec.workload).toEqual(parse(STARTER_SPEC).workload);
  });

  it("prices the run by its host when the host is priced", () => {
    const infraPricing = {
      source: "static",
      static: { gpus: { "NVIDIA GeForce RTX 3070": { usd_per_hour: 0.08 } } },
    };
    const spec = parse(starterForManagedTarget({ ...managedTarget, run_analysis: { infra_pricing: infraPricing } }));
    expect(spec.analysis.infra_pricing).toEqual(infraPricing);
    expect(parse(starterForManagedTarget(managedTarget)).analysis?.infra_pricing).toBeUndefined();
  });

  it("copies the run target read as the run starts, a host's launcher args with it", () => {
    const runTarget = {
      ...managedTarget.run_target,
      launcher: { args: ["Qwen/Qwen2.5-0.5B-Instruct", "--port=8000"] },
    };
    expect(parse(starterForManagedTarget(managedTarget, undefined, runTarget)).target).toEqual(runTarget);
  });

  it("declares no knobs before the first deploy", () => {
    expect(parse(starterForManagedTarget(managedTarget))).not.toHaveProperty("knobs");
  });

  it("loads the target around its measured SLO-max", () => {
    const spec = parse(starterForManagedTarget(managedTarget, 12));
    expect(spec.load.stages).toEqual([
      { rate: 8.4, duration: "60s" },
      { rate: 12, duration: "60s" },
      { rate: 15.6, duration: "60s" },
    ]);
    expect(spec.load.warmup).toBe(parse(STARTER_SPEC).load.warmup);
  });

  it("names the install's Prometheus when the spec names none", () => {
    const prometheus = { url: "http://kps-prometheus.monitoring.svc:9090", tls: { enabled: false as const } };
    expect(parse(withRunDefaults(STARTER_SPEC, { prometheus })).prometheus).toEqual(prometheus);
    expect(withRunDefaults(STARTER_SPEC, {})).toBe(STARTER_SPEC);
    expect(withRunDefaults(STARTER_SPEC, undefined)).toBe(STARTER_SPEC);
    const own = `${STARTER_SPEC}prometheus:\n  url: http://mine:9090\n  tls: {enabled: false}\n`;
    expect(parse(withRunDefaults(own, { prometheus })).prometheus.url).toBe("http://mine:9090");
  });

  it("prices the run from the install's price book unless it sets its own", () => {
    const infra_pricing = { source: "aws", aws: { region: "eu-central-1" } };
    expect(parse(withRunDefaults(STARTER_SPEC, { infra_pricing })).analysis.infra_pricing).toEqual(infra_pricing);
    const own = `${STARTER_SPEC}analysis:\n  target_rps: 5\n  infra_pricing: {source: none}\n`;
    const kept = parse(withRunDefaults(own, { infra_pricing })).analysis;
    expect(kept).toEqual({ target_rps: 5, infra_pricing: { source: "none" } });
  });
});

describe("where a new run starts", () => {
  it("names no target, so nothing is sent before the user picks one", () => {
    const spec = parse(newRunStarter(workloadPresets));
    expect(spec.target).toMatchObject({ type: "openai-compatible", endpoint: "", model: "" });
    expect(spec.labels).toBeUndefined();
    expect(newRunStarter([])).not.toContain("openai-mock");
  });

  it("starts from the first preset, with its SLOs", () => {
    const spec = parse(newRunStarter(workloadPresets));
    expect(spec.workload.preset).toBe("chat-short@1");
    expect(spec.workload.dataset).toBeUndefined();
    expect(spec.slos).toMatchObject(workloadPresets[0]!.slos);
  });

  it("lengthens its stages for the install's Prometheus, and only its own", () => {
    const prometheus = { url: "http://prometheus.example:9090", tls: { enabled: false } } as RunDefaults["prometheus"];
    const durations = (text: string) =>
      (parse(text).load.stages as { duration: string }[]).map((stage) => stage.duration);
    const starter = newRunStarter(workloadPresets);
    expect(durations(withRunDefaults(starter, { prometheus }))).toEqual(["150s", "150s"]);
    expect(durations(withRunDefaults(starter, {}))).toEqual(["60s", "60s"]);
    const own = starter.replace("duration: 60s", "duration: 5m");
    expect(durations(withRunDefaults(own, { prometheus }))).toEqual(["5m", "150s"]);
  });
});
