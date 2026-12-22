import {
  Accordion,
  Alert,
  Anchor,
  Button,
  Group,
  Loader,
  NumberInput,
  PasswordInput,
  SegmentedControl,
  Select,
  SimpleGrid,
  Stack,
  Text,
  TextInput,
  Textarea,
} from "@mantine/core";
import { useState } from "react";
import { ApiError } from "../../api/client";
import {
  type ManagedTargetSave,
  useCreateHostRead,
  useHosts,
  useKnobCatalog,
  useManagedTargets,
  useRunDefaults,
} from "../../api/hooks";
import type { HostCredentialSlot, ManagedTarget } from "../../api/types";
import { FIELD_GRID_STYLE } from "../../components/layout";
import { SaveError } from "./SaveError";
import { unknownFlags } from "../knobs/baseFlags";
import { generateName } from "./names";
import {
  missingRequired,
  type MissingFields,
  serverLabel,
  type ModelServer,
  buildBody,
  type CertificateSource,
  DEFAULT_GPUS,
  type FormFields,
  type FormState,
  initialState,
  HOST_METRICS_NAMESPACE,
  hostNameFrom,
  isSuggestedEndpoint,
  MAX_GPUS,
  needsCpuImage,
  pastedCredentials,
  CREDENTIAL_SET_HINT,
  formError,
  memoryTierOf,
  movesRunningLMCache,
  type Placement,
  VLLM_CPU_IMAGE,
  VLLM_DEFAULT_PORT,
  withRegistry,
  withLauncherUrl,
  withPlacement,
  withServer,
  withGpus,
} from "./form";
import { FitEstimateLine } from "./FitEstimateLine";
import { KvOffloadFields, type SidecarDefaults } from "./KvOffloadFields";
import { useGate } from "../../api/auth";

export type FieldProps = {
  value: string;
  onChange: (event: React.ChangeEvent<HTMLInputElement | HTMLTextAreaElement>) => void;
  /** What the api refused about this field, shown under it. */
  error?: string;
};

// The fields always shown; every other refused field opens Advanced.
// The KV offload section's fields sit outside Advanced too.
const ESSENTIAL_API_FIELDS = new Set([
  "name",
  "model",
  "image",
  "gpus",
  "launcher_url",
  "endpoint",
  "host_id",
  "kv_offload",
  "memory_tier_gb",
  "disk_tier_gb",
  "api_key",
  "http_port",
  "device_class",
  "sidecar_image",
]);

// The api's name for each form field, so a refused field shows its problem where it is typed.
const API_FIELDS: Partial<Record<keyof FormFields, string>> = {
  name: "name",
  description: "description",
  namespace: "namespace",
  model: "model",
  servedModelName: "served_model_name",
  baseFlags: "base_flags",
  env: "env",
  image: "image",
  cpu: "cpu",
  memory: "memory",
  shmSize: "shm_size",
  nodeSelector: "node_selector",
  tolerations: "tolerations",
  launcherUrl: "launcher_url",
  endpoint: "endpoint",
  hostId: "host_id",
  memoryTierGb: "memory_tier_gb",
  diskTierGb: "disk_tier_gb",
  lmcacheKeySecret: "api_key",
  // Not lmcachePort: "port" is also the host spec's own, vLLM's, and its refusal must not land under LMCache's.
  lmcacheHttpPort: "http_port",
  sidecarDeviceClass: "device_class",
  sidecarImage: "sidecar_image",
};
export type Field = (key: keyof FormFields) => FieldProps;

/**
 * Create or edit a managed server: on Kubernetes, in a namespace the chart granted, or on a
 * host through its servtuner launcher.
 */
type FormProps = {
  existing?: ManagedTarget;
  // A new target's placement to start in (?add=host from Tuning).
  initialPlacement?: Placement;
  submitLabel: string;
  isPending: boolean;
  error: Error | null | undefined;
  onSubmit: (save: ManagedTargetSave) => void;
  onCancel: () => void;
};

/** An air-gapped install pulls vLLM from its own registry, so the form starts once the install's
 * defaults say which. */
export function ManagedTargetForm(props: FormProps) {
  const defaults = useRunDefaults();
  if (defaults.isPending) return <Loader size="sm" aria-label="Loading" />;
  const capabilities = defaults.data?.capabilities;
  const cannotDeploy = {
    kubernetes: capabilities?.deploy_kubernetes ?? null,
    host: capabilities?.deploy_hosts ?? null,
  };
  // A new server opens where this install can deploy it.
  const placement = props.initialPlacement ?? (cannotDeploy.kubernetes && !cannotDeploy.host ? "host" : undefined);
  return (
    <FormBody
      {...props}
      initialPlacement={placement}
      cannotDeploy={cannotDeploy}
      registry={defaults.data?.image_registry}
      lmcacheImage={defaults.data?.lmcache_image}
      managedNamespace={defaults.data?.managed_namespace}
      sidecar={{
        unavailable: defaults.data?.capabilities?.lmcache_sidecar,
        warning: defaults.data?.sidecar_warning,
        deviceClasses: defaults.data?.sidecar_device_classes,
        deviceClass: defaults.data?.sidecar_device_class,
        image: defaults.data?.sidecar_image,
      }}
    />
  );
}

function FormBody({
  registry,
  lmcacheImage,
  managedNamespace,
  sidecar,
  cannotDeploy,
  existing,
  initialPlacement,
  submitLabel,
  isPending,
  error,
  onSubmit,
  onCancel,
}: FormProps & {
  registry: string | null | undefined;
  lmcacheImage: string | null | undefined;
  managedNamespace: string | null | undefined;
  sidecar: SidecarDefaults;
  /** Why this install can't deploy in each placement, or null where it can. */
  cannotDeploy: Record<Placement, string | null>;
}) {
  const saveGate = useGate("targets.write");
  const [state, setState] = useState<FormState>(() => initialState(existing, initialPlacement, registry));
  // A refused save's errors go stale once the user changes the form; required fields left empty are
  // marked on Save without a request.
  const [staleError, setStaleError] = useState<Error | null>(null);
  const shownError = error && error !== staleError ? error : null;
  const [missing, setMissing] = useState<MissingFields>({});
  const touch = (key?: keyof FormFields) => {
    if (error && error !== staleError) setStaleError(error);
    if (key && missing[key])
      setMissing((current) => {
        const rest = { ...current };
        delete rest[key];
        return rest;
      });
  };
  const update = (change: Partial<FormState>) => {
    touch();
    setState((current) => ({ ...current, ...change }));
  };
  const refused = shownError instanceof ApiError ? shownError.fields : {};
  // Advanced opens by itself on an edit (it holds the server's settings) or for a refused field in it.
  const [advancedToggled, setIsAdvancedOpen] = useState<boolean | null>(null);
  const refusesAdvanced = Object.keys(refused).some((name) => !ESSENTIAL_API_FIELDS.has(name));
  const isAdvancedOpen = refusesAdvanced || (advancedToggled ?? Boolean(existing));
  const field: Field = (key) => ({
    value: state.fields[key],
    error: missing[key] ?? (API_FIELDS[key] ? refused[API_FIELDS[key]] : undefined),
    onChange: (event) => {
      // Read now: React clears currentTarget before a state updater runs.
      const value = event.currentTarget.value;
      touch(key);
      setState((current) => ({ ...current, fields: { ...current.fields, [key]: value } }));
    },
  });
  const isHost = state.placement === "host";
  const images = { registry, lmcacheImage };
  const targets = useManagedTargets();
  const rename = () => {
    const taken = (targets.data ?? []).map((target) => target.name);
    setState((current) => ({ ...current, fields: { ...current.fields, name: generateName(taken) } }));
  };
  const server = state.server;
  const serverName = serverLabel(server);
  const knobCatalog = useKnobCatalog(server);
  const unknown = knobCatalog.data ? unknownFlags(state.fields.baseFlags.split("\n"), knobCatalog.data) : [];
  const problem = formError(state);
  return (
    <Stack gap="sm" maw={900}>
      <Stack gap={4}>
        <Text size="sm" fw={500}>
          Where it runs
        </Text>
        <SegmentedControl
          value={state.placement}
          onChange={(value) => {
            touch();
            setState((current) => withPlacement(current, value as Placement, images));
          }}
          data={[
            { value: "kubernetes", label: "Kubernetes" },
            { value: "host", label: "A host with servtuner launcher" },
          ]}
        />
        <Text size="sm" c="dimmed">
          {isHost
            ? `servtuner starts and stops ${serverName} through the launcher on that host, with the args it renders. The launcher's token is a Secret in the runs namespace.`
            : `servtuner creates this ${serverName} itself, in ${managedNamespace ? `the namespace ${managedNamespace}` : "its managed namespace"} with every managed server, and never touches objects it did not create. Pin the image to a version.`}
        </Text>
        {cannotDeploy[state.placement] && (
          <Text size="sm" c="orange.8">
            {cannotDeploy[state.placement]}. You can still save it, and benchmark it once it runs elsewhere.
          </Text>
        )}
      </Stack>
      <Stack gap={4}>
        <Text size="sm" fw={500}>
          Model server
        </Text>
        <SegmentedControl
          value={state.server}
          onChange={(value) => {
            touch();
            setState((current) => withServer(current, value as ModelServer, images));
          }}
          data={[
            { value: "vllm", label: "vLLM" },
            { value: "sglang", label: "SGLang" },
          ]}
        />
        {state.server === "sglang" && (
          <Text size="sm" c="dimmed">
            {isHost
              ? "The launcher runs SGLang from the Python its sglang setting names. Its metrics are always on, and its knobs come from SGLang's own flags."
              : "The image runs python3 -m sglang.launch_server: use an SGLang image (lmsysorg/sglang), pinned to a version. Its metrics are always on, and its knobs come from SGLang's own flags."}
          </Text>
        )}
      </Stack>
      <SimpleGrid cols={{ base: 1, md: 2 }} style={FIELD_GRID_STYLE}>
        <TextInput
          label="Name"
          required
          description={
            existing ? undefined : (
              <Anchor component="button" type="button" size="xs" onClick={rename}>
                Pick another name
              </Anchor>
            )
          }
          {...field("name")}
        />
        <TextInput label="Model" placeholder="e.g. Qwen/Qwen3-32B" required {...field("model")} />
      </SimpleGrid>
      {isHost ? (
        <HostFields
          field={field}
          state={state}
          existing={existing}
          setLauncherUrl={(launcherUrl) => {
            touch("launcherUrl");
            touch("endpoint"); // it follows the URL
            setState((current) => ({ ...current, fields: withLauncherUrl(current.fields, launcherUrl) }));
          }}
          setHostId={(hostId) => setState((current) => ({ ...current, fields: { ...current.fields, hostId } }))}
        />
      ) : (
        <KubernetesFields field={field} state={state} update={update} registry={registry} />
      )}
      {state.server === "vllm" && (
        <KvOffloadFields
          field={field}
          state={state}
          update={update}
          existing={existing}
          images={images}
          sidecar={sidecar}
        />
      )}
      <FitEstimateLine state={state} memoryTierGb={memoryTierOf(state) ?? undefined} />
      <Accordion
        variant="contained"
        chevronPosition="left"
        value={isAdvancedOpen ? "advanced" : null}
        onChange={(value) => setIsAdvancedOpen(value === "advanced")}
      >
        <Accordion.Item value="advanced">
          <Accordion.Control>
            {isHost
              ? "Advanced: description, served model name, base flags, environment"
              : "Advanced: resources, weights, transport, scheduling, flags, environment"}
          </Accordion.Control>
          <Accordion.Panel>
            <Stack gap="sm">
              <SimpleGrid cols={{ base: 1, md: 2 }} style={FIELD_GRID_STYLE}>
                <TextInput label="Description" {...field("description")} />
                <TextInput
                  label="Served model name"
                  description="Optional: the name clients ask for, if not the model's"
                  {...field("servedModelName")}
                />
              </SimpleGrid>
              {!isHost && <KubernetesAdvanced field={field} state={state} update={update} />}
              <Textarea
                label="Base flags"
                spellCheck={false} // code-like text: no misspelling underlines
                description="One per line; never tuned, e.g. --max-model-len=32768"
                autosize
                minRows={2}
                {...field("baseFlags")}
              />
              {unknown.length > 0 && (
                // A warning, not a refusal: the image may be a newer vLLM than the catalog.
                <Text size="xs" c="yellow.8" mt={-8}>
                  {serverName} {knobCatalog.data?.version} has no {unknown.join(", ")}: check the spelling, unless the
                  image runs a newer {serverName}.
                </Text>
              )}
              <Textarea
                label="Environment"
                spellCheck={false} // code-like text: no misspelling underlines
                description="Optional, NAME=value per line, e.g. VLLM_USE_V1=1; never a secret"
                autosize
                minRows={1}
                {...field("env")}
              />
            </Stack>
          </Accordion.Panel>
        </Accordion.Item>
      </Accordion>
      {problem && (
        <Text size="sm" c="red" role="alert">
          {problem}
        </Text>
      )}
      {shownError && <SaveError title="Not saved" error={shownError} />}
      {movesRunningLMCache(state, existing) && (
        <Alert color="yellow" title="Saving redeploys it" role="note">
          Moving LMCache {state.fields.lmcachePlacement === "sidecar" ? "into a sidecar" : "into vLLM's container"}{" "}
          redeploys the running server now: its pod restarts, so a run against it fails, and LMCache&apos;s cache starts
          empty.
        </Alert>
      )}
      <Group>
        <Button
          onClick={() => {
            const gaps = missingRequired(state);
            setMissing(gaps);
            if (Object.keys(gaps).length === 0)
              onSubmit({ body: buildBody(state, existing), credentials: pastedCredentials(state) });
          }}
          loading={isPending}
          disabled={!!problem || saveGate.disabled}
          title={saveGate.title ?? problem}
        >
          {submitLabel}
        </Button>
        <Button variant="subtle" onClick={onCancel}>
          Cancel
        </Button>
      </Group>
    </Stack>
  );
}

function KubernetesFields({
  field,
  state,
  update,
  registry,
}: {
  field: Field;
  state: FormState;
  update: (change: Partial<FormState>) => void;
  registry: string | null | undefined;
}) {
  const cpuImage = withRegistry(VLLM_CPU_IMAGE, registry);
  return (
    <>
      <SimpleGrid cols={{ base: 1, md: 2 }} style={FIELD_GRID_STYLE}>
        <TextInput
          label="Image"
          required
          {...field("image")}
          description={
            needsCpuImage(state) ? (
              <>
                No GPU: vLLM needs its CPU build, {cpuImage}, with vllm.enforce_eager.{" "}
                <Anchor
                  component="button"
                  type="button"
                  size="xs"
                  onClick={() => update({ fields: { ...state.fields, image: cpuImage } })}
                >
                  Use it
                </Anchor>
              </>
            ) : undefined
          }
        />
        <NumberInput
          label="GPUs"
          description="0: no GPU request (a CPU-only vLLM)"
          min={0}
          max={MAX_GPUS}
          value={state.gpus}
          onChange={(value) => update(withGpus(state, typeof value === "number" ? value : DEFAULT_GPUS))}
        />
      </SimpleGrid>
    </>
  );
}

/** A Kubernetes server's settings with defaults: resources, weights, transport and scheduling. */
function KubernetesAdvanced({
  field,
  state,
  update,
}: {
  field: Field;
  state: FormState;
  update: (change: Partial<FormState>) => void;
}) {
  const serverName = serverLabel(state.server);
  return (
    <>
      <SimpleGrid cols={{ base: 1, md: 2 }} style={FIELD_GRID_STYLE}>
        <TextInput label="CPU" {...field("cpu")} />
        <TextInput label="Memory" {...field("memory")} />
        <TextInput
          label="Shared memory (/dev/shm)"
          description="Tensor parallel workers (NCCL) and large models exchange data here; it counts against Memory. Empty: no limit"
          placeholder="e.g. 16Gi"
          {...field("shmSize")}
        />
        <Select
          label="Weights"
          description={`Where ${serverName} gets the model (an install with no internet access: a mirror or a seeded claim)`}
          data={[
            { value: "hub", label: "Download from Hugging Face" },
            { value: "mirror", label: "Download from an internal mirror" },
            { value: "pvc", label: "Read from a seeded claim" },
            { value: "object_store", label: "Stream from an object store" },
          ]}
          value={state.fields.modelSource}
          allowDeselect={false}
          onChange={(value) =>
            update({
              fields: { ...state.fields, modelSource: (value ?? "hub") as FormState["fields"]["modelSource"] },
            })
          }
        />
        {(state.fields.modelSource === "hub" || state.fields.modelSource === "mirror") && (
          <TextInput label="Model cache size" description="A PVC kept across restarts" {...field("cache")} />
        )}
        {state.fields.modelSource === "mirror" && (
          <TextInput
            label="Mirror URL"
            description={`A Hugging Face mirror ${serverName} can reach (HF_ENDPOINT)`}
            placeholder="e.g. https://hf-mirror.example.internal"
            spellCheck={false}
            {...field("mirrorEndpoint")}
          />
        )}
        {state.fields.modelSource === "object_store" && (
          <>
            <TextInput
              label="Weights location"
              description="Safetensors someone put there; vLLM streams them into GPU memory (Run:ai Model Streamer)"
              placeholder="e.g. s3://models/qwen3-32b"
              spellCheck={false}
              {...field("objectUri")}
            />
            <TextInput
              label="S3-compatible endpoint"
              description="Optional: for RustFS, Ceph, MinIO and the like; empty for AWS S3, GCS or Azure"
              placeholder="e.g. https://s3.example.internal:9000"
              spellCheck={false}
              {...field("objectEndpoint")}
            />
            <TextInput
              label="Access key Secret"
              description="Optional: keys access_key_id and secret_access_key; empty uses the pod's identity"
              spellCheck={false}
              {...field("objectSecret")}
            />
          </>
        )}
        {state.fields.modelSource === "pvc" && (
          <TextInput
            label="Seeded claim"
            description="A PVC in this namespace holding the model's archive (Models); never deleted"
            spellCheck={false}
            {...field("modelClaim")}
          />
        )}
        <TextInput
          label="Hugging Face token Secret"
          description="Optional: its key token, in the same namespace"
          {...field("hfSecret")}
        />
      </SimpleGrid>
      <Stack gap={4}>
        <Text size="sm" fw={500}>
          Transport
        </Text>
        <SegmentedControl
          value={state.transport}
          onChange={(value) => update({ transport: value as CertificateSource })}
          data={[
            { value: "plain", label: "Plain HTTP" },
            { value: "issuer", label: "TLS from a cert-manager ClusterIssuer" },
            { value: "secret", label: "TLS from a Secret" },
          ]}
        />
      </Stack>
      <SimpleGrid cols={{ base: 1, md: 2 }} style={FIELD_GRID_STYLE}>
        <Textarea
          label="Node selector"
          spellCheck={false} // code-like text: no misspelling underlines
          description="Optional, key=value per line, e.g. nvidia.com/gpu.product=NVIDIA-H200"
          autosize
          minRows={1}
          {...field("nodeSelector")}
        />
        <Textarea
          label="Tolerations"
          spellCheck={false} // code-like text: no misspelling underlines
          description="Optional, a YAML list, e.g. - {key: nvidia.com/gpu, operator: Exists, effect: NoSchedule}"
          autosize
          minRows={1}
          {...field("tolerations")}
        />
      </SimpleGrid>
      {state.transport === "issuer" && <TextInput label="ClusterIssuer" required {...field("issuerName")} />}
      {state.transport === "secret" && (
        <TextInput
          label="TLS Secret"
          description="tls.crt, tls.key and ca.crt; used by this target only"
          required
          {...field("tlsSecret")}
        />
      )}
    </>
  );
}

function HostFields({
  field,
  state,
  existing,
  setLauncherUrl,
  setHostId,
}: {
  field: Field;
  state: FormState;
  existing: ManagedTarget | undefined;
  setLauncherUrl: (launcherUrl: string) => void;
  setHostId: (hostId: string) => void;
}) {
  const writeGate = useGate("targets.write");
  const hosts = useHosts();
  const readHost = useCreateHostRead();
  const serverName = serverLabel(state.server);
  // Add this host reads the machine through the launcher, so it needs the URL and a pasted token.
  const newHostName = hostNameFrom(state.fields.launcherUrl);
  const token = state.fields.launcherToken.trim();
  const cannotRead = !newHostName || !token ? "Set the launcher URL and token first" : null;
  const addHost = () =>
    readHost.mutate(
      { name: newHostName, launcher_url: state.fields.launcherUrl.trim(), launcher_token: token },
      { onSuccess: (host) => setHostId(host.id) },
    );
  const endpointHint = isSuggestedEndpoint(state.fields)
    ? `Same host as the launcher, port ${VLLM_DEFAULT_PORT}. Change it if a port proxy is between.`
    : `The base URL runs reach, ending in /v1: the launcher's host and ${serverName}'s port unless a port proxy is between`;
  const isSet = (slot: HostCredentialSlot) => existing?.credentials?.[slot]?.is_set ?? false;
  const credentialHint = (slot: HostCredentialSlot, what: string) => (isSet(slot) ? CREDENTIAL_SET_HINT : what);
  return (
    <Stack gap="sm">
      <SimpleGrid cols={{ base: 1, md: 2 }} style={FIELD_GRID_STYLE}>
        <TextInput
          label="Launcher URL"
          description="Where servtuner launcher listens, e.g. http://gpu-host.localtest.me:9123"
          required
          {...field("launcherUrl")}
          onChange={(event) => setLauncherUrl(event.currentTarget.value)}
        />
        <PasswordInput
          label="Launcher token"
          description={credentialHint(
            "launcher_token",
            "The token servtuner launcher was started with (its token file). Kept in a Secret servtuner owns, write-only.",
          )}
          autoComplete="off"
          {...field("launcherToken")}
        />
        <Stack gap={4}>
          <Group gap="xs" align="end" wrap="nowrap">
            <Select
              label="Host"
              description="The machine it runs on: its hardware and price (Settings, Hosts)"
              placeholder={hosts.data?.length ? "None" : "No host saved yet"}
              clearable
              data={(hosts.data ?? []).map((host) => ({ value: host.id, label: host.name }))}
              value={state.fields.hostId || null}
              onChange={(hostId) => setHostId(hostId ?? "")}
              comboboxProps={{ withinPortal: false }}
              style={{ flex: 1 }}
            />
            {!state.fields.hostId && (
              <Button
                variant="default"
                onClick={addHost}
                loading={readHost.isPending}
                disabled={writeGate.disabled || cannotRead !== null}
                title={
                  writeGate.title ?? cannotRead ?? `Reads ${newHostName}'s GPUs, CPU and memory through the launcher`
                }
              >
                Add this host
              </Button>
            )}
          </Group>
          {readHost.isError && (
            <Text size="xs" c="red" role="alert">
              {readHost.error.message}
            </Text>
          )}
        </Stack>
        <TextInput label={`${serverName} endpoint`} description={endpointHint} required {...field("endpoint")} />
        <PasswordInput
          label={`${serverName} API key`}
          description={credentialHint(
            "api_key",
            `Optional: the key ${serverName} was given (the launcher's api key file), sent by runs.`,
          )}
          autoComplete="off"
          {...field("apiKey")}
        />
      </SimpleGrid>
      <Accordion variant="contained" chevronPosition="left">
        <Accordion.Item value="advanced">
          <Accordion.Control>Advanced: metrics labels, or Secrets you manage</Accordion.Control>
          <Accordion.Panel>
            <SimpleGrid cols={{ base: 1, md: 2 }} style={FIELD_GRID_STYLE}>
              <TextInput
                label="Metrics namespace label"
                description="The namespace label your scrape config gives its series"
                placeholder={`Default: ${HOST_METRICS_NAMESPACE}`}
                {...field("namespace")}
              />
              <TextInput
                label="Metrics job"
                description="The Prometheus scrape job for this host"
                required
                {...field("metricsJob")}
              />
              <TextInput
                label="Metrics pod label"
                description="The pod label your scrape config gives its series; the target's name if empty"
                placeholder={state.fields.name ? `Default: ${state.fields.name}` : undefined}
                {...field("metricsPod")}
              />
              <TextInput
                label="GPU exporter host label"
                description="Optional: the DCGM exporter's Hostname label"
                {...field("metricsNode")}
              />
              <TextInput
                label="Launcher token Secret"
                description="Instead of pasting: a Secret in the runs namespace, key token"
                {...field("launcherTokenSecret")}
              />
              <TextInput
                label={`${serverName} API key Secret`}
                description="Instead of pasting: a Secret in the runs namespace, key token"
                {...field("apiKeySecret")}
              />
            </SimpleGrid>
          </Accordion.Panel>
        </Accordion.Item>
      </Accordion>
    </Stack>
  );
}
