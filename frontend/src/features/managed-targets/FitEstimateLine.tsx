import { Anchor, Collapse, List, Stack, Text } from "@mantine/core";
import { useMemo, useState } from "react";
import { useDebouncedValue } from "@mantine/hooks";
import { useQuery } from "@tanstack/react-query";
import { useCan } from "../../api/auth";
import { useApiClient, useKnobsByName } from "../../api/hooks";
import type { FitEstimate } from "../../api/types";
import { formatBytes } from "../../components/format";
import { estimateRequest } from "./estimate";
import type { FormState } from "./form";
import { isPermanentError } from "../../api/queryClient";

// Wait for typing to stop before reading the model: each read fetches its files' headers.
const ESTIMATE_DEBOUNCE_MILLISECONDS = 600;
// A model's files rarely change, but a repository or a token can: read again after a while.
const ESTIMATE_STALE_MILLISECONDS = 10 * 60 * 1000;

/** One line under the model: its weights, the least GPU memory it needs, and whether that fits;
 * on Kubernetes, also whether the container's memory fits a node.
 * A warning, never a block: the first boot is the measurement. */
export function FitEstimateLine({ state, memoryTierGb }: { state: FormState; memoryTierGb?: number }) {
  const client = useApiClient();
  // The estimate is for adding a server (targets.write): other roles would only get a refusal.
  const canEstimate = useCan("targets.write");
  const { catalog } = useKnobsByName(state.server);
  // The same object until something changes: a new one on every render would start the wait again after each.
  const wanted = useMemo(() => estimateRequest(state, catalog, memoryTierGb), [state, catalog, memoryTierGb]);
  const [request] = useDebouncedValue(wanted, ESTIMATE_DEBOUNCE_MILLISECONDS);
  const estimate = useQuery({
    queryKey: ["managed-target-estimate", request],
    enabled: request !== null && canEstimate,
    queryFn: () => client.estimateManagedTarget(request!),
    retry: false,
    staleTime: ESTIMATE_STALE_MILLISECONDS,
  });
  if (!canEstimate || request === null || estimate.isPending) return null;
  if (estimate.isLoadingError || (estimate.isError && isPermanentError(estimate.error)))
    return (
      <Text size="sm" c="dimmed">
        No estimate: {estimate.error.message}
      </Text>
    );
  return <EstimateText estimate={estimate.data} cache={state.placement === "kubernetes" ? state.fields.cache : null} />;
}

function EstimateText({ estimate, cache }: { estimate: FitEstimate; cache: string | null }) {
  const [isOpen, setIsOpen] = useState(false);
  if (!estimate.readable)
    return (
      <Stack gap={2} aria-label="Fit estimate">
        <Text size="sm" c="dimmed">
          No estimate: {estimate.reason} The first boot measures it.
        </Text>
        <MemoryVerdict estimate={estimate} />
      </Stack>
    );
  const used = estimate.gpus_used ?? 1;
  const gpus = `${used} GPU${used === 1 ? "" : "s"}`;
  const request = estimate.context_tokens ? ` and one ${estimate.context_tokens.toLocaleString()}-token request` : "";
  const where =
    estimate.gpu_memory_bytes != null
      ? `${gpus} with ${formatBytes(estimate.gpu_memory_bytes)} (${estimate.gpu_memory_source})`
      : null;
  // The last line of the basis says why when it does not fit.
  const why = estimate.basis?.[estimate.basis.length - 1];
  return (
    <Stack gap={2} aria-label="Fit estimate">
      <Text size="sm">
        Estimate: weights {formatBytes(estimate.weights_bytes)}. It needs at least{" "}
        {formatBytes(estimate.gpu_memory_needed_bytes)} of GPU memory on {gpus} for the weights{request}, plus the
        server&apos;s own overhead.
        {where &&
          estimate.verdict === "fits" &&
          ` Fits ${where}, leaving ${formatBytes(estimate.spare_bytes)} for that overhead and more requests.`}
      </Text>
      {estimate.is_tight && (
        <Text size="sm" c="orange.8">
          Tight: that is less than vLLM itself used{used > 1 ? " on each GPU" : ""} on the smallest models measured, so
          the first boot will tell.
        </Text>
      )}
      {estimate.verdict === "does_not_fit" && (
        <Text size="sm" c="orange.8">
          Does not fit{where ? ` ${where}` : ""}: {why}
        </Text>
      )}
      {estimate.verdict === "may_not_fit" && (
        <Text size="sm" c="orange.8">
          May not fit{where ? ` ${where}` : ""}: {why}
        </Text>
      )}
      <MemoryVerdict estimate={estimate} />
      {(estimate.basis?.length ?? 0) > 0 && (
        <>
          <Anchor component="button" type="button" size="xs" onClick={() => setIsOpen((open) => !open)}>
            {isOpen ? "Hide how this is worked out" : "How this is worked out"}
          </Anchor>
          <Collapse expanded={isOpen}>
            <List size="xs" c="dimmed" spacing={2}>
              {estimate.basis!.map((line) => (
                <List.Item key={line}>{line}</List.Item>
              ))}
            </List>
          </Collapse>
        </>
      )}
      {cache && estimate.minimum_cache && cacheIsTooSmall(cache, estimate.minimum_cache) && (
        <Text size="sm" c="orange.8">
          The model cache ({cache}) can&apos;t hold the model&apos;s files: make it at least {estimate.minimum_cache}.
        </Text>
      )}
    </Stack>
  );
}

/** Whether the container's memory fits a node: a warning when it does not, or may not. */
function MemoryVerdict({ estimate }: { estimate: FitEstimate }) {
  if (estimate.memory_verdict !== "does_not_fit" && estimate.memory_verdict !== "may_not_fit") return null;
  return (
    <Text size="sm" c="orange.8">
      Memory {estimate.memory_verdict === "does_not_fit" ? "does not fit" : "may not fit"}: {estimate.memory_reason}
    </Text>
  );
}

// The units a Kubernetes quantity is written in, binary and decimal, in bytes.
const QUANTITY_UNITS: Record<string, number> = {
  Ki: 2 ** 10,
  Mi: 2 ** 20,
  Gi: 2 ** 30,
  Ti: 2 ** 40,
  k: 1e3,
  M: 1e6,
  G: 1e9,
  T: 1e12,
};

/** Whether a cache size is below what the model's files need; a size not understood is not judged. */
function cacheIsTooSmall(cache: string, minimum: string): boolean {
  const bytes = (quantity: string) => {
    const match = /^(\d+(?:\.\d+)?)(Ki|Mi|Gi|Ti|k|M|G|T)$/.exec(quantity.trim());
    return match ? Number(match[1]) * QUANTITY_UNITS[match[2]!]! : null;
  };
  const [size, least] = [bytes(cache), bytes(minimum)];
  return size !== null && least !== null && size < least;
}
