import { Anchor, Text } from "@mantine/core";
import { Link } from "react-router";
import { ApiError } from "../../api/client";
import { useManagedTarget } from "../../api/hooks";
import { deletedLabel } from "./targetLabel";

/** A managed server by name, linking to its page; a deleted one as plain text, by the name the session or run
 * kept (``keptName``) when it has one, so no link leads to a 404. */
export function ManagedTargetLink({ targetId, keptName }: { targetId: string; keptName?: string | null }) {
  const target = useManagedTarget(targetId);
  if (target.error instanceof ApiError && target.error.status === 404)
    return (
      <Text span c="dimmed" inherit>
        {deletedLabel(keptName ?? targetId)}
      </Text>
    );
  return (
    <Anchor component={Link} to={`/managed-targets/${targetId}`} inherit>
      {target.data?.name ?? keptName ?? targetId}
    </Anchor>
  );
}
