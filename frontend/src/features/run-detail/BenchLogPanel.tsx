import { useState } from "react";
import { useRunLog } from "../../api/hooks";
import { LogView } from "../../components/LogView";
import { TAIL_CHOICES } from "../../components/logTail";

/** bench's log while the run is active; a finished run keeps it as bench.log under Files. */
export function BenchLogPanel({ runId }: { runId: string }) {
  const [tailLines, setTailLines] = useState(TAIL_CHOICES[0]!);
  const log = useRunLog(runId, Number(tailLines));
  return <LogView title="Bench log" log={log} tailLines={tailLines} onTailLines={setTailLines} following="the run" />;
}
