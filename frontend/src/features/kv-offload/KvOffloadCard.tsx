import { Anchor, Code, Paper, Stack, Table, Text } from "@mantine/core";
import { LMCACHE_PLACEMENT_LABEL, type LMCachePlacement } from "../../api/kvOffload";
import type { components } from "../../api/schema";
import type { TargetCheckView } from "../../api/types";
import { DOCS_BASE } from "../../components/PageIntro";

type KvOffloadServer = components["schemas"]["KvOffloadServer"];
type KvConnector = components["schemas"]["KvConnector"];

const BYTES_PER_GB = 2 ** 30; // LMCache's GB is 2^30 bytes, as the form, its sizes and the check's message use it

/** GB as the check writes it: three significant digits, whole GB from 100. */
function formatGb(bytes: number): string {
  const gb = bytes / BYTES_PER_GB;
  return gb >= 100 ? gb.toFixed(0) : String(Number(gb.toPrecision(3)));
}

function memoryTierText(tier: NonNullable<KvOffloadServer["memory_tier"]>): string {
  const used =
    tier.used_bytes != null && tier.capacity_bytes > 0
      ? `, ${Math.round((100 * tier.used_bytes) / tier.capacity_bytes)}% used`
      : "";
  return `${tier.backend ?? "memory"}, ${formatGb(tier.capacity_bytes)} GB${used}`;
}

function engineText(engine: NonNullable<KvOffloadServer["engines"]>[number]): string {
  const parts = [engine.model];
  if (engine.kv_bytes_per_token != null) parts.push(`${engine.kv_bytes_per_token} KV bytes per token`);
  parts.push(`world size ${engine.world_size ?? 1}`);
  if (engine.gpu_blocks != null && engine.tokens_per_block != null)
    parts.push(`${engine.gpu_blocks} GPU blocks × ${engine.tokens_per_block} tokens`);
  return parts.join(", ");
}

/**
 * What a KV offload layer's frontend reported (LMCache's /version, /status and /config), with
 * the connector vLLM names when a run's arguments give it, or why the frontend was not read; and
 * where it ran beside vLLM, when the snapshot found it or the RunSpec stated it.
 */
export function KvOffloadCard({
  server,
  connector,
  absentReason,
  placement,
}: {
  server?: KvOffloadServer | null;
  connector?: KvConnector | null;
  absentReason?: string | null;
  placement?: LMCachePlacement | null;
}) {
  const rows: [string, React.ReactNode][] = [];
  if (placement) rows.push(["Placement", LMCACHE_PLACEMENT_LABEL[placement]]);
  if (server) {
    rows.push(["Version", server.version]);
    if (server.transfer_mode) rows.push(["Transfer mode", server.transfer_mode]);
    if (server.chunk_size_tokens != null) rows.push(["Chunk size", `${server.chunk_size_tokens} tokens`]);
    if (server.eviction_policy) rows.push(["Eviction policy", server.eviction_policy]);
    if (server.memory_tier) rows.push(["Memory tier", memoryTierText(server.memory_tier)]);
    if (server.storage_tiers?.length) rows.push(["Storage tiers", server.storage_tiers.join(", ")]);
    for (const engine of server.engines ?? []) rows.push(["Engine", engineText(engine)]);
  }
  if (connector) {
    rows.push([
      "Connector",
      <>
        <Code>{connector.name}</Code>
        {connector.endpoint && <> to {connector.endpoint}</>}
        {connector.module_path ? <> from {connector.module_path}</> : " (vLLM's vendored copy)"}
      </>,
    ]);
  }
  return (
    <Paper withBorder p="md" radius="sm" maw={900} aria-label="KV offload">
      <Stack gap="xs">
        <Text fw={600}>KV offload: LMCache</Text>
        {rows.length > 0 && (
          <Table variant="vertical" withTableBorder>
            <Table.Tbody>
              {rows.map(([label, value], index) => (
                <Table.Tr key={`${label}-${index}`}>
                  <Table.Th w={160}>{label}</Table.Th>
                  <Table.Td>{value}</Table.Td>
                </Table.Tr>
              ))}
            </Table.Tbody>
          </Table>
        )}
        {!server && absentReason && (
          <Text size="sm" c="dimmed">
            The frontend was not read: {absentReason}
          </Text>
        )}
        <Text size="xs" c="dimmed">
          <Anchor
            href={`${DOCS_BASE}/guides/targets/lmcache/#what-servtuner-reads`}
            target="_blank"
            rel="noreferrer"
            size="xs"
          >
            Learn more
          </Anchor>
        </Text>
      </Stack>
    </Paper>
  );
}

/**
 * The card from a check's read of the frontend; after a check that did not read it, the kv_offload
 * step's own message; otherwise, what brings one.
 */
export function CheckedKvOffload({
  view,
  waiting,
  placement,
}: {
  view?: TargetCheckView | null;
  waiting: string;
  placement?: LMCachePlacement | null;
}) {
  if (view?.result.kv_offload) return <KvOffloadCard server={view.result.kv_offload} placement={placement} />;
  return (
    <Text size="sm" c="dimmed">
      {/* A check from before kv_offload was set has no such step: it never tried, so say what brings one. */}
      {view?.result.checks.find((step) => step.name === "kv_offload")?.message ?? waiting}
    </Text>
  );
}
