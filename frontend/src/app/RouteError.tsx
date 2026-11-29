import { Alert, Anchor, Button, Stack, Text } from "@mantine/core";
import { Link, useRouteError } from "react-router";
import { isStaleBuildError } from "./staleBuild";

/** What a page that failed to render shows, instead of React Router's raw error. */
export function RouteError() {
  const error = useRouteError();
  if (isStaleBuildError(error))
    return (
      <Stack m="md" maw={640}>
        <Alert color="blue" title="servtuner was updated">
          <Stack gap="sm" align="start">
            <Text size="sm">servtuner was updated since this page opened. Reload to get the new version.</Text>
            <Button size="xs" onClick={() => window.location.reload()}>
              Reload
            </Button>
          </Stack>
        </Alert>
      </Stack>
    );
  return (
    <Stack m="md" maw={640}>
      <Alert color="red" title="Something went wrong">
        <Text size="sm">{error instanceof Error ? error.message : String(error)}</Text>
      </Alert>
      <Anchor component={Link} to="/">
        Back to the overview
      </Anchor>
    </Stack>
  );
}
