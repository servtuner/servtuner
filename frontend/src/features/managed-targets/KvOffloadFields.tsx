import { PasswordInput, SimpleGrid, Stack, Switch, Text, TextInput } from "@mantine/core";
import { KV_OFFLOAD_ON } from "../../api/kvOffload";
import type { ManagedTarget } from "../../api/types";
import { FIELD_GRID_STYLE } from "../../components/layout";
import {
  CREDENTIAL_SET_HINT,
  DEFAULT_MEMORY_TIER_GB,
  type FormState,
  LMCACHE_DEFAULT_PORTS,
  withKvOffload,
} from "./form";
import type { Field } from "./ManagedTargetForm";

/** KV offload beside vLLM: an LMCache server whose memory tier holds the KV cache the GPU cannot.
 * The fit estimate under it counts the tier against the memory the server may use. */
export function KvOffloadFields({
  field,
  state,
  update,
  existing,
  images,
}: {
  field: Field;
  state: FormState;
  update: (change: Partial<FormState>) => void;
  existing?: ManagedTarget;
  /** The install's registry and the release's vLLM with LMCache image, which turning it on offers. */
  images: { registry?: string | null; lmcacheImage?: string | null };
}) {
  const isOn = state.fields.kvOffload === KV_OFFLOAD_ON;
  const isHost = state.placement === "host";
  const hasKey = existing?.credentials?.lmcache_api_key?.is_set ?? false;
  const willHaveKey = hasKey || Boolean(state.fields.lmcacheKey.trim() || state.fields.lmcacheHostKeySecret.trim());
  return (
    <Stack gap="xs">
      <Switch
        label="KV offload with LMCache"
        description={
          isHost
            ? "The launcher starts an LMCache server before vLLM, and vLLM offloads KV cache to its memory tier in host RAM. The host needs LMCache installed (the launcher's lmcache setting)."
            : `An LMCache server runs in vLLM's container, from the same image, which must carry LMCache${images.lmcacheImage ? " (turning this on sets servtuner's vLLM with LMCache image, unless you typed your own)" : ""}; vLLM offloads KV cache to its memory tier in the node's RAM.`
        }
        checked={isOn}
        onChange={(event) => {
          update(withKvOffload(state, event.currentTarget.checked, images));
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
              description="A Secret in the managed namespace holding LMCache's key: its frontend listens on the pod's network"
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
