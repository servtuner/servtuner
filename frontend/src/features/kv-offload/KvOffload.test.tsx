import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { describe, expect, it } from "vitest";
import type {
  CredentialInput,
  ManagedTarget,
  ManagedTargetReadiness,
  SavedTarget,
  TargetCheckView,
  TargetCreate,
} from "../../api/types";
import { managedTarget } from "../../test/fixtures";
import { renderApp } from "../../test/render";
import { server, TEST_API_BASE_URL } from "../../test/server";

const API = TEST_API_BASE_URL;
const ID = "01JTARGET00000000000000000K";

const lmcacheServer = {
  version: "0.5.8-g651617ef",
  transfer_mode: "lmcache_driven",
  chunk_size_tokens: 256,
  eviction_policy: "LRU",
  memory_tier: {
    backend: "dram",
    capacity_bytes: 40 * 2 ** 30,
    used_bytes: 4.8 * 2 ** 30 /* LMCache GB: 2^30 bytes */,
  },
  storage_tiers: ["local_disk"],
  engines: [{ model: "tiny", kv_bytes_per_token: 36864, world_size: 2, gpu_blocks: 1200, tokens_per_block: 16 }],
};

const target = {
  type: "vllm",
  endpoint: "http://vllm.example:8080/v1",
  model: "tiny",
  tls: { enabled: false },
  kv_offload: {
    type: "lmcache",
    endpoint: "https://vllm.example:8090",
    tls: {
      enabled: true,
      clientCert: { secretRef: { name: "lmcache-client" } },
      caSecretRef: { name: "lmcache-ca" },
    },
    // As apply_credentials stores it: the form must never send it back.
    auth: { secretRef: { name: "servtuner-target-k-lmcache", key: "key" } },
  },
} as SavedTarget["target"];

const saved: SavedTarget = {
  id: ID,
  name: "vllm-lmcache",
  type: "vllm",
  target,
  run_target: target,
  slots: ["api_key", "lmcache_api_key"],
  credentials: { api_key: { is_set: false }, lmcache_api_key: { is_set: true, source: "managed", preview: "lm**" } },
  created_at: "2026-12-05T20:00:00Z",
  updated_at: "2026-12-05T20:00:00Z",
};

const checkView = (kvOffload: typeof lmcacheServer | undefined, message: string): TargetCheckView => ({
  result: {
    status: kvOffload ? "ok" : "warning",
    checked_at: "2026-12-05T21:00:00Z",
    target_type: "vllm",
    endpoint: "http://vllm.example:8080/v1",
    checks: [{ name: "kv_offload", status: kvOffload ? "ok" : "warning", message, duration_seconds: 0.01 }],
    ...(kvOffload ? { kv_offload: kvOffload } : {}),
  },
  checked_from: "the api pod servtuner-api-0",
});

function serveSaved(current: SavedTarget, updates: TargetCreate[] = []) {
  server.use(
    http.get(`${API}/targets/${ID}`, () => HttpResponse.json(current)),
    http.put(`${API}/targets/${ID}`, async ({ request }) => {
      updates.push((await request.json()) as TargetCreate);
      return HttpResponse.json(current);
    }),
  );
  return updates;
}

describe("KV offload on a saved target", () => {
  it("creates a vLLM target with LMCache and its own TLS choice", async () => {
    let created: TargetCreate | undefined;
    server.use(
      http.get(`${API}/targets`, () => HttpResponse.json([])),
      http.post(`${API}/targets`, async ({ request }) => {
        created = (await request.json()) as TargetCreate;
        return HttpResponse.json(saved, { status: 201 });
      }),
      http.get(`${API}/targets/${ID}`, () => HttpResponse.json(saved)),
    );
    // Pasted, not typed: typing every field is slow enough to time out under a full run.
    const user = userEvent.setup();
    renderApp("/targets?new");
    await user.click(await screen.findByLabelText(/^Name/));
    await user.paste("vllm-lmcache");
    await user.click(screen.getByLabelText(/^Endpoint/));
    await user.paste("http://vllm.example:8080/v1");
    await user.click(screen.getByLabelText(/^Model/));
    await user.paste("tiny");
    await user.click(screen.getByRole("switch", { name: /^LMCache beside this vLLM/ }));
    await user.click(screen.getByLabelText(/^LMCache frontend URL/));
    await user.paste("https://vllm.example:8090");
    // The frontend's TLS is its own: on, with a CA, while the target stays plain.
    const switches = screen.getAllByRole("switch", { name: /^TLS/ });
    expect(switches).toHaveLength(2);
    await user.click(switches[1]!);
    await user.click(screen.getByLabelText(/^CA Secret/));
    await user.paste("lmcache-ca");
    await user.click(screen.getByRole("button", { name: "Save target" }));
    await screen.findByRole("heading", { name: "vllm-lmcache" });
    expect(created?.target).toMatchObject({
      tls: { enabled: false },
      kv_offload: {
        type: "lmcache",
        endpoint: "https://vllm.example:8090",
        tls: { enabled: true, caSecretRef: { name: "lmcache-ca" } },
      },
    });
  });

  it("offers no KV offload for a type other than vLLM", async () => {
    const litellm = {
      type: "litellm",
      endpoint: "http://litellm.example:4000/v1",
      model: "tiny",
    } as SavedTarget["target"];
    serveSaved({ ...saved, type: "litellm", target: litellm, run_target: litellm, slots: ["api_key"] });
    const user = userEvent.setup();
    renderApp(`/targets/${ID}`);
    await user.click(await screen.findByRole("button", { name: "Edit" }));
    expect(screen.getByRole("switch", { name: /^TLS/ })).toBeInTheDocument();
    expect(screen.queryByRole("switch", { name: /^LMCache beside this vLLM/ })).toBeNull();
    expect(screen.queryByRole("heading", { name: "KV offload" })).toBeNull();
  });

  it("edits a target whose LMCache key is set without sending the key back, and switching off drops the block", async () => {
    const updates = serveSaved(saved);
    const user = userEvent.setup();
    renderApp(`/targets/${ID}`);
    await user.click(await screen.findByRole("button", { name: "Edit" }));
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    await screen.findByRole("button", { name: "Edit" });
    expect(updates[0]?.target.kv_offload).toEqual({
      type: "lmcache",
      endpoint: "https://vllm.example:8090",
      tls: {
        enabled: true,
        clientCert: { secretRef: { name: "lmcache-client" } },
        caSecretRef: { name: "lmcache-ca" },
      },
    });

    await user.click(screen.getByRole("button", { name: "Edit" }));
    await user.click(screen.getByRole("switch", { name: /^LMCache beside this vLLM/ }));
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    await screen.findByRole("button", { name: "Edit" });
    expect(updates[1]?.target).not.toHaveProperty("kv_offload");
  });

  it("keeps where LMCache runs when the target is edited, though the form does not show it", async () => {
    const offload = { ...saved.target.kv_offload!, placement: "sidecar" as const };
    const updates = serveSaved({ ...saved, target: { ...saved.target, kv_offload: offload } });
    const user = userEvent.setup();
    renderApp(`/targets/${ID}`);
    await user.click(await screen.findByRole("button", { name: "Edit" }));
    await user.type(screen.getByRole("textbox", { name: "Description" }), "in the lab");
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    await waitFor(() => expect(updates).toHaveLength(1));
    expect(updates[0]?.target.kv_offload).toMatchObject({ type: "lmcache", placement: "sidecar" });
  });

  it("sets the LMCache key from a Secret I manage, key only", async () => {
    const puts: CredentialInput[] = [];
    serveSaved(saved);
    server.use(
      http.put(`${API}/targets/${ID}/credentials/lmcache_api_key`, async ({ request }) => {
        puts.push((await request.json()) as CredentialInput);
        return new HttpResponse(null, { status: 204 });
      }),
    );
    const user = userEvent.setup();
    renderApp(`/targets/${ID}`);
    const card = (await screen.findByText("LMCache frontend key")).closest(".mantine-Paper-root") as HTMLElement;
    expect(within(card).queryByText("Test key")).toBeNull(); // Check connection tests it
    await user.click(within(card).getByText("A Secret I manage"));
    expect(within(card).queryByLabelText(/^Username key/)).toBeNull();
    await user.type(within(card).getByLabelText(/^Secret name/), "lmcache-key");
    await user.click(within(card).getByRole("button", { name: "Replace Secret" }));
    await expect.poll(() => puts).toEqual([{ external: { name: "lmcache-key", key: "token" } }]);
  });

  it("shows LMCache's settings from the last check, or the step's message when it was not read", async () => {
    serveSaved({ ...saved, last_check: checkView(lmcacheServer, "LMCache 0.5.8 answered") });
    const { unmount } = renderApp(`/targets/${ID}`);
    const card = await screen.findByLabelText("KV offload");
    expect(within(card).getByText("0.5.8-g651617ef")).toBeInTheDocument();
    expect(within(card).getByText("dram, 40 GB, 12% used")).toBeInTheDocument();
    expect(within(card).getByText("256 tokens")).toBeInTheDocument();
    expect(
      within(card).getByText(/tiny, 36864 KV bytes per token, world size 2, 1200 GPU blocks × 16 tokens/),
    ).toBeInTheDocument();
    unmount();

    serveSaved({ ...saved, last_check: checkView(undefined, "The LMCache frontend refused the key.") });
    renderApp(`/targets/${ID}`);
    expect(await screen.findAllByText("The LMCache frontend refused the key.")).not.toHaveLength(0);
    expect(screen.queryByLabelText("KV offload")).toBeNull();
  });

  it("asks for a check before there is one", async () => {
    serveSaved(saved);
    renderApp(`/targets/${ID}`);
    expect(await screen.findByText("Check the connection to read LMCache's settings.")).toBeInTheDocument();
  });
});

describe("KV offload on a managed server", () => {
  const withOffload: ManagedTarget = {
    ...managedTarget,
    spec: {
      ...managedTarget.spec,
      kv_offload: {
        kind: "lmcache",
        placement: "container",
        memory_tier_gb: 40,
        api_key: { name: "lmcache-key", key: "token" },
      },
    },
    deployment: { knobs: {}, args: [], deployed_at: "2026-12-05T09:00:00Z" },
  } as ManagedTarget;
  const route = `${API}/managed-targets/${managedTarget.id}`;

  function serve(target: ManagedTarget, readiness: ManagedTargetReadiness) {
    server.use(
      http.get(route, () => HttpResponse.json(target)),
      http.get(`${route}/readiness`, () => HttpResponse.json(readiness)),
      http.get(`${route}/logs`, () => HttpResponse.json({ source: "pod", lines: [] })),
    );
  }

  it("shows the live card from readiness once the server is ready", async () => {
    serve(withOffload, { state: "ready", reason: "ready", check: checkView(lmcacheServer, "LMCache answered") });
    renderApp(`/managed-targets/${managedTarget.id}`);
    expect(await within(await screen.findByLabelText("KV offload")).findByText("0.5.8-g651617ef")).toBeInTheDocument();
  });

  it("waits for a ready server, and gives the step's message when ready but not read", async () => {
    serve(withOffload, { state: "pending", reason: "booting" });
    const { unmount } = renderApp(`/managed-targets/${managedTarget.id}`);
    expect(await screen.findByText("LMCache's settings appear once the server is ready.")).toBeInTheDocument();
    unmount();

    serve(withOffload, { state: "ready", reason: "ready", check: checkView(undefined, "LMCache did not answer.") });
    renderApp(`/managed-targets/${managedTarget.id}`);
    expect(await screen.findAllByText("LMCache did not answer.")).not.toHaveLength(0);
  });

  it("shows no card from a ready readiness once the server is stopped", async () => {
    const stopped = {
      ...withOffload,
      deployment: { ...withOffload.deployment!, scaled_down_at: "2026-12-05T10:00:00Z" },
    } as ManagedTarget;
    serve(stopped, { state: "ready", reason: "ready", check: checkView(lmcacheServer, "LMCache answered") });
    renderApp(`/managed-targets/${managedTarget.id}`);
    expect(await screen.findByText("LMCache's settings appear once the server is ready.")).toBeInTheDocument();
    expect(screen.queryByLabelText("KV offload")).toBeNull();
  });
});
