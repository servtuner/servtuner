import { Alert, Button, Group, NumberInput, Select, Stack, Text } from "@mantine/core";
import { useState } from "react";
import { useWorkloadPresets } from "../../api/hooks";
import type { WorkloadPreset } from "../../api/types";
import {
  customizeChanges,
  LADDER_FACTORS,
  LADDER_STAGE_DURATION,
  poolChanges,
  presetChanges,
  hintBasis,
  presetReference,
  selectedPreset,
  startingLadder,
  type Workload,
} from "./presets";
import type { Change } from "./savedTarget";

/** The Select value for a workload written out by hand (no preset). */
const CUSTOM = "custom";

function tokens(distribution: { mean: number; stddev?: number }): string {
  return distribution.stddev ? `${distribution.mean} ± ${distribution.stddev}` : `${distribution.mean}`;
}

function shape(preset: WorkloadPreset): string {
  const { dataset, conversation } = preset.workload;
  const parts = [`${tokens(dataset.input_tokens)} tokens in`];
  if (dataset.shared_prefix) {
    parts[0] += ` (a ${dataset.shared_prefix.tokens}-token prefix shared by ${dataset.shared_prefix.groups} groups)`;
  }
  parts.push(`${tokens(dataset.output_tokens)} out`);
  if (conversation) parts.push(`${conversation.turns} turns`);
  return `${parts.join(", ")}. Runs on ${preset.engines.join(", ")}.`;
}

export function WorkloadPicker({
  workload,
  engine,
  slos,
  kvTokens,
  edit,
}: {
  workload: Workload;
  slos: Record<string, unknown> | undefined;
  engine: string;
  /** The KV cache the last check of this target read, to size a sized preset's pool. */
  kvTokens: number | undefined;
  edit: (changes: Change[]) => void;
}) {
  const presets = useWorkloadPresets();
  const [gpuClass, setGpuClass] = useState<string | null>(null);
  const selected = workload?.preset;
  const preset = selectedPreset(presets.data, selected);
  if (presets.isLoadingError) {
    return (
      <Text size="sm" c="dimmed">
        Workload presets are unavailable ({presets.error.message}); the workload is on the YAML tab.
      </Text>
    );
  }
  const hint = preset?.rps_hint.find((candidate) => candidate.gpu_class === gpuClass);
  return (
    <Stack gap="xs">
      <Group align="end">
        <Select
          label="Workload"
          description="A preset fixes the request mix, so runs compare by name"
          data={[
            { value: CUSTOM, label: "Custom (dataset on the YAML tab)" },
            ...(presets.data ?? []).map((candidate) => ({
              value: presetReference(candidate),
              label: presetReference(candidate),
            })),
          ]}
          value={selected ?? CUSTOM}
          onChange={(value) => {
            const chosen = selectedPreset(presets.data, value);
            if (chosen)
              edit([...presetChanges(chosen, workload, engine, slos, preset), ...poolChanges(chosen, kvTokens)]);
          }}
          allowDeselect={false}
          disabled={presets.isPending}
          w={320}
        />
        {preset && (
          <Button variant="default" onClick={() => edit(customizeChanges(preset))}>
            Customize
          </Button>
        )}
      </Group>
      {selected && !preset && !presets.isPending && (
        <Alert color="orange" title="Unknown preset">
          {selected} is not in this servtuner&apos;s catalog; Validate will say so.
        </Alert>
      )}
      {preset && (
        <>
          <Text size="sm">{preset.description}</Text>
          <Text size="sm" c="dimmed">
            {shape(preset)}
          </Text>
          {preset.pool_sizing && (
            <NumberInput
              label="KV cache (tokens)"
              description={`Sizes the prefix pool to ${preset.pool_sizing.overflow_factor}× this, so it overflows the cache. Check connection fills it in from the target; empty runs the preset's own groups.`}
              value={workload?.pool?.kv_capacity_tokens ?? ""}
              onChange={(value) => edit(poolChanges(preset, typeof value === "number" ? value : null))}
              min={1}
              allowDecimal={false}
              thousandSeparator=","
              w={320}
            />
          )}
          <Group align="end">
            <Select
              label="GPU class"
              description={
                hint
                  ? `${hint.start_rps} RPS to start: ${hintBasis(hint)}`
                  : "For a starting ladder from the preset's hint"
              }
              data={preset.rps_hint.map((candidate) => candidate.gpu_class)}
              value={gpuClass}
              onChange={setGpuClass}
              w={220}
            />
            <Button
              variant="default"
              disabled={!hint}
              title={hint ? undefined : "Pick a GPU class first"}
              onClick={() => hint && edit([[["load", "stages"], startingLadder(hint.start_rps)]])}
            >
              Use starting ladder
            </Button>
          </Group>
          {hint && (
            <Text size="xs" c="dimmed">
              {LADDER_FACTORS.map((factor) => hint.start_rps * factor).join(", ")} RPS, {LADDER_STAGE_DURATION} each: a
              hand-written starting point, not measured capacity.
            </Text>
          )}
        </>
      )}
    </Stack>
  );
}
