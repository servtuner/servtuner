import { TABLE_MIN_WIDTH } from "../../components/layout";
import { Table, Text } from "@mantine/core";
import type { AnalysisResult, RunDetail } from "../../api/types";
import { formatNumber } from "../../components/format";
import { IntervalValue } from "../../components/IntervalValue";

type Summary = NonNullable<RunDetail["summary"]>;

function formatSeconds(seconds: number | null | undefined): string {
  return seconds === null || seconds === undefined ? "n/a" : `${seconds.toFixed(3)} s`;
}

function validity(stage: { is_valid: boolean; is_client_bound?: boolean | null; is_excluded?: boolean | null }) {
  return [
    stage.is_valid ? "valid" : "invalid",
    stage.is_client_bound && "client-bound",
    stage.is_excluded && "excluded",
  ]
    .filter(Boolean)
    .join(", ");
}

/**
 * The stages, with their validity next to the numbers it qualifies (frontend/CLAUDE.md). An analysed run's
 * come from analysis.json: percentiles with their intervals, and validity from its quality checks. Until
 * then, bench's early summary.json, which carries rates and counts but no percentiles.
 */
export function StageSummaryTable({ summary, analysis }: { summary: Summary; analysis?: AnalysisResult | null }) {
  const quality = new Map((analysis?.quality.stages ?? []).map((stage) => [stage.stage_index, stage]));
  const rows = analysis
    ? analysis.stages.map((stage) => {
        const checked = quality.get(stage.stage_index);
        return {
          index: stage.stage_index,
          offered: stage.offered_rps,
          achieved: stage.achieved_rps,
          requests: stage.requests,
          errors: stage.errors,
          ttft: <IntervalValue interval={stage.ttft?.p95_seconds} />,
          e2e: <IntervalValue interval={stage.e2e?.p95_seconds} />,
          validity: checked ? validity(checked) : "–",
        };
      })
    : summary.stages.map((stage) => ({
        index: stage.stage_index,
        offered: stage.offered_rps,
        achieved: stage.achieved_rps,
        requests: stage.requests,
        errors: stage.errors,
        ttft: formatSeconds(stage.ttft_p95_seconds),
        e2e: formatSeconds(stage.e2e_p95_seconds),
        validity: validity(stage),
      }));
  return (
    <>
      {/* bench's summary leaves this out until it judges SLOs; the verdict above has the analysed answer. */}
      {!analysis && summary.max_sustainable_rps != null && (
        <Text size="sm">Max sustainable RPS: {summary.max_sustainable_rps} req/s</Text>
      )}
      <Table.ScrollContainer minWidth={TABLE_MIN_WIDTH}>
        <Table>
          <Table.Thead>
            <Table.Tr>
              <Table.Th>Stage</Table.Th>
              <Table.Th>Offered (req/s)</Table.Th>
              <Table.Th>Achieved (req/s)</Table.Th>
              <Table.Th>Requests</Table.Th>
              <Table.Th>Errors</Table.Th>
              <Table.Th>p95 TTFT (client)</Table.Th>
              <Table.Th>p95 E2E (client)</Table.Th>
              <Table.Th>Validity</Table.Th>
            </Table.Tr>
          </Table.Thead>
          <Table.Tbody>
            {rows.map((row) => (
              <Table.Tr key={row.index}>
                <Table.Td>{row.index}</Table.Td>
                <Table.Td>{formatNumber(row.offered, 3)}</Table.Td>
                <Table.Td>{formatNumber(row.achieved, 3)}</Table.Td>
                <Table.Td>{row.requests}</Table.Td>
                <Table.Td>{row.errors ?? "–"}</Table.Td>
                <Table.Td>{row.ttft}</Table.Td>
                <Table.Td>{row.e2e}</Table.Td>
                <Table.Td>{row.validity}</Table.Td>
              </Table.Tr>
            ))}
          </Table.Tbody>
        </Table>
      </Table.ScrollContainer>
    </>
  );
}
