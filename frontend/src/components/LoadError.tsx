import { Anchor, Stack } from "@mantine/core";
import { Link } from "react-router";
import { QueryError } from "./QueryError";

/** A page whose object could not be loaded, or no longer exists: why, and the way back to its list. */
export function LoadError({ title, error, to, back }: { title: string; error: Error; to: string; back: string }) {
  return (
    <Stack gap="md" align="flex-start">
      <QueryError title={title} error={error} />
      <Anchor component={Link} to={to} size="sm">
        {back}
      </Anchor>
    </Stack>
  );
}
