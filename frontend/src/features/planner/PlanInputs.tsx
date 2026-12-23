import { MultiSelect, NumberInput, SimpleGrid, Stack, Switch, Text, TextInput, Title } from "@mantine/core";
import { NumberField } from "../../components/NumberField";
import { useRuns } from "../../api/hooks";
import type { PlanRequest } from "../../api/types";
import { FIELD_GRID_STYLE } from "../../components/layout";
import { nameWithId } from "../../components/runName";
import { scalesOut } from "../../api/runStatus";
import { DEFAULT_REPLICA_HEADROOM } from "./slos";

type Slos = PlanRequest["slos"];
type DurationSlo = Exclude<keyof Slos, "max_error_rate">;

const SLO_FIELDS: { key: DurationSlo; label: string; placeholder: string }[] = [
  { key: "ttft_p95", label: "TTFT p95", placeholder: "e.g. 500ms" },
  { key: "ttft_p99", label: "TTFT p99", placeholder: "e.g. 1s" },
  { key: "e2e_p95", label: "E2E p95", placeholder: "e.g. 2s" },
  { key: "e2e_p99", label: "E2E p99", placeholder: "e.g. 3s" },
  { key: "itl_p95", label: "ITL p95", placeholder: "e.g. 50ms" },
];

// The run picker lists this many recent succeeded runs.
const RUN_CHOICES = 200;

/** The planner's left panel: runs, traffic, SLOs, availability and headroom. */
export function PlanInputs({
  request,
  onRequest,
  runIds,
  onRunIds,
}: {
  request: PlanRequest;
  onRequest: (request: PlanRequest) => void;
  runIds: string[];
  onRunIds: (runIds: string[]) => void;
}) {
  const runs = useRuns({ status: "succeeded", limit: RUN_CHOICES });
  const choices = (runs.data ?? []).map((run) => ({
    value: run.id,
    label: nameWithId(run),
  }));
  // Replicas, zones and N+1 apply to routers; a model server is planned as one server. A run not listed
  // (its type unknown here) keeps them shown.
  const typeOf = new Map((runs.data ?? []).map((run) => [run.id, run.target_type]));
  const hasRouter = runIds.length === 0 || runIds.some((id) => !typeOf.has(id) || scalesOut(typeOf.get(id) ?? ""));
  // A run named in the URL or a saved scenario stays selectable even when it is not listed.
  for (const id of runIds) if (!choices.some((choice) => choice.value === id)) choices.push({ value: id, label: id });
  const set = (patch: Partial<PlanRequest>) => onRequest({ ...request, ...patch });
  const setSlo = (key: DurationSlo, value: string) => {
    const slos: Slos = { ...request.slos };
    if (value.trim()) slos[key] = value.trim();
    else delete slos[key];
    set({ slos });
  };
  // The schema defaults, so each field can be changed on its own.
  const availability = { min_replicas: 2, spare: false, zones: 1, ...request.availability };
  // Only a count the plan can take: "0" or "2." on the way to another number is not sent.
  const setCount = (name: "min_replicas" | "zones") => (value: number | null) => {
    if (value !== null && Number.isInteger(value) && value >= 1)
      set({ availability: { ...availability, [name]: value } });
  };
  return (
    <Stack gap="md">
      <MultiSelect
        label="Configurations"
        description="Analysed runs; each becomes a tier, or an alternative for the same tier"
        data={choices}
        value={runIds}
        onChange={onRunIds}
        searchable
      />
      <Title order={5}>Traffic</Title>
      <SimpleGrid cols={2} style={FIELD_GRID_STYLE}>
        {/* Emptied, a number the plan needs keeps its last value: the plan stays until another is typed. */}
        <NumberField
          label="Peak RPS"
          min={0}
          value={request.peak_rps}
          onChange={(value) => value !== null && set({ peak_rps: value })}
        />
        {/* The HPA minimum: a router's; one server has no autoscaler. */}
        {hasRouter && (
          <NumberInput
            label="Baseline RPS"
            description="Optional, sets the HPA minimum"
            min={0}
            value={request.baseline_rps ?? ""}
            onChange={(value) => set({ baseline_rps: value === "" ? undefined : Number(value) })}
          />
        )}
      </SimpleGrid>
      <Title order={5}>SLOs</Title>
      <SimpleGrid cols={2} style={FIELD_GRID_STYLE}>
        {SLO_FIELDS.map((field) => (
          <TextInput
            key={field.key}
            label={field.label}
            placeholder={field.placeholder}
            value={request.slos?.[field.key] ?? ""}
            onChange={(e) => setSlo(field.key, e.currentTarget.value)}
          />
        ))}
      </SimpleGrid>
      <Text size="xs" c="dimmed">
        Capacity is recomputed for these SLOs from the measured curves, interpolating only between measured stages.
      </Text>
      <Title order={5}>{hasRouter ? "Availability and headroom" : "Headroom"}</Title>
      <SimpleGrid cols={2} style={FIELD_GRID_STYLE}>
        {hasRouter && (
          <>
            <NumberField
              label="Minimum replicas"
              min={1}
              value={availability.min_replicas ?? 2}
              onChange={setCount("min_replicas")}
            />
            <NumberField
              label="Zones"
              description="Replicas round up to a multiple"
              min={1}
              value={availability.zones ?? 1}
              onChange={setCount("zones")}
            />
          </>
        )}
        <NumberField
          label="Headroom"
          description={hasRouter ? "Spare capacity per replica" : "Capacity kept free under the SLO-max"}
          min={0}
          max={90}
          suffix="%"
          placeholder={`Default: ${DEFAULT_REPLICA_HEADROOM * 100}%`}
          // 0.07 × 100 is 7.000000000000001: six digits hide floating point's noise, not the user's decimals.
          value={request.replica_headroom == null ? null : Number((request.replica_headroom * 100).toPrecision(6))}
          onChange={(value) => set({ replica_headroom: value === null ? undefined : value / 100 })}
        />
        <NumberInput
          label="Burst factor"
          min={1}
          step={0.1}
          decimalScale={2}
          placeholder="Default: 1"
          value={request.burst_factor ?? ""}
          onChange={(value) => set({ burst_factor: value === "" ? undefined : Number(value) })}
        />
      </SimpleGrid>
      {hasRouter && (
        <Switch
          label="N+1: one replica beyond the peak"
          checked={availability.spare ?? false}
          onChange={(e) => set({ availability: { ...availability, spare: e.currentTarget.checked } })}
        />
      )}
    </Stack>
  );
}
