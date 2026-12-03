import { Anchor, Stack, Table, Text, Title } from "@mantine/core";
import type { AnalysisResult } from "../../../api/types";
import { TABLE_MIN_WIDTH } from "../../../components/layout";
import { formatNumber, formatSeconds } from "../../../components/format";
import { DOCS_BASE } from "../../../components/PageIntro";

type Stage = AnalysisResult["stages"][number];
type Sources = NonNullable<Stage["prompt_token_sources"]>;
type Fit = NonNullable<AnalysisResult["kv_cache_fit"]>;

// Shares to three significant figures, so a row's parts add up to what they split (12.5% = 10% + 2.5%).
function share(fraction: number | null | undefined): string {
  return fraction == null ? "–" : `${formatNumber(fraction * 100, 3)}%`;
}

// The guide that explains these numbers.
const LMCACHE_GUIDE = `${DOCS_BASE}/guides/targets/lmcache/`;

/**
 * What the server's own counters say about each stage, beside the client's numbers: where prompt tokens came
 * from, where mean end-to-end time went, and the reused KV cache against the caches that could hold it. Each
 * part shows only when analysis.json has it (vLLM; a KV offload layer for its columns).
 */
export function StageBreakdown({ analysis }: { analysis: AnalysisResult }) {
  // LMCache's transfer speeds stand on their own: a vLLM without the by-source counter still has them.
  const sourced = analysis.stages.filter((stage) => stage.prompt_token_sources || stage.kv_offload_transfer);
  const split = analysis.stages.filter((stage) => stage.response_time_split);
  const fit = analysis.kv_cache_fit;
  if (sourced.length === 0 && split.length === 0 && !fit) return null;
  return (
    <Stack gap="xl">
      {sourced.length > 0 && <TokenSources stages={sourced} run={analysis.prompt_token_sources ?? undefined} />}
      {split.length > 0 && <TimeSplit stages={split} />}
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
        <Anchor href={`${LMCACHE_GUIDE}#where-prompt-tokens-came-from`} target="_blank" rel="noreferrer" size="xs">
          Learn more
        </Anchor>
      </Text>
    </Stack>
  );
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

function signedSeconds(seconds: number): string {
  return seconds < 0 ? `−${formatSeconds(-seconds)}` : formatSeconds(seconds);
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
