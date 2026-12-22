import { describe, expect, it } from "vitest";
import type { ManagedTarget } from "../../api/types";
import { managedTarget } from "../../test/fixtures";
import {
  buildBody,
  formError,
  hostNameFrom,
  initialState,
  isSuggestedEndpoint,
  memoryTierOf,
  movesRunningLMCache,
  parseKeyValues,
  withGpus,
  parseTolerations,
  pastedCredentials,
  VLLM_CPU_IMAGE,
  withKvOffload,
  withLMCachePlacement,
  withPlacement,
  withServer,
} from "./form";

const hostTarget: ManagedTarget = {
  ...managedTarget,
  name: "rtx",
  namespace: "vllm-lan",
  spec: {
    placement: "host",
    server: "vllm",
    launcher_url: "http://gpu-host.localtest.me:9123",
    launcher_token: { name: "launcher-token", key: "launcher" },
    endpoint: "http://gpu-host.localtest.me:8000/v1",
    port: 8000,
    model: "Qwen/Qwen2.5-0.5B-Instruct",
    served_model_name: "tiny",
    base_flags: ["--max-model-len=4096"],
    env: {},
    auth: { name: "vllm-key", key: "token" },
    metrics: { job: "servtuner-external", pod: "vllm-lan", node: "vllm-lan-gpu" },
  },
};

describe("managed target form body", () => {
  it("keeps a kv_offload the form does not show when a target is edited", () => {
    const offload = { kind: "lmcache" as const, memory_tier_gb: 2 };
    const withOffload: ManagedTarget = {
      ...hostTarget,
      spec: { ...hostTarget.spec, kv_offload: offload },
    } as ManagedTarget;
    const state = initialState(withOffload, "host", "");
    expect((buildBody(state, withOffload).spec as Record<string, unknown>).kv_offload).toEqual(offload);
  });

  it("adds KV offload on Kubernetes with its tier and key Secret, and checks both", () => {
    const state = initialState();
    state.fields = { ...state.fields, name: "q", model: "m", kvOffload: "lmcache", memoryTierGb: "24" };
    expect(formError(state)).toMatch(/Secret holding LMCache's key/);
    state.fields.lmcacheKeySecret = "lmcache-key";
    expect(formError(state)).toBeUndefined();
    expect(memoryTierOf(state)).toBe(24);
    expect((buildBody(state).spec as Record<string, unknown>).kv_offload).toEqual({
      kind: "lmcache",
      placement: "container",
      memory_tier_gb: 24,
      api_key: { name: "lmcache-key", key: "token" },
    });
    for (const tier of ["", "0", "-2", "lots", "5000", "1e2", "0x10"]) {
      state.fields.memoryTierGb = tier;
      expect(formError(state), tier).toMatch(/memory tier/);
      expect(memoryTierOf(state), tier).toBeNull(); // the estimate counts no tier it cannot read
    }
    // Beside SGLang there is no KV offload: nothing blocks the save, which drops the layer, and the
    // estimate counts no tier.
    state.fields.memoryTierGb = "24";
    state.server = "sglang";
    state.fields.image = "lmsysorg/sglang:v0.5.23";
    expect(formError(state)).toBeUndefined();
    expect(buildBody(state).spec).not.toHaveProperty("kv_offload");
    expect(memoryTierOf(state)).toBeNull();
  });

  it("sends a disk tier only when one is typed, and an emptied field drops a stored one", () => {
    const state = initialState(undefined, "host");
    state.fields = { ...state.fields, name: "h", model: "m", kvOffload: "lmcache", memoryTierGb: "8", diskTierGb: "x" };
    expect(formError(state)).toMatch(/disk tier is a size/);
    state.fields = { ...state.fields, diskTierGb: "40" };
    expect(formError(state)).toBeUndefined();
    expect((buildBody(state).spec as Record<string, unknown>).kv_offload).toEqual({
      kind: "lmcache",
      memory_tier_gb: 8,
      disk_tier_gb: 40,
    });
    const stored: ManagedTarget = {
      ...managedTarget,
      spec: {
        ...managedTarget.spec,
        kv_offload: {
          kind: "lmcache",
          memory_tier_gb: 8,
          disk_tier_gb: 40,
          api_key: { name: "lmcache-key", key: "token" },
        },
      } as ManagedTarget["spec"],
    };
    const edit = initialState(stored);
    expect(edit.fields.diskTierGb).toBe("40");
    edit.fields = { ...edit.fields, diskTierGb: "" };
    expect((buildBody(edit, stored).spec as Record<string, unknown>).kv_offload).not.toHaveProperty("disk_tier_gb");
  });

  it("gives a host's LMCache its ports, and checks they differ", () => {
    const state = initialState(undefined, "host");
    state.fields = { ...state.fields, name: "h", model: "m", kvOffload: "lmcache", memoryTierGb: "8" };
    expect((buildBody(state).spec as Record<string, unknown>).kv_offload).toEqual({
      kind: "lmcache",
      memory_tier_gb: 8,
    });
    state.fields = { ...state.fields, lmcachePort: "8080" };
    expect(formError(state)).toMatch(/must differ/); // 8080 is the frontend's default
    state.fields = { ...state.fields, lmcachePort: "70000" };
    expect(formError(state)).toMatch(/1 to 65535/);
    state.fields = { ...state.fields, lmcachePort: "5556", lmcacheHttpPort: "8090" };
    expect(formError(state)).toBeUndefined();
    expect((buildBody(state).spec as Record<string, unknown>).kv_offload).toEqual({
      kind: "lmcache",
      memory_tier_gb: 8,
      port: 5556,
      http_port: 8090,
    });
  });

  it("pastes a host's LMCache key only while KV offload is on beside vLLM", () => {
    const state = initialState(undefined, "host");
    state.fields = { ...state.fields, lmcacheKey: " lmcache-secret ", launcherToken: "t" };
    expect(pastedCredentials(state)).toEqual({ launcher_token: "t" }); // offload off: the api would refuse the slot
    state.fields = { ...state.fields, kvOffload: "lmcache", memoryTierGb: "8" };
    expect(pastedCredentials(state)).toEqual({ launcher_token: "t", lmcache_api_key: "lmcache-secret" });
    expect(pastedCredentials(withServer(state, "sglang", {}))).toEqual({ launcher_token: "t" });
    expect(pastedCredentials({ ...state, placement: "kubernetes" })).toEqual({}); // there it names a Secret
  });

  it("moves a default vLLM image to the LMCache image with KV offload on Kubernetes, and back", () => {
    const images = { registry: "reg:5000", lmcacheImage: "reg:5000/servtuner/servtuner-vllm-lmcache:0.4.0" };
    const state = initialState(undefined, "kubernetes", "reg:5000");
    const on = withKvOffload(state, true, images);
    expect(on.fields).toMatchObject({ kvOffload: "lmcache", image: images.lmcacheImage });
    expect(withKvOffload(on, false, images).fields).toMatchObject({
      kvOffload: "off",
      image: "reg:5000/vllm/vllm-openai:v0.34.0",
    });
    // A dev build names no image, and a host has none to change.
    expect(withKvOffload(state, true, { registry: "reg:5000" }).fields.image).toBe(state.fields.image);
    const host = initialState(undefined, "host");
    expect(withKvOffload(host, true, images).fields.image).toBe(host.fields.image);
  });

  it("moves the LMCache image to SGLang's when the server changes, as it does vLLM's", () => {
    const images = { registry: "reg:5000", lmcacheImage: "reg:5000/servtuner/servtuner-vllm-lmcache:0.4.0" };
    const on = withKvOffload(initialState(undefined, "kubernetes", "reg:5000"), true, images);
    expect(withServer(on, "sglang", images).fields.image).toBe("reg:5000/lmsysorg/sglang:v0.5.23-runtime");
  });

  it("keeps the LMCache image with KV offload through SGLang and back, and from a host to Kubernetes", () => {
    const images = { registry: "reg:5000", lmcacheImage: "reg:5000/servtuner/servtuner-vllm-lmcache:0.4.0" };
    const on = withKvOffload(initialState(undefined, "kubernetes", "reg:5000"), true, images);
    expect(withServer(withServer(on, "sglang", images), "vllm", images)).toEqual(on);
    const host = withKvOffload(initialState(undefined, "host", "reg:5000"), true, images);
    expect(withPlacement(host, "kubernetes", images).fields.image).toBe(images.lmcacheImage);
    // The CPU build suits vLLM without KV offload; an image the user typed suits whatever they say.
    const cpu = { ...host, fields: { ...host.fields, kvOffload: "off" as const, image: VLLM_CPU_IMAGE } };
    expect(withPlacement(cpu, "kubernetes", images).fields.image).toBe(VLLM_CPU_IMAGE);
    const typed = { ...host, fields: { ...host.fields, image: "my/vllm:custom" } };
    expect(withPlacement(typed, "kubernetes", images).fields.image).toBe("my/vllm:custom");
  });

  it("returns to vLLM's CPU build when KV offload is turned off on a server with no GPU", () => {
    const images = { registry: "reg:5000", lmcacheImage: "reg:5000/servtuner/servtuner-vllm-lmcache:0.4.0" };
    const state = withGpus(initialState(undefined, "kubernetes", "reg:5000"), 0);
    const cpu = { ...state, fields: { ...state.fields, image: `reg:5000/${VLLM_CPU_IMAGE}` } };
    expect(withKvOffload(withKvOffload(cpu, true, images), false, images)).toEqual(cpu);
  });

  it("names a host's LMCache key Secret in the spec, and shows only a Secret the user named on edit", () => {
    const state = initialState(undefined, "host");
    state.fields = { ...state.fields, name: "h", model: "m", kvOffload: "lmcache", memoryTierGb: "8" };
    state.fields.lmcacheHostKeySecret = "lmcache-key";
    expect((buildBody(state).spec as Record<string, unknown>).kv_offload).toEqual({
      kind: "lmcache",
      memory_tier_gb: 8,
      api_key: { name: "lmcache-key", key: "token" },
    });
    const offload = {
      kind: "lmcache" as const,
      placement: "container" as const,
      memory_tier_gb: 8,
      api_key: { name: "lmcache-key", key: "token" },
    };
    const named: ManagedTarget = {
      ...hostTarget,
      spec: { ...hostTarget.spec, kv_offload: offload },
      credentials: { lmcache_api_key: { is_set: true, source: "external", secret_name: "lmcache-key" } },
    };
    expect(initialState(named).fields.lmcacheHostKeySecret).toBe("lmcache-key");
    const pasted: ManagedTarget = {
      ...named,
      credentials: { lmcache_api_key: { is_set: true, source: "managed", secret_name: "servtuner-managed-x" } },
    };
    const edited = initialState(pasted);
    expect(edited.fields.lmcacheHostKeySecret).toBe("");
    // An edit that names no Secret keeps the stored reference, servtuner's own included.
    expect((buildBody(edited, pasted).spec as Record<string, unknown>).kv_offload).toMatchObject({
      api_key: offload.api_key,
    });
  });

  it("moves a stored KV offload between placements, dropping what the other placement refuses", () => {
    const kubernetesOffload = {
      ...managedTarget,
      spec: {
        ...managedTarget.spec,
        kv_offload: { kind: "lmcache", memory_tier_gb: 16, api_key: { name: "lmcache-key", key: "token" } },
      },
    } as ManagedTarget;
    const toHost = initialState(kubernetesOffload);
    toHost.placement = "host";
    expect((buildBody(toHost, kubernetesOffload).spec as Record<string, unknown>).kv_offload).toEqual({
      kind: "lmcache",
      memory_tier_gb: 16,
    });
    const hostOffload = {
      ...hostTarget,
      spec: { ...hostTarget.spec, kv_offload: { kind: "lmcache", memory_tier_gb: 8, port: 5556, http_port: 8090 } },
    } as ManagedTarget;
    const toKubernetes = initialState(hostOffload, "host", "");
    toKubernetes.placement = "kubernetes";
    expect(formError(toKubernetes)).toMatch(/Secret holding LMCache's key/);
    toKubernetes.fields.lmcacheKeySecret = "lmcache-key";
    expect((buildBody(toKubernetes, hostOffload).spec as Record<string, unknown>).kv_offload).toEqual({
      kind: "lmcache",
      placement: "container",
      memory_tier_gb: 8,
      api_key: { name: "lmcache-key", key: "token" },
    });
    // A host edit that clears a port drops the stored one, back to LMCache's default.
    const cleared = initialState(hostOffload, "host", "");
    cleared.fields.lmcachePort = "";
    expect((buildBody(cleared, hostOffload).spec as Record<string, unknown>).kv_offload).toEqual({
      kind: "lmcache",
      memory_tier_gb: 8,
      http_port: 8090,
    });
  });

  it("moves LMCache into a sidecar with its own settings, and back without them", () => {
    const sidecar = {
      ...managedTarget,
      spec: {
        ...managedTarget.spec,
        kv_offload: {
          kind: "lmcache",
          placement: "sidecar",
          device_class: "gpu.example.com",
          sidecar_image: "lmcache/standalone:v0.5.9",
          memory_tier_gb: 16,
          api_key: { name: "lmcache-key", key: "token" },
        },
      },
    } as ManagedTarget;
    const state = initialState(sidecar);
    expect([state.fields.lmcachePlacement, state.fields.sidecarDeviceClass, state.fields.sidecarImage]).toEqual([
      "sidecar",
      "gpu.example.com",
      "lmcache/standalone:v0.5.9",
    ]);
    expect((buildBody(state, sidecar).spec as Record<string, unknown>).kv_offload).toMatchObject({
      placement: "sidecar",
      device_class: "gpu.example.com",
      sidecar_image: "lmcache/standalone:v0.5.9",
    });
    // Emptied settings leave the api's defaults.
    state.fields = { ...state.fields, sidecarDeviceClass: " ", sidecarImage: "" };
    const defaults = (buildBody(state, sidecar).spec as Record<string, unknown>).kv_offload as Record<string, unknown>;
    expect([defaults.device_class, defaults.sidecar_image]).toEqual([undefined, undefined]);
    // Back in vLLM's container, the stored settings go: the api refuses them there.
    const container = withLMCachePlacement(initialState(sidecar), "container");
    expect((buildBody(container, sidecar).spec as Record<string, unknown>).kv_offload).toEqual({
      kind: "lmcache",
      placement: "container",
      memory_tier_gb: 16,
      api_key: { name: "lmcache-key", key: "token" },
    });
  });

  it("knows when saving moves a running server's LMCache, which redeploys it", () => {
    const running = {
      ...managedTarget,
      spec: {
        ...managedTarget.spec,
        kv_offload: { kind: "lmcache", memory_tier_gb: 16, api_key: { name: "k", key: "token" } },
      },
      deployment: { knobs: {}, args: [], deployed_at: "2026-11-24T09:00:00Z" },
    } as unknown as ManagedTarget;
    const state = initialState(running);
    expect(movesRunningLMCache(state, running)).toBe(false);
    const moved = withLMCachePlacement(state, "sidecar");
    expect(movesRunningLMCache(moved, running)).toBe(true);
    // Stopped, never deployed, or turning KV offload on or off: nothing restarts on save.
    const stopped = { ...running, deployment: { ...running.deployment!, scaled_down_at: "2026-11-24T10:00:00Z" } };
    expect(movesRunningLMCache(moved, stopped)).toBe(false);
    expect(movesRunningLMCache(moved, { ...running, deployment: null } as unknown as ManagedTarget)).toBe(false);
    expect(movesRunningLMCache(withKvOffload(moved, false, {}), running)).toBe(false);
  });

  it("round-trips a stored KV offload, and clears it when turned off", () => {
    const offload = { kind: "lmcache" as const, memory_tier_gb: 2, http_port: 8090 };
    const withOffload = { ...hostTarget, spec: { ...hostTarget.spec, kv_offload: offload } } as ManagedTarget;
    const state = initialState(withOffload, "host", "");
    expect([state.fields.kvOffload, state.fields.memoryTierGb, state.fields.lmcacheHttpPort]).toEqual([
      "lmcache",
      "2",
      "8090",
    ]);
    state.fields = { ...state.fields, kvOffload: "off" };
    // null, not absent: an absent field would keep the stored layer.
    expect((buildBody(state, withOffload).spec as Record<string, unknown>).kv_offload).toBeNull();
    // A target that never had one sends nothing.
    expect(buildBody(initialState(hostTarget, "host", ""), hostTarget).spec).not.toHaveProperty("kv_offload");
  });

  it("reads the weights from a mirror or a seeded claim", () => {
    const state = initialState(undefined, "kubernetes", "registry.example.internal:5000");
    expect(state.fields.image).toBe("registry.example.internal:5000/vllm/vllm-openai:v0.34.0");
    state.fields = { ...state.fields, name: "q", namespace: "n", model: "m", modelSource: "pvc" };
    expect(formError(state)).toMatch(/claim/);
    state.fields.modelClaim = "weights";
    const seeded = buildBody(state).spec as Record<string, unknown>;
    expect([seeded.model_cache, seeded.model_source]).toEqual([null, { kind: "pvc", claim: "weights" }]);
    state.fields = { ...state.fields, modelSource: "mirror", mirrorEndpoint: "hf.example" };
    expect(formError(state)).toMatch(/http/);
    state.fields.mirrorEndpoint = "https://hf.example.internal";
    const mirrored = buildBody(state).spec as Record<string, unknown>;
    expect(mirrored.model_source).toEqual({ kind: "mirror", endpoint: "https://hf.example.internal" });
    expect(mirrored.model_cache).toEqual({ size: "200Gi" });
    state.fields = { ...state.fields, modelSource: "object_store", objectUri: "models/q" };
    expect(formError(state)).toMatch(/s3:\/\//);
    state.fields = { ...state.fields, objectUri: "s3://models/q", objectSecret: "model-store" };
    const streamed = buildBody(state).spec as Record<string, unknown>;
    expect([streamed.model_cache, streamed.model_source]).toEqual([
      null,
      { kind: "object_store", uri: "s3://models/q", credentials: { name: "model-store" } },
    ]);
  });

  it("runs SGLang when chosen, round-trips it on edit, and refuses SGLang streaming from a store", () => {
    const state = initialState();
    expect(state.server).toBe("vllm");
    state.fields = { ...state.fields, name: "s", namespace: "n", model: "m", image: "lmsysorg/sglang:v0.5.23" };
    state.server = "sglang";
    const spec = buildBody(state).spec as Record<string, unknown>;
    expect(spec.server).toBe("sglang");
    const stored = { ...managedTarget, spec: { ...managedTarget.spec, server: "sglang" } } as ManagedTarget;
    expect(initialState(stored).server).toBe("sglang");
    expect(initialState(hostTarget).server).toBe("vllm");
    state.fields = { ...state.fields, modelSource: "object_store", objectUri: "s3://models/q" };
    expect(formError(state)).toMatch(/SGLang cannot stream/);
  });

  it("moves a default image to the chosen server's, and keeps one the user typed", () => {
    const state = initialState(undefined, "kubernetes", "registry.example.internal:5000");
    const sglang = withServer(state, "sglang", { registry: "registry.example.internal:5000" });
    expect(sglang.fields.image).toBe("registry.example.internal:5000/lmsysorg/sglang:v0.5.23-runtime");
    expect(withServer(sglang, "vllm", { registry: "registry.example.internal:5000" }).fields.image).toBe(
      state.fields.image,
    );
    const typed = { ...state, fields: { ...state.fields, image: "my/vllm:custom" } };
    expect(withServer(typed, "sglang", {}).fields.image).toBe("my/vllm:custom");
  });

  it("builds a new Kubernetes target, leaving cleared optional fields out", () => {
    const state = initialState();
    state.fields = {
      ...state.fields,
      name: " qwen ",
      image: "vllm/vllm-openai:v0.34.0",
    };
    state.fields.model = "Qwen/Qwen3-32B";
    state.fields.baseFlags = "--max-model-len=32768\n\n";
    // No namespace: the api puts every Kubernetes server in its managed namespace.
    expect(buildBody(state)).toEqual({
      name: "qwen",
      spec: {
        placement: "kubernetes",
        server: "vllm",
        image: "vllm/vllm-openai:v0.34.0",
        model: "Qwen/Qwen3-32B",
        gpus: 1,
        cpu: "8",
        memory: "64Gi",
        model_cache: { size: "200Gi" },
        transport: { enabled: false },
        base_flags: ["--max-model-len=32768"],
      },
    });
  });

  it("round-trips a host target, keeping its Secret references (pasted keys go elsewhere)", () => {
    const body = buildBody(initialState(hostTarget), hostTarget);
    expect(body).toEqual({
      name: "rtx",
      description: undefined,
      namespace: "vllm-lan",
      spec: hostTarget.spec,
    });
  });

  it("saves a host target's server, so the launcher can start SGLang", () => {
    const sglang = { ...initialState(hostTarget), server: "sglang" as const };
    expect(buildBody(sglang, hostTarget).spec).toMatchObject({ placement: "host", server: "sglang" });
    const stored = { ...hostTarget, spec: { ...hostTarget.spec, server: "sglang" as const } };
    expect(initialState(stored).server).toBe("sglang");
  });

  it("keeps a stored Secret key, issuer kind and storage class on edit", () => {
    const tls: ManagedTarget = {
      ...managedTarget,
      spec: {
        ...managedTarget.spec,
        placement: "kubernetes",
        hf_token: { name: "hf", key: "hf_token" },
        model_cache: { size: "200Gi", storage_class: "fast" },
        node_selector: { "nvidia.com/gpu.product": "NVIDIA-H200" },
        transport: {
          enabled: true,
          client_auth: "none",
          issuer: { kind: "Issuer", name: "local-ca", group: "cert-manager.io" },
        },
      } as ManagedTarget["spec"],
    };
    const state = initialState(tls);
    expect(state.transport).toBe("issuer");
    state.fields.cache = "300Gi";
    const spec = buildBody(state, tls).spec;
    expect(spec.hf_token).toEqual({ name: "hf", key: "hf_token" });
    expect(spec.model_cache).toEqual({ size: "300Gi", storage_class: "fast" });
    expect(spec.node_selector).toEqual({ "nvidia.com/gpu.product": "NVIDIA-H200" });
    expect(spec.transport).toEqual({
      enabled: true,
      issuer: { kind: "Issuer", name: "local-ca", group: "cert-manager.io" },
    });
  });

  it("starts a fresh spec when an edit changes the placement", () => {
    const state = { ...initialState(hostTarget), placement: "kubernetes" as const };
    state.fields = { ...state.fields, image: "vllm/vllm-openai:v0.34.0" };
    const spec = buildBody(state, hostTarget).spec;
    expect(spec.placement).toBe("kubernetes");
    expect(spec).not.toHaveProperty("launcher_url");
    expect(spec.served_model_name).toBe("tiny"); // a shown field carries over
  });

  it("reads env as NAME=value lines, and clears it on edit", () => {
    expect(parseKeyValues("VLLM_USE_V1=1\n\nA=b=c")).toEqual({ pairs: { VLLM_USE_V1: "1", A: "b=c" } });
    expect(parseKeyValues("NOPE")).toEqual({ error: "Write NAME=value: NOPE" });
    const withEnv: ManagedTarget = {
      ...managedTarget,
      spec: { ...managedTarget.spec, env: { VLLM_USE_V1: "1" } } as ManagedTarget["spec"],
    };
    const state = initialState(withEnv);
    expect(state.fields.env).toBe("VLLM_USE_V1=1");
    state.fields.env = "";
    expect(buildBody(state, withEnv).spec.env).toEqual({});
  });

  it("places a Kubernetes target with a node selector and tolerations, round-tripped on edit", () => {
    const gpuNode: ManagedTarget = {
      ...managedTarget,
      spec: {
        ...managedTarget.spec,
        node_selector: { "nvidia.com/gpu.product": "NVIDIA-H200" },
        tolerations: [{ key: "nvidia.com/gpu", operator: "Exists", effect: "NoSchedule" }],
      } as ManagedTarget["spec"],
    };
    const state = initialState(gpuNode);
    expect(state.fields.nodeSelector).toBe("nvidia.com/gpu.product=NVIDIA-H200");
    const spec = buildBody(state, gpuNode).spec;
    expect(spec.node_selector).toEqual({ "nvidia.com/gpu.product": "NVIDIA-H200" });
    expect(spec.tolerations).toEqual([{ key: "nvidia.com/gpu", operator: "Exists", effect: "NoSchedule" }]);
    state.fields.nodeSelector = "";
    state.fields.tolerations = "";
    expect(buildBody(state, gpuNode).spec).toMatchObject({ node_selector: {}, tolerations: [] });
  });

  it("keeps Save off while a free-text field does not parse", () => {
    const state = initialState();
    expect(formError(state)).toBeUndefined();
    expect(parseTolerations("key: x")).toHaveProperty("error");
    expect(formError({ ...state, fields: { ...state.fields, tolerations: "key: x" } })).toMatch(/YAML list/);
    expect(formError({ ...state, fields: { ...state.fields, nodeSelector: "gpu" } })).toBe("Write NAME=value: gpu");
    // A host has no node selector: its leftover text does not block it.
    expect(
      formError({ ...state, placement: "host", fields: { ...state.fields, nodeSelector: "gpu" } }),
    ).toBeUndefined();
  });

  it("sizes /dev/shm when asked, and clears a stored size on edit", () => {
    const fresh = initialState();
    expect(buildBody(fresh).spec).not.toHaveProperty("shm_size");
    fresh.fields.shmSize = " 16Gi ";
    expect(buildBody(fresh).spec.shm_size).toBe("16Gi");

    const sized: ManagedTarget = {
      ...managedTarget,
      spec: { ...managedTarget.spec, shm_size: "16Gi" } as ManagedTarget["spec"],
    };
    const editing = initialState(sized);
    expect(editing.fields.shmSize).toBe("16Gi");
    editing.fields.shmSize = "";
    expect(buildBody(editing, sized).spec.shm_size).toBeNull();
  });
});

describe("a host target's derived fields", () => {
  it("names a new host after the launcher's address, as a DNS label", () => {
    expect(hostNameFrom("http://gpu-host.localtest.me:9123")).toBe("gpu-host");
    expect(hostNameFrom("https://GPU_Box.lan")).toBe("gpu-box");
    expect(hostNameFrom("http://10.0.0.7:9123")).toBe("host-10-0-0-7");
    expect(hostNameFrom("not a url")).toBe("");
  });

  it("knows when the endpoint is the one the launcher URL suggests", () => {
    const fields = { ...initialState().fields, launcherUrl: "http://a:9123" };
    expect(isSuggestedEndpoint({ ...fields, endpoint: "http://a:8000/v1" })).toBe(true);
    expect(isSuggestedEndpoint({ ...fields, endpoint: "http://a:8080/v1" })).toBe(false);
    expect(isSuggestedEndpoint({ ...fields, endpoint: "" })).toBe(false);
  });
});

describe("withGpus", () => {
  it("sizes a 0-GPU server for a small node, and back, while the sizes are the defaults", () => {
    const cpuOnly = withGpus(initialState(), 0);
    expect(cpuOnly.fields).toMatchObject({ cpu: "2", memory: "8Gi", cache: "20Gi" });
    expect(withGpus(cpuOnly, 1).fields).toMatchObject({ cpu: "8", memory: "64Gi", cache: "200Gi" });
    const edited = { ...cpuOnly, fields: { ...cpuOnly.fields, memory: "16Gi" } };
    expect(withGpus(edited, 1).fields.memory).toBe("16Gi");
  });
});
