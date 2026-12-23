import { Alert, Anchor, Badge, Button, Group, Loader, Stack, Table, Text, Title } from "@mantine/core";
import { ManagedTargetLink } from "../managed-targets/ManagedTargetLink";
import { Link, useParams } from "react-router";
import { useGate } from "../../api/auth";
import { useTuningSession, useTuningSessionActions } from "../../api/hooks";
import type { ObjectiveName, TuningSession } from "../../api/types";
import { LoadError } from "../../components/LoadError";
import { PresetName } from "../../components/PresetName";
import { formatNumber, formatSeconds, plural } from "../../components/format";
import { QueryError } from "../../components/QueryError";
import { TimeValue } from "../../components/TimeValue";
import { STATUS_BADGE, describeStep, isActive, isWithoutOffload, type Proposed, type Step } from "./session";
import { KnobValues } from "../knobs/KnobValues";
import { OBJECTIVE_LABELS } from "../experiments/objectives";
import { AnswerCard, type Progress, type Recommendation } from "./AnswerCard";
import { ConfirmButton } from "../../components/ConfirmButton";
import { isPermanentError } from "../../api/queryClient";

// The widths below which the session's tables scroll sideways inside their box (pixels): the
// Steps table's reasons need room to read; the Pareto table is four short columns.
const STEPS_TABLE_MIN_WIDTH = 720;
const PARETO_TABLE_MIN_WIDTH = 480;

type HistoryEntry = {
  action: string;
  config_id: string;
  knobs: Record<string, unknown>;
  rationale?: { kind?: string; text?: string };
  run_ids?: string[];
  boot_result?: { outcome: string; c_kv?: number; reason?: string };
};

/** One tuning session: what it is doing, what it tried, and the command line it recommends. */
export function SessionPage() {
  const { sessionId = "" } = useParams();
  const session = useTuningSession(sessionId);
  if (session.isPending) return <Loader size="sm" aria-label="Loading the session" />;
  if (session.isLoadingError || (session.isError && isPermanentError(session.error)))
    return <LoadError title="Could not load the session" error={session.error} to="/tuning" back="Back to Tuning" />;
  return (
    <Stack>
      {session.isRefetchError && (
        <QueryError title="Could not refresh the session: showing it as last loaded" error={session.error} />
      )}
      <SessionView session={session.data} />
    </Stack>
  );
}

function SessionView({ session }: { session: TuningSession }) {
  const actions = useTuningSessionActions(session.id);
  const gate = useGate("tuning.write"); // approve and cancel
  const outcome = (session.outcome ?? {}) as {
    reason?: string;
    outcome?: string;
    recommendation?: Recommendation;
    pareto?: ParetoConfiguration[];
    comparison?: { objective: string };
    pareto_error?: string;
    progress?: Progress;
  };
  const history = session.history as HistoryEntry[];
  const step = session.step as Step | null | undefined;
  return (
    <Stack gap="md">
      <Anchor component={Link} to="/tuning" size="sm">
        Tuning
      </Anchor>
      <Group justify="space-between">
        <Group gap="sm">
          <Title order={2}>{session.experiment}</Title>
          <Badge variant="light" color={STATUS_BADGE[session.status].color}>
            {STATUS_BADGE[session.status].label}
          </Badge>
          <PresetName preset={session.request.preset} />
        </Group>
        <Group>
          {session.status === "awaiting_approval" && (
            <Button onClick={() => actions.approve.mutate()} loading={actions.approve.isPending} {...gate}>
              Run this step
            </Button>
          )}
          {isActive(session) && (
            <ConfirmButton
              label="Cancel session"
              title={`Cancel ${session.experiment}?`}
              message="servtuner stops its current step and frees the server. Finished steps and their runs are kept, and it gives no recommendation."
              confirmLabel="Cancel session"
              isPending={actions.cancel.isPending}
              gate={gate}
              onConfirm={() => actions.cancel.mutate()}
            />
          )}
        </Group>
      </Group>
      <Text size="sm">
        Tunes <ManagedTargetLink targetId={session.managed_target_id} keptName={session.managed_target_name} />.{" "}
        {isActive(session) ? describeStep(step) : STATUS_BADGE[session.status].label}. {session.runs_started} of{" "}
        {session.request.budget.max_runs} runs used. Started <TimeValue timestamp={session.created_at} />.{" "}
        {/* The experiment exists once the first run has started (its row comes with the run). */}
        {session.runs_started > 0 ? (
          <Anchor component={Link} to={`/experiments/${encodeURIComponent(session.experiment)}`}>
            Its experiment
          </Anchor>
        ) : isActive(session) ? (
          "Its experiment appears with the first run."
        ) : (
          "No run started, so it has no experiment."
        )}
      </Text>
      {session.status === "awaiting_approval" && step?.proposed && <ProposedStep proposed={step.proposed} />}
      {outcome.recommendation && (
        <AnswerCard
          recommendation={outcome.recommendation}
          experiment={session.experiment}
          progress={outcome.progress}
          // The api refuses a deploy while the session holds the target (backlog U1).
          deployTo={isActive(session) ? undefined : session.managed_target_id}
        />
      )}
      {(outcome.pareto || outcome.pareto_error) && (
        <ParetoCard
          pareto={outcome.pareto ?? []}
          objective={outcome.comparison?.objective}
          error={outcome.pareto_error}
          experiment={session.experiment}
        />
      )}
      {/* A cancelled session's reason is just "cancelled": the badge already says it. */}
      {!outcome.recommendation && outcome.reason && outcome.reason !== session.status && (
        <Alert
          color={session.status === "failed" ? "red" : "gray"}
          title={session.status === "failed" ? "The session failed" : "Ended"}
        >
          {outcome.reason}
        </Alert>
      )}
      <Title order={4}>Steps</Title>
      {history.length === 0 ? (
        <Text size="sm" c="dimmed">
          {!isActive(session) && session.runs_started > 0 ? (
            <>
              No step finished. The run it started is in{" "}
              <Anchor component={Link} to={`/experiments/${encodeURIComponent(session.experiment)}`}>
                its experiment
              </Anchor>
              .
            </>
          ) : (
            "No step finished yet."
          )}
        </Text>
      ) : (
        // Wider than a phone: it scrolls sideways inside its box, never the page.
        <Table.ScrollContainer minWidth={STEPS_TABLE_MIN_WIDTH}>
          <Table verticalSpacing={6}>
            <Table.Thead>
              <Table.Tr>
                <Table.Th>Configuration</Table.Th>
                <Table.Th>Knobs</Table.Th>
                <Table.Th>Why</Table.Th>
                <Table.Th>Result</Table.Th>
              </Table.Tr>
            </Table.Thead>
            <Table.Tbody>
              {history.map((entry, index) => (
                <Table.Tr key={index}>
                  <Table.Td ff="monospace">{entry.config_id}</Table.Td>
                  <Table.Td fz="xs">
                    {isWithoutOffload(entry.knobs) && (
                      <Badge
                        size="xs"
                        variant="light"
                        color="gray"
                        mr={6}
                        title="The same vLLM without LMCache: what the offloaded configurations are measured against"
                      >
                        No-offload baseline
                      </Badge>
                    )}
                    <KnobValues knobs={entry.knobs} />
                  </Table.Td>
                  <Table.Td fz="sm">{entry.rationale?.text ?? entry.rationale?.kind ?? "–"}</Table.Td>
                  <Table.Td fz="sm">{resultOf(entry)}</Table.Td>
                </Table.Tr>
              ))}
            </Table.Tbody>
          </Table>
        </Table.ScrollContainer>
      )}
    </Stack>
  );
}

function resultOf(entry: HistoryEntry): string {
  const boot = entry.boot_result;
  if (boot?.outcome === "infeasible") {
    // It booted when it has runs: they are what failed, and the reason says so.
    const what = entry.run_ids?.length ? "Ruled out" : "Did not boot";
    return `${what}: ${boot.reason ?? "no reason recorded"}`;
  }
  if (boot?.outcome === "feasible") return `Boots; the KV cache holds about ${Math.floor(boot.c_kv ?? 0)} requests`;
  if (entry.run_ids?.length) return `${entry.run_ids.length} run${entry.run_ids.length === 1 ? "" : "s"}`;
  return "–";
}

/** The managed server a session tunes, by name, linked to its page (its id while it loads). */

type ParetoConfiguration = {
  knobs: Record<string, unknown>;
  run_ids: string[];
  objective_value?: number | null;
  ttft_p95_seconds?: number | null;
};

/** The session's Pareto set: no configuration beats these on both the objective and p95 TTFT. */
function ParetoCard({
  pareto,
  objective,
  error,
  experiment,
}: {
  pareto: ParetoConfiguration[];
  objective: string | undefined;
  error: string | undefined;
  experiment: string;
}) {
  const label = objective ? (OBJECTIVE_LABELS[objective as ObjectiveName] ?? objective) : "the objective";
  const fullComparison = (
    <Anchor component={Link} to={`/experiments/${encodeURIComponent(experiment)}`}>
      the full comparison
    </Anchor>
  );
  return (
    <Stack gap="xs">
      <Title order={4}>Pareto set</Title>
      {error ? (
        <Text size="sm" c="dimmed">
          No comparison of this session&apos;s runs ({error}); its experiment page can run one.
        </Text>
      ) : pareto.length === 0 ? (
        // The comparison places configurations only when every one has both figures: the objective,
        // and a p95 TTFT at the highest stage valid in every run. A figure can be missing, or no
        // run kept a usable stage at all; the outcome does not say which.
        <Text size="sm" c="dimmed">
          No Pareto set: the configurations cannot all be placed on both {label} and p95 TTFT at a stage valid in every
          run (a figure is missing, or no run kept a usable stage); see {fullComparison}.
        </Text>
      ) : (
        <>
          <Text size="sm" c="dimmed">
            No other configuration was better on both {label} and p95 TTFT; see {fullComparison}.
          </Text>
          <Table.ScrollContainer minWidth={PARETO_TABLE_MIN_WIDTH}>
            <Table maw={900} verticalSpacing={6}>
              <Table.Thead>
                <Table.Tr>
                  <Table.Th>Knobs</Table.Th>
                  <Table.Th>{objective ? label : "Objective"}</Table.Th>
                  <Table.Th>p95 TTFT</Table.Th>
                  <Table.Th>Runs</Table.Th>
                </Table.Tr>
              </Table.Thead>
              <Table.Tbody>
                {pareto.map((configuration) => (
                  <Table.Tr key={configuration.run_ids.join(",")}>
                    <Table.Td>
                      <KnobValues knobs={configuration.knobs} />
                    </Table.Td>
                    <Table.Td>{formatNumber(configuration.objective_value)}</Table.Td>
                    <Table.Td>{formatSeconds(configuration.ttft_p95_seconds)}</Table.Td>
                    <Table.Td>{configuration.run_ids.length}</Table.Td>
                  </Table.Tr>
                ))}
              </Table.Tbody>
            </Table>
          </Table.ScrollContainer>
        </>
      )}
    </Stack>
  );
}

/** What Run this step would do: the configuration's knobs, its ladder and repeats, and why. */
function ProposedStep({ proposed }: { proposed: Proposed }) {
  const rates = proposed.ladder?.rps ?? [];
  return (
    <Alert variant="light" color="yellow" title={`Proposed: ${proposed.config_id ?? "the next configuration"}`}>
      <Stack gap={6}>
        {proposed.rationale?.text && <Text size="sm">{proposed.rationale.text}</Text>}
        {proposed.knobs && (
          <Text size="sm">
            Knobs: <KnobValues knobs={proposed.knobs} />
          </Text>
        )}
        <Text size="sm">
          {proposed.action === "boot_probe"
            ? "A boot probe: it deploys the configuration with no load and checks it starts."
            : `${plural(proposed.repeats ?? 1, "run")} of the ${proposed.ladder?.kind} ladder: ${rates
                .map((rate) => formatNumber(rate, 3))
                .join(", ")} RPS.`}
        </Text>
      </Stack>
    </Alert>
  );
}
