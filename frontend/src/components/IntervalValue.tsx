import { Text, Tooltip } from "@mantine/core";
import type { GroupDifference, BootstrapInterval } from "../api/types";
import { formatSeconds, formatSecondsRange, formatSigned, formatSignedRange } from "./format";

/**
 * A statistic with its 95% interval: a bootstrap one, or for a difference of
 * two groups' means one from batch means. Too few samples renders as
 * "n/a (n=…)" with the reason on hover, never as a number. A difference is
 * signed, as are its interval's ends, and its samples are the smaller group's.
 */
/** What a group difference's batch-means interval leaves out. */
export const TREND_CAVEAT =
  "The interval allows for neighbouring requests moving together, not for latency that rises through the stage while the cached share drifts.";
/** What the bootstrap interval of analyses before analyzer 1.47.0 leaves out. */
export const INDEPENDENCE_CAVEAT =
  "The interval treats the stage's requests as independent, so under load it is narrower than the truth.";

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
  const label = !difference
    ? `95% interval from ${interval.samples} samples`
    : "batches" in interval && interval.batches != null
      ? `95% interval from ${interval.batches} batches of neighbouring requests; the smaller group has ${interval.samples} requests. ${TREND_CAVEAT}`
      : // An analysis from before analyzer 1.47.0: a bootstrap over the requests.
        `95% interval; the smaller group has ${interval.samples} requests. ${INDEPENDENCE_CAVEAT}`;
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
