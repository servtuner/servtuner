import { Anchor, Text } from "@mantine/core";
import { Link } from "react-router";
import { useListedManagedTarget } from "../../api/hooks";
import { deletedLabel } from "./targetLabel";

/** A managed server by name, linking to its page; a deleted one as plain text, by the name the session or run
 * kept (``keptName``) when it has one, so no link leads to a 404. */
export function ManagedTargetLink({ targetId, keptName }: { targetId: string; keptName?: string | null }) {
  const { target, isDeleted } = useListedManagedTarget(targetId);
  if (isDeleted)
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
