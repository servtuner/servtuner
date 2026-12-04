import { SimpleGrid, Stack, Switch, Text, TextInput } from "@mantine/core";
import { KV_OFFLOAD_ON } from "../../api/kvOffload";
import { FIELD_GRID_STYLE } from "../../components/layout";
import { DEFAULT_MEMORY_TIER_GB, type FormState, LMCACHE_DEFAULT_PORTS } from "./form";
import type { Field } from "./ManagedTargetForm";

/** KV offload beside vLLM: an LMCache server whose memory tier holds the KV cache the GPU cannot.
 * The fit estimate under it counts the tier against the memory the server may use. */
export function KvOffloadFields({
  field,
  state,
  update,
}: {
  field: Field;
  state: FormState;
  update: (change: Partial<FormState>) => void;
}) {
  const isOn = state.fields.kvOffload === KV_OFFLOAD_ON;
  const isHost = state.placement === "host";
  return (
    <Stack gap="xs">
      <Switch
        label="KV offload with LMCache"
        description={
          isHost
            ? "The launcher starts an LMCache server before vLLM, and vLLM offloads KV cache to its memory tier in host RAM. The host needs LMCache installed (the launcher's lmcache setting)."
            : "An LMCache server runs in vLLM's container, from the same image, which must carry LMCache; vLLM offloads KV cache to its memory tier in the node's RAM."
        }
        checked={isOn}
        onChange={(event) => {
          const checked = event.currentTarget.checked;
          update({ fields: { ...state.fields, kvOffload: checked ? KV_OFFLOAD_ON : "off" } });
        }}
      />
      {isOn && (
        <SimpleGrid cols={{ base: 1, md: 2 }} style={FIELD_GRID_STYLE}>
          <TextInput
            label="Memory tier (GB)"
            description={
              isHost
                ? "Host RAM LMCache pins; the launcher refuses more than the host has free"
                : "RAM LMCache pins, counted inside the container's Memory"
            }
            placeholder={`e.g. ${DEFAULT_MEMORY_TIER_GB}`}
            inputMode="decimal"
            {...field("memoryTierGb")}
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
            </>
          ) : (
            <TextInput
              label="LMCache key Secret"
              description="A Secret in the managed namespace holding LMCache's key: its frontend listens on the pod's network"
              placeholder="e.g. lmcache-key"
              spellCheck={false}
              {...field("lmcacheKeySecret")}
            />
          )}
        </SimpleGrid>
      )}
      {isOn && isHost && (
        <Text size="xs" c="dimmed">
          On a host, LMCache&apos;s frontend stays on loopback, so runs carry no LMCache series and the server cannot be
          tuned with KV offload yet.
        </Text>
      )}
    </Stack>
  );
}
