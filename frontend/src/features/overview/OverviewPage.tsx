import { TABLE_MIN_WIDTH } from "../../components/layout";
import { managedTargetLabel } from "../managed-targets/targetLabel";
import { showsData } from "../../api/queryClient";
import { Anchor, Badge, Button, Group, Loader, Paper, SimpleGrid, Stack, Table, Text, Title } from "@mantine/core";
import { Link } from "react-router";
import {
  isActiveSession,
  useRunDefaults,
  useManagedTargets,
  useRuns,
  useTargets,
  useTuningSessions,
} from "../../api/hooks";
import type { ManagedTarget, RunResource, TuningSession } from "../../api/types";
import { formatNumber } from "../../components/format";
import { QueryFailure } from "../../components/QueryError";
import { StatusBadge } from "../../components/StatusBadge";
import { TimeValue } from "../../components/TimeValue";
import { deploymentState, placementLine } from "../managed-targets/summary";
import { ADD_HOST_FOR_TUNING, NO_SERVER_TO_TUNE, describeStep, STATUS_BADGE } from "../tuning/session";
import { Allowed } from "../auth/Allowed";
import { GatedLink } from "../../components/GatedLink";
import { PageIntro } from "../../components/PageIntro";

// The newest runs and sessions the home page shows; the full lists are a click away.
const RECENT_RUNS = 5;
const RECENT_SESSIONS = 3;

// Why New session waits: a session tunes a managed server.
/**
 * The home page: what servtuner deploys and what it is doing. Managed servers with their state, the
 * tuning sessions (active ones first), and the newest runs, each linking to its own page. An install
 * with nothing in it yet shows the two ways in instead.
 */
export function OverviewPage() {
  const targets = useTargets();
  const managed = useManagedTargets();
  const runs = useRuns({ limit: RECENT_RUNS });
  const isEmpty =
    showsData(targets) &&
    showsData(managed) &&
    showsData(runs) &&
    targets.data.length + managed.data.length + runs.data.length === 0;
  return (
    <Stack gap="lg">
      <Title order={2}>Overview</Title>
      <PageIntro docs="overview/what-is-servtuner">
        Where to start: benchmark an endpoint you run, or have servtuner deploy a model server and tune it.
      </PageIntro>
      {isEmpty ? (
        <WhereToStart />
      ) : (
        <>
          <SimpleGrid cols={{ base: 1, lg: 2 }} spacing="lg">
            <ManagedServers />
            <Sessions />
          </SimpleGrid>
          <RecentRuns />
        </>
      )}
    </Stack>
  );
}

/** The reasons this install can't deploy, by placement (null: it can); the api gives them. */
function useDeployBlocks() {
  const capabilities = useRunDefaults().data?.capabilities;
  return { kubernetes: capabilities?.deploy_kubernetes ?? null, host: capabilities?.deploy_hosts ?? null };
}

function WhereToStart() {
  const blocks = useDeployBlocks();
  const cannotDeploy = blocks.kubernetes && blocks.host;
  return (
    <SimpleGrid cols={{ base: 1, md: 2 }} spacing="lg">
      <Paper withBorder p="md" radius="sm">
        <Stack gap="sm" h="100%">
          <Title order={3}>Benchmark an endpoint</Title>
          <Text size="sm">
            You already run a server, router or API. Save it as a target, then start a run against it.
          </Text>
          <Group gap="xs" mt="auto">
            <Allowed action="targets.write">
              <Button component={Link} to="/targets?new">
                Add a target
              </Button>
            </Allowed>
            <Allowed action="runs.write">
              <Button component={Link} to="/runs/new" variant="default">
                New run
              </Button>
            </Allowed>
          </Group>
        </Stack>
      </Paper>
      <Paper withBorder p="md" radius="sm">
        <Stack gap="sm" h="100%">
          <Title order={3}>Deploy and tune a server</Title>
          <Text size="sm">
            servtuner deploys a model server on Kubernetes or on a host, benchmarks it and finds its best flags.
          </Text>
          {cannotDeploy && (
            <Stack gap={2}>
              <Text size="sm">This install can&apos;t deploy servers yet.</Text>
              <Text size="xs" c="dimmed">
                {blocks.kubernetes}
              </Text>
            </Stack>
          )}
          <Allowed action="targets.write">
            <Group gap="xs" mt="auto">
              {cannotDeploy ? (
                <Button disabled title={blocks.kubernetes ?? undefined}>
                  Tune a model
                </Button>
              ) : (
                <Button component={Link} to="/tune">
                  Tune a model
                </Button>
              )}
              <GatedLink
                size="xs"
                variant="default"
                to="/managed-targets/new?placement=kubernetes"
                blocked={blocks.kubernetes}
                action="targets.write"
              >
                Add on Kubernetes
              </GatedLink>
              <GatedLink
                size="xs"
                variant="default"
                to="/managed-targets/new?placement=host"
                blocked={blocks.host}
                action="targets.write"
              >
                Add on a host
              </GatedLink>
            </Group>
          </Allowed>
        </Stack>
      </Paper>
    </SimpleGrid>
  );
}

function Section({
  title,
  to,
  action,
  children,
}: {
  title: string;
  to: string;
  action?: React.ReactNode;
  children: React.ReactNode;
}) {
  return (
    <Paper withBorder p="md" radius="sm">
      <Stack gap="sm">
        <Group justify="space-between">
          <Anchor component={Link} to={to} fw={600} size="lg">
            {title}
          </Anchor>
          {action}
        </Group>
        {children}
      </Stack>
    </Paper>
  );
}

function ManagedServers() {
  const targets = useManagedTargets();
  const blocks = useDeployBlocks();
  const cannotDeploy = Boolean(blocks.kubernetes && blocks.host);
  return (
    <Section
      title="Managed Servers"
      to="/managed-targets"
      action={
        <Group gap="xs">
          <GatedLink
            size="xs"
            variant="default"
            to="/managed-targets/new?placement=kubernetes"
            blocked={blocks.kubernetes}
            action="targets.write"
          >
            Add on Kubernetes
          </GatedLink>
          <GatedLink size="xs" variant="default" to={ADD_HOST_FOR_TUNING} blocked={blocks.host} action="targets.write">
            Add a host server
          </GatedLink>
        </Group>
      }
    >
      {cannotDeploy && (
        <Text size="sm" c="dimmed">
          This install can't deploy servers: you can save them here, but not deploy or tune them.
        </Text>
      )}
      {targets.isPending && <Loader size="sm" aria-label="Loading managed servers" />}
      <QueryFailure query={targets} what="managed servers" />
      {showsData(targets) && targets.data.length === 0 && (
        <Text size="sm" c="dimmed">
          None yet: add a server for servtuner to deploy, benchmark and tune.
        </Text>
      )}
      {showsData(targets) && targets.data.map((target) => <ManagedServerRow key={target.id} target={target} />)}
    </Section>
  );
}

function ManagedServerRow({ target }: { target: ManagedTarget }) {
  const state = deploymentState(target);
  // On a narrow screen the badge and its time move under the description instead of past the card's edge.
  return (
    <Group justify="space-between" gap="xs">
      <div style={{ flex: "1 1 14rem", minWidth: 0, overflowWrap: "anywhere" }}>
        <Anchor component={Link} to={`/managed-targets/${target.id}`}>
          {target.name}
        </Anchor>
        <Text size="xs" c="dimmed">
          {placementLine(target)} · {target.spec.model}
        </Text>
      </div>
      <Group gap="xs" wrap="nowrap" style={{ flexShrink: 0 }}>
        <Badge variant="light" color={state.color}>
          {state.label}
        </Badge>
        {state.since && (
          <Text size="xs" c="dimmed">
            <TimeValue timestamp={state.since} />
          </Text>
        )}
      </Group>
    </Group>
  );
}

function Sessions() {
  const sessions = useTuningSessions();
  const targets = useManagedTargets();
  const targetName = targets.data && new Map(targets.data.map((target) => [target.id, target.name]));
  // Active sessions first (there is at most one), then the newest finished ones.
  const shown = [
    ...(sessions.data ?? []).filter(isActiveSession),
    ...(sessions.data ?? []).filter((session) => !isActiveSession(session)),
  ].slice(0, RECENT_SESSIONS);
  return (
    <Section
      title="Tuning"
      to="/tuning"
      action={
        <GatedLink
          size="xs"
          variant="default"
          to="/tuning/new"
          blocked={targets.data?.length ? null : NO_SERVER_TO_TUNE}
          action="tuning.write"
        >
          New session
        </GatedLink>
      }
    >
      {sessions.isPending && <Loader size="sm" aria-label="Loading sessions" />}
      <QueryFailure query={sessions} what="sessions" />
      {showsData(sessions) && shown.length === 0 && (
        <Text size="sm" c="dimmed">
          No sessions yet: a session finds the best server flags for a workload and SLOs.
          {showsData(targets) && targets.data.length === 0 && ` ${NO_SERVER_TO_TUNE}.`}
        </Text>
      )}
      {showsData(sessions) &&
        shown.map((session) => (
          <SessionRow
            key={session.id}
            session={session}
            target={managedTargetLabel(targetName, session.managed_target_id, session.managed_target_name)}
          />
        ))}
    </Section>
  );
}

function SessionRow({ session, target }: { session: TuningSession; target: string }) {
  const badge = STATUS_BADGE[session.status];
  return (
    <Group justify="space-between" wrap="nowrap">
      {/* A long name breaks anywhere rather than widening the page past its badge. */}
      <div style={{ minWidth: 0, overflowWrap: "anywhere" }}>
        <Anchor component={Link} to={`/tuning/${session.id}`}>
          {session.experiment}
        </Anchor>
        <Text size="xs" c="dimmed">
          {target} · {session.request.preset} ·{" "}
          {isActiveSession(session)
            ? describeStep(session.step as Parameters<typeof describeStep>[0])
            : `${session.runs_started} runs`}
        </Text>
      </div>
      <Badge variant="light" color={badge.color} style={{ flexShrink: 0 }}>
        {badge.label}
      </Badge>
    </Group>
  );
}

function RecentRuns() {
  const runs = useRuns({ limit: RECENT_RUNS }); // the same query as the page's, so one request
  return (
    <Section
      title="Recent runs"
      to="/runs"
      action={
        <Allowed action="runs.write">
          <Button component={Link} to="/runs/new" size="xs" variant="default">
            New run
          </Button>
        </Allowed>
      }
    >
      {runs.isPending && <Loader size="sm" aria-label="Loading runs" />}
      <QueryFailure query={runs} what="runs" />
      {showsData(runs) && runs.data.length === 0 && (
        <Text size="sm" c="dimmed">
          No runs yet.
        </Text>
      )}
      {showsData(runs) && runs.data.length > 0 && <RunsSummary runs={runs.data} />}
    </Section>
  );
}

function RunsSummary({ runs }: { runs: RunResource[] }) {
  return (
    <Table.ScrollContainer minWidth={TABLE_MIN_WIDTH}>
      <Table verticalSpacing={4}>
        <Table.Thead>
          <Table.Tr>
            <Table.Th>Run</Table.Th>
            <Table.Th>Status</Table.Th>
            <Table.Th>SLO-max (RPS)</Table.Th>
            <Table.Th>Created</Table.Th>
          </Table.Tr>
        </Table.Thead>
        <Table.Tbody>
          {runs.map((run) => (
            <Table.Tr key={run.id}>
              <Table.Td>
                <Anchor component={Link} to={`/runs/${run.id}`}>
                  {run.name}
                </Anchor>
              </Table.Td>
              <Table.Td>
                <StatusBadge status={run.status} grade={run.quality_grade} />
              </Table.Td>
              <Table.Td>{run.slo_max_rps == null ? "–" : formatNumber(run.slo_max_rps, 3)}</Table.Td>
              <Table.Td>
                <TimeValue timestamp={run.created_at} />
              </Table.Td>
            </Table.Tr>
          ))}
        </Table.Tbody>
      </Table>
    </Table.ScrollContainer>
  );
}
