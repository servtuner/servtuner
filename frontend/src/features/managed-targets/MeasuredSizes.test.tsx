import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { describe, expect, it } from "vitest";
import type { ManagedTarget } from "../../api/types";
import { managedTarget, succeededRun } from "../../test/fixtures";
import { renderApp } from "../../test/render";
import { signedInAs } from "../../test/auth";
import { server, TEST_API_BASE_URL } from "../../test/server";
import { sizesFromPatch } from "./sizes";

const API = TEST_API_BASE_URL;

// patches/resources.yaml as bench's sizing package writes it: a header, then one entry per workload.
const PATCH = `# servtuner resources patch: sized for 4 RPS per replica at stage 2.
workloads:
  - role: target
    target_type: vllm
    namespace: servtuner-managed
    containers:
      - name: vllm
        resources:
          requests:
            cpu: 2500m
            memory: 20Gi
          limits:
            memory: 24Gi
  - role: upstream
    upstream_index: 0
    target_type: openai-compatible
    namespace: elsewhere
    containers:
      - name: vllm
        resources:
          requests:
            cpu: "9"
`;

describe("sizes from a run's resources patch", () => {
  it("reads the model server's container only", () => {
    expect(sizesFromPatch(PATCH)).toEqual({
      cpu: { request: "2500m", limit: undefined },
      memory: { request: "20Gi", limit: "24Gi" },
    });
  });

  it("is nothing when the server's container was not sized", () => {
    expect(sizesFromPatch("# nothing sized\nworkloads: []\n")).toBeNull();
    expect(sizesFromPatch("")).toBeNull();
  });
});

describe("measured sizes on a managed server's page", () => {
  const sizedRun = { ...succeededRun, id: "01JSIZEDRUN000000000000000A", name: "qwen-bench", slo_max_rps: 4 };

  function serve(target: ManagedTarget, patch: string | null) {
    server.use(
      http.get(`${API}/managed-targets/:id`, () => HttpResponse.json(target)),
      http.get(`${API}/runs`, () => HttpResponse.json([{ ...succeededRun, slo_max_rps: null }, sizedRun])),
      http.get(`${API}/runs/:id/files/patches/resources.yaml`, ({ params }) => {
        expect(params.id).toBe(sizedRun.id);
        return patch === null
          ? HttpResponse.json({ detail: "no such file" }, { status: 404 })
          : HttpResponse.text(patch);
      }),
    );
  }

  it("shows what the newest sized run measured and fills the edit form with it", async () => {
    const user = userEvent.setup();
    serve(managedTarget, PATCH);
    renderApp(`/managed-targets/${managedTarget.id}`);
    const table = await screen.findByRole("table", { name: "Measured sizes" });
    expect(within(table).getByText("2500m")).toBeInTheDocument();
    // A managed server's memory is one value: the limit, which covers the peak.
    expect(within(table).getByText("24Gi")).toBeInTheDocument();
    expect(
      within(screen.getByText(/the newest run that met its SLOs/)).getByRole("link", { name: "qwen-bench" }),
    ).toHaveAttribute("href", `/runs/${sizedRun.id}`);
    await user.click(screen.getByRole("button", { name: "Use these sizes" }));
    expect(await screen.findByRole("textbox", { name: "CPU" })).toHaveValue("2500m");
    expect(screen.getByRole("textbox", { name: /^Memory$/ })).toHaveValue("24Gi");
    expect(screen.getByRole("button", { name: "Save changes" })).toBeInTheDocument();
  });

  it("disables Use these sizes for an operator, saying why", async () => {
    signedInAs("operator");
    serve(managedTarget, PATCH);
    renderApp(`/managed-targets/${managedTarget.id}`);
    const use = await screen.findByRole("button", { name: "Use these sizes" });
    expect(use).toBeDisabled();
    expect(use).toHaveAttribute("title", "Not available to you as an operator");
  });

  it("says when the server is already set to them", async () => {
    serve({ ...managedTarget, spec: { ...managedTarget.spec, cpu: "2500m", memory: "24Gi" } } as ManagedTarget, PATCH);
    renderApp(`/managed-targets/${managedTarget.id}`);
    expect(await screen.findByText("The server is already set to these sizes.")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Use these sizes" })).toBeNull();
  });

  it("shows nothing when no run sized the server", async () => {
    serve(managedTarget, null);
    renderApp(`/managed-targets/${managedTarget.id}`);
    expect(await screen.findByRole("heading", { name: managedTarget.name })).toBeInTheDocument();
    expect(screen.queryByRole("table", { name: "Measured sizes" })).toBeNull();
  });
});
