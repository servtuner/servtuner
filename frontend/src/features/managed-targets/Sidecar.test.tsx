import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { describe, expect, it } from "vitest";
import type { ManagedTarget, ManagedTargetCreate, ManagedTargetLog, RunDefaults } from "../../api/types";
import { managedTarget } from "../../test/fixtures";
import { renderApp } from "../../test/render";
import { server, TEST_API_BASE_URL } from "../../test/server";

const API = TEST_API_BASE_URL;
const PAGE = `/managed-targets/${managedTarget.id}`;
const ROUTE = `${API}${PAGE}`;
const NO_DRA = "the cluster has no DRA (resource.k8s.io/v1): a sidecar shares vLLM's GPUs through a DRA claim";

const withOffload = (offload: Record<string, unknown>, deployment: ManagedTarget["deployment"] = null) =>
  ({
    ...managedTarget,
    spec: {
      ...managedTarget.spec,
      kv_offload: { kind: "lmcache", memory_tier_gb: 16, api_key: { name: "lmcache-key", key: "token" }, ...offload },
    },
    deployment,
  }) as ManagedTarget;

const running = { knobs: {}, args: ["--model=Qwen/Qwen3-32B"], deployed_at: "2026-11-24T09:00:00Z" };

function serveDefaults(defaults: Partial<RunDefaults>) {
  server.use(
    http.get(`${API}/managed-targets`, () => HttpResponse.json([])),
    http.get(`${API}/run-defaults`, () =>
      HttpResponse.json({
        sidecar_device_class: "gpu.nvidia.com",
        sidecar_image: "lmcache/standalone:v0.5.8",
        ...defaults,
      }),
    ),
  );
}

function serveTarget(target: ManagedTarget) {
  const containers: (string | null)[] = [];
  server.use(
    http.get(ROUTE, () => HttpResponse.json(target)),
    http.get(`${ROUTE}/readiness`, () => HttpResponse.json({ state: "pending", reason: "starting" })),
    http.get(`${ROUTE}/logs`, ({ request }) => {
      const container = new URL(request.url).searchParams.get("container");
      containers.push(container);
      const lines = container === "lmcache" ? ["LMCache server listening"] : ["INFO vLLM loading"];
      return HttpResponse.json<ManagedTargetLog>({ source: `pod qwen-1 ${container ?? "vllm"}`, lines });
    }),
  );
  return containers;
}

/** New managed server, with a model, KV offload on and its key Secret named. */
async function newWithOffload(user: ReturnType<typeof userEvent.setup>) {
  renderApp("/managed-targets/new?placement=kubernetes");
  await user.type(await screen.findByLabelText(/^Model(?! cache)/), "Qwen/Qwen3-32B");
  await user.click(screen.getByRole("switch", { name: /KV offload with LMCache/ }));
  await user.type(screen.getByLabelText(/^LMCache key Secret/), "lmcache-key");
}

describe("LMCache in a sidecar, on the form", () => {
  it("says why a sidecar is unavailable, and keeps LMCache in vLLM's container", async () => {
    const user = userEvent.setup();
    serveDefaults({ capabilities: { lmcache_sidecar: NO_DRA } });
    await newWithOffload(user);
    expect(screen.getByRole("radio", { name: "In vLLM's container" })).toBeChecked();
    expect(screen.getByRole("radio", { name: "In a sidecar" })).toBeDisabled();
    expect(screen.getByLabelText("Why no sidecar")).toHaveTextContent(
      `A sidecar is not available on this cluster: ${NO_DRA}.`,
    );
    expect(screen.queryByLabelText(/^GPU device class/)).toBeNull();
  });

  it("offers a sidecar the cluster may not allocate now, with the warning, and suggests its classes", async () => {
    const user = userEvent.setup();
    const warning = "no node publishes a whole GPU through the NVIDIA DRA driver";
    serveDefaults({ sidecar_warning: warning, sidecar_device_classes: ["gpu.example.com"] });
    await newWithOffload(user);
    expect(screen.getByRole("radio", { name: "In a sidecar" })).toBeEnabled();
    expect(screen.getByLabelText("Sidecar warning")).toHaveTextContent(
      `A sidecar can be saved, but its GPUs may not be allocated now: ${warning}.`,
    );
    expect(screen.queryByLabelText("Why no sidecar")).toBeNull();
    await user.click(screen.getByText("In a sidecar"));
    expect(screen.getByRole("radio", { name: "In a sidecar" })).toBeChecked();
    await user.click(screen.getByRole("combobox", { name: /^GPU device class/ }));
    expect(await screen.findByRole("option", { name: "gpu.example.com", hidden: true })).toBeInTheDocument();
    expect(screen.queryByRole("option", { name: "gpu.nvidia.com", hidden: true })).toBeNull();
  });

  it("shows a sidecar's own settings, the cluster's device classes to pick from, and saves them", async () => {
    const user = userEvent.setup();
    let created: ManagedTargetCreate | undefined;
    serveDefaults({ sidecar_device_classes: ["gpu.nvidia.com", "mig.nvidia.com"] });
    server.use(
      http.post(`${API}/managed-targets`, async ({ request }) => {
        created = (await request.json()) as ManagedTargetCreate;
        return HttpResponse.json(managedTarget, { status: 201 });
      }),
    );
    serveTarget(managedTarget);
    await newWithOffload(user);
    expect(screen.queryByLabelText(/^GPU device class/)).toBeNull();
    await user.click(screen.getByText("In a sidecar"));
    expect(screen.getByText(/A container of its own in vLLM's pod/)).toBeInTheDocument();
    // The class to pick, or none for the default.
    const deviceClass = screen.getByPlaceholderText("Default: gpu.nvidia.com");
    expect(screen.getByLabelText(/^LMCache image/)).toHaveAttribute(
      "placeholder",
      "Default: lmcache/standalone:v0.5.8",
    );
    await user.click(deviceClass);
    await user.click(await screen.findByRole("option", { name: "mig.nvidia.com", hidden: true }));
    await user.click(screen.getByRole("button", { name: "Save managed server" }));
    await waitFor(() => expect(created).toBeDefined());
    expect(created?.spec.kv_offload).toEqual({
      kind: "lmcache",
      placement: "sidecar",
      device_class: "mig.nvidia.com",
      memory_tier_gb: 16,
      api_key: { name: "lmcache-key", key: "token" },
    });
  });

  it("sends a typed device class, one the cluster does not list included", async () => {
    const user = userEvent.setup();
    let created: ManagedTargetCreate | undefined;
    serveDefaults({ sidecar_device_classes: ["gpu.nvidia.com"] });
    server.use(
      http.post(`${API}/managed-targets`, async ({ request }) => {
        created = (await request.json()) as ManagedTargetCreate;
        return HttpResponse.json(managedTarget, { status: 201 });
      }),
    );
    serveTarget(managedTarget);
    await newWithOffload(user);
    await user.click(screen.getByText("In a sidecar"));
    await user.type(screen.getByRole("combobox", { name: /^GPU device class/ }), "gpu.example.com");
    await user.click(screen.getByRole("button", { name: "Save managed server" }));
    await waitFor(() => expect(created?.spec.kv_offload).toMatchObject({ device_class: "gpu.example.com" }));
  });

  it("shows a stored device class the cluster does not list, and keeps it", async () => {
    const user = userEvent.setup();
    let saved: ManagedTargetCreate | undefined;
    serveDefaults({ sidecar_device_classes: ["gpu.nvidia.com"] });
    serveTarget(withOffload({ placement: "sidecar", device_class: "custom.example.com" }));
    server.use(
      http.put(ROUTE, async ({ request }) => {
        saved = (await request.json()) as ManagedTargetCreate;
        return HttpResponse.json(withOffload({ placement: "sidecar", device_class: "custom.example.com" }));
      }),
    );
    renderApp(PAGE);
    await user.click(await screen.findByRole("button", { name: "Details" }));
    await user.click(await screen.findByRole("button", { name: "Edit" }));
    expect(screen.getByRole("combobox", { name: /^GPU device class/ })).toHaveValue("custom.example.com");
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    await waitFor(() => expect(saved?.spec.kv_offload).toMatchObject({ device_class: "custom.example.com" }));
  });

  it("lets a stored sidecar move to the container and back while the cluster offers none", async () => {
    const user = userEvent.setup();
    serveDefaults({ capabilities: { lmcache_sidecar: NO_DRA } });
    serveTarget(withOffload({ placement: "sidecar" }));
    renderApp(PAGE);
    await user.click(await screen.findByRole("button", { name: "Details" }));
    await user.click(await screen.findByRole("button", { name: "Edit" }));
    await user.click(screen.getByText("In vLLM's container"));
    expect(screen.getByRole("radio", { name: "In vLLM's container" })).toBeChecked();
    expect(screen.getByRole("radio", { name: "In a sidecar" })).toBeEnabled();
    await user.click(screen.getByText("In a sidecar"));
    expect(screen.getByRole("radio", { name: "In a sidecar" })).toBeChecked();
  });

  it("shows the save's warnings on the new server's page", async () => {
    const user = userEvent.setup();
    const warning = "spec.kv_offload.placement: no node publishes a whole GPU of DeviceClass gpu.nvidia.com now";
    serveDefaults({ sidecar_device_classes: ["gpu.nvidia.com"] });
    server.use(
      http.post(`${API}/managed-targets`, () =>
        HttpResponse.json({ ...withOffload({ placement: "sidecar" }), warnings: [warning] }, { status: 201 }),
      ),
    );
    serveTarget(withOffload({ placement: "sidecar" }));
    await newWithOffload(user);
    await user.click(screen.getByText("In a sidecar"));
    await user.click(screen.getByRole("button", { name: "Save managed server" }));
    const alert = await screen.findByRole("alert", { name: /Saved, with a warning/ });
    expect(within(alert).getByText(warning)).toBeInTheDocument();
  });

  it("warns before saving that moving a running server's LMCache redeploys it, and shows the save's warnings", async () => {
    const user = userEvent.setup();
    const warning = "spec.kv_offload.placement: the cluster's GPUs may all be taken";
    let saved: ManagedTargetCreate | undefined;
    serveDefaults({ sidecar_device_classes: ["gpu.nvidia.com"] });
    serveTarget(withOffload({ placement: "container" }, running));
    server.use(
      http.put(ROUTE, async ({ request }) => {
        saved = (await request.json()) as ManagedTargetCreate;
        return HttpResponse.json({ ...withOffload({ placement: "sidecar" }, running), warnings: [warning] });
      }),
    );
    renderApp(PAGE);
    await user.click(await screen.findByRole("button", { name: "Details" }));
    await user.click(await screen.findByRole("button", { name: "Edit" }));
    expect(screen.queryByText("Saving redeploys it")).toBeNull();
    await user.click(screen.getByText("In a sidecar"));
    expect(screen.getByRole("note")).toHaveTextContent(/redeploys the running server now: its pod restarts/);
    expect(screen.getByRole("note")).toHaveTextContent(/cache starts empty/);
    await user.click(screen.getByText("In vLLM's container"));
    expect(screen.queryByText("Saving redeploys it")).toBeNull(); // back where it runs: nothing moves
    await user.click(screen.getByText("In a sidecar"));
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    await waitFor(() => expect(saved?.spec.kv_offload).toMatchObject({ placement: "sidecar" }));
    expect(await screen.findByRole("alert", { name: /Saved, with a warning/ })).toHaveTextContent(warning);
  });

  it("shows the server starting after a save that moves LMCache, not the old pod's Ready", async () => {
    const user = userEvent.setup();
    let target = withOffload({ placement: "container" }, running);
    let readiness = { state: "ready", reason: "vLLM answers" };
    serveDefaults({});
    serveTarget(target);
    server.use(
      http.get(ROUTE, () => HttpResponse.json(target)),
      http.get(`${ROUTE}/readiness`, () => HttpResponse.json(readiness)),
      http.put(ROUTE, () => {
        target = withOffload({ placement: "sidecar" }, { ...running, deployed_at: "2026-11-24T10:00:00Z" });
        readiness = { state: "pending", reason: "vLLM is starting" };
        return HttpResponse.json(target);
      }),
    );
    renderApp(PAGE);
    expect(await screen.findByRole("link", { name: "Benchmark" })).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Details" }));
    await user.click(await screen.findByRole("button", { name: "Edit" }));
    await user.click(screen.getByText("In a sidecar"));
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    expect(await screen.findByText("vLLM is starting")).toBeInTheDocument();
    expect(screen.queryByText("Ready", { exact: true })).toBeNull();
    expect(screen.getByRole("button", { name: "Benchmark" })).toBeDisabled();
  });

  it("never warns of a redeploy for a server that is not running", async () => {
    const user = userEvent.setup();
    serveDefaults({});
    serveTarget(withOffload({ placement: "container" }));
    renderApp(PAGE);
    await user.click(await screen.findByRole("button", { name: "Details" }));
    await user.click(await screen.findByRole("button", { name: "Edit" }));
    await user.click(screen.getByText("In a sidecar"));
    expect(screen.queryByText("Saving redeploys it")).toBeNull();
  });
});

describe("LMCache in a sidecar, on the server's page", () => {
  it("says where LMCache runs, with a sidecar's device class and image, defaults named", async () => {
    const user = userEvent.setup();
    serveDefaults({});
    serveTarget(withOffload({ placement: "sidecar", sidecar_image: "lmcache/standalone:v0.5.9" }));
    renderApp(PAGE);
    await user.click(await screen.findByRole("button", { name: "Details" }));
    expect(await screen.findByRole("row", { name: "LMCache placement In a sidecar" })).toBeInTheDocument();
    expect(await screen.findByRole("row", { name: "Sidecar GPU device class gpu.nvidia.com (default)" })).toBeVisible();
    expect(screen.getByRole("row", { name: "Sidecar image lmcache/standalone:v0.5.9" })).toBeInTheDocument();
  });

  it("says LMCache runs in vLLM's container, with no sidecar settings", async () => {
    const user = userEvent.setup();
    serveDefaults({});
    serveTarget(withOffload({}));
    renderApp(PAGE);
    await user.click(await screen.findByRole("button", { name: "Details" }));
    expect(await screen.findByRole("row", { name: "LMCache placement In vLLM's container" })).toBeInTheDocument();
    expect(screen.queryByRole("row", { name: /Sidecar image/ })).toBeNull();
  });

  it("reads the LMCache sidecar's log on request", async () => {
    const user = userEvent.setup();
    serveDefaults({});
    const containers = serveTarget(withOffload({ placement: "sidecar" }, running));
    renderApp(PAGE);
    expect(await screen.findByLabelText("vLLM log")).toHaveTextContent("INFO vLLM loading");
    await user.click(screen.getByText("LMCache sidecar"));
    expect(await screen.findByLabelText("LMCache log")).toHaveTextContent("LMCache server listening");
    expect(containers).toContain("lmcache");
  });

  it("offers no container choice without a sidecar", async () => {
    serveDefaults({});
    const containers = serveTarget(withOffload({}, running));
    renderApp(PAGE);
    expect(await screen.findByLabelText("vLLM log")).toHaveTextContent("INFO vLLM loading");
    expect(screen.queryByText("LMCache sidecar")).toBeNull();
    expect(containers.every((container) => container === null)).toBe(true);
  });
});
