import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { describe, expect, it } from "vitest";
import type { ManagedTargetCreate, TuningSessionCreate } from "../../api/types";
import { searchSpaces } from "../../test/bundles";
import { managedTarget } from "../../test/fixtures";
import { renderApp } from "../../test/render";
import { server, TEST_API_BASE_URL } from "../../test/server";

const API = TEST_API_BASE_URL;
const SESSION_ID = "01JSESSION0000000000000000B";

/** Records what the page sends, in order. */
function recordRequests({ refuseSession = false } = {}) {
  const sent: { path: string; body: unknown }[] = [];
  server.use(
    http.post(`${API}/managed-targets`, async ({ request }) => {
      const body = (await request.json()) as ManagedTargetCreate;
      sent.push({ path: "managed-targets", body });
      return HttpResponse.json({ ...managedTarget, name: body.name }, { status: 201 });
    }),
    http.put(`${API}/managed-targets/:id/credentials/:slot`, async ({ request, params }) => {
      sent.push({ path: `credentials/${String(params.slot)}`, body: await request.json() });
      return new HttpResponse(null, { status: 204 });
    }),
    http.post(`${API}/tuning-sessions`, async ({ request }) => {
      sent.push({ path: "tuning-sessions", body: await request.json() });
      return refuseSession
        ? HttpResponse.json({ detail: "another tuning session is active: one at a time" }, { status: 409 })
        : HttpResponse.json({ id: SESSION_ID }, { status: 201 });
    }),
    http.get(`${API}/tuning-sessions/:id`, () => HttpResponse.json({ detail: "not in this test" }, { status: 404 })),
  );
  return sent;
}

describe("Tune a model", () => {
  it("adds the server, then starts a session on it with the defaults", async () => {
    const user = userEvent.setup();
    const sent = recordRequests();
    const { router } = renderApp("/tune");
    await user.type(await screen.findByRole("textbox", { name: /^Model/ }), "Qwen/Qwen3-8B");
    // The preset's SLOs are filled in.
    expect(screen.getByRole("textbox", { name: "TTFT p95" })).toHaveValue("500ms");
    await user.click(screen.getByRole("button", { name: "What servtuner will do" }));
    expect(await screen.findByText("One GPU")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Start" }));
    await waitFor(() => expect(router.state.location.pathname).toBe(`/tuning/${SESSION_ID}`));
    expect(sent.map((request) => request.path)).toEqual(["managed-targets", "tuning-sessions"]);
    const added = sent[0]!.body as ManagedTargetCreate;
    expect(added.spec).toMatchObject({ model: "Qwen/Qwen3-8B", gpus: 1 });
    const session = sent[1]!.body as TuningSessionCreate;
    expect(session).toMatchObject({
      managed_target_id: managedTarget.id,
      preset: "chat-short@1",
      slos: { ttft_p95: "500ms", itl_p95: "50ms" },
      budget: { max_runs: 40, max_hours: 8 },
      mode: "auto",
    });
    expect(session.space).toHaveProperty("knobs");
  });

  it("sends nothing while the model is missing", async () => {
    const user = userEvent.setup();
    const sent = recordRequests();
    renderApp("/tune");
    await user.click(await screen.findByRole("button", { name: "Start" }));
    expect(await screen.findByText("Model is required")).toBeInTheDocument();
    expect(sent).toEqual([]);
  });

  it("keeps the added server when the session is refused, and retries on it", async () => {
    const user = userEvent.setup();
    const sent = recordRequests({ refuseSession: true });
    renderApp("/tune");
    await user.type(await screen.findByRole("textbox", { name: /^Model/ }), "Qwen/Qwen3-8B");
    await user.click(screen.getByRole("button", { name: "Start" }));
    expect(await screen.findByText("The session did not start")).toBeInTheDocument();
    expect(screen.getByText(/Another tuning session is active/)).toBeInTheDocument();
    const added = (sent[0]!.body as ManagedTargetCreate).name;
    expect(screen.getByRole("link", { name: added })).toHaveAttribute("href", `/managed-targets/${managedTarget.id}`);
    await user.click(screen.getByRole("button", { name: "Start the session" }));
    await waitFor(() => expect(sent.filter((request) => request.path === "tuning-sessions")).toHaveLength(2));
    expect(sent.filter((request) => request.path === "managed-targets")).toHaveLength(1);
  });

  it("adds a host server with its token, sent write-only", async () => {
    const user = userEvent.setup();
    const sent = recordRequests();
    renderApp("/tune");
    await user.type(await screen.findByRole("textbox", { name: /^Model/ }), "Qwen/Qwen2.5-0.5B-Instruct");
    await user.click(screen.getByRole("radio", { name: "A host" }));
    await user.type(screen.getByRole("textbox", { name: /^Launcher URL/ }), "http://gpu-box.example:9123");
    expect(screen.getByText("The server will answer at http://gpu-box.example:8000/v1")).toBeInTheDocument();
    await user.type(screen.getByLabelText("Launcher token"), "secret-token");
    await user.click(screen.getByRole("button", { name: "Start" }));
    await waitFor(() => expect(sent.map((request) => request.path)).toContain("tuning-sessions"));
    expect(sent.map((request) => request.path)).toEqual([
      "managed-targets",
      "credentials/launcher_token",
      "tuning-sessions",
    ]);
    expect(JSON.stringify(sent[0]!.body)).not.toContain("secret-token");
  });

  it("does not start with the GPUs empty, which would mean a server without one", async () => {
    const user = userEvent.setup();
    renderApp("/tune");
    const gpus = await screen.findByRole("textbox", { name: "GPUs" });
    await user.clear(gpus);
    expect(gpus).toHaveValue("");
    expect(screen.getByText("Set the number of GPUs")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Start" })).toBeDisabled();
  });

  it("starts SGLang on a host from an SGLang space, and says it is only the closest", async () => {
    const user = userEvent.setup();
    const sent = recordRequests();
    const space = { knobs: [{ name: "sglang.max_running_requests", tier: "scheduler", min: 16, max: 512 }] };
    const sglangSpace = {
      ...searchSpaces[0]!,
      name: "sglang-single-gpu",
      title: "SGLang on one GPU",
      fits: { placements: ["kubernetes"], min_gpus: 1, max_gpus: 1, servers: ["sglang"] },
      space,
    };
    server.use(http.get(`${API}/search-spaces`, () => HttpResponse.json([...searchSpaces, sglangSpace])));
    renderApp("/tune");
    await user.type(await screen.findByRole("textbox", { name: /^Model/ }), "Qwen/Qwen2.5-0.5B-Instruct");
    await user.click(screen.getByRole("radio", { name: "A host" }));
    await user.click(screen.getByRole("radio", { name: "SGLang" }));
    await user.type(screen.getByRole("textbox", { name: /^Launcher URL/ }), "http://gpu-box.example:9123");
    await user.click(screen.getByRole("button", { name: "What servtuner will do" }));
    expect(await screen.findByText(/SGLang on one GPU/)).toBeInTheDocument();
    expect(screen.getByText(/No starting space is made for this server's setup/)).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Start" }));
    await waitFor(() => expect(sent.map((request) => request.path)).toContain("tuning-sessions"));
    expect((sent.at(-1)!.body as TuningSessionCreate).space).toEqual(space);
  });

  it("tries a failed token again on the server it added, then starts the session", async () => {
    const user = userEvent.setup();
    const sent = recordRequests();
    server.use(
      http.put(
        `${API}/managed-targets/:id/credentials/:slot`,
        () => HttpResponse.json({ detail: "no secret store is configured" }, { status: 503 }),
        { once: true },
      ),
      http.put(`${API}/managed-targets/:id`, async ({ request }) => {
        sent.push({ path: "edit", body: await request.json() });
        return HttpResponse.json(managedTarget);
      }),
    );
    renderApp("/tune");
    await user.type(await screen.findByRole("textbox", { name: /^Model/ }), "Qwen/Qwen2.5-0.5B-Instruct");
    await user.click(screen.getByRole("radio", { name: "A host" }));
    await user.type(screen.getByRole("textbox", { name: /^Launcher URL/ }), "http://gpu-box.example:9123");
    await user.type(screen.getByLabelText("Launcher token"), "secret-token");
    await user.click(screen.getByRole("button", { name: "Start" }));
    expect(await screen.findByText("The server was saved, but not its credentials")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Start" }));
    await waitFor(() => expect(sent.map((request) => request.path)).toContain("tuning-sessions"));
    expect(sent.map((request) => request.path)).toEqual([
      "managed-targets",
      "edit",
      "credentials/launcher_token",
      "tuning-sessions",
    ]);
  });

  it("says why when the install can't deploy", async () => {
    const reason = "no deployer: the api needs the kubernetes runner";
    server.use(
      http.get(`${API}/run-defaults`, () =>
        HttpResponse.json({ capabilities: { deploy_kubernetes: reason, deploy_hosts: reason } }),
      ),
    );
    renderApp("/tune");
    expect(await screen.findByText("This install can't deploy servers yet")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Start" })).toBeNull();
  });

  it("is where the overview and Tuning send a new user", async () => {
    server.use(
      http.get(`${API}/tuning-sessions`, () => HttpResponse.json([])),
      http.get(`${API}/managed-targets`, () => HttpResponse.json([])),
    );
    renderApp("/tuning");
    expect(await screen.findByRole("link", { name: "Tune a model" })).toHaveAttribute("href", "/tune");
  });
});
