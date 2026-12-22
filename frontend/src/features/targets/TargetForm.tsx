import {
  Accordion,
  Button,
  Code,
  Group,
  SegmentedControl,
  Select,
  SimpleGrid,
  Stack,
  Switch,
  Text,
  TextInput,
  Textarea,
  Title,
} from "@mantine/core";
import { useState } from "react";
import { useGate } from "../../api/auth";
import type { SavedTarget, TargetCreate } from "../../api/types";
import { FIELD_GRID_STYLE } from "../../components/layout";
import { type TlsChoice, tlsBlock, tlsChoice } from "../../api/tls";
import { TlsFields } from "../../components/TlsFields";
import { PricingSection } from "./PricingSection";
import { type PricingFields, pricingBody, pricingError, pricingFields } from "./pricing";

type Location = "workload" | "metrics" | "none";

const TYPE_HELP: Record<string, string> = {
  vllm: "A vLLM server. Its /metrics feed the KV cache, queue and token panels.",
  litellm: "A LiteLLM proxy. The API key is its master key or a virtual key.",
  bifrost: "A Bifrost gateway. Add an admin credential if /api/config sits behind auth.",
  "openai-compatible": "Any OpenAI-compatible server. Only client-side metrics are measured.",
  sglang:
    "An SGLang server. For now servtuner reads its model list and Kubernetes workload; its metrics and settings come next.",
};

/** The form's own fields; anything else in an existing target (upstreams, …) is kept as it is. */
interface FormState {
  name: string;
  description: string;
  type: string;
  endpoint: string;
  model: string;
  tls: TlsChoice;
  location: Location;
  namespace: string;
  selector: string;
  pod: string;
  node: string;
  job: string;
  /** LMCache beside this vLLM (RunSpec target.kv_offload): its HTTP frontend and that hop's TLS. */
  kvOffload: boolean;
  kvOffloadEndpoint: string;
  kvOffloadTls: TlsChoice;
}

/** The scrape job a target outside Kubernetes is found under by default (RunSpec target.metrics.job). */
const DEFAULT_JOB = "servtuner-external";

function initialState(existing: SavedTarget | undefined): FormState {
  const target = (existing?.target ?? {}) as Record<string, unknown>;
  const workload = target.workload as { namespace?: string; selector?: Record<string, string> } | undefined;
  const kvOffload = target.kv_offload as { endpoint?: string; tls?: unknown } | undefined;
  const metrics = target.metrics as { namespace?: string; pod?: string; node?: string; job?: string } | undefined;
  return {
    name: existing?.name ?? "",
    description: existing?.description ?? "",
    type: (target.type as string | undefined) ?? "vllm",
    endpoint: (target.endpoint as string | undefined) ?? "",
    model: (target.model as string | undefined) ?? "",
    // A new target starts as plain HTTP, as it always has; switching TLS on is one click.
    tls: existing ? tlsChoice(target.tls) : { enabled: false, clientCertSecret: "", caSecret: "" },
    location: workload ? "workload" : metrics ? "metrics" : "none",
    namespace: workload?.namespace ?? metrics?.namespace ?? "",
    selector: Object.entries(workload?.selector ?? {})
      .map(([key, value]) => `${key}=${value}`)
      .join(", "),
    pod: metrics?.pod ?? "",
    node: metrics?.node ?? "",
    job: metrics?.job ?? DEFAULT_JOB,
    kvOffload: Boolean(kvOffload),
    kvOffloadEndpoint: kvOffload?.endpoint ?? "",
    // The frontend is its own hop with its own explicit TLS choice; a new one starts plain, like the target.
    kvOffloadTls: kvOffload ? tlsChoice(kvOffload.tls) : { enabled: false, clientCertSecret: "", caSecret: "" },
  };
}

function parseSelector(text: string): Record<string, string> {
  const selector: Record<string, string> = {};
  for (const part of text.split(",")) {
    const [key, ...rest] = part.split("=");
    if (key?.trim() && rest.length > 0) selector[key.trim()] = rest.join("=").trim();
  }
  return selector;
}

function toBody(state: FormState, existing: SavedTarget | undefined, pricing: PricingFields): TargetCreate {
  // The form owns these; keys are never in this body (they are set on the target's page). kv_offload is
  // rebuilt from the form: the stored one carries its key's auth, which the api refuses in a body.
  const owned = new Set(["auth", "admin", "workload", "metrics", "kv_offload"]);
  const kept = Object.fromEntries(
    Object.entries((existing?.target ?? {}) as Record<string, unknown>).filter(([key]) => !owned.has(key)),
  );
  const target: Record<string, unknown> = {
    ...kept,
    type: state.type,
    endpoint: state.endpoint.trim(),
    model: state.model.trim(),
    tls: tlsBlock(state.tls),
  };
  if (state.type === "vllm" && state.kvOffload) {
    // The form does not show the placement, so an edit keeps it.
    const placement = existing?.target.kv_offload?.placement;
    target.kv_offload = {
      type: "lmcache",
      ...(placement ? { placement } : {}),
      endpoint: state.kvOffloadEndpoint.trim(),
      tls: tlsBlock(state.kvOffloadTls),
    };
  }
  if (state.location === "workload") {
    target.workload = { namespace: state.namespace.trim(), selector: parseSelector(state.selector) };
  } else if (state.location === "metrics") {
    target.metrics = {
      namespace: state.namespace.trim(),
      pod: state.pod.trim(),
      ...(state.job.trim() && state.job.trim() !== DEFAULT_JOB ? { job: state.job.trim() } : {}),
      ...(state.node.trim() ? { node: state.node.trim() } : {}),
    };
  }
  return {
    name: state.name.trim(),
    ...(state.description.trim() ? { description: state.description.trim() } : {}),
    target,
    pricing: pricingBody(pricing),
  };
}

/** Create or edit a saved target. It never holds a key: keys are set on the target's page. */
export function TargetForm({
  existing,
  submitLabel,
  isPending,
  error,
  onSubmit,
  onCancel,
}: {
  existing?: SavedTarget;
  submitLabel: string;
  isPending: boolean;
  error?: string;
  onSubmit: (body: TargetCreate) => void;
  onCancel?: () => void;
}) {
  const writeGate = useGate("targets.write");
  const [state, setState] = useState(() => initialState(existing));
  const [pricing, setPricing] = useState(() => pricingFields(existing?.pricing));
  const pricingProblem = pricingError(pricing);
  const set =
    <K extends keyof FormState>(key: K) =>
    (value: FormState[K]) =>
      setState((current) => ({ ...current, [key]: value }));
  const field = (key: keyof FormState) => ({
    value: state[key] as string,
    onChange: (event: React.ChangeEvent<HTMLInputElement | HTMLTextAreaElement>) =>
      set(key)(event.currentTarget.value as never),
  });

  return (
    <form
      onSubmit={(event) => {
        event.preventDefault();
        if (pricingProblem === null) onSubmit(toBody(state, existing, pricing));
      }}
    >
      <Stack gap="md">
        <SimpleGrid cols={{ base: 1, md: 2 }} style={FIELD_GRID_STYLE}>
          <TextInput label="Name" description="Lower case, digits and dashes" required {...field("name")} />
          <Select
            label="Type"
            data={["vllm", "sglang", "litellm", "bifrost", "openai-compatible"]}
            value={state.type}
            onChange={(value) => value && set("type")(value)}
            description={TYPE_HELP[state.type]}
            allowDeselect={false}
          />
        </SimpleGrid>
        <Textarea label="Description" autosize minRows={1} {...field("description")} />
        <SimpleGrid cols={{ base: 1, md: 2 }} style={FIELD_GRID_STYLE}>
          <TextInput label="Endpoint" placeholder="e.g. http://vllm.llm.svc:8000/v1" required {...field("endpoint")} />
          <TextInput label="Model" description="As the server lists it in /v1/models" required {...field("model")} />
        </SimpleGrid>
        <TlsFields value={state.tls} onChange={set("tls")} />
        {state.type === "vllm" && (
          <Stack gap="sm">
            <Title order={5}>KV offload</Title>
            <Switch
              label="LMCache beside this vLLM"
              description="servtuner reads its settings and tiers when it checks the target and in every run"
              checked={state.kvOffload}
              onChange={(event) => set("kvOffload")(event.currentTarget.checked)}
            />
            {state.kvOffload && (
              <>
                <TextInput
                  label="LMCache frontend URL"
                  placeholder="e.g. http://vllm.llm.svc:8080"
                  description="lmcache server's --http-host and --http-port, not the port vLLM connects to"
                  required
                  {...field("kvOffloadEndpoint")}
                />
                <TlsFields value={state.kvOffloadTls} onChange={set("kvOffloadTls")} />
              </>
            )}
          </Stack>
        )}
        <Title order={5}>Where Prometheus finds its metrics</Title>
        <SegmentedControl
          value={state.location}
          onChange={(value) => set("location")(value as Location)}
          data={[
            { value: "workload", label: "Kubernetes workload" },
            { value: "metrics", label: "Outside Kubernetes" },
            { value: "none", label: "Not collected" },
          ]}
        />
        <LocationHelp state={state} />
        {state.location === "workload" && (
          <SimpleGrid cols={{ base: 1, md: 2 }} style={FIELD_GRID_STYLE}>
            <TextInput label="Namespace" description="Where the target's pods run" required {...field("namespace")} />
            <TextInput
              label="Pod selector"
              placeholder="e.g. app=vllm"
              description="key=value, comma-separated"
              required
              {...field("selector")}
            />
          </SimpleGrid>
        )}
        {state.location === "metrics" && (
          <SimpleGrid cols={{ base: 1, md: 2 }} style={FIELD_GRID_STYLE}>
            <TextInput
              label="Scrape job"
              description="The Prometheus job that scrapes this server"
              required
              {...field("job")}
            />
            <TextInput
              label="namespace label"
              description="The value the job attaches as namespace"
              required
              {...field("namespace")}
            />
            <TextInput label="pod label" description="The value the job attaches as pod" required {...field("pod")} />
            <TextInput
              label="GPU hostname label"
              description="Optional: the hostname its DCGM exporter's job sets"
              {...field("node")}
            />
          </SimpleGrid>
        )}
        {state.location !== "none" && <SelectorPreview state={state} />}
        <PricingSection
          fields={pricing}
          onChange={(changes) => setPricing((current) => ({ ...current, ...changes }))}
        />
        {error && (
          <Text size="sm" c="red" role="alert">
            {error}
          </Text>
        )}
        <Group>
          <Button
            type="submit"
            loading={isPending}
            disabled={writeGate.disabled || pricingProblem !== null}
            title={writeGate.title ?? pricingProblem ?? undefined}
          >
            {submitLabel}
          </Button>
          {onCancel && (
            <Button variant="default" onClick={onCancel}>
              Cancel
            </Button>
          )}
          {pricingProblem && (
            <Text size="xs" c="dimmed">
              {pricingProblem}
            </Text>
          )}
        </Group>
      </Stack>
    </form>
  );
}

/** What each choice means, in plain words (RunSpec target.metrics). */
function LocationHelp({ state }: { state: FormState }) {
  if (state.location === "workload") {
    return (
      <Text size="sm" c="dimmed">
        The target runs as pods in this cluster. servtuner finds them with the Kubernetes API, records their config and
        resources, and reads their series from Prometheus by namespace and pod name. Prometheus must already scrape them
        (a ServiceMonitor or PodMonitor, or the pod label <Code>servtuner.dev/scrape=true</Code>).
      </Text>
    );
  }
  if (state.location === "none") {
    return (
      <Text size="sm" c="dimmed">
        No server-side metrics: runs measure what the client sees (TTFT, latency, RPS), with no server or GPU panels.
      </Text>
    );
  }
  return (
    <Stack gap="xs">
      <Text size="sm" c="dimmed">
        For a server that is not a pod: a VM, a bare-metal box, a GPU host on the LAN. servtuner does not set up
        scraping. Prometheus must already scrape the server with a job of its own, and because there is no real pod to
        take names from, that job attaches a <Code>namespace</Code> and a <Code>pod</Code> label of its choosing to
        every series. Enter the same values here: servtuner uses them only to find this server's series among everything
        Prometheus holds, exactly as it would find a pod's.
      </Text>
      <Text size="sm" c="dimmed">
        For GPU panels, the job that scrapes the host's DCGM exporter sets a <Code>hostname</Code> label; enter it as
        the GPU hostname label. Check connection confirms both are found.
      </Text>
      <Accordion variant="contained" chevronPosition="left">
        <Accordion.Item value="example">
          <Accordion.Control>
            <Text size="sm">Example scrape job (Prometheus config)</Text>
          </Accordion.Control>
          <Accordion.Panel>
            <Code block>{exampleScrapeJob(state)}</Code>
            <Text size="xs" c="dimmed" mt="xs">
              The full example, with the DCGM job, is in deploy/prometheus/servtuner-external.values.yaml.
            </Text>
          </Accordion.Panel>
        </Accordion.Item>
      </Accordion>
    </Stack>
  );
}

function exampleScrapeJob(state: FormState): string {
  const host = (() => {
    try {
      return new URL(state.endpoint).host || "HOST:PORT";
    } catch {
      return "HOST:PORT";
    }
  })();
  return [
    `- job_name: ${state.job || DEFAULT_JOB}`,
    "  scrape_interval: 5s",
    "  static_configs:",
    `    - targets: ["${host}"]`,
    "      labels:",
    `        namespace: ${state.namespace || "<namespace label>"}`,
    `        pod: ${state.pod || "<pod label>"}`,
  ].join("\n");
}

/** The selectors servtuner's queries will use, built from the fields as they are typed. */
function SelectorPreview({ state }: { state: FormState }) {
  const lines =
    state.location === "workload"
      ? [`{namespace="${state.namespace || "…"}", pod=~"<pods matching ${state.selector || "…"}>"}`]
      : [
          `{job="${state.job || DEFAULT_JOB}", namespace="${state.namespace || "…"}", pod="${state.pod || "…"}"}`,
          ...(state.node ? [`DCGM_…{hostname="${state.node}"}`] : []),
        ];
  return (
    <Stack gap={4}>
      <Text size="xs" c="dimmed">
        servtuner will look for series matching
      </Text>
      <Code block aria-label="Prometheus selector">
        {lines.join("\n")}
      </Code>
    </Stack>
  );
}
