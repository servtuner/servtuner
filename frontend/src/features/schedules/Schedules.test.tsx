import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { describe, expect, it } from "vitest";
import type { Schedule, ScheduleCreate, ScheduleDetail, ScheduleUpdate } from "../../api/types";
import { succeededRun } from "../../test/fixtures";
import { signedInAs } from "../../test/auth";
import { renderApp } from "../../test/render";
import { server, TEST_API_BASE_URL } from "../../test/server";

const API = TEST_API_BASE_URL;
const ID = "01JSCHED00000000000000000A";
const BASE = "01JRUN0000000000000000000A";
const LATEST = "01JRUN0000000000000000000C";

const schedule: Schedule = {
  id: ID,
  name: "nightly vllm",
  spec: { name: "nightly" },
  every_hours: 24,
  start_at: "2026-11-01T02:00:00Z",
  next_run_at: "2026-11-23T02:00:00Z",
  is_enabled: true,
  regression_tolerance: 0.1,
  last_run_id: LATEST,
  created_at: "2026-11-01T01:00:00Z",
};

const detail: ScheduleDetail = {
  ...schedule,
  effective_baseline_run_id: BASE,
  baseline_slo_max_rps: 100,
  runs: [
    {
      run_id: BASE,
      status: "succeeded",
      created_at: "2026-11-20T02:00:00Z",
      slo_max_rps: 100,
      verdict: "baseline",
      change: 0,
    },
    {
      run_id: "01JRUN0000000000000000000B",
      status: "succeeded",
      created_at: "2026-11-21T02:00:00Z",
      slo_max_rps: 96,
      verdict: "steady",
      change: -0.04,
    },
    {
      run_id: LATEST,
      status: "succeeded",
      created_at: "2026-11-22T02:00:00Z",
      slo_max_rps: 80,
      verdict: "regressed",
      change: -0.2,
    },
  ],
};

describe("schedules", () => {
  it("lists schedules and creates one from YAML", async () => {
    const created: ScheduleCreate[] = [];
    server.use(
      http.get(`${API}/schedules`, () => HttpResponse.json([schedule])),
      http.post(`${API}/schedules`, async ({ request }) => {
        created.push((await request.json()) as ScheduleCreate);
        return HttpResponse.json(schedule, { status: 201 });
      }),
      http.get(`${API}/schedules/${ID}`, () => HttpResponse.json(detail)),
    );
    renderApp("/schedules");
    expect(await screen.findByRole("link", { name: "nightly vllm" })).toBeInTheDocument();
    expect(screen.getByText("every day")).toBeInTheDocument();
    await userEvent.type(screen.getByRole("textbox", { name: /Name/ }), "weekly");
    expect(screen.getByText("To create it, pick a run to repeat.")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Or paste a RunSpec instead" }));
    await userEvent.type(screen.getByRole("textbox", { name: /RunSpec/ }), "name: weekly{enter}labels: {{}");
    await userEvent.click(screen.getByRole("button", { name: "Create schedule" }));
    expect(await screen.findByRole("heading", { name: "nightly vllm" })).toBeInTheDocument();
    expect(created).toEqual([{ name: "weekly", spec: { name: "weekly", labels: {} }, every_hours: 24 }]);
  });

  it("creates one by picking a run to repeat", async () => {
    const created: ScheduleCreate[] = [];
    server.use(
      http.get(`${API}/schedules`, () => HttpResponse.json([])),
      // With an SLO-max, so it can be the baseline.
      http.get(`${API}/runs`, () => HttpResponse.json([{ ...succeededRun, slo_max_rps: 20 }])),
      http.get(`${API}/runs/:id/files/spec.yaml`, () =>
        HttpResponse.text("name: picked\nexperiment: ab\nlabels: {}\n"),
      ),
      http.post(`${API}/schedules`, async ({ request }) => {
        created.push((await request.json()) as ScheduleCreate);
        return HttpResponse.json(schedule, { status: 201 });
      }),
      http.get(`${API}/schedules/${ID}`, () => HttpResponse.json(detail)),
    );
    renderApp("/schedules");
    const repeat = await screen.findByRole("combobox", { name: /Run to repeat/ });
    await userEvent.click(repeat);
    // Baseline run lists the same runs: pick from Run to repeat's own list.
    const list = document.getElementById(repeat.getAttribute("aria-controls")!)!;
    await userEvent.click(
      await within(list).findByRole("option", { name: new RegExp(succeededRun.name), hidden: true }),
    );
    // The spec comes from the run; the name is suggested from it.
    const name = await screen.findByRole("textbox", { name: /Name/ });
    expect(name).toHaveValue(`regression of ${succeededRun.name}`);
    expect(screen.queryByRole("textbox", { name: /RunSpec/ })).toBeNull(); // folded: no YAML needed
    // The run to repeat is the baseline unless another is picked; a tolerance in percent.
    expect(screen.getByRole("combobox", { name: /^Baseline run/ })).toHaveValue(
      `${succeededRun.name} (${succeededRun.id})`,
    );
    await userEvent.type(screen.getByRole("textbox", { name: /^Regression tolerance/ }), "7.5");
    const every = screen.getByRole("textbox", { name: "Every" });
    await userEvent.type(every, "{Backspace}{Backspace}");
    expect(every).toHaveValue("");
    expect(screen.getByText("To create it, set how often it runs.")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Create schedule" })).toBeDisabled();
    await userEvent.type(every, "6");
    await userEvent.click(screen.getByRole("button", { name: "Create schedule" }));
    expect(await screen.findByRole("heading", { name: "nightly vllm" })).toBeInTheDocument();
    // Not in the source run's experiment, whose comparison each scheduled run would put out of date.
    expect(created[0]?.spec).toEqual({ name: "picked", labels: {} });
    expect(created[0]).toMatchObject({
      every_hours: 6,
      baseline_run_id: succeededRun.id,
      regression_tolerance: 0.075,
    });
  });

  it("leaves the baseline to the schedule when the run to repeat has no SLO-max", async () => {
    const created: ScheduleCreate[] = [];
    server.use(
      http.get(`${API}/schedules`, () => HttpResponse.json([])),
      http.get(`${API}/runs`, () => HttpResponse.json([succeededRun])), // no slo_max_rps
      http.get(`${API}/runs/:id/files/spec.yaml`, () => HttpResponse.text("name: picked\nlabels: {}\n")),
      http.post(`${API}/schedules`, async ({ request }) => {
        created.push((await request.json()) as ScheduleCreate);
        return HttpResponse.json(schedule, { status: 201 });
      }),
      http.get(`${API}/schedules/${ID}`, () => HttpResponse.json(detail)),
    );
    renderApp(`/schedules?from=${succeededRun.id}`);
    await userEvent.click(await screen.findByRole("button", { name: "Create schedule" }));
    await screen.findByRole("heading", { name: "nightly vllm" });
    expect(created[0]).not.toHaveProperty("baseline_run_id");
  });

  it("fills the spec of the run to repeat once it exists, though an earlier visit found none", async () => {
    let spec: string | null = null;
    server.use(
      http.get(`${API}/schedules`, () => HttpResponse.json([])),
      http.get(`${API}/runs/:id/files/spec.yaml`, () =>
        spec === null ? new HttpResponse(null, { status: 404 }) : HttpResponse.text(spec),
      ),
    );
    const page = `/schedules?from=${succeededRun.id}`;
    const { router } = renderApp(page);
    expect(await screen.findByText(/pick a run to repeat/)).toBeInTheDocument();
    await act(() => router.navigate("/runs"));
    spec = "name: picked\n";
    await act(() => router.navigate(page));
    await userEvent.click(await screen.findByRole("button", { name: "Edit the spec" }));
    expect(screen.getByRole("textbox", { name: /RunSpec/ })).toHaveValue(spec);
  });

  it("asks for a RunSpec, not a run, once one is being pasted", async () => {
    renderApp("/schedules");
    expect(await screen.findByText(/^To create it, pick a run to repeat/)).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Or paste a RunSpec instead" }));
    expect(screen.getByText(/^To create it, paste a RunSpec/)).toBeInTheDocument();
  });

  it("deletes a schedule only after asking", async () => {
    let deleted = 0;
    let askedAfterDelete = 0;
    server.use(
      http.get(`${API}/schedules/${ID}`, () => {
        if (deleted > 0) askedAfterDelete += 1;
        return HttpResponse.json(detail);
      }),
      http.get(`${API}/schedules`, () => HttpResponse.json([])),
      http.delete(`${API}/schedules/${ID}`, () => {
        deleted += 1;
        return new HttpResponse(null, { status: 204 });
      }),
    );
    const { router } = renderApp(`/schedules/${ID}`);
    await userEvent.click(await screen.findByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText(/The runs it made are kept/)).toBeInTheDocument();
    expect(deleted).toBe(0);
    await userEvent.click(within(dialog).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/schedules"));
    expect(deleted).toBe(1);
    expect(askedAfterDelete).toBe(0); // the deleted schedule isn't asked for again (a 404)
  });

  it("disables every change for a viewer, saying why", async () => {
    signedInAs("viewer");
    server.use(
      http.get(`${API}/schedules/${ID}`, () => HttpResponse.json(detail)),
      http.get(`${API}/schedules`, () => HttpResponse.json([schedule])),
    );
    const { unmount } = renderApp(`/schedules/${ID}`);
    await screen.findByText("The latest run regressed");
    const controls = [
      screen.getByRole("switch", { name: "Enabled" }),
      screen.getByRole("button", { name: "Run now" }),
      screen.getByRole("button", { name: "Delete" }),
      ...screen.getAllByRole("button", { name: "Use as baseline" }),
    ];
    for (const control of controls) expect(control).toBeDisabled();
    expect(screen.getByRole("button", { name: "Delete" })).toHaveAttribute("title", "Not available to you as a viewer");
    unmount();
    renderApp("/schedules");
    expect(await screen.findByRole("button", { name: "Create schedule" })).toBeDisabled();
  });

  it("flags a regression and moves the baseline", async () => {
    const updates: ScheduleUpdate[] = [];
    server.use(
      http.get(`${API}/schedules/${ID}`, () => HttpResponse.json(detail)),
      http.get(`${API}/schedules`, () => HttpResponse.json([schedule])),
      http.patch(`${API}/schedules/${ID}`, async ({ request }) => {
        updates.push((await request.json()) as ScheduleUpdate);
        return HttpResponse.json(schedule);
      }),
    );
    renderApp(`/schedules/${ID}`);
    expect(await screen.findByText("The latest run regressed")).toBeInTheDocument();
    expect(screen.getByText(/20% below the baseline's 100 RPS/)).toBeInTheDocument();
    const row = screen.getByText(LATEST).closest("tr")!;
    expect(within(row).getByText("Regressed")).toBeInTheDocument();
    expect(within(row).getByText("-20%")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: /Compare the latest run/ })).toHaveAttribute(
      "href",
      `/compare?runs=${encodeURIComponent(`${BASE},${LATEST}`)}`,
    );
    await userEvent.click(within(row).getByRole("button", { name: "Use as baseline" }));
    expect(updates).toEqual([{ baseline_run_id: LATEST }]);
  });

  it("flags a run that measured nothing, as a target that stopped answering would", async () => {
    const outage = {
      run_id: "01JRUN0000000000000000000D",
      status: "succeeded",
      created_at: "2026-11-23T02:00:00Z",
      slo_max_rps: null,
      verdict: "unusable",
      change: null,
    } as const;
    server.use(
      http.get(`${API}/schedules/${ID}`, () => HttpResponse.json({ ...detail, runs: [...detail.runs, outage] })),
    );
    renderApp(`/schedules/${ID}`);
    expect(await screen.findByText("The latest run measured nothing")).toBeInTheDocument();
    expect(within(screen.getByText(outage.run_id).closest("tr")!).getByText("No usable result")).toBeInTheDocument();
    expect(screen.getByText(/^4 runs; 1 regressed, 1 no usable result\./)).toBeInTheDocument();
  });

  it.each([
    [true, "No runs yet: the first is due at the next run time, or start one with Run now."],
    [false, "No runs yet. It is paused: enable it to run on its schedule, or start one with Run now."],
  ])("with no runs, says a run is due only while enabled (enabled %s)", async (isEnabled, sentence) => {
    const empty: ScheduleDetail = { ...detail, is_enabled: isEnabled, last_run_id: null, runs: [] };
    server.use(http.get(`${API}/schedules/${ID}`, () => HttpResponse.json(empty)));
    renderApp(`/schedules/${ID}`);
    expect(await screen.findByText(sentence)).toBeInTheDocument();
  });
});
