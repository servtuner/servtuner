import { Alert, List, Text } from "@mantine/core";
import { hasNoUsableResult, NO_USABLE_RESULT, type QualityGrade } from "../../api/runStatus";
import { plural } from "../../components/format";
import type { AnalysisResult, RunStatus } from "../../api/types";
import { qualityIssueLines, qualityReason } from "./runData";

/**
 * Why the run's grade is not good, under its title: the reason it measured nothing usable, or
 * the issues that make a degraded run's measurements less certain. A good run shows nothing. Past the
 * Overview (isBrief) a degraded run's issues are one line: they are listed there.
 */
export function QualityNotice({
  status,
  grade,
  analysis,
  isBrief,
}: {
  status: RunStatus;
  grade: QualityGrade | null | undefined;
  analysis: AnalysisResult | null | undefined;
  isBrief: boolean;
}) {
  if (hasNoUsableResult(status, grade)) {
    const reason = qualityReason(analysis);
    return (
      <Text c="orange.8" size="sm">
        {NO_USABLE_RESULT}
        {reason ? `: ${reason}` : ": no stage gave a usable measurement."}
      </Text>
    );
  }
  const lines = grade === "degraded" ? qualityIssueLines(analysis) : [];
  if (lines.length === 0) return null;
  if (isBrief)
    return (
      <Text c="orange.8" size="sm">
        Degraded: some measurements are less certain ({plural(lines.length, "issue")}, on the Overview tab)
      </Text>
    );
  return (
    <Alert variant="light" color="yellow" title="Degraded: some measurements are less certain">
      <List size="sm" spacing={2}>
        {lines.map((line) => (
          <List.Item key={line}>{line}</List.Item>
        ))}
      </List>
    </Alert>
  );
}
