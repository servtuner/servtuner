import { Anchor, Stack, Table, Text, Title, Tooltip } from "@mantine/core";
import type { AnalysisResult } from "../../../api/types";
import { TABLE_MIN_WIDTH } from "../../../components/layout";
import { formatNumber, formatSeconds, formatWhole } from "../../../components/format";
import { DOCS_BASE } from "../../../components/PageIntro";

type Stage = AnalysisResult["stages"][number];
type Sources = NonNullable<Stage["prompt_token_sources"]>;
type Fit = NonNullable<AnalysisResult["kv_cache_fit"]>;
type CachedShareGroup = NonNullable<Stage["latency_by_cached_share"]>[number];

// Shares to three significant figures, so a row's parts add up to what they split (12.5% = 10% + 2.5%).
function share(fraction: number | null | undefined): string {
  return fraction == null ? "–" : `${formatNumber(fraction * 100, 3)}%`;
}

// The guide that explains these numbers.
const LMCACHE_GUIDE = `${DOCS_BASE}/guides/targets/lmcache/`;

/**
 * What the server's own counters say about each stage, beside the client's numbers: where prompt tokens came
 * from, mean response time by how much of a prompt was cached, where mean end-to-end time went, prefill speed
 * against LMCache's load speed, and the reused KV cache against the caches that could hold it. Each part shows
 * only when analysis.json has it (vLLM; a KV offload layer for its columns and the speeds).
 */
export function StageBreakdown({ analysis }: { analysis: AnalysisResult }) {
  // LMCache's transfer speeds stand on their own: a vLLM without the by-source counter still has them.
  const sourced = analysis.stages.filter((stage) => stage.prompt_token_sources || stage.kv_offload_transfer);
  const shared = analysis.stages.filter((stage) => stage.latency_by_cached_share?.length);
  const split = analysis.stages.filter((stage) => stage.response_time_split);
  // Prefill speed alone (a vLLM without LMCache) has nothing to stand against, so speeds need a load speed.
  const loads = analysis.stages.some((stage) => stage.kv_offload_transfer?.load_tokens_per_second != null);
  const speeds = loads
    ? analysis.stages.filter(
        (stage) =>
          stage.response_time_split?.prefill_tokens_per_second != null ||
          stage.kv_offload_transfer?.load_tokens_per_second != null,
      )
    : [];
  const fit = analysis.kv_cache_fit;
  if (sourced.length === 0 && shared.length === 0 && split.length === 0 && speeds.length === 0 && !fit) return null;
  return (
    <Stack gap="xl">
      {sourced.length > 0 && <TokenSources stages={sourced} run={analysis.prompt_token_sources ?? undefined} />}
      {shared.length > 0 && <CachedShare stages={shared} />}
      {split.length > 0 && <TimeSplit stages={split} />}
      {speeds.length > 0 && <Speeds stages={speeds} />}
      {fit && <CacheFit fit={fit} />}
    </Stack>
  );
}

function TokenSources({ stages, run }: { stages: Stage[]; run?: Sources }) {
  const offloaded = [...stages.map((stage) => stage.prompt_token_sources), run].some(
    (sources) => sources && sources.kv_offload_share > 0,
  );
  const hasTiers = [...stages.map((stage) => stage.prompt_token_sources), run].some(
    (sources) => sources?.kv_offload_memory_share != null,
  );
  const hasTransfer = stages.some((stage) => stage.kv_offload_transfer);
  const row = (label: string, sources: Sources | null | undefined, stage?: Stage) => (
    <Table.Tr key={label}>
      <Table.Td>{label}</Table.Td>
      <Table.Td>{formatNumber(sources?.prompt_tokens)}</Table.Td>
      <Table.Td>{share(sources?.recomputed_share)}</Table.Td>
      <Table.Td>{share(sources?.gpu_cache_share)}</Table.Td>
      {offloaded && <Table.Td>{share(sources?.kv_offload_share)}</Table.Td>}
      {offloaded && hasTiers && (
        <Table.Td>
          {sources?.kv_offload_memory_share == null
            ? "–"
            : `${share(sources.kv_offload_memory_share)} / ${share(sources.kv_offload_storage_share)}`}
        </Table.Td>
      )}
      {hasTransfer && (
        <Table.Td>
          {stage?.kv_offload_transfer
            ? `${formatNumber(stage.kv_offload_transfer.store_mean_gb_per_second, 3)} / ${formatNumber(stage.kv_offload_transfer.load_mean_gb_per_second, 3)}`
            : "–"}
        </Table.Td>
      )}
    </Table.Tr>
  );
  return (
    <Stack gap="xs">
      <Title order={4}>Where prompt tokens came from</Title>
      <Table.ScrollContainer minWidth={TABLE_MIN_WIDTH}>
        <Table striped>
          <Table.Thead>
            <Table.Tr>
              <Table.Th>Stage</Table.Th>
              <Table.Th>Prompt tokens</Table.Th>
              <Table.Th>Prefilled on the GPU</Table.Th>
              <Table.Th>vLLM&apos;s prefix cache</Table.Th>
              {offloaded && <Table.Th>KV offload</Table.Th>}
              {offloaded && hasTiers && <Table.Th>Memory / storage tier</Table.Th>}
              {/* LMCache stores before it serves anything, so its speeds show on a cold cache too. */}
              {hasTransfer && <Table.Th>LMCache store / load, GB/s</Table.Th>}
            </Table.Tr>
          </Table.Thead>
          <Table.Tbody>
            {/* Stage numbers as the charts' bands and every other table on the page write them. */}
            {stages.map((stage) => row(`Stage ${stage.stage_index}`, stage.prompt_token_sources, stage))}
            {run && row("Run", run)}
          </Table.Tbody>
        </Table>
      </Table.ScrollContainer>
      <Text size="xs" c="dimmed">
        Shares of the prompt tokens vLLM counted by source, inside each stage.
        {hasTiers && " The tier split is a proportion from LMCache's own lookup counters."}
        {hasTransfer && " LMCache's transfer speeds are means of the GB/s it reports per transfer."}{" "}
        <GuideLink section="where-prompt-tokens-came-from" />
      </Text>
    </Stack>
  );
}

type Share = CachedShareGroup["share"];
type Measure = "ttft" | "e2e";

// The groups bench sorts requests into, by the cached part of their prompt, as column names.
const SHARE_LABEL: Record<Share, string> = {
  none: "Miss",
  some: "Partly cached",
  most: "Mostly cached",
};

const MEASURE_LABEL: Record<Measure, string> = { ttft: "TTFT", e2e: "End-to-end" };

function CachedShare({ stages }: { stages: Stage[] }) {
  const groupsOf = (stage: Stage) => stage.latency_by_cached_share!;
  // A prompt under 128 tokens is never partly cached, so many runs have no such group: no empty columns.
  const hasSome = stages.some((stage) => groupsOf(stage).some((group) => group.share === "some"));
  const shares = (Object.keys(SHARE_LABEL) as Share[]).filter((share) => share !== "some" || hasSome);
  const measures = Object.keys(MEASURE_LABEL) as Measure[];
  return (
    <Stack gap="xs">
      <Title order={4}>Response time by cached share</Title>
      <Table.ScrollContainer minWidth={TABLE_MIN_WIDTH}>
        <Table striped>
          <Table.Thead>
            <Table.Tr>
              <Table.Th rowSpan={2}>Stage</Table.Th>
              {measures.map((measure) => (
                <Table.Th key={measure} colSpan={shares.length + 1} scope="colgroup">
                  {MEASURE_LABEL[measure]} (mean)
                </Table.Th>
              ))}
            </Table.Tr>
            <Table.Tr>
              {measures.flatMap((measure) => [
                ...shares.map((share) => <Table.Th key={`${measure}-${share}`}>{SHARE_LABEL[share]}</Table.Th>),
                <Table.Th key={`${measure}-change`}>Change</Table.Th>,
              ])}
            </Table.Tr>
          </Table.Thead>
          <Table.Tbody>
            {stages.map((stage) => {
              const group = (share: Share) => groupsOf(stage).find((each) => each.share === share);
              return (
                <Table.Tr key={stage.stage_index}>
                  <Table.Td>Stage {stage.stage_index}</Table.Td>
                  {measures.flatMap((measure) => [
                    ...shares.map((share) => (
                      <GroupCell key={`${measure}-${share}`} group={group(share)} measure={measure} />
                    )),
                    <Table.Td key={`${measure}-change`}>{change(group("none"), group("most"), measure)}</Table.Td>,
                  ])}
                </Table.Tr>
              );
            })}
          </Table.Tbody>
        </Table>
      </Table.ScrollContainer>
      <Text size="xs" c="dimmed">
        Mean response times, with requests grouped by how much of their prompt the server reported as cached. In a
        conversation, longer prompts are both more cached and slower, so check each group&apos;s prompt length: hover a
        value for its requests and prompt length. A negative change is faster when mostly cached.{" "}
        <GuideLink section="read-the-run-report" />
      </Text>
    </Stack>
  );
}

/** One group's mean, with what the columns leave out on hover. */
function GroupCell({ group, measure }: { group: CachedShareGroup | undefined; measure: Measure }) {
  if (!group) return <Table.Td>–</Table.Td>;
  const label = `${formatNumber(group.requests)} requests, ${formatNumber(group.mean_input_tokens)} prompt tokens (mean), ${formatNumber(group.mean_cached_input_tokens)} cached`;
  return (
    <Table.Td>
      <Tooltip label={label}>
        <span>{formatSeconds(group[measure]?.mean_seconds)}</span>
      </Tooltip>
    </Table.Td>
  );
}

// Mostly cached against a miss in the same stage, negative when faster. The difference of two means already on
// the row, not a summary of raw data.
function change(miss: CachedShareGroup | undefined, most: CachedShareGroup | undefined, measure: Measure): string {
  const from = miss?.[measure]?.mean_seconds;
  const to = most?.[measure]?.mean_seconds;
  return from == null || to == null ? "–" : signedSeconds(to - from, { plus: true });
}

function TimeSplit({ stages }: { stages: Stage[] }) {
  return (
    <Stack gap="xs">
      <Title order={4}>Where end-to-end time went</Title>
      <Table.ScrollContainer minWidth={TABLE_MIN_WIDTH}>
        <Table striped>
          <Table.Thead>
            <Table.Tr>
              <Table.Th>Stage</Table.Th>
              <Table.Th>Mean end-to-end</Table.Th>
              <Table.Th>Queue</Table.Th>
              <Table.Th>Prefill</Table.Th>
              <Table.Th>Decode</Table.Th>
              <Table.Th>Other</Table.Th>
            </Table.Tr>
          </Table.Thead>
          <Table.Tbody>
            {stages.map((stage) => {
              const split = stage.response_time_split!;
              return (
                <Table.Tr key={stage.stage_index}>
                  <Table.Td>Stage {stage.stage_index}</Table.Td>
                  <Table.Td>{formatSeconds(split.e2e_mean_seconds)}</Table.Td>
                  <Table.Td>{formatSeconds(split.queue_mean_seconds)}</Table.Td>
                  <Table.Td>{formatSeconds(split.prefill_mean_seconds)}</Table.Td>
                  <Table.Td>{formatSeconds(split.decode_mean_seconds)}</Table.Td>
                  <Table.Td>{signedSeconds(split.other_mean_seconds)}</Table.Td>
                </Table.Tr>
              );
            })}
          </Table.Tbody>
        </Table>
      </Table.ScrollContainer>
      <Text size="xs" c="dimmed">
        Means, because they add up: the server&apos;s queue, prefill and decode times from its request-phase histograms,
        and other, the rest of the client&apos;s mean (network, tokenization, a router, the HTTP server). Other can be
        slightly negative, as client and server see the stage&apos;s edges differently.
      </Text>
    </Stack>
  );
}

function Speeds({ stages }: { stages: Stage[] }) {
  return (
    <Stack gap="xs">
      <Title order={4}>Prefill against LMCache load</Title>
      <Table.ScrollContainer minWidth={TABLE_MIN_WIDTH}>
        <Table striped>
          <Table.Thead>
            <Table.Tr>
              <Table.Th>Stage</Table.Th>
              <Table.Th>Prefill, tokens/s per request</Table.Th>
              <Table.Th>LMCache load, tokens/s</Table.Th>
              <Table.Th>Saved per 1k tokens, up to</Table.Th>
            </Table.Tr>
          </Table.Thead>
          <Table.Tbody>
            {stages.map((stage) => {
              const saved = stage.kv_offload_transfer?.saved_ms_per_1k_tokens;
              return (
                <Table.Tr key={stage.stage_index}>
                  <Table.Td>Stage {stage.stage_index}</Table.Td>
                  <Table.Td>{formatWhole(stage.response_time_split?.prefill_tokens_per_second)}</Table.Td>
                  <Table.Td>{formatWhole(stage.kv_offload_transfer?.load_tokens_per_second)}</Table.Td>
                  {/* bench reports milliseconds; negative when a load is slower than computing the tokens. */}
                  <Table.Td>{saved == null ? "–" : signedSeconds(saved / 1000)}</Table.Td>
                </Table.Tr>
              );
            })}
          </Table.Tbody>
        </Table>
      </Table.ScrollContainer>
      <Text size="xs" c="dimmed">
        Saved per 1k tokens follows the stage&apos;s prefill speed per request, which falls as load rises, so the stages
        are not a trend in LMCache itself. It is an upper estimate: prefill time in a run that loads can include waiting
        for loads. <GuideLink section="read-the-run-report" />
      </Text>
    </Stack>
  );
}

/** A Learn more link to one section of the LMCache guide. */
function GuideLink({ section }: { section: string }) {
  return (
    <Anchor href={`${LMCACHE_GUIDE}#${section}`} target="_blank" rel="noreferrer" size="xs">
      Learn more
    </Anchor>
  );
}

// A minus on a negative time; plus marks a positive one too, for a change whose direction is the point.
function signedSeconds(seconds: number, { plus = false } = {}): string {
  if (seconds < 0) return `−${formatSeconds(-seconds)}`;
  return plus && seconds > 0 ? `+${formatSeconds(seconds)}` : formatSeconds(seconds);
}

function CacheFit({ fit }: { fit: Fit }) {
  const against = (capacity: number | null | undefined) =>
    capacity
      ? `${formatNumber(capacity)} tokens (the pool is ${formatNumber(fit.reused_pool_tokens / capacity, 3)}× this)`
      : "–";
  return (
    <Stack gap="xs">
      <Title order={4}>Reused KV cache against the caches</Title>
      <Table maw={720}>
        <Table.Tbody>
          <Table.Tr>
            <Table.Td>Reused pool ({fit.reuse === "conversation" ? "conversations" : "shared prefixes"})</Table.Td>
            <Table.Td>{formatNumber(fit.reused_pool_tokens)} tokens</Table.Td>
          </Table.Tr>
          <Table.Tr>
            <Table.Td>GPU KV cache</Table.Td>
            <Table.Td>{against(fit.gpu_kv_capacity_tokens)}</Table.Td>
          </Table.Tr>
          {fit.memory_tier_capacity_tokens != null && (
            <Table.Tr>
              <Table.Td>KV offload memory tier</Table.Td>
              <Table.Td>{against(fit.memory_tier_capacity_tokens)}</Table.Td>
            </Table.Tr>
          )}
        </Table.Tbody>
      </Table>
      <Text size="xs" c="dimmed">
        A cache serves every reuse only when it holds the whole pool: above 1×, it evicts what the workload sends again.
      </Text>
    </Stack>
  );
}
