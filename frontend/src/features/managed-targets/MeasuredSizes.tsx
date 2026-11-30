import { Anchor, Button, Group, Paper, Stack, Table, Text, Title } from "@mantine/core";
import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router";
import { useGate } from "../../api/auth";
import { useApiClient, useRuns } from "../../api/hooks";
import type { ManagedTarget } from "../../api/types";
import { RESOURCES_PATCH, sizesFromPatch, type MeasuredSizes } from "./sizes";
import { runLabelFilter } from "./summary";

/** The newest run of the server that met its SLOs at some stage, and the sizes its patch holds. */
function useMeasuredSizes(target: ManagedTarget) {
  const client = useApiClient();
  const runs = useRuns({ label: runLabelFilter(target) });
  // Newest first: a run with an SLO-max had a valid stage to size at.
  const sized = runs.data?.find((run) => run.status === "succeeded" && run.slo_max_rps != null);
  return useQuery({
    queryKey: ["run", sized?.id, RESOURCES_PATCH],
    enabled: Boolean(sized),
    queryFn: async (): Promise<MeasuredSizes | null> => {
      const text = await client.getFileText(sized!.id, RESOURCES_PATCH);
      const sizes = text ? sizesFromPatch(text) : null;
      return sizes && { runId: sized!.id, runName: sized!.name, ...sizes };
    },
  });
}

/** The sizes a run measured, beside what the server is set to, and a way to use them. Kubernetes
 * servers only: a host server's runs have no container to measure. */
export function MeasuredSizesPanel({
  target,
  onUse,
}: {
  target: ManagedTarget;
  onUse: (sizes: { cpu: string; memory: string }) => void;
}) {
  const measured = useMeasuredSizes(target).data;
  const gate = useGate("targets.write");
  if (target.spec.placement === "host" || !measured) return null;
  const spec = target.spec;
  // A managed server's memory is one value (request and limit); the limit covers the peak.
  const memory = measured.memory.limit ?? measured.memory.request;
  const cpu = measured.cpu.request;
  const changes = (cpu && cpu !== spec.cpu) || (memory && memory !== spec.memory);
  return (
    <Paper withBorder p="md" radius="sm" maw={900}>
      <Stack gap="sm">
        <Title order={4}>Measured sizes</Title>
        <Text size="sm">
          From{" "}
          <Anchor component={Link} to={`/runs/${measured.runId}`}>
            {measured.runName}
          </Anchor>
          , the newest run that met its SLOs: what the server used, with headroom.
        </Text>
        <Table maw={560} verticalSpacing={4} aria-label="Measured sizes">
          <Table.Thead>
            <Table.Tr>
              <Table.Th>Resource</Table.Th>
              <Table.Th>Set to</Table.Th>
              <Table.Th>Measured</Table.Th>
            </Table.Tr>
          </Table.Thead>
          <Table.Tbody>
            <Table.Tr>
              <Table.Td>CPU</Table.Td>
              <Table.Td ff="monospace">{spec.cpu}</Table.Td>
              <Table.Td ff="monospace">{cpu ?? "Not sized"}</Table.Td>
            </Table.Tr>
            <Table.Tr>
              <Table.Td>Memory</Table.Td>
              <Table.Td ff="monospace">{spec.memory}</Table.Td>
              <Table.Td ff="monospace">{memory ?? "Not sized"}</Table.Td>
            </Table.Tr>
          </Table.Tbody>
        </Table>
        <Group>
          {changes ? (
            <Button
              size="xs"
              variant="light"
              {...gate}
              onClick={() => onUse({ cpu: cpu ?? spec.cpu, memory: memory ?? spec.memory })}
            >
              Use these sizes
            </Button>
          ) : (
            <Text size="sm" c="dimmed">
              The server is already set to these sizes.
            </Text>
          )}
        </Group>
      </Stack>
    </Paper>
  );
}
