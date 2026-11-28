import { Alert, Text } from "@mantine/core";
import type { ReactNode } from "react";
import { useRunDocument } from "../../../api/hooks";
import type { RunStatus } from "../../../api/types";
import { hasNoCompletedRequests, qualityReason } from "../runData";

/**
 * A chart tab's content, or one line saying why there is nothing to chart: a run whose stages
 * completed no request has only empty axes to show. Reads the analysis query the page shares.
 */
export function RunDataGate({
  runId,
  status,
  children,
}: {
  runId: string;
  status: RunStatus | undefined;
  children: ReactNode;
}) {
  const analysis = useRunDocument("getAnalysis", runId, status);
  if (!hasNoCompletedRequests(analysis.data)) return <>{children}</>;
  const reason = qualityReason(analysis.data);
  return (
    <Alert variant="light" color="gray" title="Nothing to chart">
      <Text size="sm">No stage completed requests, so there is nothing to chart{reason ? `: ${reason}` : "."}</Text>
    </Alert>
  );
}

/** A chart tab's label, dimmed when the run has nothing to chart. */
export function ChartTabLabel({
  runId,
  status,
  label,
}: {
  runId: string;
  status: RunStatus | undefined;
  label: string;
}) {
  const analysis = useRunDocument("getAnalysis", runId, status);
  return hasNoCompletedRequests(analysis.data) ? (
    <Text span c="dimmed" inherit>
      {label}
    </Text>
  ) : (
    <>{label}</>
  );
}
