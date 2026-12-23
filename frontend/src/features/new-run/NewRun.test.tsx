import { act, fireEvent, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { describe, expect, it } from "vitest";
import { managedTarget, succeededRun, workloadPresets } from "../../test/fixtures";
import { renderApp } from "../../test/render";
import { server, TEST_API_BASE_URL } from "../../test/server";

async function yamlText(): Promise<string> {
  await userEvent.click(screen.getByRole("tab", { name: "YAML" }));
  return (screen.getByRole("textbox", { name: "RunSpec YAML" }) as HTMLTextAreaElement).value;
}

describe("new run", () => {
  it.each([
    [true, 1],
    [false, 0],
  ])("offers the bundled mock's example only where it is installed (%s)", async (bundledMock, links) => {
    server.use(http.get(`${TEST_API_BASE_URL}/run-defaults`, () => HttpResponse.json({ bundled_mock: bundledMock })));
    renderApp("/runs/new");
    expect(await screen.findByRole("heading", { name: "New run" })).toBeInTheDocument();
    await waitFor(() =>
      expect(screen.queryAllByRole("link", { name: "Try it against the bundled mock" })).toHaveLength(links),
    );
  });

  it("says a run without any SLO can't answer how much load the target holds", async () => {
    renderApp("/runs/new");
    const ttft = await screen.findByRole("textbox", { name: "TTFT p95" });
    expect(screen.queryByText(/^No SLO set/)).toBeNull();
    await userEvent.clear(ttft);
    await userEvent.clear(screen.getByRole("textbox", { name: "ITL p95" }));
    expect(screen.getByText(/^No SLO set/)).toBeInTheDocument();
    await userEvent.type(screen.getByRole("textbox", { name: "Failed requests" }), "2");
    expect(screen.queryByText(/^No SLO set/)).toBeNull();
  });

  it("restores what was typed on going back, and starts a new visit fresh", async () => {
    const { router } = renderApp("/runs/new");
    const name = await screen.findByRole("textbox", { name: "Name" });
    const started = (name as HTMLInputElement).value;
    await userEvent.clear(name);
    await userEvent.type(name, "half-typed");
    await act(() => router.navigate("/targets"));
    await act(() => router.navigate(-1));
    expect(await screen.findByRole("textbox", { name: "Name" })).toHaveValue("half-typed");
    await act(() => router.navigate("/targets"));
    await act(() => router.navigate("/runs/new"));
    expect(await screen.findByRole("textbox", { name: "Name" })).toHaveValue(started);
  });

  it("keeps no draft of what was typed and undone", async () => {
    let sloMaxRps = 40;
    server.use(
      http.get(`${TEST_API_BASE_URL}/managed-targets/:targetId`, () => HttpResponse.json(managedTarget)),
      http.get(`${TEST_API_BASE_URL}/managed-targets/:targetId/run-target`, () =>
        HttpResponse.json(managedTarget.run_target),
      ),
      http.get(`${TEST_API_BASE_URL}/runs`, () => HttpResponse.json([{ ...succeededRun, slo_max_rps: sloMaxRps }])),
    );
    const { router } = renderApp(`/runs/new?managed=${managedTarget.id}`);
    const rate = () => screen.getByRole("textbox", { name: "Stage 0 RPS" });
    const name = await screen.findByRole("textbox", { name: "Name" });
    const before = (rate() as HTMLInputElement).value;
    await userEvent.type(name, "x{Backspace}");
    await act(() => router.navigate("/targets"));
    sloMaxRps = 400; // measured meanwhile: the untouched form starts from it, not from a draft
    await act(() => router.navigate(-1));
    await screen.findByRole("textbox", { name: "Name" });
    expect(rate()).not.toHaveValue(before);
  });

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

  it("leaves an emptied stage rate empty, for the check to refuse, never 0", async () => {
    renderApp("/runs/new");
    const rate = await screen.findByRole("textbox", { name: "Stage 0 RPS" });
    await userEvent.clear(rate);
    await userEvent.tab();
    expect(rate).toHaveValue("");
    expect(await yamlText()).toMatch(/- rate: null\n\s+duration: 60s/);
    await userEvent.click(screen.getByRole("tab", { name: "Form" }));
    await userEvent.type(screen.getByRole("textbox", { name: "Stage 0 RPS" }), "2.5");
    expect(await yamlText()).toMatch(/- rate: 2\.5\n/);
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
    expect(text).toMatch(/- rate: 32\n\s+duration: 100s/);

    await userEvent.click(screen.getByRole("tab", { name: "Form" }));
    await userEvent.click(screen.getByRole("button", { name: "Customize" }));
    text = await yamlText();
    expect(text).not.toContain("preset:");
    expect(text).toContain("shared_prefix:");
  });

  it("benchmarks a managed server with the run target read now, else the page's", async () => {
    const args = ["Qwen/Qwen2.5-0.5B-Instruct", "--max-num-seqs=64"];
    server.use(
      http.get(`${TEST_API_BASE_URL}/managed-targets/:id/run-target`, () =>
        HttpResponse.json({ ...managedTarget.run_target, launcher: { args } }),
      ),
    );
    const { unmount } = renderApp(`/runs/new?managed=${managedTarget.id}`);
    await screen.findByRole("textbox", { name: "Name" });
    expect(await yamlText()).toContain("--max-num-seqs=64");
    unmount();

    server.use(
      http.get(`${TEST_API_BASE_URL}/managed-targets/:id/run-target`, () =>
        HttpResponse.json({ detail: "the launcher is unreachable" }, { status: 503 }),
      ),
    );
    renderApp(`/runs/new?managed=${managedTarget.id}`);
    await screen.findByRole("textbox", { name: "Name" });
    const text = await yamlText();
    expect(text).toContain(managedTarget.run_target.endpoint);
    expect(text).not.toContain("launcher:");
  });

  it("starts from the server's current run target when Benchmark is opened again after a redeploy", async () => {
    let args = ["--max-num-seqs=64"];
    server.use(
      http.get(`${TEST_API_BASE_URL}/managed-targets/:id/run-target`, () =>
        HttpResponse.json({ ...managedTarget.run_target, launcher: { args } }),
      ),
    );
    const { router } = renderApp(`/runs/new?managed=${managedTarget.id}`);
    await screen.findByRole("textbox", { name: "Name" });
    await act(() => router.navigate("/runs"));
    args = ["--max-num-seqs=256"];
    await act(() => router.navigate(`/runs/new?managed=${managedTarget.id}`));
    await screen.findByRole("textbox", { name: "Name" });
    const text = await yamlText();
    expect(text).toContain("--max-num-seqs=256");
    expect(text).not.toContain("--max-num-seqs=64");
  });

  it("never starts from an earlier answer when reading the server or its run target again fails", async () => {
    const page = `/runs/new?managed=${managedTarget.id}`;
    const unreachable = () => HttpResponse.json({ detail: "try again" }, { status: 503 });
    server.use(
      http.get(`${TEST_API_BASE_URL}/managed-targets/:id/run-target`, () =>
        HttpResponse.json({ ...managedTarget.run_target, launcher: { args: ["--max-num-seqs=64"] } }),
      ),
    );
    const { router } = renderApp(page);
    await screen.findByRole("textbox", { name: "Name" });
    expect(await yamlText()).toContain("--max-num-seqs=64");
    await act(() => router.navigate("/runs"));
    server.use(http.get(`${TEST_API_BASE_URL}/managed-targets/:id/run-target`, unreachable));
    await act(() => router.navigate(page));
    await screen.findByRole("textbox", { name: "Name" });
    expect(await yamlText()).not.toContain("launcher:");

    await act(() => router.navigate("/runs"));
    server.use(http.get(`${TEST_API_BASE_URL}/managed-targets/:id`, unreachable));
    await act(() => router.navigate(page));
    expect(await screen.findByRole("alert", { name: "Could not load the managed server" })).toBeInTheDocument();
    expect(screen.queryByRole("textbox", { name: "Name" })).toBeNull();
  });

  it("keeps the form when a refresh of the server fails after it was read", async () => {
    const { queryClient } = renderApp(`/runs/new?managed=${managedTarget.id}`);
    const name = await screen.findByRole("textbox", { name: "Name" });
    await userEvent.type(name, "-mine");
    server.use(
      http.get(`${TEST_API_BASE_URL}/managed-targets/:id`, () =>
        HttpResponse.json({ detail: "try again" }, { status: 503 }),
      ),
    );
    await act(() => queryClient.refetchQueries({ queryKey: ["managed-target", managedTarget.id], exact: true }));
    expect(screen.getByRole("textbox", { name: "Name" })).toHaveValue(`${managedTarget.name}-bench-mine`);
  });

  // A target check that answers when release() is called, with this KV cache.
  function heldCheck(kvTokens: number): { release: () => void } {
    let release = () => {};
    const answered = new Promise<void>((resolve) => (release = resolve));
    server.use(
      http.post(`${TEST_API_BASE_URL}/targets/check`, async () => {
        await answered;
        return HttpResponse.json({
          result: {
            status: "ok",
            checked_at: "2026-12-05T12:00:00Z",
            target_type: "vllm",
            endpoint: "http://vllm.example:8080/v1",
            checks: [],
            kv_capacity_tokens: kvTokens,
          },
          checked_from: "the api pod",
        });
      }),
    );
    return { release: () => release() };
  }

  async function choosePreset(name: string): Promise<void> {
    const workload = await screen.findByRole("combobox", { name: /^Workload/ });
    await waitFor(() => expect(workload).toBeEnabled());
    await userEvent.click(workload);
    await userEvent.click(await screen.findByRole("option", { name, hidden: true }));
  }

  const capacityField = () => screen.getByRole("textbox", { name: /^KV cache \(tokens\)/ });

  it("drops the last preset's SLOs with it, and keeps one the user set", async () => {
    const summarize = { ...workloadPresets[1]!, name: "summarize", slos: { ttft_p95: "4s", e2e_p95: "30s" } };
    server.use(
      http.get(`${TEST_API_BASE_URL}/workload-presets`, () => HttpResponse.json([workloadPresets[0], summarize])),
    );
    renderApp("/runs/new");
    const slo = (name: string) => screen.getByRole("textbox", { name });
    await choosePreset("summarize@1"); // from chat-short@1, which the page starts with
    expect(slo("TTFT p95")).toHaveValue("4s");
    expect(slo("ITL p95")).toHaveValue("");
    await userEvent.clear(slo("TTFT p95"));
    await userEvent.type(slo("TTFT p95"), "3s");
    await choosePreset("chat-short@1");
    expect(slo("TTFT p95")).toHaveValue("3s");
    expect(slo("ITL p95")).toHaveValue("50ms");
    expect(slo("E2E p95")).toHaveValue("");
  });

  it("sizes a sized preset's pool against the KV cache the target check read", async () => {
    const check = heldCheck(131072);
    renderApp("/runs/new");
    await choosePreset("prefix-overflow@1");
    expect(capacityField()).toHaveValue("");
    await userEvent.click(screen.getByRole("button", { name: "Check connection" }));
    // An edit made while the check runs is kept when its answer arrives.
    const name = screen.getByRole("textbox", { name: "Name" });
    await userEvent.clear(name);
    await userEvent.type(name, "while-checking");
    check.release();
    await waitFor(() => expect(capacityField()).toHaveValue("131,072"));
    const text = await yamlText();
    expect(text).toMatch(/pool:\n\s+kv_capacity_tokens: 131072/);
    expect(text).toContain("name: while-checking");

    // Emptied, the preset's own groups run.
    await userEvent.click(screen.getByRole("tab", { name: "Form" }));
    await userEvent.clear(capacityField());
    expect(await yamlText()).not.toContain("pool:");
  });

  it("sizes a preset chosen after the check, and leaves an unsized one alone", async () => {
    heldCheck(131072).release();
    renderApp("/runs/new");
    await choosePreset("chat-short@1");
    await userEvent.click(screen.getByRole("button", { name: "Check connection" }));
    expect(await screen.findByLabelText("Check result")).toBeInTheDocument();
    expect(await yamlText()).not.toContain("pool:");
    await userEvent.click(screen.getByRole("tab", { name: "Form" }));
    await choosePreset("prefix-overflow@1");
    expect(capacityField()).toHaveValue("131,072");
  });

  it("sizes nothing for a target edited during the check, and fills an answer that came on the YAML tab", async () => {
    let check = heldCheck(131072);
    renderApp("/runs/new");
    await choosePreset("prefix-overflow@1");
    await userEvent.click(screen.getByRole("button", { name: "Check connection" }));
    const endpoint = screen.getByLabelText("Endpoint");
    await userEvent.clear(endpoint);
    await userEvent.type(endpoint, "http://other.example:8000/v1");
    check.release();
    const checkButton = screen.getByRole("button", { name: "Check connection" });
    await waitFor(() => expect(checkButton).not.toHaveAttribute("data-loading"));
    expect(screen.queryByLabelText("Check result")).toBeNull(); // it was about the endpoint before the edit
    expect(capacityField()).toHaveValue("");

    // The answer arrives while the YAML tab is open (the form unmounted), and still sizes the pool.
    check = heldCheck(65536);
    await userEvent.click(screen.getByRole("button", { name: "Check connection" }));
    await userEvent.click(screen.getByRole("tab", { name: "YAML" }));
    check.release();
    await waitFor(() =>
      expect((screen.getByRole("textbox", { name: "RunSpec YAML" }) as HTMLTextAreaElement).value).toMatch(
        /kv_capacity_tokens: 65536/,
      ),
    );
  });

  it("fills a bare pool written by hand", async () => {
    heldCheck(131072).release();
    renderApp("/runs/new");
    await choosePreset("prefix-overflow@1");
    const text = await yamlText();
    const preset = text.match(/^(\s*)preset: prefix-overflow@1$/m);
    expect(preset).not.toBeNull();
    fireEvent.change(screen.getByRole("textbox", { name: "RunSpec YAML" }), {
      target: { value: text.replace(preset![0], `${preset![0]}\n${preset![1]}pool:`) },
    });
    await userEvent.click(screen.getByRole("tab", { name: "Form" }));
    await userEvent.click(screen.getByRole("button", { name: "Check connection" }));
    await waitFor(() => expect(capacityField()).toHaveValue("131,072"));
  });

  it("says why the api refused a valid spec, without calling it Valid", async () => {
    server.use(
      http.post(`${TEST_API_BASE_URL}/specs/validate`, () =>
        HttpResponse.json({ valid: true, name: "my-run", errors: [], warnings: [] }),
      ),
      http.post(`${TEST_API_BASE_URL}/runs`, () =>
        HttpResponse.json({ detail: { message: "rejected", violations: ["target.auth: not yours"] } }, { status: 422 }),
      ),
    );
    renderApp("/runs/new");
    await userEvent.click(await screen.findByRole("button", { name: "Create run" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("not yours");
    expect(screen.queryByText("Valid")).toBeNull();
  });

  it("writes the share of requests that may fail as a ratio", async () => {
    renderApp("/runs/new");
    await userEvent.type(await screen.findByLabelText("Failed requests"), "0.7");
    expect(await yamlText()).toMatch(/max_error_rate: 0.007\n/);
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

  it("clones the spec once it exists, though an earlier visit found none", async () => {
    let spec: string | null = null;
    server.use(
      http.get(`${TEST_API_BASE_URL}/runs/:runId/files/spec.yaml`, () =>
        spec === null ? new HttpResponse(null, { status: 404 }) : HttpResponse.text(spec),
      ),
    );
    const clone = `/runs/new?from=${succeededRun.id}`;
    const { router } = renderApp(clone);
    expect(await screen.findByText("Nothing to clone")).toBeInTheDocument();
    await act(() => router.navigate("/runs"));
    spec = "apiVersion: servtuner.dev/v2\nkind: RunSpec\nname: cloned-run\n";
    await act(() => router.navigate(clone));
    expect(await screen.findByRole("textbox", { name: "Name" })).toHaveValue("cloned-run");
    expect(screen.queryByText("Nothing to clone")).toBeNull();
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
