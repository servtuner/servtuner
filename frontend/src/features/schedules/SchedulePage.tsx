import { LoadError } from "../../components/LoadError";
import { TABLE_MIN_WIDTH } from "../../components/layout";
import { Alert, Anchor, Badge, Button, Group, Loader, Stack, Switch, Table, Text, Title } from "@mantine/core";
import { Link, useNavigate, useParams } from "react-router";
import { useGate } from "../../api/auth";
import { useSchedule, useScheduleActions } from "../../api/hooks";
import type { ScheduleDetail } from "../../api/types";
import { QueryError } from "../../components/QueryError";
import { StatusBadge } from "../../components/StatusBadge";
import { TimeValue } from "../../components/TimeValue";
import { formatNumber, formatPercent } from "../../components/format";
import { VERDICT_META, describeInterval, describeRuns } from "./verdicts";
import { ConfirmButton } from "../../components/ConfirmButton";
import { isPermanentError } from "../../api/queryClient";
import { DocsLink } from "../../components/PageIntro";

export function SchedulePage() {
  const { scheduleId = "" } = useParams();
  const schedule = useSchedule(scheduleId);
  if (schedule.isPending) return <Loader aria-label="Loading the schedule" />;
  if (schedule.isLoadingError || (schedule.isError && isPermanentError(schedule.error)))
    return (
      <LoadError title="Could not load the schedule" error={schedule.error} to="/schedules" back="Back to schedules" />
    );
  return (
    <Stack>
      <Anchor component={Link} to="/schedules" size="sm">
        All schedules
      </Anchor>
      {schedule.isRefetchError && (
        <QueryError title="Could not refresh the schedule: showing it as last loaded" error={schedule.error} />
      )}
      <Schedule schedule={schedule.data} />
    </Stack>
  );
}

function Schedule({ schedule }: { schedule: ScheduleDetail }) {
  const navigate = useNavigate();
  const { update, trigger, remove } = useScheduleActions(schedule.id);
  const gate = useGate("runs.write"); // every change to a schedule
  const latest = schedule.runs.at(-1);
  const isBusy = latest?.verdict === "pending";
  return (
    <Stack>
      <Group justify="space-between" align="start">
        <Stack gap={4}>
          <Group gap="xs" align="baseline">
            <Title order={2}>{schedule.name}</Title>
            <DocsLink path="guides/schedules/" />
          </Group>
          <Text size="sm" c="dimmed">
            {schedule.is_enabled ? (
              <>
                Runs {describeInterval(schedule.every_hours)}; next <TimeValue timestamp={schedule.next_run_at} />.
              </>
            ) : (
              `Paused: it runs ${describeInterval(schedule.every_hours)} once enabled again.`
            )}{" "}
            A drop of more than {formatPercent(schedule.regression_tolerance)} in SLO-max RPS against the baseline is a
            regression.
          </Text>
        </Stack>
        <Group>
          <Switch
            label="Enabled"
            checked={schedule.is_enabled}
            disabled={update.isPending || gate.disabled}
            title={gate.title}
            onChange={(event) => update.mutate({ is_enabled: event.currentTarget.checked })}
          />
          <Button
            variant="default"
            onClick={() => trigger.mutate()}
            loading={trigger.isPending}
            disabled={isBusy || gate.disabled}
            title={gate.title ?? (isBusy ? "Its latest run is not judged yet" : undefined)}
          >
            Run now
          </Button>
          <ConfirmButton
            label="Delete"
            title={`Delete ${schedule.name}?`}
            message="It stops running on its interval, and its baseline and verdicts go. The runs it made are kept."
            confirmLabel="Delete"
            isPending={remove.isPending}
            gate={gate}
            onConfirm={() => remove.mutate(undefined, { onSuccess: () => navigate("/schedules") })}
          />
        </Group>
      </Group>
      {latest?.verdict === "regressed" && (
        <Alert color="red" title="The latest run regressed">
          Its SLO-max is {formatNumber(latest.slo_max_rps, 3)} RPS, {formatPercent(-(latest.change ?? 0))} below the
          baseline's {formatNumber(schedule.baseline_slo_max_rps, 3)} RPS. Compare the two runs' Server tabs for the
          cause.
        </Alert>
      )}
      {(latest?.verdict === "unusable" || latest?.verdict === "failed") && (
        <Alert color="orange" title="The latest run measured nothing">
          {latest.verdict === "failed" ? "It failed or was cancelled" : "No stage gave a usable measurement"}, so it
          could not be judged. Open the run to see why: a target that stopped answering shows here first.
        </Alert>
      )}
      {schedule.last_note && (
        <Alert color="yellow" variant="light">
          {schedule.last_note}
        </Alert>
      )}
      {trigger.isError && <QueryError title="Could not start a run" error={trigger.error} />}
      {update.isError && <QueryError title="Could not change the schedule" error={update.error} />}
      {schedule.runs.length === 0 ? (
        <Text c="dimmed">
          {schedule.is_enabled
            ? "No runs yet: the first is due at the next run time, or start one with Run now."
            : "No runs yet. It is paused: enable it to run on its schedule, or start one with Run now."}
        </Text>
      ) : (
        <>
          <Text size="sm">
            {describeRuns(schedule.runs.map((run) => run.verdict))}{" "}
            {schedule.effective_baseline_run_id
              ? schedule.baseline_run_id
                ? "The baseline is the run it was given."
                : "The baseline is the first run with an SLO-max."
              : "No run has an SLO-max yet, so there is no baseline."}
          </Text>
          <Table.ScrollContainer minWidth={TABLE_MIN_WIDTH}>
            <Table striped verticalSpacing={6} style={{ fontVariantNumeric: "tabular-nums" }}>
              <Table.Thead>
                <Table.Tr>
                  <Table.Th>Run</Table.Th>
                  <Table.Th>Status</Table.Th>
                  <Table.Th>Started</Table.Th>
                  <Table.Th>SLO-max RPS</Table.Th>
                  <Table.Th>Against baseline</Table.Th>
                  <Table.Th>Verdict</Table.Th>
                  <Table.Th />
                </Table.Tr>
              </Table.Thead>
              <Table.Tbody>
                {schedule.runs.map((run) => {
                  const meta = VERDICT_META[run.verdict];
                  return (
                    <Table.Tr key={run.run_id}>
                      <Table.Td>
                        <Anchor component={Link} to={`/runs/${run.run_id}`} ff="monospace" size="sm">
                          {run.run_id}
                        </Anchor>
                      </Table.Td>
                      <Table.Td>
                        <StatusBadge status={run.status} />
                      </Table.Td>
                      <Table.Td>
                        <TimeValue timestamp={run.created_at} />
                      </Table.Td>
                      <Table.Td>{formatNumber(run.slo_max_rps, 3)}</Table.Td>
                      <Table.Td>
                        {run.change == null ? "–" : `${run.change > 0 ? "+" : ""}${formatPercent(run.change)}`}
                      </Table.Td>
                      <Table.Td>
                        <Badge color={meta.color} variant="light">
                          {meta.label}
                        </Badge>
                      </Table.Td>
                      <Table.Td>
                        {run.slo_max_rps != null && run.verdict !== "baseline" && (
                          <Button
                            size="compact-xs"
                            variant="subtle"
                            {...gate}
                            onClick={() => update.mutate({ baseline_run_id: run.run_id })}
                          >
                            Use as baseline
                          </Button>
                        )}
                      </Table.Td>
                    </Table.Tr>
                  );
                })}
              </Table.Tbody>
            </Table>
          </Table.ScrollContainer>
          {latest && schedule.effective_baseline_run_id && latest.run_id !== schedule.effective_baseline_run_id && (
            <Anchor
              component={Link}
              size="sm"
              to={`/compare?runs=${encodeURIComponent(`${schedule.effective_baseline_run_id},${latest.run_id}`)}`}
            >
              Compare the latest run with the baseline
            </Anchor>
          )}
        </>
      )}
    </Stack>
  );
}
