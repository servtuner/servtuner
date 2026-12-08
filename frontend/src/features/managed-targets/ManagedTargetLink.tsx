import { Anchor, Text } from "@mantine/core";
import { Link } from "react-router";
import { ApiError } from "../../api/client";
import { useManagedTarget } from "../../api/hooks";
import { deletedLabel } from "./targetLabel";

/** A managed server by name, linking to its page; a deleted one as plain text, so no link leads to a 404. */
export function ManagedTargetLink({ targetId }: { targetId: string }) {
  const target = useManagedTarget(targetId);
  if (target.error instanceof ApiError && target.error.status === 404)
    return (
      <Text span c="dimmed" inherit>
        {deletedLabel(targetId)}
      </Text>
    );
  return (
    <Anchor component={Link} to={`/managed-targets/${targetId}`} inherit>
      {target.data?.name ?? targetId}
    </Anchor>
  );
}
