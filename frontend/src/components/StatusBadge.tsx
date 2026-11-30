import { Badge, Tooltip } from "@mantine/core";
import { hasNoUsableResult, NO_USABLE_RESULT, type QualityGrade, RUN_STATUS_META } from "../api/runStatus";
import type { RunStatus } from "../api/types";

/**
 * A run's status. A run can succeed (bench finished) and still measure nothing usable: its quality
 * grade then shows as "No usable result", with the reason on hover when the caller knows it.
 */
export function StatusBadge({
  status,
  grade,
  reason,
}: {
  status: RunStatus;
  grade?: QualityGrade | null;
  reason?: string;
}) {
  if (hasNoUsableResult(status, grade))
    return (
      <Tooltip label={reason ?? "Open the run to see why"} multiline maw={360} withArrow>
        <Badge color="orange" miw="max-content">
          {NO_USABLE_RESULT}
        </Badge>
      </Tooltip>
    );
  const { label, color } = RUN_STATUS_META[status];
  // A badge keeps its words: in a narrow table cell it would otherwise shrink to an ellipsis.
  return (
    <Badge color={color} miw="max-content">
      {label}
    </Badge>
  );
}
