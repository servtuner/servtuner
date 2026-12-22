import {
  Alert,
  Anchor,
  Button,
  Group,
  NumberInput,
  SegmentedControl,
  Select,
  SimpleGrid,
  Stack,
  Text,
  TextInput,
  Textarea,
  Title,
} from "@mantine/core";
import { NumberField } from "../../components/NumberField";
import { useState } from "react";
import { Link, useNavigate, useSearchParams } from "react-router";
import { parse } from "yaml";
import {
  useCreateTuningSession,
  useTargetKnobs,
  useManagedTargets,
  useRunDefaults,
  useSearchSpaces,
  useWorkloadPresets,
} from "../../api/hooks";
import { useGate } from "../../api/auth";
import type { SearchSpaceTemplate } from "../../api/types";
import { FIELD_GRID_STYLE } from "../../components/layout";
import { QueryError } from "../../components/QueryError";
import { KnobEditor } from "../knobs/KnobEditor";
import { entriesOf, knobsOf } from "../knobs/knobValues";
import { presetReference } from "../new-run/presets";
import { ADD_HOST_FOR_TUNING, DEFAULT_MAX_HOURS, DEFAULT_MAX_RUNS, SLO_FIELDS, filledSlos, slosOf } from "./session";
import { ProbeRates } from "./ProbeRates";
import { ReuseSessions } from "./ReuseSessions";
import { SpaceKnobEditor } from "./SpaceKnobEditor";
import { baseOf, tunedKnobsOf, tunedProblem, withBase, withTunedKnobs } from "./spaceKnobs";
import {
  DEFAULT_STAGE_DURATION,
  rankForTarget,
  fallbackSpace,
  NO_SPACE_FITS,
  shortStageWarning,
  templateKey,
  templateText,
  withObjective,
  withProbeRates,
} from "./spaces";
import { OBJECTIVE_LABELS } from "../experiments/objectives";
import type { ObjectiveName } from "../../api/types";
import { PageIntro } from "../../components/PageIntro";

/** Start a tuning session: a managed target, a preset, SLOs, a space and a budget. */
export function NewSessionPage() {
  const targets = useManagedTargets();
  const presets = useWorkloadPresets();
  const create = useCreateTuningSession();
  const gate = useGate("tuning.write");
  const navigate = useNavigate();
  // ?target=<id>: the managed server page's Tune button picks the target.
  const [searchParams] = useSearchParams();
  const [pickedTargetId, setTargetId] = useState<string | null>(searchParams.get("target"));
  const [pickedPreset, setPreset] = useState<string | null>(null);
  const [editedSlos, setSlos] = useState<Record<string, string> | null>(null);
  // Start from what the user has: the server they came from or the only one, and the first preset
  // with its suggested SLOs; a pick or an edit replaces each.
  const targetId = pickedTargetId ?? (targets.data?.length === 1 ? (targets.data[0]?.id ?? null) : null);
  const firstPreset = presets.data?.[0];
  const preset = pickedPreset ?? (firstPreset ? presetReference(firstPreset) : null);
  const slos = editedSlos ?? (pickedPreset === null && firstPreset ? slosOf(firstPreset) : {});
  const spaces = useSearchSpaces();
  // The space shown: the user's edit, else the starting space they picked, else the best fit.
  const [pickedTemplate, setPickedTemplate] = useState<string | null>(null);
  const [editedSpace, setEditedSpace] = useState<string | null>(null);
  const [isEditingSpace, setIsEditingSpace] = useState(false);
  const target = targets.data?.find((candidate) => candidate.id === targetId);
  const { fitting, others } = rankForTarget(spaces.data ?? [], target);
  const template =
    [...fitting, ...others].find((candidate) => templateKey(candidate) === pickedTemplate) ??
    fitting[0] ??
    fallbackSpace(others, target);
  const space = editedSpace ?? (template ? templateText(template) : "");
  const [reused, setReused] = useState<string[]>([]);
  const [maxRuns, setMaxRuns] = useState<number>(DEFAULT_MAX_RUNS);
  const [maxHours, setMaxHours] = useState<number | null>(DEFAULT_MAX_HOURS);
  // Empty sends nothing, so the api's defaults apply (stage_duration 90s, warmup 30s).
  const [stageDuration, setStageDuration] = useState("");
  const stageWarning = shortStageWarning(space, stageDuration);
  const [warmup, setWarmup] = useState("");
  const [mode, setMode] = useState<"auto" | "manual">("auto");
  let spaceError: string | null = null;
  let parsedSpace: Record<string, unknown> = {};
  try {
    parsedSpace = (parse(space) ?? {}) as Record<string, unknown>;
  } catch (error) {
    spaceError = (error as Error).message;
  }
  const targetServer = target?.spec.server ?? "vllm";
  const { query: knobCatalog, catalog } = useTargetKnobs(targetServer, Boolean(target?.spec.kv_offload));
  const tuned = tunedKnobsOf(parsedSpace);
  const base = entriesOf(baseOf(parsedSpace));
  const hasKnobProblem =
    knobsOf(base, catalog) === null || tuned.some((knob) => tunedProblem(knob, catalog.get(knob.name)) !== null);
  const choosePreset = (reference: string | null) => {
    setPreset(reference);
    setReused([]); // reuse needs the same preset
    const chosen = presets.data?.find((candidate) => presetReference(candidate) === reference);
    if (chosen) {
      setSlos(slosOf(chosen));
    }
  };
  // The api refuses a session it cannot deploy for; say so before Start (the reason by placement).
  const capabilities = useRunDefaults().data?.capabilities;
  const cannotDeploy =
    (target?.spec.placement === "host" ? capabilities?.deploy_hosts : capabilities?.deploy_kubernetes) ?? null;
  const missing = [
    !targetId && "choose a managed server",
    !preset && "choose a workload preset",
    spaceError !== null && "fix the search space YAML",
    hasKnobProblem && "fix the knobs marked above",
    maxHours === null && "set the max hours",
  ].filter(Boolean) as string[];
  const submit = () =>
    targetId &&
    preset &&
    maxHours !== null &&
    create.mutate(
      {
        managed_target_id: targetId,
        preset,
        slos: filledSlos(slos),
        space: parsedSpace,
        budget: { max_runs: maxRuns, max_hours: maxHours },
        ...(stageDuration.trim() ? { stage_duration: stageDuration.trim() } : {}),
        ...(warmup.trim() ? { warmup: warmup.trim() } : {}),
        mode,
        ...(reused.length > 0 ? { reuse_from: reused } : {}),
      },
      { onSuccess: (session) => navigate(`/tuning/${session.id}`) },
    );
  return (
    <Stack gap="md" maw={900}>
      <Anchor component={Link} to="/tuning" size="sm">
        Tuning
      </Anchor>
      <Title order={2}>New tuning session</Title>
      <PageIntro docs="guides/tuning-sessions">
        A session searches a managed server's flags for one workload and its SLOs, and ends with the command line and
        sizes to run it with.
      </PageIntro>
      <SimpleGrid cols={{ base: 1, md: 2 }} style={FIELD_GRID_STYLE}>
        <Select
          description={
            <>
              A server servtuner deploys.{" "}
              <Anchor component={Link} to={ADD_HOST_FOR_TUNING} size="xs">
                Add one on a host
              </Anchor>{" "}
              (servtuner launcher)
            </>
          }
          label="Managed server"
          data={(targets.data ?? []).map((target) => ({
            value: target.id,
            label: `${target.name} (${target.spec.model})`,
          }))}
          value={targetId}
          onChange={(id) => {
            setTargetId(id);
            setReused([]); // reuse needs the same target
          }}
          required
        />
        <Select
          label="Workload preset"
          description="The request mix the flags are tuned for"
          data={(presets.data ?? []).map((candidate) => presetReference(candidate))}
          value={preset}
          onChange={choosePreset}
          required
        />
      </SimpleGrid>
      <Group>
        {SLO_FIELDS.map(([key, label]) => (
          <TextInput
            key={key}
            label={label}
            value={slos[key] ?? ""}
            onChange={(event) => {
              const value = event.currentTarget.value;
              setSlos({ ...slos, [key]: value });
            }}
            w={160}
          />
        ))}
      </Group>
      <Select
        label="Start from"
        description={
          template ? (
            <TemplateDescription key={templateKey(template)} text={template.description} />
          ) : (
            "A starting search space from servtuner's catalog; edit it below as needed"
          )
        }
        placeholder={spaces.isError ? "The catalog did not load: write the space below" : undefined}
        data={[
          ...(fitting.length > 0
            ? [{ group: `Fits ${target?.name ?? "this target"}`, items: fitting.map(templateOption) }]
            : []),
          ...(others.length > 0
            ? [{ group: target ? "Other starting spaces" : "Starting spaces", items: others.map(templateOption) }]
            : []),
        ]}
        value={template ? templateKey(template) : null}
        onChange={(key) => {
          setPickedTemplate(key);
          setEditedSpace(null); // a new start replaces the edits
        }}
        allowDeselect={false}
      />
      {target && template && fitting.length === 0 && (
        <Text size="sm" c="dimmed">
          {NO_SPACE_FITS}
        </Text>
      )}
      {target && (target.session_objectives?.length ?? 0) > 0 && (
        <Select
          label="Rank by"
          description="What the session optimizes. Per-GPU objectives need the host's hardware, cost ones its price (Hosts)."
          data={(target.session_objectives ?? []).map((objective) => ({
            value: objective,
            label: OBJECTIVE_LABELS[objective as ObjectiveName] ?? objective,
          }))}
          value={typeof parsedSpace.objective === "string" ? parsedSpace.objective : target.session_objectives![0]!}
          onChange={(objective) => objective && setEditedSpace(withObjective(space, objective))}
          allowDeselect={false}
          w={360}
        />
      )}
      {isEditingSpace || spaceError ? (
        <Textarea
          label="Search space"
          description="YAML. servtuner propose checks it when the session starts."
          value={space}
          onChange={(event) => setEditedSpace(event.currentTarget.value)}
          autosize
          minRows={8}
          spellCheck={false}
          error={spaceError}
          styles={{
            input: {
              fontFamily: "var(--mantine-font-family-monospace)",
              fontSize: 13,
            },
          }}
        />
      ) : (
        // Most sessions start from the picked space; its knobs are chips, the rest stays in the YAML.
        <Stack gap="sm">
          {knobCatalog.isError && <QueryError title="Could not load the knob catalog" error={knobCatalog.error} />}
          <SpaceKnobEditor
            knobs={tuned}
            catalog={catalog}
            exclude={new Set(base.map((entry) => entry.name))}
            onChange={(knobs) => setEditedSpace(withTunedKnobs(space, knobs))}
          />
          <KnobEditor
            label="Fixed knobs"
            description="Set on every configuration and never tuned"
            entries={base}
            catalog={catalog}
            exclude={new Set(tuned.map((knob) => knob.name))}
            onChange={(entries) =>
              setEditedSpace(withBase(space, Object.fromEntries(entries.map((entry) => [entry.name, entry.value]))))
            }
          />
          <Group>
            <Button variant="subtle" size="compact-sm" onClick={() => setIsEditingSpace(true)}>
              Edit as YAML
            </Button>
          </Group>
        </Stack>
      )}
      {target && <ReuseSessions target={target} preset={preset} reused={reused} onReusedChange={setReused} />}
      {target && (
        <ProbeRates
          target={target}
          preset={presets.data?.find((candidate) => presetReference(candidate) === preset)}
          onApply={(rates) => setEditedSpace(withProbeRates(space, rates))}
        />
      )}
      <Group align="end">
        <NumberInput
          label="Max runs"
          min={1}
          max={500}
          value={maxRuns}
          onChange={(value) => setMaxRuns(Number(value) || 1)}
          w={140}
        />
        <NumberField label="Max hours" min={0.5} max={72} step={0.5} value={maxHours} onChange={setMaxHours} w={140} />
        <TextInput
          label="Stage duration"
          description="Each ladder stage; shorter for a quick check"
          placeholder={`Default: ${DEFAULT_STAGE_DURATION}`}
          value={stageDuration}
          onChange={(event) => setStageDuration(event.currentTarget.value)}
          w={170}
        />
        <TextInput
          label="Warmup"
          description="Before the first stage"
          placeholder="Default: 30s"
          value={warmup}
          onChange={(event) => setWarmup(event.currentTarget.value)}
          w={170}
        />
        <Stack gap={4}>
          <Text size="sm" fw={500}>
            Steps
          </Text>
          <SegmentedControl
            value={mode}
            onChange={(value) => setMode(value as "auto" | "manual")}
            data={[
              { value: "auto", label: "Run on their own" },
              { value: "manual", label: "Wait for my approval" },
            ]}
          />
        </Stack>
      </Group>
      {stageWarning && (
        <Alert color="yellow" variant="light" title="The stages may be too short to judge the SLOs">
          {stageWarning}
        </Alert>
      )}
      {create.isError && (
        <Alert color="red" title="Not started">
          {create.error.message}
        </Alert>
      )}
      <Group>
        <Button
          onClick={submit}
          disabled={missing.length > 0 || cannotDeploy !== null || gate.disabled}
          title={gate.title ?? cannotDeploy ?? undefined}
          loading={create.isPending}
        >
          Start session
        </Button>
        {cannotDeploy !== null ? (
          <Text size="sm" c="dimmed">
            {cannotDeploy}.
          </Text>
        ) : (
          missing.length > 0 && (
            <Text size="sm" c="dimmed">
              To start, {missing.join(" and ")}.
            </Text>
          )
        )}
      </Group>
    </Stack>
  );
}

const templateOption = (template: SearchSpaceTemplate) => ({ value: templateKey(template), label: template.title });

/** A starting space's first sentence, in plain words; the rest (what it tunes) on request. */
function TemplateDescription({ text }: { text: string }) {
  const [isOpen, setIsOpen] = useState(false);
  const firstSentence = /^.*?[.:](\s|$)/s.exec(text)?.[0]?.trim() ?? text;
  if (firstSentence === text.trim()) return <>{text}</>;
  return (
    <>
      {isOpen ? text : firstSentence}{" "}
      <Anchor component="button" type="button" size="xs" onClick={() => setIsOpen((open) => !open)}>
        {isOpen ? "Show less" : "Show what it tunes"}
      </Anchor>
    </>
  );
}
