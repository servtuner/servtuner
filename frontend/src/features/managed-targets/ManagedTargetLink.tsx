import { Anchor, Text } from "@mantine/core";
import { Link } from "react-router";
import { useManagedTargets } from "../../api/hooks";
import { deletedLabel } from "./targetLabel";

/** A managed server by name, linking to its page; a deleted one as plain text, by the name the session or run
 * kept (``keptName``) when it has one, so no link leads to a 404. Read from the list, which every page
 * shares, so a deleted server costs no failed request. */
export function ManagedTargetLink({ targetId, keptName }: { targetId: string; keptName?: string | null }) {
  const targets = useManagedTargets();
  const target = targets.data?.find((candidate) => candidate.id === targetId);
  if (targets.data && !target)
    return (
      <Text span c="dimmed" inherit>
        {deletedLabel(keptName ?? targetId)}
      </Text>
    );
  return (
    <Anchor component={Link} to={`/managed-targets/${targetId}`} inherit>
      {target?.name ?? keptName ?? targetId}
    </Anchor>
  );
}
