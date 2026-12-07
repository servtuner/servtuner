import { SegmentedControl, Stack, Text, Title } from "@mantine/core";
import { useState } from "react";
import { useCan } from "../../api/auth";
import { useManagedTargetLogs } from "../../api/hooks";
import type { LogContainer } from "../../api/types";
import { LMCACHE_SIDECAR_LABEL } from "../../api/kvOffload";
import { LogView } from "../../components/LogView";
import { TAIL_CHOICES } from "../../components/logTail";

type LogPanelProps = {
  targetId: string;
  isBooting: boolean;
  /** vLLM or SGLang, as the log is its. */
  serverName: string;
  /** LMCache runs in a sidecar, whose container has a log of its own. */
  hasSidecar?: boolean;
};

/** The end of vLLM's log: why a boot failed, or what a running vLLM is doing, without kubectl or SSH.
 * A server's own log may hold more than a run's, so it needs logs.read: other roles see why, and no
 * request is made that the api would refuse. */
export function LogPanel(props: LogPanelProps) {
  const canRead = useCan("logs.read");
  if (!canRead) {
    return (
      <Stack gap="xs">
        <Title order={4}>{props.serverName} log</Title>
        <Text size="sm" c="dimmed">
          Reading the {props.serverName} log needs an operator or an admin.
        </Text>
      </Stack>
    );
  }
  return <ReadableLogPanel {...props} />;
}

function ReadableLogPanel({ targetId, isBooting, serverName, hasSidecar }: LogPanelProps) {
  const [tailLines, setTailLines] = useState(TAIL_CHOICES[0]!);
  const [chosen, setContainer] = useState<LogContainer>("vllm");
  const container = hasSidecar ? chosen : "vllm";
  const log = useManagedTargetLogs(targetId, Number(tailLines), isBooting, container);
  return (
    <LogView
      title={`${container === "lmcache" ? "LMCache" : serverName} log`}
      log={log}
      tailLines={tailLines}
      onTailLines={setTailLines}
      following={isBooting ? "the boot" : undefined}
      source={
        hasSidecar && (
          <SegmentedControl
            size="xs"
            aria-label="Whose log"
            value={container}
            onChange={(value) => setContainer(value as LogContainer)}
            data={[
              { value: "vllm", label: serverName },
              { value: "lmcache", label: LMCACHE_SIDECAR_LABEL },
            ]}
          />
        )
      }
    />
  );
}
