import { Anchor, Button, Group, Paper, Stack, Text } from "@mantine/core";
import { Link } from "react-router";
import { useListedManagedTarget, useRunDocument } from "../../api/hooks";
import { idFromLabel, MANAGED_TARGET_RUN_LABEL } from "../../api/labels";
import { hasNoUsableResult } from "../../api/runStatus";
import type { AnalysisResult, Recommendations, RunDetail } from "../../api/types";
import { formatNumber } from "../../components/format";
import { SLO_NAMES, noSloMaxReason, setsNoSlo, type SloMax } from "./sloText";
import { Allowed } from "../auth/Allowed";
import { recommendationValue } from "./tabs/recommendationValue";
import { subjectName } from "./subjectName";

type Recommendation = Recommendations["recommendations"][number];

const ACTIVE = new Set(["pending", "launching", "running", "collecting"]);

/**
 * The run's answer, first: how much load it held within its SLOs (its SLO-max RPS and the two
 * stages that bracket it), or why there is no answer yet.
 */
export function Verdict({ run }: { run: RunDetail }) {
  const analysis = useRunDocument("getAnalysis", run.id, run.status);
  const sloMax = analysis.data?.capacity.slo_max;
  return (
    <Paper withBorder p="md" radius="sm">
      {run.status === "awaiting_config" ? (
        <Text>Not started: it waits for the change it tests, and the answer appears here once it has run.</Text>
      ) : run.waits_for ? (
        <Text>
          Waiting for{" "}
          <Anchor component={Link} to={`/runs/${run.waits_for.id}`}>
            {run.waits_for.name}
          </Anchor>{" "}
          to finish: both send load to the same server, and would measure each other.
        </Text>
      ) : ACTIVE.has(run.status) ? (
        <Text>Still running{run.phase ? ` (${run.phase})` : ""}: the answer appears here when it finishes.</Text>
      ) : run.status !== "succeeded" ? (
        <Text>
          {run.status === "cancelled" ? "Cancelled" : "Failed"}
          {run.failure_message && run.failure_message !== run.status
            ? `: ${run.failure_message}`
            : ", so there is no answer."}
          {run.exit_code != null &&
            !run.failure_message?.includes(`exit code ${run.exit_code}`) &&
            ` (exit code ${run.exit_code})`}
        </Text>
      ) : sloMax ? (
        <Stack gap={4}>
          <Group gap="xs" align="baseline">
            <Text fz={32} fw={700} style={{ fontVariantNumeric: "tabular-nums" }}>
              {formatNumber(sloMax.rps, 3)} RPS
            </Text>
            <Text c="dimmed">the most load it held within its SLOs</Text>
          </Group>
          <Text size="sm">{bracket(sloMax, analysis.data?.stages ?? [])}</Text>
        </Stack>
      ) : analysis.isPending ? (
        <Text c="dimmed">Reading the analysis…</Text>
      ) : analysis.data && setsNoSlo(analysis.data) ? (
        <Text>This run sets no SLO, so there is no SLO-max: set one to learn how much load the target holds.</Text>
      ) : (
        <Text>
          No stage held every SLO, so there is no SLO-max
          {/* A run with no usable result already says why, above the tabs. */}
          {analysis.data && !hasNoUsableResult(run.status, run.quality_grade)
            ? `: ${noSloMaxReason(analysis.data)}`
            : "."}
        </Text>
      )}
    </Paper>
  );
}

/** "Stage 3 (60 RPS) met every SLO; stage 4 (80 RPS) missed TTFT p95." */
function bracket(sloMax: SloMax, stages: AnalysisResult["stages"]): string {
  const rate = (index: number) => {
    const offered = stages.find((stage) => stage.stage_index === index)?.offered_rps;
    return offered == null ? "" : ` (${formatNumber(offered, 3)} RPS)`;
  };
  const held = `Stage ${sloMax.valid_stage_index}${rate(sloMax.valid_stage_index)} met every SLO`;
  if (sloMax.failed_stage_index == null)
    return `${held} and was the heaviest stage: a heavier one would find the limit.`;
  const missed = sloMax.limiting_slo ? SLO_NAMES[sloMax.limiting_slo] : "an SLO";
  return `${held}; stage ${sloMax.failed_stage_index}${rate(sloMax.failed_stage_index)} missed ${missed}.`;
}

/** The recommendation to read first: an urgent one, else the first. */
export function TopRecommendation({ run }: { run: RunDetail }) {
  const document = useRunDocument("getRecommendations", run.id, run.status);
  const all = document.data?.recommendations ?? [];
  const top = all.find((recommendation) => recommendation.is_urgent) ?? all[0];
  if (!top) return null;
  return (
    <Group gap="xs" align="baseline">
      <Text size="sm" fw={600}>
        {top.is_urgent ? `Urgent (${top.confidence} confidence):` : "Top recommendation:"}
      </Text>
      <Text size="sm">{describe(top)}</Text>
      <Anchor component={Link} to={`/runs/${run.id}?tab=recommendations`} size="sm">
        {all.length > 1 ? `All ${all.length} recommendations` : "Details"}
      </Anchor>
    </Group>
  );
}

function describe(recommendation: Recommendation): string {
  // Advice with no value to set (a direction to explore) reads as its first sentence of advice, never "–".
  if (recommendation.recommended == null) {
    const advice = recommendation.caveats[0] ?? recommendation.evidence[0]?.text;
    return advice
      ? `${subjectName(recommendation.subject.name)}: ${String(advice)}`
      : subjectName(recommendation.subject.name);
  }
  const to = recommendationValue(recommendation.recommended, recommendation.unit);
  if (recommendation.current == null) return `${subjectName(recommendation.subject.name)} ${to}`;
  const from = recommendationValue(recommendation.current, recommendation.unit === "bytes" ? "bytes" : null);
  return `${subjectName(recommendation.subject.name)} from ${from} to ${to}`;
}

/**
 * What to do next with the answer: compare it, or tune the server it measured. No planning link: servtuner
 * deploys on a single server, and the planner sizes replicas.
 */
export function NextActions({ run }: { run: RunDetail }) {
  const managedId = idFromLabel(run.labels[MANAGED_TARGET_RUN_LABEL]);
  return (
    <Group gap="xs">
      {run.experiment ? (
        <Button component={Link} to={`/experiments/${encodeURIComponent(run.experiment)}`} variant="default" size="xs">
          Compare in {run.experiment}
        </Button>
      ) : (
        <Button component={Link} to="/runs" variant="default" size="xs">
          Compare with other runs
        </Button>
      )}
      {managedId && <TuneServer managedId={managedId} />}
    </Group>
  );
}

/** Left out once the server is deleted: there is nothing left to tune. */
function TuneServer({ managedId }: { managedId: string }) {
  const { isDeleted } = useListedManagedTarget(managedId);
  if (isDeleted) return null;
  return (
    <Allowed action="tuning.write">
      <Button component={Link} to={`/tuning/new?target=${encodeURIComponent(managedId)}`} variant="default" size="xs">
        Tune this server
      </Button>
    </Allowed>
  );
}
