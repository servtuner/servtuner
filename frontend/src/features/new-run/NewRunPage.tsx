import {
  ActionIcon,
  Alert,
  Anchor,
  Button,
  Group,
  List,
  Loader,
  Select,
  SimpleGrid,
  Stack,
  Table,
  Tabs,
  Text,
  Textarea,
  TextInput,
  Title,
} from "@mantine/core";
import { NumberField } from "../../components/NumberField";
import { createContext, useContext, useEffect, useMemo, useState } from "react";
import { Link, useLocation, useNavigate, useSearchParams } from "react-router";
import { isMap, isSeq, parseDocument, type Document } from "yaml";
import {
  useWorkloadPresets,
  useCreateRun,
  useManagedTarget,
  useManagedRunTarget,
  useRunDefaults,
  useRuns,
  useCloneSpec,
  useValidateSpec,
} from "../../api/hooks";
import { ApiError } from "../../api/client";
import { type BodyProblems, describeSpecErrors } from "../../api/problems";
import { runLabelFilter } from "../managed-targets/summary";
import { newRunStarter, STARTER_SPEC, starterForManagedTarget, withRunDefaults } from "./starter";
import { tlsBlock, tlsChoice } from "../../api/tls";
import { TlsFields } from "../../components/TlsFields";
import { type Change, TARGET_LABEL, withChanges } from "./savedTarget";
import { poolChanges, selectedPreset, type Workload } from "./presets";
import { TargetPicker } from "./TargetPicker";
import { WorkloadPicker } from "./WorkloadPicker";
import { FIELD_GRID_STYLE } from "../../components/layout";
import { useDrafts } from "../../components/drafts";
import { PageIntro } from "../../components/PageIntro";
import { QueryError } from "../../components/QueryError";
import { ExperimentInput } from "../../components/ExperimentInput";
import { useGate } from "../../api/auth";
import { awaitsAnswer, isPermanentError } from "../../api/queryClient";

type Path = (string | number)[];

// What servtuner validate refused, by the spec path of each field ("target.endpoint"); the form's
// fields show theirs.
const ProblemsContext = createContext<Record<string, string>>({});

function useProblem() {
  const problems = useContext(ProblemsContext);
  return (path: Path) => problems[path.join(".")];
}

const NO_PROBLEMS: BodyProblems = { problems: [], fields: {} };

/**
 * New run. The form and the YAML tab edit one document: the form
 * writes into the parsed YAML (keeping its comments), so switching tabs never
 * loses a field. Create run first runs servtuner validate (the authoritative rules)
 * and creates nothing while it finds a problem; each shows by its field. The YAML tab
 * can check the document on its own (Check YAML).
 */
export function NewRunPage() {
  const [searchParams] = useSearchParams();
  const managedId = searchParams.get("managed");
  if (managedId) return <ManagedTargetRun key={managedId} managedId={managedId} />;
  return <CloneOrNewRun from={searchParams.get("from")} isMockExample={searchParams.get("example") === "mock"} />;
}

function CloneOrNewRun({ from, isMockExample }: { from: string | null; isMockExample: boolean }) {
  const clone = useCloneSpec(from);
  const defaults = useRunDefaults();
  const presets = useWorkloadPresets();
  if (from && awaitsAnswer(clone)) return <Loader size="sm" aria-label="Loading the run to clone" />;
  if (!from && [defaults, presets].some(awaitsAnswer))
    return <Loader size="sm" aria-label="Loading the run defaults" />;
  // A new run starts from a preset and no target; the bundled mock is one link away.
  const starter = isMockExample ? STARTER_SPEC : newRunStarter(presets.data);
  // The editor mounts once its starting text is known, so its state starts there.
  return (
    <SpecEditor
      key={from ?? (isMockExample ? "mock" : "new")}
      from={from}
      // A clone keeps its own spec; the starter gets the install's defaults (a failed read: none).
      initialText={(from && clone.data) || withRunDefaults(starter, defaults.data)}
      missingClone={!!from && clone.data === null}
    />
  );
}

/** ?managed=<id>: benchmark a managed server (its page's Benchmark button), around its last SLO-max. */
function ManagedTargetRun({ managedId }: { managedId: string }) {
  const [openedAt] = useState(() => Date.now());
  const target = useManagedTarget(managedId);
  const runTarget = useManagedRunTarget(managedId);
  const runs = useRuns({ label: target.data ? runLabelFilter(target.data) : "" }, Boolean(target.data));
  const defaults = useRunDefaults();
  if (target.isPending || [target, defaults, runTarget].some(awaitsAnswer) || (target.data && awaitsAnswer(runs)))
    return <Loader size="sm" aria-label="Loading the managed server" />;
  // Not read since the page opened, it may be from before a redeploy; a refresh that fails later keeps the form.
  const isOld = target.dataUpdatedAt < openedAt;
  if (target.isLoadingError || (target.isError && (isOld || isPermanentError(target.error))))
    return <QueryError title="Could not load the managed server" error={target.error} />;
  // Newest first: the latest measurement of this target. A failed runs query only loses the hint.
  const sloMaxRps = runs.data?.find((run) => run.slo_max_rps != null)?.slo_max_rps ?? undefined;
  // A failed read only loses a host's launcher args: the view's run_target stands in, never an earlier answer.
  const currentRunTarget = runTarget.isError ? undefined : runTarget.data;
  return (
    <SpecEditor
      key={managedId}
      from={null}
      // Its prices come with it (run_analysis: its host's, or the price book's), never the book's twice.
      initialText={withRunDefaults(starterForManagedTarget(target.data, sloMaxRps, currentRunTarget), {
        ...defaults.data,
        infra_pricing: undefined,
      })}
      missingClone={false}
    />
  );
}

function SpecEditor({
  from,
  initialText,
  missingClone,
}: {
  from: string | null;
  initialText: string;
  missingClone: boolean;
}) {
  const entry = useLocation().key;
  const drafts = useDrafts();
  const [started] = useState(initialText);
  const [text, setText] = useState(() => drafts.get(entry) ?? initialText);
  useEffect(() => {
    if (text === started) drafts.delete(entry);
    else drafts.set(entry, text);
  }, [drafts, entry, text, started]);
  const [tab, setTab] = useState<string | null>("form");
  // The example run needs deploy/mocks' mock, which only some installs have (examples.bundledMock).
  const hasBundledMock = useRunDefaults().data?.bundled_mock === true;
  const [refused, setRefused] = useState<BodyProblems>(NO_PROBLEMS);
  const document = useMemo(() => parseDocument(text), [text]);
  const parseErrors = document.errors.map((error) => error.message);
  // Changes apply to the text as it is when React applies them, not as this render saw it, so an
  // edit made from a later callback never undoes what was typed meanwhile.
  const editAll = (changes: Change[]) => {
    if (changes.length === 0) return;
    setText((current) => withChanges(current, () => changes));
    // An edited field's problem goes away (and any under it: a replaced stage list).
    const edited = changes.map(([path]) => path.join("."));
    setRefused((current) => ({
      ...current,
      fields: Object.fromEntries(
        Object.entries(current.fields).filter(
          ([key]) => !edited.some((prefix) => key === prefix || key.startsWith(`${prefix}.`)),
        ),
      ),
    }));
  };
  const edit = (path: Path, value: unknown) => editAll([[path, value]]);

  // The KV cache the last target check read, for the target it checked. Kept here, not in the
  // form (which the YAML tab unmounts): a preset chosen after the check is sized against it, and
  // another target has none until it is checked.
  const presets = useWorkloadPresets().data;
  const [checked, setChecked] = useState<{ target: string; tokens: number }>();
  const kvTokens = checked && checked.target === JSON.stringify(get(document, ["target"])) ? checked.tokens : undefined;
  const onKVCapacity = (tokens: number, checkedTarget: unknown) => {
    const target = JSON.stringify(checkedTarget);
    setChecked({ target, tokens });
    // Sized by the preset the document names when the answer arrives, and only while its target
    // is still the one checked.
    setText((current) =>
      withChanges(current, (next) =>
        JSON.stringify(get(next, ["target"])) === target
          ? poolChanges(selectedPreset(presets, get(next, ["workload", "preset"])), tokens)
          : [],
      ),
    );
  };

  return (
    <Stack gap="md">
      <Anchor component={Link} to="/runs" size="sm">
        All runs
      </Anchor>
      <Group justify="space-between" align="baseline">
        <Title order={2}>New run</Title>
        {!from && hasBundledMock && (
          <Anchor component={Link} to="/runs/new?example=mock" reloadDocument size="sm">
            Try it against the bundled mock
          </Anchor>
        )}
      </Group>
      <PageIntro docs="guides/runspecs">
        A run sends a ladder of load at a target and measures the most it holds within your SLOs.
      </PageIntro>
      {missingClone && (
        <Alert color="gray" title="Nothing to clone">
          Run {from} has no submitted RunSpec in its bundle yet; starting from the template.
        </Alert>
      )}
      <Tabs value={tab} onChange={setTab} keepMounted={false}>
        <Tabs.List mb="md">
          <Tabs.Tab value="form">Form</Tabs.Tab>
          <Tabs.Tab value="yaml">YAML</Tabs.Tab>
        </Tabs.List>
        <Tabs.Panel value="form">
          {parseErrors.length > 0 ? (
            <Alert color="orange" title="The YAML does not parse">
              Fix it on the YAML tab first: {parseErrors[0]}
            </Alert>
          ) : (
            <ProblemsContext.Provider value={refused.fields}>
              <SpecForm
                document={document}
                edit={edit}
                editAll={editAll}
                kvTokens={kvTokens}
                onKVCapacity={onKVCapacity}
              />
            </ProblemsContext.Provider>
          )}
        </Tabs.Panel>
        <Tabs.Panel value="yaml">
          <Textarea
            aria-label="RunSpec YAML"
            value={text}
            onChange={(event) => setText(event.currentTarget.value)}
            autosize
            minRows={24}
            spellCheck={false}
            styles={{ input: { fontFamily: "var(--mantine-font-family-monospace)", fontSize: 13 } }}
          />
          {parseErrors.map((message) => (
            <Text key={message} size="sm" c="red" role="alert">
              {message}
            </Text>
          ))}
        </Tabs.Panel>
      </Tabs>
      <Actions text={text} document={document} isYaml={tab === "yaml"} refused={refused} onRefused={setRefused} />
    </Stack>
  );
}

function get(document: Document, path: Path): unknown {
  const value = document.getIn(path);
  return isMap(value) || isSeq(value) ? value.toJSON() : value;
}

function SpecForm({
  document,
  edit,
  editAll,
  kvTokens,
  onKVCapacity,
}: {
  document: Document;
  edit: (path: Path, value: unknown) => void;
  editAll: (changes: Change[]) => void;
  kvTokens: number | undefined;
  onKVCapacity: (tokens: number, checkedTarget: unknown) => void;
}) {
  const text = (path: Path) => {
    const value = get(document, path);
    return value === undefined || value === null ? "" : String(value);
  };
  const problem = useProblem();
  const workload = get(document, ["workload"]) as Workload;
  const slos = get(document, ["slos"]) as Record<string, unknown> | null | undefined;
  const maxErrorRate = slos?.max_error_rate as number | null | undefined;
  const hasSlo = Object.values(slos ?? {}).some((value) => value != null && value !== "");
  return (
    <Stack gap="lg">
      <SimpleGrid cols={{ base: 1, md: 2 }} style={FIELD_GRID_STYLE}>
        <TextInput
          label="Name"
          value={text(["name"])}
          error={problem(["name"])}
          onChange={(e) => edit(["name"], e.currentTarget.value)}
        />
        <ExperimentInput
          description="Runs with the same experiment are compared together"
          value={text(["experiment"])}
          onChange={(value) => edit(["experiment"], value)}
        />
      </SimpleGrid>
      <Title order={4}>Target</Title>
      <TargetPicker
        selected={text(["labels", TARGET_LABEL]) || undefined}
        target={get(document, ["target"])}
        prometheus={get(document, ["prometheus"])}
        edit={editAll}
        onKVCapacity={onKVCapacity}
      />
      <SimpleGrid cols={{ base: 1, md: 3 }} style={FIELD_GRID_STYLE}>
        <Select
          label="Type"
          data={["vllm", "sglang", "bifrost", "litellm", "openai-compatible"]}
          error={problem(["target", "type"])}
          value={text(["target", "type"])}
          onChange={(value) => value && edit(["target", "type"], value)}
        />
        <TextInput
          label="Endpoint"
          placeholder="e.g. http://my-server.my-namespace.svc:8000/v1"
          error={problem(["target", "endpoint"])}
          value={text(["target", "endpoint"])}
          onChange={(e) => edit(["target", "endpoint"], e.currentTarget.value)}
        />
        <TextInput
          label="Model"
          placeholder="e.g. Qwen/Qwen2.5-0.5B-Instruct"
          error={problem(["target", "model"])}
          value={text(["target", "model"])}
          onChange={(e) => edit(["target", "model"], e.currentTarget.value)}
        />
      </SimpleGrid>
      <TlsFields
        value={tlsChoice(get(document, ["target", "tls"]))}
        onChange={(choice) => edit(["target", "tls"], tlsBlock(choice))}
      />
      <Title order={4}>Workload</Title>
      <WorkloadPicker
        workload={workload}
        engine={text(["engine", "type"])}
        slos={slos ?? undefined}
        kvTokens={kvTokens}
        edit={editAll}
      />
      <Title order={4}>Load</Title>
      <Group align="end">
        <Select
          label="Engine"
          data={["loadgen", "inference-perf"]}
          error={problem(["engine", "type"])}
          value={text(["engine", "type"])}
          onChange={(value) => value && edit(["engine", "type"], value)}
          w={200}
        />
        <Select
          label="Arrivals"
          data={["constant", "poisson", "linear", "sine"]}
          error={problem(["load", "pacing"])}
          value={text(["load", "pacing"]) || "constant"}
          onChange={(value) => value && edit(["load", "pacing"], value)}
          w={200}
        />
        <TextInput
          label="Warmup"
          error={problem(["load", "warmup"])}
          value={text(["load", "warmup"])}
          onChange={(e) => edit(["load", "warmup"], e.currentTarget.value)}
          w={140}
        />
      </Group>
      <Stages stages={(get(document, ["load", "stages"]) as Stage[] | undefined) ?? []} edit={edit} />
      <Title order={4}>SLOs</Title>
      <Group>
        <TextInput
          label="TTFT p95"
          placeholder="e.g. 500ms"
          error={problem(["slos", "ttft_p95"])}
          value={text(["slos", "ttft_p95"])}
          onChange={(e) => edit(["slos", "ttft_p95"], e.currentTarget.value)}
          w={160}
        />
        <TextInput
          label="ITL p95"
          placeholder="e.g. 50ms"
          error={problem(["slos", "itl_p95"])}
          value={text(["slos", "itl_p95"])}
          onChange={(e) => edit(["slos", "itl_p95"], e.currentTarget.value)}
          w={160}
        />
        <TextInput
          label="E2E p95"
          placeholder="e.g. 2s"
          error={problem(["slos", "e2e_p95"])}
          value={text(["slos", "e2e_p95"])}
          onChange={(e) => edit(["slos", "e2e_p95"], e.currentTarget.value)}
          w={160}
        />
        <NumberField
          label="Failed requests"
          placeholder="Default: 1%"
          suffix="%"
          min={0}
          max={100}
          error={problem(["slos", "max_error_rate"])}
          value={maxErrorRate == null ? null : Number((maxErrorRate * 100).toPrecision(12))}
          onChange={(percent) =>
            edit(["slos", "max_error_rate"], percent == null ? undefined : Number((percent / 100).toPrecision(12)))
          }
          w={160}
        />
      </Group>
      {!hasSlo && (
        <Text size="sm" c="orange">
          No SLO set: the run measures every stage, but can&apos;t say how much load the target holds.
        </Text>
      )}
      <Text size="xs" c="dimmed">
        Everything else (a custom workload, Prometheus, knobs, analysis settings) is on the YAML tab; it is the same
        document.
      </Text>
    </Stack>
  );
}

type Stage = { rate: number | null; duration: string };

function Stages({ stages, edit }: { stages: Stage[]; edit: (path: Path, value: unknown) => void }) {
  const set = (next: Stage[]) => edit(["load", "stages"], next);
  const problem = useProblem();
  return (
    // Only as wide as its inputs: RPS and duration side by side, not at the page's two ends.
    <Stack gap={4} align="flex-start">
      <Text size="sm" fw={500}>
        Stages
      </Text>
      <Table verticalSpacing={4} withRowBorders={false} w="auto">
        <Table.Thead>
          <Table.Tr>
            <Table.Th>RPS</Table.Th>
            <Table.Th>Duration</Table.Th>
            <Table.Th />
          </Table.Tr>
        </Table.Thead>
        <Table.Tbody>
          {stages.map((stage, index) => (
            <Table.Tr key={index}>
              <Table.Td>
                <NumberField
                  aria-label={`Stage ${index} RPS`}
                  min={0}
                  value={stage.rate}
                  error={problem(["load", "stages", index, "rate"])}
                  // Emptied, it is null in the YAML, which servtuner validate refuses.
                  onChange={(rate) => set(stages.map((s, i) => (i === index ? { ...s, rate } : s)))}
                  w={140}
                />
              </Table.Td>
              <Table.Td>
                <TextInput
                  aria-label={`Stage ${index} duration`}
                  value={stage.duration}
                  error={problem(["load", "stages", index, "duration"])}
                  onChange={(e) => {
                    const duration = e.currentTarget.value;
                    set(stages.map((s, i) => (i === index ? { ...s, duration } : s)));
                  }}
                  w={140}
                />
              </Table.Td>
              <Table.Td>
                <ActionIcon
                  variant="subtle"
                  color="gray"
                  aria-label={`Remove stage ${index}`}
                  onClick={() => set(stages.filter((_, i) => i !== index))}
                >
                  ×
                </ActionIcon>
              </Table.Td>
            </Table.Tr>
          ))}
        </Table.Tbody>
      </Table>
      <Group>
        <Button
          size="xs"
          variant="subtle"
          onClick={() =>
            set([...stages, { rate: (stages.at(-1)?.rate ?? 5) * 2, duration: stages.at(-1)?.duration ?? "60s" }])
          }
        >
          Add a stage
        </Button>
      </Group>
    </Stack>
  );
}

function Actions({
  text,
  document,
  isYaml,
  refused,
  onRefused,
}: {
  text: string;
  document: Document;
  isYaml: boolean;
  refused: BodyProblems;
  onRefused: (problems: BodyProblems) => void;
}) {
  const runsGate = useGate("runs.write");
  const validate = useValidateSpec();
  const create = useCreateRun();
  const navigate = useNavigate();
  const parses = document.errors.length === 0;
  const report = validate.data;
  const createRun = () => create.mutate(document.toJSON(), { onSuccess: (run) => navigate(`/runs/${run.id}`) });
  // Create checks first: a refused spec creates nothing. An install without servtuner validate (503)
  // still creates, and the api checks the schema.
  const checkAndCreate = () => {
    onRefused(NO_PROBLEMS);
    create.reset();
    validate.mutate(text, {
      onSuccess: (checked) => (checked.valid ? createRun() : onRefused(describeSpecErrors(checked.errors))),
      onError: (error) => error instanceof ApiError && error.status === 503 && createRun(),
    });
  };
  const isChecking = validate.isPending || create.isPending;
  return (
    <Stack gap="sm">
      <Group>
        {isYaml && (
          <Button
            variant="default"
            loading={validate.isPending}
            disabled={!parses}
            onClick={() => {
              create.reset();
              validate.mutate(text);
            }}
          >
            Check YAML
          </Button>
        )}
        <Button
          loading={isChecking}
          disabled={!parses || runsGate.disabled}
          title={runsGate.title}
          onClick={checkAndCreate}
        >
          Create run
        </Button>
      </Group>
      {validate.isError && !(validate.error instanceof ApiError && validate.error.status === 503) && (
        <Text size="sm" c="red" role="alert">
          {validate.error.message}
        </Text>
      )}
      {refused.problems.length > 0 ? (
        <Alert color="red" title="Not created: fix these first">
          <List size="sm">
            {refused.problems.map((problem) => (
              <List.Item key={problem}>{problem}</List.Item>
            ))}
          </List>
        </Alert>
      ) : (
        report &&
        !create.isPending &&
        // Checked and still refused: the reason below is the answer, not "Valid".
        !create.isError && (
          <Alert
            color={!report.valid ? "red" : report.warnings.length ? "yellow" : "teal"}
            title={report.valid ? (report.warnings.length ? "Valid, with warnings" : "Valid") : "Not valid"}
          >
            {[...report.errors, ...report.warnings].length > 0 && (
              <List size="sm">
                {describeSpecErrors(report.errors).problems.map((problem) => (
                  <List.Item key={problem}>{problem}</List.Item>
                ))}
                {report.warnings.map((warning) => (
                  <List.Item key={warning}>Warning: {warning}</List.Item>
                ))}
              </List>
            )}
          </Alert>
        )
      )}
      {create.isError && (
        <Text size="sm" c="red" role="alert">
          {create.error.message}
        </Text>
      )}
    </Stack>
  );
}
