import { TABLE_MIN_WIDTH } from "../../components/layout";
import { managedTargetLabel } from "../managed-targets/targetLabel";
import { showsData } from "../../api/queryClient";
import { Anchor, Badge, Button, Group, Loader, Stack, Table, Text, Title } from "@mantine/core";
import { Link } from "react-router";
import { useManagedTargets, useTuningSessions } from "../../api/hooks";
import { PresetName } from "../../components/PresetName";
import { QueryFailure } from "../../components/QueryError";
import { TimeValue } from "../../components/TimeValue";
import { ADD_HOST_FOR_TUNING, NO_SERVER_TO_TUNE, STATUS_BADGE } from "./session";
import { GatedLink } from "../../components/GatedLink";
import { PageIntro } from "../../components/PageIntro";
import { Allowed } from "../auth/Allowed";

/** Tuning: sessions that search a managed server's flags. */
export function TuningPage() {
  const sessions = useTuningSessions();
  const targets = useManagedTargets();
  const targetName = targets.data && new Map(targets.data.map((target) => [target.id, target.name]));
  return (
    <Stack gap="lg">
      <Group justify="space-between">
        <Title order={2}>Tuning</Title>
        <Group gap="xs">
          <GatedLink variant="default" to={ADD_HOST_FOR_TUNING} action="targets.write">
            Add a host server
          </GatedLink>
          <GatedLink
            variant="default"
            to="/tuning/new"
            blocked={targets.data?.length ? null : NO_SERVER_TO_TUNE}
            action="tuning.write"
          >
            New session
          </GatedLink>
          <Allowed action="targets.write">
            <Button component={Link} to="/tune">
              Tune a model
            </Button>
          </Allowed>
        </Group>
      </Group>
      <PageIntro docs="guides/tuning-sessions">
        A session finds the best flags for a managed server under one workload and its SLOs, one session at a time.
      </PageIntro>
      <Title order={4}>Sessions</Title>
      {sessions.isPending && <Loader size="sm" aria-label="Loading sessions" />}
      <QueryFailure query={sessions} what="sessions" />
      {showsData(sessions) && sessions.data.length === 0 && (
        <Text size="sm" c="dimmed">
          No sessions yet.
        </Text>
      )}
      {showsData(sessions) && sessions.data.length > 0 && (
        <Table.ScrollContainer minWidth={TABLE_MIN_WIDTH}>
          <Table striped verticalSpacing={6}>
            <Table.Thead>
              <Table.Tr>
                <Table.Th>Session</Table.Th>
                <Table.Th>Target</Table.Th>
                <Table.Th>Workload</Table.Th>
                <Table.Th>Runs</Table.Th>
                <Table.Th>Status</Table.Th>
                <Table.Th>Started</Table.Th>
              </Table.Tr>
            </Table.Thead>
            <Table.Tbody>
              {sessions.data.map((session) => (
                <Table.Tr key={session.id}>
                  <Table.Td>
                    <Anchor component={Link} to={`/tuning/${session.id}`}>
                      {session.experiment}
                    </Anchor>
                  </Table.Td>
                  <Table.Td>
                    {managedTargetLabel(targetName, session.managed_target_id, session.managed_target_name)}
                  </Table.Td>
                  <Table.Td>
                    <PresetName preset={session.request.preset} />
                  </Table.Td>
                  <Table.Td>{session.runs_started}</Table.Td>
                  <Table.Td>
                    <Badge variant="light" color={STATUS_BADGE[session.status].color}>
                      {STATUS_BADGE[session.status].label}
                    </Badge>
                  </Table.Td>
                  <Table.Td>
                    <TimeValue timestamp={session.created_at} />
                  </Table.Td>
                </Table.Tr>
              ))}
            </Table.Tbody>
          </Table>
        </Table.ScrollContainer>
      )}
      {showsData(targets) && targets.data.length === 0 && (
        <Text size="sm">
          A session needs a managed server to deploy:{" "}
          <Anchor component={Link} to="/managed-targets">
            add one first
          </Anchor>
          .
        </Text>
      )}
    </Stack>
  );
}
