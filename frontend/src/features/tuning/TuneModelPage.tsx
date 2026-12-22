import {
  Accordion,
  Alert,
  Anchor,
  Button,
  Group,
  List,
  Loader,
  PasswordInput,
  SegmentedControl,
  Select,
  Stack,
  Text,
  TextInput,
  Title,
} from "@mantine/core";
import { NumberField } from "../../components/NumberField";
import { useState } from "react";
import { Link, useNavigate } from "react-router";
import { parse } from "yaml";
import { ApiError } from "../../api/client";
import {
  useCreateTuningSession,
  useRunDefaults,
  useSaveManagedTarget,
  useSearchSpaces,
  useWorkloadPresets,
} from "../../api/hooks";
import type { ManagedTarget, WorkloadPreset } from "../../api/types";
import { PageIntro } from "../../components/PageIntro";
import { QueryError } from "../../components/QueryError";
import { SaveError } from "../managed-targets/SaveError";
import {
  MAX_GPUS,
  buildBody,
  formError,
  initialState,
  missingRequired,
  pastedCredentials,
  serverLabel,
  withLauncherUrl,
  withPlacement,
  withServer,
  type FormState,
  type ModelServer,
  type Placement,
  withGpus,
} from "../managed-targets/form";
import { FitEstimateLine } from "../managed-targets/FitEstimateLine";
import { presetReference } from "../new-run/presets";
import { DEFAULT_MAX_HOURS, DEFAULT_MAX_RUNS, SLO_FIELDS, filledSlos, slosOf } from "./session";
import { rankForTarget, fallbackSpace, NO_SPACE_FITS, templateText } from "./spaces";
import { useGate } from "../../api/auth";

/** Four questions, then servtuner adds the managed server and starts a session on it with the
 * defaults the two full forms use. */
export function TuneModelPage() {
  const defaults = useRunDefaults();
  const presets = useWorkloadPresets();
  if (defaults.isPending || presets.isPending) return <Loader size="sm" aria-label="Loading" />;
  if (presets.isLoadingError) return <QueryError title="Could not load the workload presets" error={presets.error} />;
  const capabilities = defaults.data?.capabilities;
  const blocks: Record<Placement, string | null> = {
    kubernetes: capabilities?.deploy_kubernetes ?? null,
    host: capabilities?.deploy_hosts ?? null,
  };
  if (blocks.kubernetes && blocks.host)
    return (
      <Stack gap="md" maw={720}>
        <Title order={2}>Tune a model</Title>
        <Alert color="gray" title="This install can't deploy servers yet">
          {blocks.kubernetes}
        </Alert>
      </Stack>
    );
  return <TuneModelForm registry={defaults.data?.image_registry} blocks={blocks} presets={presets.data} />;
}

function TuneModelForm({
  registry,
  blocks,
  presets,
}: {
  registry: string | null | undefined;
  blocks: Record<Placement, string | null>;
  presets: WorkloadPreset[];
}) {
  const addGate = useGate("targets.write");
  const navigate = useNavigate();
  const save = useSaveManagedTarget();
  const create = useCreateTuningSession();
  const spaces = useSearchSpaces();
  // Start where this install can deploy: Kubernetes, else a host.
  const [state, setState] = useState<FormState>(() =>
    initialState(undefined, blocks.kubernetes ? "host" : "kubernetes", registry),
  );
  const [preset, setPreset] = useState<WorkloadPreset | undefined>(presets[0]);
  const [slos, setSlos] = useState<Record<string, string>>(() => (presets[0] ? slosOf(presets[0]) : {}));
  const [isChecked, setIsChecked] = useState(false);
  // The server once added: a refused session is retried on it, never added twice.
  const [added, setAdded] = useState<ManagedTarget | null>(null);
  const isHost = state.placement === "host";
  const planned = { spec: { placement: state.placement, server: state.server, gpus: state.gpus ?? undefined } };
  const { fitting, others } = rankForTarget(spaces.data ?? [], planned);
  const template = fitting[0] ?? fallbackSpace(others, planned);
  const missing = isChecked ? missingRequired(state) : {};
  const refused = save.error instanceof ApiError ? save.error.fields : {};
  const problem = formError(state);
  const setField = (key: keyof FormState["fields"], value: string) =>
    setState((current) => ({ ...current, fields: { ...current.fields, [key]: value } }));
  const startSession = (target: ManagedTarget) =>
    preset &&
    template &&
    create.mutate(
      {
        managed_target_id: target.id,
        preset: presetReference(preset),
        slos: filledSlos(slos),
        space: (parse(templateText(template)) ?? {}) as Record<string, unknown>,
        budget: { max_runs: DEFAULT_MAX_RUNS, max_hours: DEFAULT_MAX_HOURS },
        mode: "auto",
      },
      { onSuccess: (session) => navigate(`/tuning/${session.id}`) },
    );
  const start = () => {
    setIsChecked(true);
    if (added) return startSession(added);
    if (Object.keys(missingRequired(state)).length > 0 || problem) return;
    save.mutate(
      { body: buildBody(state), credentials: pastedCredentials(state) },
      {
        onSuccess: (target) => {
          setAdded(target);
          startSession(target);
        },
      },
    );
  };
  const notReady = [!preset && "choose a workload preset", !template && "wait for the search spaces to load"].filter(
    Boolean,
  ) as string[];
  return (
    <Stack gap="lg" maw={720}>
      <Anchor component={Link} to="/tuning" size="sm">
        Tuning
      </Anchor>
      <Title order={2}>Tune a model</Title>
      <PageIntro docs="guides/tuning-sessions">
        Answer four questions: servtuner deploys the model, benchmarks it and finds the arguments and sizes to run it
        with.
      </PageIntro>
      {addGate.disabled && (
        <Alert color="gray" title="Adding a server needs an admin">
          Start sets up a new managed server first, so only an admin can use this page. To tune a server an admin has
          already added, use{" "}
          <Anchor component={Link} to="/tuning/new">
            New session
          </Anchor>
          .
        </Alert>
      )}
      <Question number={1} title="Which model?">
        <TextInput
          label="Model"
          description="A Hugging Face model ID, as the server loads it"
          placeholder="e.g. Qwen/Qwen3-8B"
          value={state.fields.model}
          onChange={(event) => setField("model", event.currentTarget.value)}
          error={missing.model ?? refused.model}
          disabled={added !== null}
          required
        />
        <SegmentedControl
          aria-label="Model server"
          value={state.server}
          onChange={(server) => setState((current) => withServer(current, server as ModelServer, { registry }))}
          data={(["vllm", "sglang"] as const).map((server) => ({ value: server, label: serverLabel(server) }))}
          disabled={added !== null}
        />
      </Question>
      <Question number={2} title="Where does it run?">
        <SegmentedControl
          aria-label="Where it runs"
          value={state.placement}
          onChange={(placement) => setState((current) => withPlacement(current, placement as Placement, { registry }))}
          data={[
            { value: "kubernetes", label: "Kubernetes", disabled: Boolean(blocks.kubernetes) },
            { value: "host", label: "A host", disabled: Boolean(blocks.host) },
          ]}
          disabled={added !== null}
        />
        {isHost ? (
          <>
            <TextInput
              label="Launcher URL"
              placeholder="e.g. http://gpu-box.example:9123"
              value={state.fields.launcherUrl}
              onChange={(event) => {
                const url = event.currentTarget.value;
                setState((current) => ({ ...current, fields: withLauncherUrl(current.fields, url) }));
              }}
              error={missing.launcherUrl ?? refused.launcher_url ?? missing.endpoint ?? refused.endpoint}
              description={
                state.fields.endpoint
                  ? `The server will answer at ${state.fields.endpoint}`
                  : "Where servtuner launcher listens on the host"
              }
              disabled={added !== null}
              required
            />
            <PasswordInput
              label="Launcher token"
              description="Sent once and kept in a Secret; never shown again"
              value={state.fields.launcherToken}
              onChange={(event) => setField("launcherToken", event.currentTarget.value)}
              disabled={added !== null}
            />
          </>
        ) : (
          <NumberField
            label="GPUs"
            description="On one node"
            min={0}
            max={MAX_GPUS}
            value={state.gpus}
            onChange={(gpus) => setState((current) => withGpus(current, gpus))}
            error={refused.gpus}
            disabled={added !== null}
            w={160}
          />
        )}
      </Question>
      <FitEstimateLine state={state} />
      <Question number={3} title="What traffic?">
        <Select
          label="Workload preset"
          description={preset?.description ?? "The request mix the arguments are tuned for"}
          data={presets.map(presetReference)}
          value={preset ? presetReference(preset) : null}
          onChange={(reference) => {
            const chosen = presets.find((candidate) => presetReference(candidate) === reference);
            setPreset(chosen);
            if (chosen) setSlos(slosOf(chosen));
          }}
          allowDeselect={false}
          required
        />
      </Question>
      <Question number={4} title="How fast must it answer?">
        <Group>
          {SLO_FIELDS.map(([key, label]) => (
            <TextInput
              key={key}
              label={label}
              placeholder="e.g. 500ms"
              value={slos[key] ?? ""}
              onChange={(event) => {
                const value = event.currentTarget.value;
                setSlos((current) => ({ ...current, [key]: value }));
              }}
              w={160}
            />
          ))}
        </Group>
      </Question>
      <Accordion variant="contained">
        <Accordion.Item value="defaults">
          <Accordion.Control>What servtuner will do</Accordion.Control>
          <Accordion.Panel>
            <List size="sm" spacing={4}>
              <List.Item>
                Add the managed server <b>{state.fields.name}</b>
                {isHost
                  ? " on the host"
                  : ` with ${state.fields.image}, ${state.fields.cpu} CPUs, ${state.fields.memory} of memory and a ${state.fields.cache} model cache`}
                .
              </List.Item>
              <List.Item>
                Start a tuning session from the search space <b>{template?.title ?? "…"}</b>, up to {DEFAULT_MAX_RUNS}{" "}
                runs or {DEFAULT_MAX_HOURS} hours, each step on its own. The session deploys the server.
                {template && fitting.length === 0 && ` ${NO_SPACE_FITS}`}
              </List.Item>
            </List>
            <Text size="sm" mt="sm">
              To change any of this, use the full forms:{" "}
              <Anchor component={Link} to={`/managed-targets/new?placement=${state.placement}`}>
                Add a managed server
              </Anchor>
              , then{" "}
              <Anchor component={Link} to="/tuning/new">
                New session
              </Anchor>
              .
            </Text>
          </Accordion.Panel>
        </Accordion.Item>
      </Accordion>
      {problem && (
        <Alert color="red" variant="light">
          {problem}
        </Alert>
      )}
      {spaces.isError && <QueryError title="Could not load the search spaces" error={spaces.error} />}
      {save.isError && <SaveError title="The server was not added" error={save.error} />}
      {added && create.isError && (
        <Alert color="orange" title="The session did not start">
          <Stack gap={4}>
            <Text size="sm">{create.error.message}</Text>
            <Text size="sm">
              The managed server{" "}
              <Anchor component={Link} to={`/managed-targets/${added.id}`}>
                {added.name}
              </Anchor>{" "}
              was added and is kept. Start again here, or tune it from its page.
            </Text>
          </Stack>
        </Alert>
      )}
      <Group>
        <Button
          onClick={start}
          disabled={notReady.length > 0 || Boolean(problem) || addGate.disabled}
          title={addGate.title}
          loading={save.isPending || create.isPending}
        >
          {added ? "Start the session" : "Start"}
        </Button>
        {notReady.length > 0 && (
          <Text size="sm" c="dimmed">
            To start, {notReady.join(" and ")}.
          </Text>
        )}
      </Group>
    </Stack>
  );
}

function Question({ number, title, children }: { number: number; title: string; children: React.ReactNode }) {
  return (
    <Stack gap="xs">
      <Title order={4}>
        {number}. {title}
      </Title>
      {children}
    </Stack>
  );
}
