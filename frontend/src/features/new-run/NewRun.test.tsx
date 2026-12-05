import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { describe, expect, it } from "vitest";
import { succeededRun } from "../../test/fixtures";
import { renderApp } from "../../test/render";
import { server, TEST_API_BASE_URL } from "../../test/server";

async function yamlText(): Promise<string> {
  await userEvent.click(screen.getByRole("tab", { name: "YAML" }));
  return (screen.getByRole("textbox", { name: "RunSpec YAML" }) as HTMLTextAreaElement).value;
}

describe("new run", () => {
  it("edits one document from the form, keeping the YAML's comments", async () => {
    renderApp("/runs/new");
    const name = await screen.findByRole("textbox", { name: "Name" });
    await userEvent.clear(name);
    await userEvent.type(name, "ladder-a");
    await userEvent.click(screen.getByRole("button", { name: "Add a stage" }));
    const text = await yamlText();
    expect(text).toContain("name: ladder-a");
    expect(text).toContain("# experiment: my-experiment");
    expect(text).toMatch(/- rate: 40\n\s+duration: 60s/);
  });

  it("picks a workload preset, fills its SLOs and a starting ladder, and customizes it", async () => {
    renderApp("/runs/new");
    const workload = await screen.findByRole("combobox", { name: /^Workload/ });
    await waitFor(() => expect(workload).toBeEnabled());
    await userEvent.click(workload);
    await userEvent.click(await screen.findByRole("option", { name: "rag-prefill@1", hidden: true }));
    expect(screen.getByText(/512-token prefix shared by 4 groups/)).toBeInTheDocument();
    await userEvent.click(screen.getByRole("combobox", { name: /^GPU class/ }));
    await userEvent.click(await screen.findByRole("option", { name: "a100-80gb", hidden: true }));
    await userEvent.click(screen.getByRole("button", { name: "Use starting ladder" }));
    let text = await yamlText();
    expect(text).toContain("preset: rag-prefill@1");
    expect(text).not.toContain("dataset:");
    expect(text).toContain("ttft_p95: 2s");
    expect(text).toMatch(/- rate: 32\n\s+duration: 90s/);

    await userEvent.click(screen.getByRole("tab", { name: "Form" }));
    await userEvent.click(screen.getByRole("button", { name: "Customize" }));
    text = await yamlText();
    expect(text).not.toContain("preset:");
    expect(text).toContain("shared_prefix:");
  });

  it("sizes a sized preset's pool against the KV cache the target check read", async () => {
    server.use(
      http.post(`${TEST_API_BASE_URL}/targets/check`, () =>
        HttpResponse.json({
          result: {
            status: "ok",
            checked_at: "2026-12-05T12:00:00Z",
            target_type: "vllm",
            endpoint: "http://vllm.example:8080/v1",
            checks: [],
            kv_capacity_tokens: 131072,
          },
          checked_from: "the api pod",
        }),
      ),
    );
    renderApp("/runs/new");
    const workload = await screen.findByRole("combobox", { name: /^Workload/ });
    await waitFor(() => expect(workload).toBeEnabled());
    await userEvent.click(workload);
    await userEvent.click(await screen.findByRole("option", { name: "prefix-overflow@1", hidden: true }));
    const capacity = screen.getByRole("textbox", { name: /^KV cache \(tokens\)/ });
    expect(capacity).toHaveValue("");
    await userEvent.click(screen.getByRole("button", { name: "Check connection" }));
    await waitFor(() => expect(capacity).toHaveValue("131,072"));
    expect(await yamlText()).toMatch(/pool:\n\s+kv_capacity_tokens: 131072/);

    // Emptied, the preset's own groups run.
    await userEvent.click(screen.getByRole("tab", { name: "Form" }));
    await userEvent.clear(screen.getByRole("textbox", { name: /^KV cache \(tokens\)/ }));
    expect(await yamlText()).not.toContain("pool:");
  });

  it("validates with bench when creating, then creates the run as JSON", async () => {
    let validated = "";
    let created: unknown = null;
    server.use(
      http.post(`${TEST_API_BASE_URL}/specs/validate`, async ({ request }) => {
        validated = await request.text();
        return HttpResponse.json({ valid: true, name: "my-run", errors: [], warnings: [] });
      }),
      http.post(`${TEST_API_BASE_URL}/runs`, async ({ request }) => {
        created = await request.json();
        return HttpResponse.json({ ...succeededRun, status: "pending" }, { status: 201 });
      }),
    );
    const { router } = renderApp("/runs/new");
    await userEvent.click(await screen.findByRole("button", { name: "Create run" }));
    await screen.findByRole("heading", { name: succeededRun.name });
    expect(validated).toContain("apiVersion: servtuner.dev/v2");
    expect(created).toMatchObject({ apiVersion: "servtuner.dev/v2", kind: "RunSpec", load: { pacing: "poisson" } });
    expect(router.state.location.pathname).toBe(`/runs/${succeededRun.id}`);
  });

  it("creates nothing for a refused spec and shows each problem by its field until it is edited", async () => {
    let creates = 0;
    server.use(
      http.post(`${TEST_API_BASE_URL}/specs/validate`, () =>
        HttpResponse.json({
          valid: false,
          errors: [
            "at '/target/model': minLength: got 0, want 1",
            "at '/slos/ttft_p95': 'fast' does not match pattern '^([0-9]+(\\\\.[0-9]+)?(ns|us|ms|s|m|h))+$'",
          ],
          warnings: [],
        }),
      ),
      http.post(`${TEST_API_BASE_URL}/runs`, () => {
        creates += 1;
        return HttpResponse.json(succeededRun, { status: 201 });
      }),
    );
    renderApp("/runs/new");
    await userEvent.click(await screen.findByRole("button", { name: "Create run" }));
    expect(await screen.findByText("Not created: fix these first")).toBeInTheDocument();
    expect(creates).toBe(0);
    const model = screen.getByRole("textbox", { name: "Model" });
    expect(model).toHaveAttribute("aria-invalid", "true");
    expect(model).toHaveAccessibleDescription("Model is required.");
    expect(screen.getByRole("textbox", { name: "TTFT p95" })).toHaveAccessibleDescription(
      "TTFT p95 must be a duration such as 90s or 1m30s.",
    );
    await userEvent.type(model, "Qwen/Qwen2.5-0.5B-Instruct");
    expect(model).not.toHaveAttribute("aria-invalid", "true");
    expect(screen.getByRole("textbox", { name: "TTFT p95" })).toHaveAttribute("aria-invalid", "true");
  });

  it("checks the YAML on its own on the YAML tab only", async () => {
    server.use(
      http.post(`${TEST_API_BASE_URL}/specs/validate`, () =>
        HttpResponse.json({ valid: true, errors: [], warnings: ["load.stages[0].duration 60s is short"] }),
      ),
    );
    renderApp("/runs/new");
    await screen.findByRole("button", { name: "Create run" });
    expect(screen.queryByRole("button", { name: "Check YAML" })).toBeNull();
    await userEvent.click(screen.getByRole("tab", { name: "YAML" }));
    await userEvent.click(screen.getByRole("button", { name: "Check YAML" }));
    expect(await screen.findByText("Valid, with warnings")).toBeInTheDocument();
    expect(screen.getByText(/Warning: load.stages\[0\]/)).toBeInTheDocument();
  });

  it("still creates on an install that cannot run servtuner validate", async () => {
    let created = false;
    server.use(
      http.post(`${TEST_API_BASE_URL}/specs/validate`, () =>
        HttpResponse.json({ detail: "no bench binary" }, { status: 503 }),
      ),
      http.post(`${TEST_API_BASE_URL}/runs`, () => {
        created = true;
        return HttpResponse.json({ ...succeededRun, status: "pending" }, { status: 201 });
      }),
    );
    renderApp("/runs/new");
    await userEvent.click(await screen.findByRole("button", { name: "Create run" }));
    await screen.findByRole("heading", { name: succeededRun.name });
    expect(created).toBe(true);
  });

  it("clones a run from its submitted spec and blocks a YAML that does not parse", async () => {
    server.use(
      http.get(`${TEST_API_BASE_URL}/runs/:runId/files/spec.yaml`, () =>
        HttpResponse.text("apiVersion: servtuner.dev/v2\nkind: RunSpec\nname: cloned-run\n"),
      ),
    );
    renderApp(`/runs/new?from=${succeededRun.id}`);
    expect(await screen.findByDisplayValue("cloned-run")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("tab", { name: "YAML" }));
    const editor = screen.getByRole("textbox", { name: "RunSpec YAML" });
    await userEvent.clear(editor);
    await userEvent.type(editor, "name: [[unclosed"); // "[[" types one "["
    expect(screen.getByRole("button", { name: "Create run" })).toBeDisabled();
    await userEvent.click(screen.getByRole("tab", { name: "Form" }));
    expect(screen.getByText("The YAML does not parse")).toBeInTheDocument();
  });
});
