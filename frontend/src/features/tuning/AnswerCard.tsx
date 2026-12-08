import { Anchor, Badge, Button, Code, CopyButton, Group, Paper, Stack, Table, Text } from "@mantine/core";
import { useNavigate } from "react-router";
import { ApiError } from "../../api/client";
import { useManagedTarget, useManagedTargetActions } from "../../api/hooks";
import { formatBytes, formatNumber } from "../../components/format";
import type { ObjectiveName, VllmKnobs } from "../../api/types";
import { useGate } from "../../api/auth";

/** A request and a limit, as Kubernetes quantities; either may be missing. */
type Bounds = { request?: string; limit?: string };

/** One configuration's figure on the objective; a lower bound when the ladder never found its limit. */
type Figure = { value: number; is_lower_bound: boolean };

/** How far tuning moved the objective: the answer's figure and the first run's, from one comparison. */
export type Progress = { objective: string; reached: Figure; baseline?: Figure & { config_id: string } };

/** The tuning session's answer (`recommendation` in its outcome, built by the api). */
export type Recommendation = {
  command: string;
  /** The winner's knobs, as POST /managed-targets/{id}/deploy takes them. */
  knobs: VllmKnobs;
  confirmed: boolean;
  evidence: {
    confidence?: string;
    is_significant?: boolean;
    /** How many configurations the session ran: with one, there is no runner-up. */
    configurations?: number;
    objective_value?: number;
    slo_max_rps?: number;
    run_ids?: string[];
  };
  infeasible: { knobs: Record<string, unknown>; reason?: string }[];
  /** servtuner propose's findings, such as utilizations that booted the same configuration. */
  notes?: string[];
  /** How vLLM sized the winner's KV cache, when it logged it (vLLM 0.34+). */
  kv_sizing?: {
    bound: "memory" | "utilization";
    kv_cache_gib: number;
    requested_gib: number;
  } | null;
  /** What the results hold for: they were measured there and nowhere else. */
  measured_for?: {
    model: string;
    image?: string;
    gpus?: number;
    host_endpoint?: string;
    preset: string;
    /** A sized preset's pool, as the api says it. */
    pool?: string;
    slos: Record<string, string>;
  };
  /** What to give the server: GPUs and /dev/shm from its spec, CPU and memory measured by the
   * winner's runs (sessions that finished before servtuner sized them have none). */
  resources?: {
    gpus: number | null;
    /** A host server's cards, from its host record. */
    gpu_model?: string | null;
    gpu_memory_bytes?: number | null;
    /** The command uses more GPUs than the host's record lists. */
    gpu_warning?: string | null;
    shm_size: string | null;
    cpu: Bounds | null;
    memory: Bounds | null;
    confidence: string | null;
    sized_from: string[];
    reason: string | null;
  };
  /** A strategic merge patch for the user's own Deployment: the args, and the resources when sized. */
  deployment_patch?: Record<string, unknown>;
  /** The whole answer as Markdown, to paste into an issue or a pull request. */
  summary_markdown?: string;
};

/** The answer to "how do I run it, and on how much": the command line, the sizes, and what they
 * were measured on, with ways to take them away. */
export function AnswerCard({
  recommendation,
  experiment,
  deployTo,
  progress,
}: {
  recommendation: Recommendation;
  experiment: string;
  deployTo: string | undefined;
  progress?: Progress;
}) {
  const badge = badgeOf(recommendation);
  return (
    <Paper withBorder p="lg" radius="sm" style={{ borderColor: "var(--mantine-color-teal-6)", borderWidth: 2 }}>
      <Stack gap="md">
        <Group gap="xs">
          <Text fw={600}>Tuned configuration</Text>
          <Badge variant="light" color={badge.color}>
            {badge.label}
          </Badge>
        </Group>
        <Reached progress={progress} />
        <Stack gap={4}>
          <Text size="sm" fw={600}>
            Run it with
          </Text>
          <Group gap="xs" align="start" wrap="nowrap">
            <Code block style={{ flex: 1, wordBreak: "break-all", whiteSpace: "pre-wrap" }}>
              {recommendation.command}
            </Code>
            <CopyButton value={recommendation.command}>
              {({ copied, copy }) => (
                <Button variant="default" size="xs" onClick={copy}>
                  {copied ? "Copied" : "Copy"}
                </Button>
              )}
            </CopyButton>
          </Group>
        </Stack>
        <Sizes recommendation={recommendation} />
        {recommendation.measured_for && <MeasuredOn measured={recommendation.measured_for} />}
        <Group gap="sm">
          {recommendation.summary_markdown && (
            <CopyButton value={recommendation.summary_markdown}>
              {({ copied, copy }) => (
                <Button variant="default" size="xs" onClick={copy}>
                  {copied ? "Copied" : "Copy as Markdown"}
                </Button>
              )}
            </CopyButton>
          )}
          {recommendation.deployment_patch && (
            <Anchor
              size="sm"
              href={`data:application/json;charset=utf-8,${encodeURIComponent(
                JSON.stringify(recommendation.deployment_patch, null, 2),
              )}`}
              download={`${experiment}-patch.json`}
            >
              Download patch
            </Anchor>
          )}
        </Group>
        {deployTo && <DeployRecommendation targetId={deployTo} knobs={recommendation.knobs} />}
        {(recommendation.notes ?? []).map((note) => (
          <Text key={note} size="sm" c="dimmed">
            {note}
          </Text>
        ))}
        {recommendation.infeasible.length > 0 && (
          <Text size="sm" c="dimmed">
            {recommendation.infeasible.length} configuration
            {recommendation.infeasible.length === 1 ? "" : "s"} did not boot; the steps below say why.
          </Text>
        )}
      </Stack>
    </Paper>
  );
}

/** "Give it": GPUs, GPU memory, CPU, memory and /dev/shm, each saying where it comes from. */
function Sizes({ recommendation }: { recommendation: Recommendation }) {
  const { resources, kv_sizing: kv } = recommendation;
  const rows: { name: string; request: string; limit: string; note?: string }[] = [];
  if (resources?.gpus != null)
    rows.push({
      name: "GPUs",
      request: resources.gpu_model ? `${resources.gpus} × ${resources.gpu_model}` : String(resources.gpus),
      limit: String(resources.gpus),
      note:
        resources.gpu_memory_bytes != null
          ? // Mixed cards name no model; the figure is then the smallest card's.
            `${formatBytes(resources.gpu_memory_bytes)} ${resources.gpu_model ? "each" : "on the smallest card"}, from the host's record`
          : undefined,
    });
  if (kv)
    rows.push({
      name: "GPU memory",
      request: `${kv.requested_gib} GiB`,
      limit: "",
      note:
        kv.bound === "memory"
          ? `KV cache ${kv.kv_cache_gib} GiB, sized by the memory free after warmup, below the ${kv.requested_gib} GiB gpu_memory_utilization allows: a higher utilization would not add any`
          : `KV cache ${kv.kv_cache_gib} GiB, sized by gpu_memory_utilization`,
    });
  if (resources) {
    for (const [name, bounds] of [
      ["CPU", resources.cpu],
      ["Memory", resources.memory],
    ] as const) {
      rows.push(
        bounds
          ? { name, request: bounds.request ?? "", limit: bounds.limit ?? "" }
          : { name, request: "Not sized", limit: "" },
      );
    }
    if (resources.shm_size)
      rows.push({
        name: "/dev/shm",
        request: resources.shm_size,
        limit: "",
        note: "As set on the server, not measured",
      });
  }
  if (rows.length === 0) return null;
  return (
    <Stack gap={4}>
      <Text size="sm" fw={600}>
        Give it
      </Text>
      <Table.ScrollContainer minWidth={360}>
        <Table verticalSpacing={4} maw={720} aria-label="Resources to give the server">
          <Table.Thead>
            <Table.Tr>
              <Table.Th>Resource</Table.Th>
              <Table.Th>Request</Table.Th>
              <Table.Th>Limit</Table.Th>
              <Table.Th />
            </Table.Tr>
          </Table.Thead>
          <Table.Tbody>
            {rows.map((row) => (
              <Table.Tr key={row.name}>
                <Table.Td>{row.name}</Table.Td>
                <Table.Td ff="monospace">{row.request}</Table.Td>
                <Table.Td ff="monospace">{row.limit}</Table.Td>
                <Table.Td fz="xs" c="dimmed">
                  {row.note}
                </Table.Td>
              </Table.Tr>
            ))}
          </Table.Tbody>
        </Table>
      </Table.ScrollContainer>
      {resources?.gpu_warning && (
        <Text size="sm" c="red" fw={600}>
          {resources.gpu_warning}
        </Text>
      )}
      {resources?.reason ? (
        <Text size="sm" c="dimmed">
          {resources.reason}
        </Text>
      ) : (
        resources?.confidence && (
          <Text size="sm" c="dimmed">
            CPU and memory from {resources.sized_from.length} run{resources.sized_from.length === 1 ? "" : "s"},{" "}
            {resources.confidence} confidence.
          </Text>
        )
      )}
    </Stack>
  );
}

// The one objective whose figure reads as requests a second at the SLOs.
const SLO_MAX: ObjectiveName = "slo_max_rps";

/** What the configuration reached at the SLOs, and where the session started. */
function Reached({ progress }: { progress?: Progress }) {
  // Only SLO-max RPS reads as "RPS at the SLOs"; other objectives keep their own figures below.
  if (progress?.objective !== SLO_MAX) return null;
  const { reached, baseline } = progress;
  const rps = (figure: Figure) => `${figure.is_lower_bound ? "at least " : ""}${formatNumber(figure.value, 3)} RPS`;
  // A ratio over a lower-bound baseline would overstate the gain, so it is left out.
  const ratio = baseline && !baseline.is_lower_bound && baseline.value > 0 ? reached.value / baseline.value : null;
  return (
    <Text size="sm">
      <Text span fw={600}>
        Reached {rps(reached)}
      </Text>{" "}
      at the SLOs
      {baseline &&
        `, from ${rps(baseline)} for the first configuration run${ratio != null ? ` (${formatNumber(ratio, 2)}×)` : ""}`}
      .
    </Text>
  );
}

/** One sentence: the answer holds for this model, hardware, workload and SLOs. */
function MeasuredOn({ measured }: { measured: NonNullable<Recommendation["measured_for"]> }) {
  const where = measured.host_endpoint
    ? `the host at ${measured.host_endpoint}`
    : `${measured.gpus} GPU${measured.gpus === 1 ? "" : "s"} with ${measured.image}`;
  const slos = Object.entries(measured.slos)
    .map(([name, value]) => `${name} ${value}`)
    .join(", ");
  return (
    <Text size="sm">
      <Text span fw={600}>
        Measured on
      </Text>{" "}
      {measured.model}, {where}, workload {measured.preset}
      {measured.pool ? ` (${measured.pool})` : ""}
      {slos ? `, SLOs ${slos}` : ""}.
    </Text>
  );
}

/** Repeats that ran but did not separate the top configurations are not a confirmation: the
 * command line is the best mean, and the badge says the difference was within noise. */
function badgeOf(recommendation: Recommendation): {
  label: string;
  color: string;
} {
  if (!recommendation.confirmed) return { label: "Unconfirmed: the budget ran out first", color: "yellow" };
  if (recommendation.evidence.configurations === 1)
    return { label: "The only configuration that ran: nothing to compare it with", color: "yellow" };
  if (recommendation.evidence.is_significant === false)
    return {
      label: "Repeated, no significant winner: the best mean, within noise of the runner-up",
      color: "yellow",
    };
  return {
    label: `Confirmed, ${recommendation.evidence.confidence ?? "medium"} confidence`,
    color: "teal",
  };
}

/** Deploys the winner on the session's managed server, then opens the server to watch it boot. */
function DeployRecommendation({ targetId, knobs }: { targetId: string; knobs: VllmKnobs }) {
  const deployGate = useGate("targets.write");
  const { deploy } = useManagedTargetActions(targetId);
  const target = useManagedTarget(targetId);
  const navigate = useNavigate();
  const isDeleted = target.error instanceof ApiError && target.error.status === 404;
  return (
    <Stack gap={4}>
      <Group>
        <Button
          size="xs"
          loading={deploy.isPending}
          disabled={deployGate.disabled || isDeleted}
          title={deployGate.title ?? (isDeleted ? "Its managed server was deleted" : undefined)}
          onClick={() => deploy.mutate(knobs, { onSuccess: () => navigate(`/managed-targets/${targetId}`) })}
        >
          Deploy this configuration
        </Button>
      </Group>
      {deploy.isError && (
        <Text size="sm" c="red" role="alert">
          {deploy.error.message}
        </Text>
      )}
    </Stack>
  );
}
