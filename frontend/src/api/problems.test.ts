import { describe, expect, it } from "vitest";
import { describeBody, describeStatus, describeViolation } from "./problems";

describe("what the api refused, in words", () => {
  it("names the field by its label and says what is wrong", () => {
    expect(describeViolation("spec.kubernetes.model: String should have at least 1 character")).toBe(
      "Model is required.",
    );
    expect(describeViolation("spec.host.launcher_url: String should match pattern '^https?://'")).toBe(
      "Launcher URL isn't in the expected format.",
    );
    expect(describeViolation("spec.kubernetes.gpus: Input should be greater than or equal to 0")).toBe(
      "GPUs must be at least 0.",
    );
    expect(describeViolation("spec.base_flags.2: Extra inputs are not permitted")).toBe(
      "Base flags isn't a setting servtuner knows.",
    );
  });

  it("keeps a check's own words", () => {
    expect(describeViolation("spec.kubernetes: Value error, servtuner sets --model-path itself")).toBe(
      "servtuner sets --model-path itself.",
    );
    expect(describeViolation("the namespace is not granted")).toBe("The namespace is not granted.");
  });

  it("reads every body shape the api sends", () => {
    const rejected = {
      detail: { message: "rejected", violations: ["spec.kubernetes.model: String should have at least 1 character"] },
    };
    expect(describeBody(rejected).problems).toEqual(["Model is required."]);
    expect(describeBody(rejected).fields).toEqual({ model: "Model is required." });
    expect(describeBody({ detail: "experiment x not found" }).problems).toEqual(["Experiment x not found."]);
    expect(describeBody({ detail: { code: "forbidden", message: "viewers cannot run" } })).toEqual({
      problems: ["Viewers cannot run."],
      fields: {},
      code: "forbidden",
    });
    const fastapi = { detail: [{ loc: ["body", "name"], msg: "Field required", type: "missing" }] };
    expect(describeBody(fastapi).problems).toEqual(["Name is required."]);
    expect(describeBody(fastapi).fields).toEqual({ name: "Name is required." });
    expect(describeBody("not json").problems).toEqual([]);
  });

  it("says something useful from the status alone", () => {
    expect(describeStatus(404)).toBe("It no longer exists.");
    expect(describeStatus(502)).toBe("The server failed (HTTP 502).");
  });
});
