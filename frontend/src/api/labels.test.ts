import { describe, expect, it } from "vitest";
import { withoutSessionProvenance } from "./labels";

describe("withoutSessionProvenance", () => {
  it("drops a session run's tuning labels and experiment, keeping the rest", () => {
    const spec = [
      "name: tune-abc-c-1-3",
      "experiment: tune-vllm-abc # the session's",
      "labels:",
      "  servtuner.dev/tuning-session: 01abc",
      "  servtuner.dev/tuning-config: c-1",
      "  servtuner.dev/tuning-ladder: probe",
      "  servtuner.managed-target: 01def",
      "  team: infra",
      "",
    ].join("\n");
    expect(withoutSessionProvenance(spec)).toBe(
      ["name: tune-abc-c-1-3", "labels:", "  servtuner.managed-target: 01def", "  team: infra", ""].join("\n"),
    );
  });

  it("leaves a run no session started as it was", () => {
    const spec = "name: mine\nexperiment: sweep # grouped on purpose\nlabels:\n  team: infra\n";
    expect(withoutSessionProvenance(spec)).toBe(spec);
  });
});
