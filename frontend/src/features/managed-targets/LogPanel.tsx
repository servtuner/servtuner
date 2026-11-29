import { useState } from "react";
import { useManagedTargetLogs } from "../../api/hooks";
import { LogView } from "../../components/LogView";
import { TAIL_CHOICES } from "../../components/logTail";

/** The end of vLLM's log: why a boot failed, or what a running vLLM is doing, without kubectl or SSH. */
export function LogPanel({
  targetId,
  isBooting,
  serverName,
}: {
  targetId: string;
  isBooting: boolean;
  /** vLLM or SGLang, as the log is its. */
  serverName: string;
}) {
  const [tailLines, setTailLines] = useState(TAIL_CHOICES[0]!);
  const log = useManagedTargetLogs(targetId, Number(tailLines), isBooting);
  return (
    <LogView
      title={`${serverName} log`}
      log={log}
      tailLines={tailLines}
      onTailLines={setTailLines}
      following={isBooting ? "the boot" : undefined}
    />
  );
}
