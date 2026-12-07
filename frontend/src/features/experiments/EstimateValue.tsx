import { Text, Tooltip } from "@mantine/core";
import type { ObjectiveName } from "../../api/types";
import { estimateHow, formatObjective, type Estimate } from "./objectives";

/**
 * An objective estimate: the value with its 95% interval and how it was
 * found. Unavailable is said with the reason, never shown as zero.
 */
export function EstimateValue({ objective, estimate }: { objective: ObjectiveName; estimate: Estimate | undefined }) {
  if (estimate == null)
    return (
      <Text span c="dimmed">
        –
      </Text>
    );
  if (estimate.value == null) return <Unavailable reason={estimate.unavailable_reason} />;
  return (
    <Tooltip label={estimateHow(estimate)} multiline w={300}>
      <span>
        {estimate.is_lower_bound ? "≥ " : estimate.is_upper_bound ? "≤ " : ""}
        {formatObjective(objective, estimate.value)}{" "}
        <Text span size="xs" c="dimmed">
          {estimate.ci_low != null && estimate.ci_high != null
            ? `${formatObjective(objective, estimate.ci_low)}–${formatObjective(objective, estimate.ci_high)}`
            : "single run"}
        </Text>
      </span>
    </Tooltip>
  );
}

/** A value bench could not compute: "unavailable", with its reason on hover. */
export function Unavailable({ reason }: { reason: string | null | undefined }) {
  return (
    <Tooltip label={reason ?? "Unavailable"} multiline w={320}>
      {/* The size of the cell around it, as a value beside it has. */}
      <Text span c="dimmed" fz="inherit">
        unavailable
      </Text>
    </Tooltip>
  );
}
