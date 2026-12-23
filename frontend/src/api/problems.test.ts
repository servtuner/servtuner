import { describe, expect, it } from "vitest";
import { describeBody, describeSpecErrors, describeStatus, describeViolation } from "./problems";

describe("what the api refused, in words", () => {
  it("names the field by its label and says what is wrong", () => {
    expect(describeViolation("spec.kubernetes.model: String should have at least 1 character")).toBe(
      "Model is required.",
    );
    expect(describeViolation("spec.host.launcher_url: String should match pattern '^https?://[^/\\s]+/?$'")).toBe(
      "Launcher URL must be an address such as http://host:9123, with no path.",
    );
    expect(describeViolation("target.endpoint: String should match pattern '^https?://'")).toBe(
      "Endpoint must start with http:// or https://.",
    );
    expect(
      describeSpecErrors(["at '/name': 'My Run' does not match pattern '^[a-z0-9]([-a-z0-9]*[a-z0-9])?$'"]).problems,
    ).toEqual(["Name must be lower case letters, digits and dashes (at most 63), with a dash at neither end."]);
    // A Secret's name may have dots, unlike a server's.
    expect(
      describeViolation(
        "external.name: String should match pattern '^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$'",
      ),
    ).toBe("Name must be lower case letters, digits, dashes and dots, starting and ending with a letter or digit.");
    expect(describeViolation("other: String should match pattern '^x+$'")).toBe("Other isn't in the expected format.");
    expect(describeViolation("spec.kubernetes.gpus: Input should be greater than or equal to 0")).toBe(
      "GPUs must be at least 0.",
    );
    expect(describeViolation("spec.base_flags.2: Extra inputs are not permitted")).toBe(
      "Base flags isn't a setting servtuner knows.",
    );
  });

  it("says what a duration field wants", () => {
    expect(
      describeViolation("body.stage_duration: String should match pattern '^([0-9]+(\\.[0-9]+)?(ns|us|ms|s|m|h))+$'"),
    ).toBe("Stage duration must be a duration such as 90s or 1m30s.");
  });

  it("says a field left empty is required", () => {
    expect(describeSpecErrors(["at '/load/stages/0/rate': got null, want number"])).toEqual({
      problems: ["RPS is required."],
      fields: { "load.stages.0.rate": "RPS is required." },
    });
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

describe("servtuner validate's problems", () => {
  it("names each by the spec path of its field, in plain words", () => {
    expect(
      describeSpecErrors([
        "at '/slos/ttft_p95': 'fast' does not match pattern '^([0-9]+(\\\\.[0-9]+)?(ns|us|ms|s|m|h))+$'",
        "at '/target/model': minLength: got 0, want 1",
        'target: tls disabled needs an http:// url, got "https://x:8000/v1"',
      ]),
    ).toEqual({
      problems: [
        "TTFT p95 must be a duration such as 90s or 1m30s.",
        "Model is required.",
        'Endpoint: tls disabled needs an http:// url, got "https://x:8000/v1".',
      ],
      fields: {
        "slos.ttft_p95": "TTFT p95 must be a duration such as 90s or 1m30s.",
        "target.model": "Model is required.",
        "target.endpoint": 'Endpoint: tls disabled needs an http:// url, got "https://x:8000/v1".',
      },
    });
  });

  it("leaves out the lines that only group others, and says an empty field is required", () => {
    expect(
      describeSpecErrors([
        "at '/target': validation failed",
        "at '/target/endpoint': '' does not match pattern '^https?://'",
        "at '/target/model': minLength: got 0, want 1",
      ]).problems,
    ).toEqual(["Endpoint is required.", "Model is required."]);
  });

  it("splits missing properties into one problem per field", () => {
    expect(describeSpecErrors(["at '/target': missing properties 'endpoint', 'model'"]).fields).toEqual({
      "target.endpoint": "Endpoint is required.",
      "target.model": "Model is required.",
    });
  });

  it("names a missing target, whose name elsewhere is only a branch of the spec", () => {
    expect(describeSpecErrors(["at '': missing properties 'target', 'engine'"]).problems).toEqual([
      "Target is required.",
      "Engine is required.",
    ]);
  });

  it("keeps a problem about no one field as a sentence", () => {
    expect(describeSpecErrors(["at '': missing property 'load'"]).fields).toEqual({ load: "Load is required." });
    expect(describeSpecErrors(["something went wrong"])).toEqual({ problems: ["Something went wrong."], fields: {} });
  });
});
