import { TABLE_MIN_WIDTH } from "../../components/layout";
import { showsData } from "../../api/queryClient";
import { Anchor, Badge, Button, Group, Loader, Stack, Table, Text, Title } from "@mantine/core";
import { Link, Navigate, useNavigate, useSearchParams } from "react-router";
import { useManagedTargets, useSaveManagedTarget } from "../../api/hooks";
import type { ManagedTarget } from "../../api/types";
import { QueryFailure } from "../../components/QueryError";
import { TimeValue } from "../../components/TimeValue";
import type { Placement } from "./form";
import { ManagedTargetForm } from "./ManagedTargetForm";
import { Allowed } from "../auth/Allowed";
import { deploymentState, placementLine } from "./summary";
import { PageIntro } from "../../components/PageIntro";

/** Where Add a managed server goes; ?placement= and ?next=tuning carry on from there. */
export const ADD_MANAGED_SERVER = "/managed-targets/new";

/** The servers servtuner deploys itself: on Kubernetes, or on a host through servtuner launcher. */
export function ManagedTargetsPage() {
  const targets = useManagedTargets();
  const [searchParams] = useSearchParams();
  // An older link (?add=host) opens the add page.
  const asked = searchParams.get("add");
  if (asked) {
    const next = new URLSearchParams({ placement: asked });
    if (searchParams.get("next")) next.set("next", searchParams.get("next") ?? "");
    return <Navigate replace to={`${ADD_MANAGED_SERVER}?${next.toString()}`} />;
  }
  return (
    <Stack gap="lg">
      <Group justify="space-between">
        <Title order={2}>Managed Servers</Title>
        <Allowed action="targets.write">
          <Button component={Link} to={ADD_MANAGED_SERVER}>
            Add a managed server
          </Button>
        </Allowed>
      </Group>
      <PageIntro docs="guides/managed-servers">
        Servers servtuner deploys, benchmarks and tunes itself, on Kubernetes or on a host; for one you run yourself,
        use{" "}
        <Anchor component={Link} to="/targets" size="sm">
          Targets
        </Anchor>
        .
      </PageIntro>
      {targets.isPending && <Loader size="sm" aria-label="Loading managed servers" />}
      <QueryFailure query={targets} what="managed servers" />
      {showsData(targets) && targets.data.length === 0 && (
        <Text size="sm" c="dimmed">
          No managed servers yet.
        </Text>
      )}
      {showsData(targets) && targets.data.length > 0 && <ManagedTargetsTable targets={targets.data} />}
      <Text size="sm" c="dimmed">
        Host machines and prices are in{" "}
        <Anchor component={Link} to="/settings" size="sm">
          Settings
        </Anchor>
        .
      </Text>
    </Stack>
  );
}

function ManagedTargetsTable({ targets }: { targets: ManagedTarget[] }) {
  return (
    <Table.ScrollContainer minWidth={TABLE_MIN_WIDTH}>
      <Table verticalSpacing={6}>
        <Table.Thead>
          <Table.Tr>
            <Table.Th>Name</Table.Th>
            <Table.Th>Where</Table.Th>
            <Table.Th>Model</Table.Th>
            <Table.Th>GPUs</Table.Th>
            <Table.Th>Transport</Table.Th>
            <Table.Th>State</Table.Th>
          </Table.Tr>
        </Table.Thead>
        <Table.Tbody>
          {targets.map((target) => (
            <Table.Tr key={target.id}>
              <Table.Td>
                <Anchor component={Link} to={`/managed-targets/${target.id}`}>
                  {target.name}
                </Anchor>
              </Table.Td>
              <Table.Td>{placementLine(target)}</Table.Td>
              <Table.Td ff="monospace">{target.spec.model}</Table.Td>
              <Table.Td>{target.spec.placement === "host" ? "–" : target.spec.gpus}</Table.Td>
              <Table.Td>
                {target.spec.placement !== "host" && target.spec.transport?.enabled ? "TLS" : "Plain HTTP"}
              </Table.Td>
              <Table.Td>
                <DeploymentStateCell target={target} />
              </Table.Td>
            </Table.Tr>
          ))}
        </Table.Tbody>
      </Table>
    </Table.ScrollContainer>
  );
}

function DeploymentStateCell({ target }: { target: ManagedTarget }) {
  const state = deploymentState(target);
  return (
    <Group gap="xs">
      <Badge variant="light" color={state.color}>
        {state.label}
      </Badge>
      {state.since && <TimeValue timestamp={state.since} />}
    </Group>
  );
}

/**
 * Adds a managed server, on its own page; the form is shared with the server's own page (edit).
 * ?placement=host or ?placement=kubernetes opens it in that placement, and ?next=tuning goes on
 * to New session with the new server picked (Tuning's "Add a host server"). Saving opens the
 * new server's page (also after ?next=tuning when the save warned, so the warnings show); Cancel goes back.
 */
export function NewManagedTargetPage() {
  const create = useSaveManagedTarget();
  const navigate = useNavigate();
  const [searchParams] = useSearchParams();
  const asked = searchParams.get("placement");
  const placement: Placement | undefined = asked === "host" || asked === "kubernetes" ? asked : undefined;
  const isNextTuning = searchParams.get("next") === "tuning";
  const back = isNextTuning ? "/tuning" : "/managed-targets";
  return (
    <Stack gap="lg">
      <Anchor component={Link} to={back} size="sm">
        {isNextTuning ? "Tuning" : "All managed servers"}
      </Anchor>
      <Title order={2}>Add a managed server</Title>
      <PageIntro docs="guides/managed-servers">
        The model, where it runs and its resources; servtuner deploys it when you choose Deploy or tune it.
      </PageIntro>
      <ManagedTargetForm
        initialPlacement={placement}
        submitLabel={isNextTuning ? "Save and tune it" : "Save managed server"}
        isPending={create.isPending}
        error={create.error}
        onSubmit={(save) =>
          create.mutate(save, {
            // What may still stop its deploy shows on its page, before a session would meet it.
            onSuccess: (saved) =>
              saved.warnings?.length
                ? navigate(`/managed-targets/${saved.id}`, { state: { warnings: saved.warnings } })
                : navigate(isNextTuning ? `/tuning/new?target=${saved.id}` : `/managed-targets/${saved.id}`),
          })
        }
        onCancel={() => navigate(back)}
      />
      <Text size="sm" c="dimmed">
        Host machines and prices are in{" "}
        <Anchor component={Link} to="/settings" size="sm">
          Settings
        </Anchor>
        .
      </Text>
    </Stack>
  );
}
