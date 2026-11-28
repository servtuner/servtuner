import { Alert, Code, Stack, Text, UnstyledButton } from "@mantine/core";
import { useState } from "react";
import { ApiError } from "../api/client";

/**
 * A failed request: what was wrong, in sentences (ApiError.message), and the raw request and body
 * behind "Details" for whoever needs to report it.
 */
export function QueryError({ title, error }: { title: string; error: Error }) {
  const [open, setOpen] = useState(false);
  const raw = error instanceof ApiError ? [error.request, error.detail].filter(Boolean).join("\n") : "";
  return (
    <Alert color="red" title={title} role="alert">
      <Stack gap={4}>
        {error instanceof ApiError && error.problems.length > 1 ? (
          error.problems.map((problem) => <Text key={problem}>{problem}</Text>)
        ) : (
          <Text>{error.message}</Text>
        )}
        {raw && (
          <>
            <UnstyledButton onClick={() => setOpen((value) => !value)} aria-expanded={open}>
              <Text size="xs" c="dimmed">
                {open ? "Hide details" : "Details"}
              </Text>
            </UnstyledButton>
            {open && <Code block>{raw}</Code>}
          </>
        )}
      </Stack>
    </Alert>
  );
}
