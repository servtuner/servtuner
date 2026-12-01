import { showsData } from "../../api/queryClient";
import { Anchor, Loader, Stack, Table, Text, Title } from "@mantine/core";
import { Link } from "react-router";
import { useExperiments } from "../../api/hooks";
import { QueryFailure } from "../../components/QueryError";
import { TimeValue } from "../../components/TimeValue";
import { PageIntro } from "../../components/PageIntro";

export function ExperimentsListPage() {
  const experiments = useExperiments();
  return (
    <Stack>
      <Title order={2}>Experiments</Title>
      <PageIntro docs="guides/experiments">
        Runs grouped to compare configurations: servtuner ranks them on an objective and says whether the lead is real.
      </PageIntro>
      {experiments.isPending && <Loader aria-label="Loading experiments" />}
      <QueryFailure query={experiments} what="experiments" />
      {showsData(experiments) && experiments.data.length === 0 && (
        <Text c="dimmed" maw={560}>
          No experiments yet. Give runs the same <code>experiment</code> name in their RunSpecs to group them here and
          compare their configurations.
        </Text>
      )}
      {showsData(experiments) && experiments.data.length > 0 && (
        <Table striped verticalSpacing={6}>
          <Table.Thead>
            <Table.Tr>
              <Table.Th>Experiment</Table.Th>
              <Table.Th>Runs</Table.Th>
              <Table.Th>Latest run</Table.Th>
            </Table.Tr>
          </Table.Thead>
          <Table.Tbody>
            {experiments.data.map((experiment) => (
              <Table.Tr key={experiment.name}>
                <Table.Td>
                  <Anchor component={Link} to={`/experiments/${encodeURIComponent(experiment.name)}`}>
                    {experiment.name}
                  </Anchor>
                </Table.Td>
                <Table.Td>{experiment.run_count}</Table.Td>
                <Table.Td>
                  <TimeValue timestamp={experiment.latest_run_at ?? null} />
                </Table.Td>
              </Table.Tr>
            ))}
          </Table.Tbody>
        </Table>
      )}
    </Stack>
  );
}
