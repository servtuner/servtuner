import {
  Autocomplete,
  PasswordInput,
  SegmentedControl,
  SimpleGrid,
  Stack,
  Switch,
  Text,
  TextInput,
} from "@mantine/core";
import { KV_OFFLOAD_ON, LMCACHE_PLACEMENT_LABEL, type LMCachePlacement } from "../../api/kvOffload";
import type { ManagedTarget } from "../../api/types";
import { FIELD_GRID_STYLE } from "../../components/layout";
import {
  CREDENTIAL_SET_HINT,
  DEFAULT_MEMORY_TIER_GB,
  type FormState,
  LMCACHE_DEFAULT_PORTS,
  withKvOffload,
  withLMCachePlacement,
} from "./form";
import type { Field } from "./ManagedTargetForm";

/** What the install says about LMCache in a sidecar (GET /run-defaults). */
export type SidecarDefaults = {
  /** Why this cluster cannot run one (capabilities.lmcache_sidecar), or null. */
  unavailable?: string | null;
  /** Why one may not be allocated now, though it can be saved (sidecar_warning), or null. */
  warning?: string | null;
  /** The DeviceClasses its GPU claim can name, suggested as one is typed; empty or absent: unknown. */
  deviceClasses?: string[] | null;
  /** What it runs when the target leaves them unset. */
  deviceClass?: string;
  image?: string;
};

/** KV offload beside vLLM: an LMCache server whose memory tier holds the KV cache the GPU cannot.
 * The fit estimate under it counts the tier against the memory the server may use. */
export function KvOffloadFields({
  field,
  state,
  update,
  existing,
  images,
  sidecar,
}: {
  field: Field;
  state: FormState;
  update: (change: Partial<FormState>) => void;
  existing?: ManagedTarget;
  /** The install's registry and the release's vLLM with LMCache image, which turning it on offers. */
  images: { registry?: string | null; lmcacheImage?: string | null };
  sidecar: SidecarDefaults;
}) {
  const isOn = state.fields.kvOffload === KV_OFFLOAD_ON;
  const isHost = state.placement === "host";
  const isSidecar = !isHost && state.fields.lmcachePlacement === "sidecar";
  const hasKey = existing?.credentials?.lmcache_api_key?.is_set ?? false;
  const willHaveKey = hasKey || Boolean(state.fields.lmcacheKey.trim() || state.fields.lmcacheHostKeySecret.trim());
  return (
    <Stack gap="xs">
      <Switch
        label="KV offload with LMCache"
        description={
          isHost
            ? "The launcher starts an LMCache server before vLLM, and vLLM offloads KV cache to its memory tier in host RAM. The host needs LMCache installed (the launcher's lmcache setting)."
            : `vLLM offloads KV cache to an LMCache server's memory tier in the node's RAM. vLLM's image must carry LMCache${images.lmcacheImage ? " (turning this on sets servtuner's vLLM with LMCache image, unless you typed your own)" : ""}.`
        }
        checked={isOn}
        onChange={(event) => {
          update(withKvOffload(state, event.currentTarget.checked, images));
        }}
      />
      {isOn && !isHost && (
        <PlacementChoice
          state={state}
          setPlacement={(placement) => update(withLMCachePlacement(state, placement))}
          unavailable={sidecar.unavailable}
          warning={sidecar.warning}
          stored={existing?.spec.placement === "kubernetes" ? existing.spec.kv_offload?.placement : undefined}
        />
      )}
      {isOn && isSidecar && (
        <SidecarSettings
          field={field}
          sidecar={sidecar}
          setDeviceClass={(sidecarDeviceClass) => update({ fields: { ...state.fields, sidecarDeviceClass } })}
        />
      )}
      {isOn && (
        <SimpleGrid cols={{ base: 1, md: 2 }} style={FIELD_GRID_STYLE}>
          <TextInput
            label="Memory tier (GB)"
            description={
              isHost
                ? "Host RAM LMCache pins; the launcher refuses more than the host has free"
                : isSidecar
                  ? "RAM LMCache pins, in the sidecar's own memory limit beside vLLM's Memory"
                  : "RAM LMCache pins, counted inside the container's Memory"
            }
            placeholder={`e.g. ${DEFAULT_MEMORY_TIER_GB}`}
            inputMode="decimal"
            {...field("memoryTierGb")}
          />
          <TextInput
            label="Disk tier (GB)"
            description={
              isHost
                ? "Optional: disk behind the memory tier, in a directory the launcher owns (its lmcache_disk_dir), emptied at every start"
                : "Optional: disk behind the memory tier, a volume on the node's disk that starts empty with every pod"
            }
            placeholder="None"
            inputMode="decimal"
            {...field("diskTierGb")}
          />
          {isHost ? (
            <>
              <TextInput
                label="LMCache request port"
                description="On the host's loopback, where vLLM's connector reaches it"
                placeholder={`Default: ${LMCACHE_DEFAULT_PORTS.port}`}
                inputMode="numeric"
                {...field("lmcachePort")}
              />
              <TextInput
                label="LMCache frontend port"
                description="Its HTTP frontend: health, status and metrics"
                placeholder={`Default: ${LMCACHE_DEFAULT_PORTS.http}`}
                inputMode="numeric"
                {...field("lmcacheHttpPort")}
              />
              <PasswordInput
                label="LMCache key"
                description={
                  hasKey
                    ? CREDENTIAL_SET_HINT
                    : "Optional: the key the launcher gives LMCache (its lmcache-api-key-file). With it the next deploy opens the frontend on the host's network, so runs read LMCache and the server can be tuned. Kept in a Secret servtuner owns, write-only."
                }
                autoComplete="off"
                {...field("lmcacheKey")}
              />
              <TextInput
                label="LMCache key Secret"
                description="Instead of pasting: a Secret in the runs namespace, key token"
                spellCheck={false}
                {...field("lmcacheHostKeySecret")}
              />
            </>
          ) : (
            <TextInput
              label="LMCache key Secret"
              description="A Secret in the managed namespace holding LMCache's key under the key token: its frontend listens on the pod's network"
              placeholder="e.g. lmcache-key"
              spellCheck={false}
              {...field("lmcacheKeySecret")}
            />
          )}
        </SimpleGrid>
      )}
      {isOn && isHost && !willHaveKey && (
        <Text size="xs" c="dimmed">
          Without LMCache&apos;s key, its frontend stays on the host&apos;s loopback: runs carry no LMCache series and
          the server cannot be tuned with KV offload.
        </Text>
      )}
    </Stack>
  );
}

const PLACEMENT_HINT: Record<LMCachePlacement, string> = {
  container: "A second process in vLLM's container, from vLLM's image, on vLLM's GPUs.",
  sidecar:
    "A container of its own in vLLM's pod, from LMCache's image, sharing vLLM's GPUs through a DRA claim: LMCache's restarts and memory are its own.",
};

/** In vLLM's container or a sidecar; a sidecar needs the cluster's DRA, so without it the choice says why not.
 * What may only keep a sidecar from being allocated now is said beside it, and it stays choosable. */
function PlacementChoice({
  state,
  setPlacement,
  unavailable,
  warning,
  stored,
}: {
  state: FormState;
  setPlacement: (placement: LMCachePlacement) => void;
  unavailable?: string | null;
  warning?: string | null;
  /** Where the saved target's LMCache runs, if it has one. */
  stored?: LMCachePlacement | null;
}) {
  const placement = state.fields.lmcachePlacement;
  return (
    <Stack gap={4}>
      <Text size="sm" fw={500}>
        Where LMCache runs
      </Text>
      <SegmentedControl
        value={placement}
        onChange={(value) => setPlacement(value as LMCachePlacement)}
        data={(["container", "sidecar"] as const).map((value) => ({
          value,
          label: LMCACHE_PLACEMENT_LABEL[value],
          // A stored sidecar stays choosable, so moving it to the container and back is not a one-way trip.
          disabled: value === "sidecar" && Boolean(unavailable) && stored !== "sidecar",
        }))}
      />
      <Text size="xs" c="dimmed">
        {PLACEMENT_HINT[placement]}
      </Text>
      {unavailable && (
        <Text size="xs" c="dimmed" aria-label="Why no sidecar">
          A sidecar is not available on this cluster: {unavailable}.
        </Text>
      )}
      {!unavailable && warning && (
        <Text size="xs" c="orange" aria-label="Sidecar warning">
          A sidecar can be saved, but its GPUs may not be allocated now: {warning}.
        </Text>
      )}
    </Stack>
  );
}

/** A sidecar's own settings: the DeviceClass its GPU claim names, and LMCache's image. */
function SidecarSettings({
  field,
  sidecar,
  setDeviceClass,
}: {
  field: Field;
  sidecar: SidecarDefaults;
  setDeviceClass: (deviceClass: string) => void;
}) {
  const deviceClass = field("sidecarDeviceClass");
  const classHint = "The DRA DeviceClass whose claim gives vLLM's and LMCache's containers the same GPUs";
  const classPlaceholder = sidecar.deviceClass ? `Default: ${sidecar.deviceClass}` : undefined;
  return (
    <SimpleGrid cols={{ base: 1, md: 2 }} style={FIELD_GRID_STYLE}>
      {/* Typed, with the cluster's classes as suggestions: a stored class outside them shows as it is. */}
      <Autocomplete
        label="GPU device class"
        description={classHint}
        placeholder={classPlaceholder}
        spellCheck={false}
        data={sidecar.deviceClasses ?? []}
        value={deviceClass.value}
        error={deviceClass.error}
        onChange={setDeviceClass}
        comboboxProps={{ withinPortal: false }}
      />
      <TextInput
        label="LMCache image"
        description="Optional: the sidecar's image, pinned to a version"
        placeholder={sidecar.image ? `Default: ${sidecar.image}` : undefined}
        spellCheck={false}
        {...field("sidecarImage")}
      />
    </SimpleGrid>
  );
}
