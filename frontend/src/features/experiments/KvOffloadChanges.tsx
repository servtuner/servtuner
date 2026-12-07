import { Alert, Paper, SimpleGrid, Stack, Table, Text, Title, Tooltip } from "@mantine/core";
import type { components } from "../../api/schema";
import type { Comparison } from "../../api/types";
import { distinctDigits, formatNumber, formatSeconds, formatSigned, plural } from "../../components/format";
import { DocsLink, LMCACHE_GUIDE } from "../../components/PageIntro";
import { KnobValues } from "../knobs/KnobValues";
import { Unavailable } from "./EstimateValue";

type KvOffloadChange = components["schemas"]["KvOffloadChange"];
type ChangeInterval = components["schemas"]["ChangeInterval"];
type PairedDifference = components["schemas"]["PairedDifference"];

// How each unit writes a change's magnitude: times in ms or s as everywhere, rates to three significant figures by
// default; an interval asks for more when its ends would read alike.
const UNITS = {
  seconds: (seconds: number, digits = 3) => formatSeconds(seconds, digits),
  rps: (rps: number, digits = 3) => `${formatNumber(rps, digits)} RPS`,
};
type Unit = keyof typeof UNITS;

// A change always shows its direction: "+40 RPS", "−375 ms".
function signed(value: number, unit: Unit, digits?: number): string {
  return formatSigned(value, (magnitude) => UNITS[unit](magnitude, digits), { plus: true });
}

// An interval of changes, each end signed, as it may cross zero: "−755 ms to +5.34 ms", with the figures its ends
// need to differ ("−373.4 ms to −372.9 ms"); null when it has no width, as the value alone says it all.
function signedRange(low: number, high: number, unit: Unit): string | null {
  if (low === high) return null;
  const digits = distinctDigits(low, high, (value, digits) => signed(value, unit, digits), 3);
  return `${signed(low, unit, digits)} to ${signed(high, unit, digits)}`;
}

/**
 * What each LMCache configuration changed against its baseline, the same knobs without a KV offload layer: where
 * the mean end-to-end change came from, the paired per-request change, and the change in SLO-max rate. Shown only
 * when bench's comparison has such changes.
 */
export function KvOffloadChanges({ comparison }: { comparison: Comparison }) {
  const changes = comparison.kv_offload_changes;
  if (!changes?.length) return null;
  return (
    <Stack gap="xs">
      <Title order={4}>With and without KV offload</Title>
      {comparison.workload_reuses_kv_cache === false && (
        <Alert variant="light" color="gray" title="This workload reuses no KV cache">
          LMCache can serve no prompt token here, so these changes are what it costs. The same pair on a workload that
          reuses cache gives its benefit.
        </Alert>
      )}
      <SimpleGrid cols={{ base: 1, lg: 2 }}>
        {changes.map((change) => (
          <ChangeBlock key={change.configuration_id} comparison={comparison} change={change} />
        ))}
      </SimpleGrid>
      <Stack gap={2}>
        <Text size="xs" c="dimmed">
          Each pair is measured on its runs with the same load steps, the steps most of them used; runs with other
          steps, such as a tuning session&apos;s probe and screening runs, are left out. End-to-end and its parts are
          means at the highest stage where every one of those runs met its SLOs, the configuration&apos;s minus its
          baseline&apos;s, with a 95% interval when each has two runs or more. Past capacity, response times grow with
          the backlog for as long as a stage runs; without SLOs the stage is the highest valid one, which may be past
          capacity. The parts add up to the end-to-end change. Negative is faster with LMCache.
        </Text>
        <Text size="xs" c="dimmed">
          Paired by request compares requests of the same shape at that stage. Its interval leaves out the variation
          from one run to the next.
        </Text>
        <Text size="xs" c="dimmed">
          For the SLO-max rate, positive is more capacity with LMCache. It is a bound when a run on one side held its
          SLOs at every stage. <DocsLink path={`${LMCACHE_GUIDE}#compare-runs-with-and-without-it`} />
        </Text>
      </Stack>
    </Stack>
  );
}

function ChangeBlock({ comparison, change }: { comparison: Comparison; change: KvOffloadChange }) {
  const rows: [string, React.ReactNode][] = [
    ["End-to-end", <ChangeValue change={change.e2e} unit="seconds" />],
    ["Queue", <ChangeValue change={change.queue} unit="seconds" />],
    ["Prefill", <ChangeValue change={change.prefill} unit="seconds" />],
    ["Decode", <ChangeValue change={change.decode} unit="seconds" />],
    ["Other", <ChangeValue change={change.other} unit="seconds" />],
    ["TTFT, paired by request", <PairedValue paired={change.paired_ttft} />],
    ["End-to-end, paired by request", <PairedValue paired={change.paired_e2e} />],
    ["SLO-max rate", <ChangeValue change={change.slo_max_rps} unit="rps" />],
  ];
  return (
    <Paper withBorder p="md" radius="sm" role="group" aria-label={`KV offload change of ${change.configuration_id}`}>
      <Stack gap="xs">
        <Text size="sm" fw={600}>
          <ConfigurationName comparison={comparison} id={change.configuration_id} /> against{" "}
          <ConfigurationName comparison={comparison} id={change.baseline_configuration_id} />
        </Text>
        <MeasuredOn change={change} />
        <Table verticalSpacing={4} style={{ fontVariantNumeric: "tabular-nums" }}>
          <Table.Thead>
            <Table.Tr>
              <Table.Th>Measure</Table.Th>
              <Table.Th>Change with LMCache</Table.Th>
            </Table.Tr>
          </Table.Thead>
          <Table.Tbody>
            {rows.map(([label, value]) => (
              <Table.Tr key={label}>
                <Table.Td>{label}</Table.Td>
                <Table.Td>{value}</Table.Td>
              </Table.Tr>
            ))}
          </Table.Tbody>
        </Table>
      </Stack>
    </Paper>
  );
}

// Which runs and stage the change was measured on: the highest stage where every run met its SLOs, or the highest
// valid one for runs without SLOs (and in a comparison from before bench judged them); the run ids on hover. Without
// such a stage there are runs alone. A comparison from before bench recorded the runs has none, and says nothing.
function MeasuredOn({ change }: { change: KvOffloadChange }) {
  const { run_ids: runs, baseline_run_ids: baseline, reference_stage_index: stage, offered_rps: offered } = change;
  if (!runs || !baseline) return null;
  const judged = change.slos_judged === true;
  const on = `${plural(runs.length, "run")} against ${baseline.length} with the same load steps`;
  const ids = `Runs ${runs.join(", ")} against ${baseline.join(", ")}.`;
  const unmeasured = " An SLO that could not be measured, with too few requests, counts as missed.";
  return (
    <Tooltip label={judged ? ids + unmeasured : ids} multiline w={300}>
      <Text size="xs" c="dimmed">
        {stage != null && offered != null
          ? `At stage ${stage}, ${UNITS.rps(offered)} offered, ${judged ? "the highest where every run met its SLOs" : "the highest valid in every run"}, on ${on}`
          : `On ${on}; no stage ${judged ? "where every run met its SLOs" : "valid in every run"}`}
      </Text>
    </Tooltip>
  );
}

// A configuration's varied knobs, only those it has (a baseline has no LMCache settings), then its id dimmed.
function ConfigurationName({ comparison, id }: { comparison: Comparison; id: string }) {
  const configuration = comparison.configurations.find((candidate) => candidate.id === id);
  return (
    <>
      {configuration && (
        <>
          <KnobValues
            knobs={configuration.knobs}
            names={comparison.varied_knobs.filter((name) => name in configuration.knobs)}
          />{" "}
        </>
      )}
      <Text span size="xs" c="dimmed" fw={400}>
        {id}
      </Text>
    </>
  );
}

/**
 * A change between two configurations' means: signed, with its Welch interval from repeats, "single run" without
 * one, or a bound with no interval, as a bound's far end means nothing. How it was found is on hover.
 */
function ChangeValue({ change, unit }: { change: ChangeInterval; unit: Unit }) {
  if (change.value == null) return <Unavailable reason={change.unavailable_reason} />;
  // A bound shows no interval, even from repeats, so its tooltip names none. Some run on that side never failed its
  // SLOs, which makes its rate, and so the change, only a bound.
  const bound = change.is_lower_bound
    ? " A lower bound: a run with LMCache held its SLOs at every stage."
    : change.is_upper_bound
      ? " An upper bound: a run without it held its SLOs at every stage."
      : "";
  const runs = `${plural(change.samples, "run")} against ${change.baseline_samples}`;
  const interval = bound ? "" : change.method === "repeats" ? ", Welch 95% interval" : ": no interval";
  const how = `${change.method === "repeats" ? `Mean of ${runs}` : runs}${interval}.`;
  const value = signed(change.value, unit);
  // An interval with no width adds nothing to its value.
  const detail =
    change.ci_low != null && change.ci_high != null ? signedRange(change.ci_low, change.ci_high, unit) : "single run";
  return (
    <Tooltip label={how + bound} multiline w={300}>
      <span>
        {change.is_lower_bound ? (
          `at least ${value}`
        ) : change.is_upper_bound ? (
          `at most ${value}`
        ) : (
          <>
            {value}
            {detail && (
              <>
                {" "}
                <Text span size="xs" c="dimmed">
                  {detail}
                </Text>
              </>
            )}
          </>
        )}
      </span>
    </Tooltip>
  );
}

/**
 * The mean per-request change over requests both sides sent, with its interval and how many pairs. The interval is
 * from batch means, as neighbouring requests share the server's queues; a comparison from before bench used them has
 * a Student t interval over the pairs, and no batch count.
 */
function PairedValue({ paired }: { paired: PairedDifference }) {
  if (paired.value == null || paired.ci_low == null || paired.ci_high == null)
    return <Unavailable reason={paired.unavailable_reason} />;
  return (
    <Tooltip
      label={`Mean difference over ${plural(paired.pairs, "pair")} of requests, ${
        paired.batches == null
          ? "Student t 95% interval."
          : `95% interval from ${paired.batches} batch means in schedule order.`
      }`}
      multiline
      w={300}
    >
      <span>
        {signed(paired.value, "seconds")}{" "}
        <Text span size="xs" c="dimmed">
          {[signedRange(paired.ci_low, paired.ci_high, "seconds"), plural(paired.pairs, "pair")]
            .filter(Boolean)
            .join(", ")}
        </Text>
      </span>
    </Tooltip>
  );
}
