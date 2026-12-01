import { showsData } from "../../api/queryClient";
import { useState } from "react";
import { useRunFiles, useRunLog } from "../../api/hooks";
import { RUN_STATUS_META } from "../../api/runStatus";
import type { RunStatus } from "../../api/types";
import { LogView } from "../../components/LogView";
import { TAIL_CHOICES } from "../../components/logTail";

// What finalize writes; once a run has it, Files shows the log and this panel steps aside.
const BENCH_LOG_FILE = "bench.log";

/**
 * bench's log from the runner: live while the run is active, and after a failure whose bundle has
 * no bench.log (bench was killed or never started), for as long as the runner keeps it.
 */
export function BenchLogPanel({ runId, status }: { runId: string; status: RunStatus }) {
  const [tailLines, setTailLines] = useState(TAIL_CHOICES[0]!);
  const isActive = !RUN_STATUS_META[status].isTerminal;
  const files = useRunFiles(runId, status);
  const hasNoBundleLog =
    status !== "succeeded" && showsData(files) && !files.data.some((file) => file.path === BENCH_LOG_FILE);
  const isShown = isActive || (RUN_STATUS_META[status].isTerminal && hasNoBundleLog);
  const log = useRunLog(runId, Number(tailLines), { enabled: isShown, isActive });
  if (!isShown) return null;
  return (
    <LogView
      title="Bench log"
      log={log}
      tailLines={tailLines}
      onTailLines={setTailLines}
      following={isActive ? "the run" : undefined}
    />
  );
}
