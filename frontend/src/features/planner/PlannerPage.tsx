import { Alert, Anchor, Button, Grid, Group, Loader, Select, Stack, Text, TextInput, Title } from "@mantine/core";
import { useDebouncedValue } from "@mantine/hooks";
import { useMemo, useState } from "react";
import { Link, useNavigate, useParams, useSearchParams } from "react-router";
import { useQuery } from "@tanstack/react-query";
import {
  useApiClient,
  useDeleteScenario,
  useRunComparison,
  useRuns,
  useSaveScenario,
  useScenario,
  useScenarioPlan,
  useScenarios,
} from "../../api/hooks";
import { formatNumber } from "../../components/format";
import type { PlanCreate, PlanRequest } from "../../api/types";
import { PageIntro } from "../../components/PageIntro";
import { CalculationTree, type Overrides } from "./CalculationTree";
import { PlanInputs } from "./PlanInputs";
import { PlanResults } from "./PlanResults";
import { peakFromSloMax, slosFromAnalysis, slosFromQuery } from "./slos";
import { ConfirmButton } from "../../components/ConfirmButton";
import { QueryError } from "../../components/QueryError";
import { Allowed } from "../auth/Allowed";
import { useGate } from "../../api/auth";
import { awaitsAnswer, isPermanentError } from "../../api/queryClient";
import { scalesOut } from "../../api/runStatus";

// Inputs settle for this long before the plan is recomputed (debounced).
const RECOMPUTE_DEBOUNCE_MILLISECONDS = 400;

// The empty planner offers this many recent analysed runs to start from.
const STARTING_RUNS = 5;

const DEFAULT_REQUEST: PlanRequest = {
  peak_rps: 100,
  slos: { ttft_p95: "500ms" },
  availability: { min_replicas: 2, spare: false, zones: 1 },
};

/**
 * The capacity planner and the scenario workbench are one page. Every number comes from servtuner plan through
 * POST /scenarios/evaluate; the page does no plan math. ?runs= picks the runs; their SLOs come from ?slos=
 * (ttft_p95:500ms,…) or else from the first run's own, and the peak from what one of its servers holds, so a
 * run's Plan capacity link shows a plan at once.
 */
export function PlannerPage() {
  const { scenarioId } = useParams();
  const [searchParams] = useSearchParams();
  const saved = useScenario(scenarioId);
  const fromRuns = (searchParams.get("runs") ?? "").split(",").filter(Boolean);
  const slosParam = searchParams.get("slos");
  // The first run's analysis, for its SLO-max as the peak (so the plan holds at once) and, when the
  // link names no SLOs, its SLOs.
  const runFrom = !scenarioId ? fromRuns[0] : undefined;
  const runAnalysis = useRunAnalysis(runFrom);
  if (scenarioId && saved.isPending) return <Loader size="sm" aria-label="Loading the scenario" />;
  if (runFrom && runAnalysis.isPending) return <Loader size="sm" aria-label="Reading the run's SLOs" />;
  if ((scenarioId && saved.isLoadingError) || (saved.isError && isPermanentError(saved.error))) {
    return (
      <Alert color="red" title="No such scenario">
        {saved.error.message}.{" "}
        <Anchor component={Link} to="/planner">
          Start a new plan
        </Anchor>
      </Alert>
    );
  }
  const linkedSlos =
    slosParam !== null ? slosFromQuery(slosParam) : runAnalysis.data && slosFromAnalysis(runAnalysis.data);
  const slos = linkedSlos && Object.keys(linkedSlos).length > 0 ? linkedSlos : DEFAULT_REQUEST.slos;
  const sloMax = runAnalysis.data?.capacity.slo_max?.rps;
  const peak = sloMax ? peakFromSloMax(sloMax) : DEFAULT_REQUEST.peak_rps;
  const initial: PlanCreate = saved.data?.scenario ?? {
    request: { ...DEFAULT_REQUEST, peak_rps: peak, slos },
    run_ids: fromRuns,
  };
  return (
    <Workbench
      // A new link (a starting run) starts a new plan.
      key={scenarioId ?? `new?${searchParams.toString()}`}
      initial={initial}
      savedName={saved.data?.name}
      savedNote={saved.data?.note ?? undefined}
      savedId={saved.data ? scenarioId : undefined}
    />
  );
}

/** A run's analysis, for its SLOs; nothing to read without a run (a failed read: the default SLOs). */
function useRunAnalysis(runId: string | undefined) {
  const client = useApiClient();
  return useQuery({
    queryKey: ["planner", "run-slos", runId],
    queryFn: () => client.getAnalysis(runId ?? ""),
    enabled: runId !== undefined,
  });
}

function splitOverrides(request: PlanRequest): [PlanRequest, Overrides] {
  const { overrides, ...rest } = request;
  return [rest, new Map((overrides ?? []).map((override) => [override.node, override]))];
}

function Workbench({
  initial,
  savedName,
  savedNote,
  savedId,
}: {
  initial: PlanCreate;
  savedName?: string;
  savedNote?: string;
  /** A saved scenario's id: it can be deleted from here. */
  savedId?: string;
}) {
  const [initialRequest, initialOverrides] = splitOverrides(initial.request);
  const [request, setRequest] = useState<PlanRequest>(initialRequest);
  const [runIds, setRunIds] = useState<string[]>(initial.run_ids);
  const [overrides, setOverrides] = useState<Overrides>(initialOverrides);

  const scenario = useMemo<PlanCreate | null>(() => {
    if (runIds.length === 0 || !(request.peak_rps > 0) || Object.keys(request.slos ?? {}).length === 0) return null;
    const list = [...overrides.values()];
    return { request: list.length ? { ...request, overrides: list } : request, run_ids: runIds };
  }, [request, runIds, overrides]);
  const baselineBody = useMemo<PlanCreate | null>(
    () => (scenario && overrides.size > 0 ? { request, run_ids: runIds } : null),
    [scenario, overrides.size, request, runIds],
  );
  const [debounced] = useDebouncedValue(scenario, RECOMPUTE_DEBOUNCE_MILLISECONDS);
  const [debouncedBaseline] = useDebouncedValue(baselineBody, RECOMPUTE_DEBOUNCE_MILLISECONDS);
  const plan = useScenarioPlan(debounced);
  const baseline = useScenarioPlan(debouncedBaseline);

  return (
    <Stack gap="md">
      <Group justify="space-between" align="end">
        <Title order={2}>{savedName ?? "Capacity planner"}</Title>
        <Group gap="sm">
          {savedId && savedName && (
            <Allowed action="runs.write">
              <DeleteScenarioButton id={savedId} name={savedName} />
            </Allowed>
          )}
          <OpenSaved />
        </Group>
      </Group>
      <PageIntro docs="guides/planner">
        How many servers or replicas your traffic needs, worked out from analysed runs and your SLOs.
      </PageIntro>
      {savedNote && <Text c="dimmed">{savedNote}</Text>}
      <Grid gap="xl">
        <Grid.Col span={{ base: 12, md: 4 }}>
          <PlanInputs request={request} onRequest={setRequest} runIds={runIds} onRunIds={setRunIds} />
        </Grid.Col>
        <Grid.Col span={{ base: 12, md: 8 }}>
          <Stack gap="xl">
            {scenario === null ? (
              <WhatToChoose request={request} runIds={runIds} />
            ) : plan.isError ? (
              <Alert color="red" title="servtuner could not plan this">
                {plan.error.message}
              </Alert>
            ) : plan.data === undefined ? (
              <Loader size="sm" aria-label="Planning" />
            ) : (
              <>
                <PlanResults
                  plan={plan.data}
                  baseline={overrides.size > 0 ? baseline.data : undefined}
                  stale={plan.isFetching}
                />
                <CalculationTree nodes={plan.data.derivation.nodes} overrides={overrides} onOverrides={setOverrides} />
              </>
            )}
            {scenario && <SaveScenario scenario={scenario} defaultName={savedName} />}
          </Stack>
        </Grid.Col>
      </Grid>
    </Stack>
  );
}

/** What the plan still needs, and a start: the newest analysed runs, one click each. */
function WhatToChoose({ request, runIds }: { request: PlanRequest; runIds: string[] }) {
  const missing = [
    runIds.length === 0 && "an analysed run (Configurations)",
    !(request.peak_rps > 0) && "a peak RPS above zero",
    Object.keys(request.slos ?? {}).length === 0 && "at least one SLO",
  ].filter(Boolean);
  return (
    <Stack gap="sm">
      <Text>To see a plan, choose {missing.join(", ")}.</Text>
      {runIds.length === 0 && <StartingRuns />}
    </Stack>
  );
}

function StartingRuns() {
  const runs = useRuns({ status: "succeeded", limit: STARTING_RUNS * 4 });
  const analysed = (runs.data ?? []).filter((run) => run.slo_max_rps != null);
  // A router's or API's run is planned per replica, so it must have counted them: its metrics then hold RPS per
  // replica. A run whose metrics can't be read is offered: the plan says what it lacks.
  const scaling = analysed.filter((run) => scalesOut(run.target_type)).map((run) => run.id);
  const metrics = useRunComparison(scaling);
  if (awaitsAnswer(runs) || (scaling.length > 0 && awaitsAnswer(metrics))) return null;
  const perReplica = metrics.data?.metrics.find((row) => row.stage === "run" && row.metric === "rps_per_replica");
  const isPlannable = (run: (typeof analysed)[number]) =>
    !scalesOut(run.target_type) ||
    !metrics.data ||
    metrics.data.unindexed_run_ids.includes(run.id) ||
    perReplica?.values[scaling.indexOf(run.id)] != null;
  const plannable = analysed.filter(isPlannable).slice(0, STARTING_RUNS);
  if (analysed.length === 0)
    return (
      <Text size="sm" c="dimmed">
        No run has an SLO-max yet: run a benchmark first (
        <Anchor component={Link} to="/runs/new" size="sm">
          New run
        </Anchor>
        ).
      </Text>
    );
  if (plannable.length === 0)
    return (
      <Text size="sm" c="dimmed">
        No recent run can be planned: servtuner counted no replicas in them. It counts a router&apos;s or API&apos;s
        when the run names its Kubernetes workload (target.workload).
      </Text>
    );
  return (
    <Stack gap={4}>
      <Text size="sm" c="dimmed">
        Start from a recent run:
      </Text>
      {plannable.map((run) => (
        <Anchor key={run.id} component={Link} to={`/planner?runs=${encodeURIComponent(run.id)}`} size="sm">
          {run.name} (SLO-max {formatNumber(run.slo_max_rps ?? 0, 3)} RPS)
        </Anchor>
      ))}
    </Stack>
  );
}

function OpenSaved() {
  const scenarios = useScenarios();
  const navigate = useNavigate();
  const data = (scenarios.data ?? []).map((scenario) => ({ value: scenario.id, label: scenario.name }));
  if (data.length === 0) return null;
  return (
    <Select
      aria-label="Open a saved scenario"
      placeholder="Open a saved scenario"
      data={data}
      searchable
      w={280}
      onChange={(id) => id && navigate(`/planner/${id}`)}
    />
  );
}

function SaveScenario({ scenario, defaultName }: { scenario: PlanCreate; defaultName?: string }) {
  const [name, setName] = useState(defaultName ?? "");
  const [note, setNote] = useState("");
  const save = useSaveScenario();
  const navigate = useNavigate();
  const gate = useGate("runs.write");
  return (
    <Stack gap="xs">
      <Title order={4}>Save scenario</Title>
      <Group align="end">
        <TextInput label="Name" value={name} onChange={(e) => setName(e.currentTarget.value)} w={240} />
        <TextInput label="Note" value={note} onChange={(e) => setNote(e.currentTarget.value)} style={{ flex: 1 }} />
        <Button
          disabled={gate.disabled || !name.trim()}
          title={gate.title ?? (name.trim() ? undefined : "Name it first")}
          loading={save.isPending}
          onClick={() =>
            save.mutate(
              { name, note: note || undefined, scenario },
              { onSuccess: (saved) => navigate(`/planner/${saved.id}`) },
            )
          }
        >
          Save scenario
        </Button>
      </Group>
      {save.isError && (
        <Text size="sm" c="red" role="alert">
          {save.error.message}
        </Text>
      )}
    </Stack>
  );
}

/** Delete a saved scenario: only its inputs go, since its plan is recomputed from the runs. */
function DeleteScenarioButton({ id, name }: { id: string; name: string }) {
  const remove = useDeleteScenario(id);
  const navigate = useNavigate();
  return (
    <>
      <ConfirmButton
        label="Delete scenario"
        title={`Delete ${name}?`}
        message="Its saved inputs go; the runs it plans from are kept."
        confirmLabel="Delete"
        isPending={remove.isPending}
        onConfirm={() => remove.mutate(undefined, { onSuccess: () => navigate("/planner") })}
      />
      {remove.isError && <QueryError title="Could not delete the scenario" error={remove.error} />}
    </>
  );
}
