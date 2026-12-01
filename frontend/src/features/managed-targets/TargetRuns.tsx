import { showsData } from "../../api/queryClient";
import { Loader, Stack, Text, Title } from "@mantine/core";
import { useRuns } from "../../api/hooks";
import type { ManagedTarget } from "../../api/types";
import { QueryFailure } from "../../components/QueryError";
import { RunsTable } from "../runs/RunsTable";
import { runLabelFilter } from "./summary";

/** Every run that measured this managed server, its benchmarks and its sessions' runs, to compare. */
export function TargetRuns({ target }: { target: ManagedTarget }) {
  const runs = useRuns({ label: runLabelFilter(target) });
  return (
    <Stack gap="sm">
      <Title order={4}>Runs</Title>
      {runs.isPending && <Loader size="sm" aria-label="Loading the server's runs" />}
      <QueryFailure query={runs} what="the server's runs" />
      {showsData(runs) && runs.data.length === 0 && (
        <Text size="sm" c="dimmed">
          No runs yet: Benchmark starts one, and tuning sessions add theirs.
        </Text>
      )}
      {showsData(runs) && runs.data.length > 0 && <RunsTable runs={runs.data} hasFilters />}
    </Stack>
  );
}
