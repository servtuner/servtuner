import { Text } from "@mantine/core";
import { useGate } from "../../api/auth";
import { useRunCancel } from "../../api/hooks";
import { ConfirmButton } from "../../components/ConfirmButton";
import { QueryError } from "../../components/QueryError";

/** Stop an unfinished run. bench keeps the stages it finished, so the run can still be read. */
export function CancelRunButton({ runId, name }: { runId: string; name: string }) {
  const cancel = useRunCancel(runId);
  const gate = useGate("runs.write");
  return (
    <>
      <ConfirmButton
        label="Cancel run"
        title={`Cancel ${name}?`}
        message={
          <Text size="sm">
            servtuner stops its load now. The stages it finished stay in the bundle, and the run ends as cancelled.
          </Text>
        }
        confirmLabel="Cancel run"
        keepLabel="Keep running"
        isPending={cancel.isPending}
        gate={gate}
        onConfirm={() => cancel.mutate()}
      />
      {cancel.isError && <QueryError title="Could not cancel the run" error={cancel.error} />}
    </>
  );
}
