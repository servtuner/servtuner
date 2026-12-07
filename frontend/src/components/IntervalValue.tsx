import { Text, Tooltip } from "@mantine/core";
import type { GroupDifference, BootstrapInterval } from "../api/types";
import { formatSeconds, formatSecondsRange, formatSigned, formatSignedRange } from "./format";

/**
 * A statistic with its 95% interval: a bootstrap one, or for a difference of
 * two groups' means one from batch means. Too few samples renders as
 * "n/a (n=…)" with the reason on hover, never as a number. A difference is
 * signed, as are its interval's ends, and its samples are the smaller group's.
 */
export function IntervalValue(
  props:
    | { interval: BootstrapInterval | null | undefined; difference?: false }
    | { interval: GroupDifference | null | undefined; difference: true },
) {
  const { interval, difference } = props;
  if (interval == null)
    return (
      <Text span c="dimmed">
        –
      </Text>
    );
  if (interval.value == null || interval.ci_low == null || interval.ci_high == null) {
    return (
      <Tooltip label={interval.insufficient_samples_reason ?? "Too few samples"} multiline w={280}>
        <Text span c="dimmed">
          n/a (n={interval.samples})
        </Text>
      </Tooltip>
    );
  }
  const value = difference
    ? formatSigned(interval.value, formatSeconds, { plus: true })
    : formatSeconds(interval.value);
  const range = difference
    ? formatSignedRange(interval.ci_low, interval.ci_high, formatSeconds)
    : formatSecondsRange(interval.ci_low, interval.ci_high);
  // Batches are absent from analyses made before the difference's interval came from batch means.
  const batches =
    "batches" in interval && interval.batches != null
      ? ` from ${interval.batches} batches of neighbouring requests`
      : "";
  const label = difference
    ? `95% interval${batches}; the smaller group has ${interval.samples} requests.`
    : `95% interval from ${interval.samples} samples`;
  return (
    <Tooltip label={label} multiline w={difference ? 300 : undefined}>
      <span>
        {value}{" "}
        <Text span size="xs" c="dimmed">
          {range}
        </Text>
      </span>
    </Tooltip>
  );
}
