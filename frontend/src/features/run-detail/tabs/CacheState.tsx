import { List, Stack, Text, Title } from "@mantine/core";
import { useRunDocument } from "../../../api/hooks";
import { failedToLoad } from "../../../api/queryClient";
import type { AnalysisResult, RunStatus } from "../../../api/types";
import { DocsLink } from "../../../components/PageIntro";

/**
 * What bench recorded about the cache the stages ran against: how priming went, the stages it excluded because
 * the cache was still filling, and how a conversation's slots lined up. Findings only: a check bench did not
 * record says nothing, so no line never means a check passed. It reads its own documents, so the Resources tab
 * (which shares ServerPanels) fetches neither.
 */
export function CacheState({
  runId,
  status,
  analysis,
}: {
  runId: string;
  status: RunStatus | undefined;
  analysis: AnalysisResult;
}) {
  const phases = useRunDocument("getPhases", runId, status);
  const environment = useRunDocument("getEnvironment", runId, status);
  const fit = analysis.kv_cache_fit;
  const lines: string[] = [];

  const prime = phases.data?.prime;
  if (prime) {
    lines.push(primingLine(prime.primed, prime.groups));
  } else if (phases.data && fit) {
    // Nothing about a cold cache: warmup may have filled it.
    lines.push("Not primed.");
  }

  for (const stage of analysis.quality.stages) {
    const issue = stage.issues?.find((candidate) => candidate.code === "cache_not_steady");
    if (issue) lines.push(`Stage ${stage.stage_index} excluded: ${issue.message}.`);
  }

  // Only from an environment that loaded: no recorded layout means aligned, but a failed or missing
  // environment.json says nothing (and nothing flashes while it loads).
  if (fit?.reuse === "conversation" && environment.data) {
    lines.push(
      environment.data.workload?.conversation_layout === "staggered"
        ? "Conversations staggered: slots are at mixed depths."
        : "Conversations aligned (before staggering): the hit share swings within each stage.",
    );
  }

  // A failed read is said, not skipped: silence here would read as "nothing to report".
  // Only for a run that reuses KV cache, where priming matters; and as the other tabs judge a failure, so a failed
  // background refresh keeps the priming line it loaded instead.
  const phasesFailed = fit != null && failedToLoad(phases);
  if (lines.length === 0 && !phasesFailed) return null;
  return (
    <Stack gap="xs">
      <Title order={4}>Cache state</Title>
      {lines.length > 0 && (
        <List size="sm">
          {lines.map((line) => (
            <List.Item key={line}>{line}</List.Item>
          ))}
        </List>
      )}
      {phasesFailed && (
        <Text size="sm" c="dimmed">
          Could not load how priming went: {phases.error?.message}
        </Text>
      )}
      <Text size="xs" c="dimmed">
        <DocsLink path="concepts/workloads/#measuring-a-cache" />
      </Text>
    </Stack>
  );
}

function primingLine(primed: number, groups: number): string {
  if (primed === groups) return `Primed: ${primed} of ${groups} requests answered before stage 0.`;
  if (primed === 0) return `Priming failed: 0 of ${groups} requests answered. The cache was cold for stage 0.`;
  return `Primed partly: ${primed} of ${groups} requests answered. The rest of the cache was cold for stage 0.`;
}
