import { Stack, Text } from "@mantine/core";
import { useDebouncedValue } from "@mantine/hooks";
import { useQuery } from "@tanstack/react-query";
import { useApiClient } from "../../api/hooks";
import type { FitEstimate } from "../../api/types";
import { formatBytes } from "../../components/format";
import { estimateRequest } from "./estimate";
import type { FormState } from "./form";

// Wait for typing to stop before reading the model: each read fetches its files' headers.
const ESTIMATE_DEBOUNCE_MILLISECONDS = 600;

/** One line under the model: its weights, the least GPU memory it needs, and whether that fits.
 * A warning, never a block: the first boot is the measurement. */
export function FitEstimateLine({ state }: { state: FormState }) {
  const client = useApiClient();
  const [request] = useDebouncedValue(estimateRequest(state), ESTIMATE_DEBOUNCE_MILLISECONDS);
  const estimate = useQuery({
    queryKey: ["managed-target-estimate", request],
    enabled: request !== null,
    queryFn: () => client.estimateManagedTarget(request!),
    retry: false,
    staleTime: Infinity, // the same model and source give the same answer
  });
  if (request === null || estimate.isPending) return null;
  if (estimate.isError)
    return (
      <Text size="sm" c="dimmed">
        No estimate: {estimate.error.message}
      </Text>
    );
  return <EstimateText estimate={estimate.data} cache={state.placement === "kubernetes" ? state.fields.cache : null} />;
}

function EstimateText({ estimate, cache }: { estimate: FitEstimate; cache: string | null }) {
  if (!estimate.readable)
    return (
      <Text size="sm" c="dimmed">
        No estimate: {estimate.reason} The first boot measures it.
      </Text>
    );
  const needed = formatBytes(estimate.gpu_memory_needed_bytes);
  const request = estimate.max_context ? ` and one ${estimate.max_context.toLocaleString()}-token request` : "";
  const where =
    estimate.gpu_memory_bytes != null
      ? `${estimate.gpus} GPU${estimate.gpus === 1 ? "" : "s"} with ${formatBytes(estimate.gpu_memory_bytes)} (${estimate.gpu_memory_source})`
      : null;
  return (
    <Stack gap={2} aria-label="Fit estimate">
      <Text size="sm">
        Estimate: weights {formatBytes(estimate.weights_bytes)}. It needs at least {needed} of GPU memory for the
        weights{request}, plus the server&apos;s own overhead.
        {where &&
          estimate.fits &&
          ` Fits ${where}, leaving ${formatBytes(estimate.spare_bytes)} for that overhead and more requests.`}
      </Text>
      {where && estimate.fits === false && (
        <Text size="sm" c="orange.8">
          Does not fit {where}: use more or larger GPUs, a quantised model, or a shorter --max-model-len.
        </Text>
      )}
      {cache && estimate.minimum_cache && cacheIsTooSmall(cache, estimate.minimum_cache) && (
        <Text size="sm" c="orange.8">
          The model cache ({cache}) can&apos;t hold the weights: make it at least {estimate.minimum_cache}.
        </Text>
      )}
    </Stack>
  );
}

// Binary units a cache size is written in (Kubernetes quantities), in bytes.
const BINARY_UNITS: Record<string, number> = { Ki: 2 ** 10, Mi: 2 ** 20, Gi: 2 ** 30, Ti: 2 ** 40 };

/** Whether a cache size is below the weights; a size not in binary units is not judged. */
function cacheIsTooSmall(cache: string, minimum: string): boolean {
  const bytes = (quantity: string) => {
    const match = /^(\d+(?:\.\d+)?)(Ki|Mi|Gi|Ti)$/.exec(quantity.trim());
    return match ? Number(match[1]) * BINARY_UNITS[match[2]!]! : null;
  };
  const [size, least] = [bytes(cache), bytes(minimum)];
  return size !== null && least !== null && size < least;
}
