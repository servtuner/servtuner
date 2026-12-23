import {
  Accordion,
  Alert,
  Anchor,
  Badge,
  Button,
  Code,
  Group,
  Loader,
  Paper,
  Stack,
  Table,
  Text,
  Title,
} from "@mantine/core";
import { useEffect, useMemo, useRef, useState } from "react";
import { KV_OFFLOAD_KNOB, LMCACHE_PLACEMENT_LABEL } from "../../api/kvOffload";
import { Link, useLocation, useNavigate, useParams } from "react-router";
import {
  useRunDefaults,
  useHosts,
  useTargetKnobs,
  useManagedTarget,
  useManagedTargetActions,
  useManagedTargetReadiness,
  useRefreshAfterSession,
  useSaveManagedTarget,
} from "../../api/hooks";
import type { KnobDescription, ManagedTarget, ManagedTargetReadiness, VllmKnobs } from "../../api/types";
import { LoadError } from "../../components/LoadError";
import { CheckResults } from "../../components/CheckResults";
import { ConfirmButton } from "../../components/ConfirmButton";
import { QueryError } from "../../components/QueryError";
import { TimeValue } from "../../components/TimeValue";
import { useHoldingSession, useServerGate } from "./tuningHold";
import { KnobEditor } from "../knobs/KnobEditor";
import { hardwareLine, priceLine } from "../hosts/summary";
import { overriddenLine } from "../knobs/baseFlags";
import { entriesOf, knobsOf, type KnobEntry } from "../knobs/knobValues";
import { CheckedKvOffload } from "../kv-offload/KvOffloadCard";
import { LauncherCheckPanel } from "./LauncherCheckPanel";
import { LogPanel } from "./LogPanel";
import { MeasuredSizesPanel } from "./MeasuredSizes";
import { TargetRuns } from "./TargetRuns";
import { ManagedTargetForm } from "./ManagedTargetForm";
import { placementLine } from "./summary";
import { serverLabel } from "./form";
import { isPermanentError } from "../../api/queryClient";

/**
 * One managed server: what servtuner deploys, whether it booted, and
 * deploy, scale down and delete, so bringing a vLLM up never needs kubectl or curl.
 */
export function ManagedTargetPage() {
  const { targetId = "" } = useParams();
  const target = useManagedTarget(targetId);
  if (target.isPending) return <Loader size="sm" aria-label="Loading the managed server" />;
  if (target.isLoadingError || (target.isError && isPermanentError(target.error)))
    return (
      <LoadError
        title="Could not load the managed server"
        error={target.error}
        to="/managed-targets"
        back="Back to managed servers"
      />
    );
  return <ManagedTargetView target={target.data} />;
}

/** Why Benchmark waits: the server is not answering yet, cannot, or its readiness could not be read. */
function notReadyReason(readiness: ManagedTargetReadiness | undefined, error: Error | null): string | null {
  if (readiness?.state === "ready") return null;
  if (readiness?.state === "pending") return `Not ready yet: ${readiness.reason}`;
  if (readiness) return `Not ready: ${readiness.reason}`;
  return error ? `Couldn't check whether it is ready: ${error.message}` : "Checking whether it is ready";
}

function ManagedTargetView({ target }: { target: ManagedTarget }) {
  const serverName = serverLabel(target.spec.server ?? "vllm");
  const actions = useManagedTargetActions(target.id);
  const readiness = useManagedTargetReadiness(target);
  const navigate = useNavigate();
  const failedAction = [actions.scaleDown, actions.remove].find((action) => action.isError);
  // What this install can do: an action that could only fail is disabled, with the reason.
  const capabilities = useRunDefaults().data?.capabilities;
  const cannotDeploy =
    (target.spec.placement === "host" ? capabilities?.deploy_hosts : capabilities?.deploy_kubernetes) ?? null;
  const isUp = Boolean(target.deployment) && !target.deployment?.scaled_down_at;
  // The server being edited: itself, or with the measured sizes filled in (Use these sizes).
  const [editing, setEditing] = useState<ManagedTarget | null>(null);
  const benchmarkBlocked = cannotDeploy
    ? "This install can't deploy it"
    : !isUp
      ? "Deploy it first"
      : notReadyReason(readiness.data, readiness.error);
  const runsGate = useServerGate("runs.write", target.id);
  const tuningGate = useServerGate("tuning.write", target.id);
  const writeGate = useServerGate("targets.write", target.id);
  const holdingSession = useHoldingSession(target.id);
  useRefreshAfterSession(target.id, holdingSession?.id);
  const update = useSaveManagedTarget(target.id);
  const location = useLocation();
  // What may still stop its deploy, from the save that just happened: an edit here, or New managed server's.
  // An edit's save replaces New managed server's warnings, even with none.
  const warnings = update.data ? update.data.warnings : (location.state as { warnings?: string[] } | null)?.warnings;
  return (
    <Stack gap="lg">
      <Anchor component={Link} to="/managed-targets" size="sm">
        All managed servers
      </Anchor>
      <Group justify="space-between" align="flex-start" gap="md">
        <div>
          <Title order={2}>{target.name}</Title>
          <Text c="dimmed" size="sm">
            {placementLine(target)} · model{" "}
            <Text span ff="monospace">
              {target.spec.model}
            </Text>
          </Text>
          <Text c="dimmed" size="sm">
            Runs reach it at{" "}
            <Text span ff="monospace">
              {target.run_target.endpoint}
            </Text>
          </Text>
          {target.spec.placement === "host" && <RunsOn hostId={target.spec.host_id ?? null} />}
          {target.description && <Text size="sm">{target.description}</Text>}
        </div>
        <Group gap="xs">
          {benchmarkBlocked || runsGate.disabled ? (
            <Button disabled title={runsGate.title ?? benchmarkBlocked ?? undefined}>
              Benchmark
            </Button>
          ) : (
            <Button component={Link} to={`/runs/new?managed=${target.id}`}>
              Benchmark
            </Button>
          )}
          {cannotDeploy || tuningGate.disabled ? (
            <Button variant="light" disabled title={tuningGate.title ?? "This install can't deploy it"}>
              Tune
            </Button>
          ) : (
            <Button component={Link} variant="light" to={`/tuning/new?target=${target.id}`}>
              Tune
            </Button>
          )}
          <Button
            variant="default"
            disabled={writeGate.disabled || editing !== null}
            title={writeGate.title ?? (editing ? "Editing it below" : undefined)}
            onClick={() => setEditing(target)}
          >
            Edit
          </Button>
          <Button
            variant="default"
            disabled={!isUp || writeGate.disabled}
            title={writeGate.title ?? (isUp ? undefined : "Not running, so nothing to stop")}
            loading={actions.scaleDown.isPending}
            onClick={() => actions.scaleDown.mutate()}
          >
            {target.spec.placement === "host" ? `Stop ${serverName}` : "Scale to zero"}
          </Button>
          <ConfirmButton
            label="Delete managed server"
            title={`Delete ${target.name}?`}
            message={
              "servtuner tears down what it deployed for it (the model cache stays) and forgets the target. " +
              "Past runs and sessions are kept."
            }
            confirmLabel="Delete"
            isPending={actions.remove.isPending}
            gate={writeGate}
            onConfirm={() => actions.remove.mutate(undefined, { onSuccess: () => navigate("/managed-targets") })}
          />
        </Group>
      </Group>
      {holdingSession && (
        <Alert color="blue" variant="light" title="A tuning session is using this server">
          <Text size="sm">
            <Anchor component={Link} to={`/tuning/${holdingSession.id}`}>
              {holdingSession.experiment}
            </Anchor>{" "}
            deploys and benchmarks it, so its controls wait until the session ends.
          </Text>
        </Alert>
      )}
      {cannotDeploy ? (
        <Alert color="gray" title="This install can't deploy managed servers">
          <Text size="sm">You can still edit it, and benchmark it once it runs elsewhere.</Text>
          <Text size="xs" c="dimmed">
            For the operator: {cannotDeploy}.
          </Text>
        </Alert>
      ) : (
        !isUp && (
          <Text size="sm" c="dimmed">
            Not running: deploy it to benchmark it, or tune it and the session deploys each candidate.
          </Text>
        )
      )}
      {warnings?.length ? (
        <Alert
          color="yellow"
          title="Saved, with a warning"
          withCloseButton
          onClose={() => {
            update.reset();
            void navigate(location.pathname, { replace: true, state: null });
          }}
        >
          {warnings.map((warning) => (
            <Text key={warning} size="sm">
              {warning}
            </Text>
          ))}
        </Alert>
      ) : null}
      {failedAction?.error && (
        <Alert color="red" title="That did not work">
          {failedAction.error.message}
        </Alert>
      )}

      <Stack gap="sm">
        <Title order={4}>Status</Title>
        {target.spec.placement === "host" && <LauncherCheckPanel check={actions.checkLauncher} />}
        {target.deployment?.scaled_down_at ? (
          // Stopped on purpose (Scale to zero, Stop, or a finished session): not a failure.
          <Group gap="sm">
            <Badge variant="light" color="gray">
              Stopped
            </Badge>
            <Text size="sm">
              {target.spec.placement === "host" ? `${serverName} stopped` : "Scaled to zero"}{" "}
              <TimeValue timestamp={target.deployment.scaled_down_at} />: deploy it to run it again.
            </Text>
          </Group>
        ) : target.deployment ? (
          <ReadinessPanel
            readiness={readiness.data}
            isChecking={readiness.isFetching}
            error={readiness.error}
            onRecheck={() => readiness.refetch()}
            serverName={serverName}
          />
        ) : (
          <Text size="sm" c="dimmed">
            Not deployed yet.
          </Text>
        )}
      </Stack>

      {target.spec.kv_offload && (
        // Read live by readiness's check of the deployed server: nothing is stored, so a redeploy never leaves it stale.
        <Stack gap="sm">
          <Title order={4}>KV offload</Title>
          <CheckedKvOffload
            view={isUp && readiness.data?.state === "ready" ? readiness.data.check : undefined}
            waiting="LMCache's settings appear once the server is ready."
            placement={
              target.spec.placement === "kubernetes" ? (target.spec.kv_offload.placement ?? "container") : null
            }
          />
        </Stack>
      )}

      {target.deployment && (
        <LogPanel
          targetId={target.id}
          isBooting={readiness.data?.state === "pending"}
          serverName={serverName}
          hasSidecar={target.spec.placement === "kubernetes" && target.spec.kv_offload?.placement === "sidecar"}
        />
      )}

      <DeployForm
        target={target}
        isPending={actions.deploy.isPending}
        error={actions.deploy.error?.message}
        onDeploy={(knobs) => actions.deploy.mutate(knobs)}
        cannotDeploy={cannotDeploy}
        isUp={isUp}
      />

      <TargetRuns target={target} />

      <MeasuredSizesPanel
        target={target}
        onUse={(sizes) => setEditing({ ...target, spec: { ...target.spec, ...sizes } } as ManagedTarget)}
      />
      <Details target={target} update={update} editing={editing} setEditing={setEditing} />
    </Stack>
  );
}

const READINESS_BADGE: Record<ManagedTargetReadiness["state"], { label: string; color: string }> = {
  pending: { label: "Starting", color: "blue" },
  ready: { label: "Ready", color: "teal" },
  infeasible: { label: "Cannot boot with these flags", color: "orange" },
  failed: { label: "Failed", color: "red" },
};

function ReadinessPanel({
  readiness,
  isChecking,
  error,
  onRecheck,
  serverName,
}: {
  readiness: ManagedTargetReadiness | undefined;
  isChecking: boolean;
  error: Error | null;
  onRecheck: () => void;
  serverName: string;
}) {
  if (error) return <QueryError title="Could not check the deployment" error={error} />;
  if (!readiness) return <Loader size="sm" aria-label="Checking the deployment" />;
  const badge = READINESS_BADGE[readiness.state];
  return (
    <Stack gap="xs">
      <Group gap="sm">
        <Badge variant="light" color={badge.color}>
          {badge.label}
        </Badge>
        <Text size="sm">{readiness.reason}</Text>
        {readiness.state !== "pending" && (
          <Button variant="subtle" size="compact-sm" loading={isChecking} onClick={onRecheck}>
            Check again
          </Button>
        )}
      </Group>
      {readiness.failure && (
        <Stack gap={4}>
          <Text size="sm">
            {readiness.failure.message}{" "}
            <Text span c="dimmed">
              ({readiness.failure.rule})
            </Text>
          </Text>
          {readiness.failure.excerpt.length > 0 && (
            <Code block aria-label={`${serverName} log excerpt`}>
              {readiness.failure.excerpt.join("\n")}
            </Code>
          )}
        </Stack>
      )}
      {readiness.check && <CheckResults view={readiness.check} />}
    </Stack>
  );
}

function DeployForm({
  target,
  isPending,
  error,
  onDeploy,
  cannotDeploy,
  isUp,
}: {
  target: ManagedTarget;
  isPending: boolean;
  error: string | undefined;
  onDeploy: (knobs: VllmKnobs) => void;
  /** Why this install can't deploy it, or null. */
  cannotDeploy: string | null;
  /** Deployed and not stopped: a deploy restarts it. */
  isUp: boolean;
}) {
  const [entries, setEntries] = useState(() => entriesOf(target.deployment?.knobs));
  const deployGate = useServerGate("targets.write", target.id);
  // A deploy sets one configuration: LMCache's knobs, not kv_offload, which only a session varies.
  const { query: knobCatalog, catalog: targetKnobs } = useTargetKnobs(
    target.spec.server ?? "vllm",
    Boolean(target.spec.kv_offload),
  );
  const catalog = useMemo(
    () => new Map([...targetKnobs].filter(([name]) => name !== KV_OFFLOAD_KNOB.name)),
    [targetKnobs],
  );
  const serverName = serverLabel(target.spec.server ?? "vllm");
  const knobs = knobsOf(entries, catalog);
  return (
    <Stack gap="sm">
      <Title order={4}>Deploy</Title>
      {target.deployment && (
        <Stack gap={4}>
          <Text size="sm">
            Last deployed <TimeValue timestamp={target.deployment.deployed_at} /> with:
          </Text>
          <Code block aria-label="Container args">
            {target.deployment.args.join(" ")}
          </Code>
        </Stack>
      )}
      {knobCatalog.isError && <QueryError title="Could not load the knob catalog" error={knobCatalog.error} />}
      <KnobEditor
        label={`${serverName} knobs`}
        description={
          entries.length === 0
            ? `None: ${serverName}'s defaults plus the base flags.`
            : `On top of ${serverName}'s defaults and the base flags.`
        }
        entries={entries}
        catalog={catalog}
        onChange={setEntries}
        locked={deployGate.disabled ? deployGate.title : undefined}
      />
      <Overrides entries={entries} catalog={catalog} baseFlags={target.spec.base_flags ?? []} />
      <Group>
        <Button
          loading={isPending}
          disabled={knobs === null || cannotDeploy !== null || deployGate.disabled}
          title={deployGate.title ?? (cannotDeploy ? "This install can't deploy it" : undefined)}
          onClick={() => knobs && onDeploy(knobs)}
        >
          {isUp ? "Redeploy" : "Deploy"}
        </Button>
        <Text size="xs" c="dimmed">
          {target.spec.placement === "host"
            ? `A redeploy has the launcher restart ${serverName}, so a run against it fails.`
            : `A redeploy restarts ${serverName} (one replica, Recreate), so a run against it fails.`}
        </Text>
      </Group>
      {error && (
        <Alert color="red" title="Not deployed">
          {error}
        </Alert>
      )}
    </Stack>
  );
}

function Details({
  target,
  update,
  editing,
  setEditing,
}: {
  target: ManagedTarget;
  update: ReturnType<typeof useSaveManagedTarget>;
  editing: ManagedTarget | null;
  setEditing: (target: ManagedTarget | null) => void;
}) {
  const sidecarDefaults = useRunDefaults().data;
  const isEditing = editing !== null;
  const [isOpen, setIsOpen] = useState(false);
  // Edit is at the top of the page and the form in here, below what the page shows of a running server.
  const section = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (isEditing) section.current?.scrollIntoView({ block: "start" });
  }, [isEditing]);
  const spec = target.spec;
  const rows: [string, React.ReactNode][] =
    spec.placement === "host"
      ? [
          ["Launcher", spec.launcher_url],
          ["Endpoint", spec.endpoint],
          ["Metrics namespace label", target.namespace],
        ]
      : [
          ["Namespace", target.namespace],
          ["Image", spec.image],
          ["GPUs", spec.gpus],
          ["CPU and memory", `${spec.cpu}, ${spec.memory}`],
          ["Shared memory (/dev/shm)", spec.shm_size ?? "Unlimited (counts against memory)"],
          [
            "Weights",
            spec.model_source?.kind === "pvc"
              ? `Seeded claim ${spec.model_source.claim} (offline)`
              : spec.model_source?.kind === "object_store"
                ? `Streamed from ${spec.model_source.uri}`
                : spec.model_source?.kind === "mirror"
                  ? `From ${spec.model_source.endpoint}, cached in ${spec.model_cache?.size ?? "?"}`
                  : `From Hugging Face, cached in ${spec.model_cache?.size ?? "?"}`,
          ],
          ["Transport", spec.transport?.enabled ? "TLS (its own certificate)" : "Plain HTTP"],
        ];
  rows.push(["Base flags", spec.base_flags?.length ? spec.base_flags.join(" ") : "–"]);
  if (spec.kv_offload) {
    // A host's LMCache frontend stays on its loopback, so the api refuses tuning one with it: say so where it shows.
    const offload = spec.kv_offload;
    const tiers = `${offload.memory_tier_gb} GB memory tier${offload.disk_tier_gb ? `, ${offload.disk_tier_gb} GB disk tier` : ""}`;
    rows.push([
      "KV offload",
      spec.placement === "host"
        ? `LMCache, started by the launcher before vLLM, ${tiers}, on the host's loopback${offload.port || offload.http_port ? ` (ports: ${[offload.port, offload.http_port].filter(Boolean).join(", ")} set)` : ""} (deployed, not tuned on a host yet)`
        : `LMCache, ${tiers}, key from Secret ${offload.api_key?.name ?? "?"}`,
    ]);
    if (spec.placement === "kubernetes") {
      const placement = offload.placement ?? "container";
      rows.push(["LMCache placement", LMCACHE_PLACEMENT_LABEL[placement]]);
      if (placement === "sidecar") {
        // Unset: what the deployer runs, which GET /run-defaults names.
        const orDefault = (value: string | null | undefined, fallback: string | undefined) =>
          value ?? (fallback ? `${fallback} (default)` : "The default");
        rows.push(["Sidecar GPU device class", orDefault(offload.device_class, sidecarDefaults?.sidecar_device_class)]);
        rows.push(["Sidecar image", orDefault(offload.sidecar_image, sidecarDefaults?.sidecar_image)]);
      }
    }
  }
  return (
    // Folded: what servtuner deploys matters when editing it, not on every visit. Editing keeps it open.
    <Accordion
      ref={section}
      variant="contained"
      transitionDuration={0} // open before the scroll to it
      style={{ scrollMarginTop: "calc(var(--app-shell-header-height, 56px) + var(--mantine-spacing-sm))" }}
      maw={900}
      value={isOpen || isEditing ? "details" : null}
      onChange={(value) => setIsOpen(value === "details")}
    >
      <Accordion.Item value="details">
        <Accordion.Control>Details</Accordion.Control>
        <Accordion.Panel>
          <Stack gap="sm">
            {isEditing ? (
              <Paper withBorder p="md" radius="sm">
                <ManagedTargetForm
                  // A new prefill (Use these sizes) starts the form over with it.
                  key={JSON.stringify(editing.spec)}
                  existing={editing}
                  submitLabel="Save changes"
                  isPending={update.isPending}
                  error={update.error}
                  onSubmit={(save) => update.mutate(save, { onSuccess: () => setEditing(null) })}
                  onCancel={() => setEditing(null)}
                />
                <Text size="xs" c="dimmed" mt="sm">
                  Saving changes nothing that is running: the next deploy uses them.
                  {spec.placement === "kubernetes" &&
                    spec.kv_offload &&
                    " Moving LMCache is the exception: it redeploys a running server."}
                </Text>
              </Paper>
            ) : (
              <Table variant="vertical" withTableBorder maw={900}>
                <Table.Tbody>
                  {rows.map(([label, value]) => (
                    <Table.Tr key={label}>
                      <Table.Th w={220}>{label}</Table.Th>
                      <Table.Td ff={typeof value === "string" ? "monospace" : undefined}>{value}</Table.Td>
                    </Table.Tr>
                  ))}
                </Table.Tbody>
              </Table>
            )}
          </Stack>
        </Accordion.Panel>
      </Accordion.Item>
    </Accordion>
  );
}

/** Knobs set on top of a base flag for the same field: the knob comes last, so vLLM takes it. */
function Overrides({
  entries,
  catalog,
  baseFlags,
}: {
  entries: KnobEntry[];
  catalog: Map<string, KnobDescription>;
  baseFlags: string[];
}) {
  const overrides = entries.flatMap((entry) => {
    const knob = catalog.get(entry.name);
    const line = knob && overriddenLine(baseFlags, knob);
    return knob && line ? [{ label: knob.label, line }] : [];
  });
  if (overrides.length === 0) return null;
  return (
    <Text size="xs" c="dimmed" aria-label="Overridden base flags">
      {overrides.map(({ label, line }, index) => (
        <span key={line}>
          {index > 0 && "; "}
          {label} overrides the base flag <Code>{line}</Code>
        </span>
      ))}
    </Text>
  );
}

/** The machine a host vLLM runs on, its hardware and price, or that none is named. */
function RunsOn({ hostId }: { hostId: string | null }) {
  const hosts = useHosts();
  const host = hosts.data?.find((candidate) => candidate.id === hostId);
  if (!hostId)
    return (
      <Text c="dimmed" size="sm">
        No host named: edit the server to pick the machine it runs on, with its hardware and price.
      </Text>
    );
  if (!host) return null;
  return (
    <Text size="sm" aria-label="Runs on">
      Runs on{" "}
      <Anchor component={Link} to={`/hosts/${host.id}`}>
        {host.name}
      </Anchor>
      : {hardwareLine(host.hardware)} · {priceLine({ usd_per_hour: host.usd_per_hour, price_basis: null })}
    </Text>
  );
}
