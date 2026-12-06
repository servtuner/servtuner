import { Anchor, List, Stack, Text, Title } from "@mantine/core";
import { useRunDocument } from "../../../api/hooks";
import type { AnalysisResult, RunStatus } from "../../../api/types";
import { DOCS_BASE } from "../../../components/PageIntro";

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
    lines.push(
      prime.primed === prime.groups
        ? `Primed: ${prime.primed} of ${prime.groups} requests answered before stage 0.`
        : `Primed partly: ${prime.primed} of ${prime.groups} requests answered. The rest of the cache was cold for stage 0.`,
    );
  } else if (phases.data && fit) {
    // Nothing about a cold cache: warmup may have filled it.
    lines.push("Not primed.");
  }

  for (const stage of analysis.quality.stages) {
    const issue = stage.issues?.find((candidate) => candidate.code === "cache_not_steady");
    if (issue) lines.push(`Stage ${stage.stage_index} excluded: ${issue.message}.`);
  }

  // Only once the environment has settled, so "aligned" never flashes while it loads.
  if (fit?.reuse === "conversation" && !environment.isPending) {
    lines.push(
      environment.data?.workload?.conversation_layout === "staggered"
        ? "Conversations staggered: slots are at mixed depths."
        : "Conversations aligned (before staggering): the hit share swings within each stage.",
    );
  }

  if (lines.length === 0) return null;
  return (
    <Stack gap="xs">
      <Title order={4}>Cache state</Title>
      <List size="sm">
        {lines.map((line) => (
          <List.Item key={line}>{line}</List.Item>
        ))}
      </List>
      <Text size="xs" c="dimmed">
        <Anchor href={`${DOCS_BASE}/concepts/workloads/#measuring-a-cache`} target="_blank" rel="noreferrer" size="xs">
          Learn more
        </Anchor>
      </Text>
    </Stack>
  );
}
