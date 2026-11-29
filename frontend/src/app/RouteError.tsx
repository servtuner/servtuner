import { Alert, Anchor, Button, Stack, Text } from "@mantine/core";
import { isRouteErrorResponse, Link, useRouteError } from "react-router";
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
        <Text size="sm">{describe(error)}</Text>
      </Alert>
      <Anchor component={Link} to="/">
        Back to the overview
      </Anchor>
    </Stack>
  );
}

/** An error as a sentence: an Error's message, a route response's status, else its text. */
function describe(error: unknown): string {
  if (error instanceof Error) return error.message;
  if (isRouteErrorResponse(error)) return `${error.status} ${error.statusText}`.trim();
  if (typeof error === "string") return error;
  try {
    return JSON.stringify(error);
  } catch {
    return "An unknown error";
  }
}
