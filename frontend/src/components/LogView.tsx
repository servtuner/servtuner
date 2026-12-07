import { Button, Code, Group, Loader, ScrollArea, SegmentedControl, Stack, Text, Title } from "@mantine/core";
import type { UseQueryResult } from "@tanstack/react-query";
import { TAIL_CHOICES } from "./logTail";
import { showsData } from "../api/queryClient";
import { QueryFailure } from "./QueryError";

const LOG_HEIGHT_PX = 420; // about 25 lines before the box scrolls

/** The end of a process's log, as the api reads it (a managed server's, or a run's bench). */
export function LogView({
  title,
  log,
  tailLines,
  onTailLines,
  following,
  source,
}: {
  title: string;
  log: UseQueryResult<{ source: string; lines: string[] }>;
  tailLines: string;
  onTailLines: (value: string) => void;
  /** What the log follows while it refreshes on its own ("the boot", "the run"), if anything. */
  following?: string;
  /** A choice of whose log it is, beside the window's, if the caller offers one. */
  source?: React.ReactNode;
}) {
  return (
    <Stack gap="xs">
      <Group justify="space-between" maw={900}>
        <Title order={4}>{title}</Title>
        <Group gap="xs">
          {source}
          <SegmentedControl
            size="xs"
            value={tailLines}
            onChange={onTailLines}
            data={TAIL_CHOICES.map((value) => ({ value, label: `Last ${value} lines` }))}
          />
          <Button variant="default" size="xs" loading={log.isFetching} onClick={() => log.refetch()}>
            Refresh
          </Button>
        </Group>
      </Group>
      {log.isPending && <Loader size="sm" aria-label={`Loading the ${title}`} />}
      <QueryFailure query={log} what={`the ${title}`} />
      {showsData(log) && (
        <>
          <Text size="xs" c="dimmed">
            From {log.data.source}
            {following && `, following ${following}`}
          </Text>
          {log.data.lines.length > 0 ? (
            <ScrollArea.Autosize mah={LOG_HEIGHT_PX} maw={900}>
              <Code block aria-label={title}>
                {log.data.lines.join("\n")}
              </Code>
            </ScrollArea.Autosize>
          ) : (
            <Text size="sm" c="dimmed">
              No log lines yet.
            </Text>
          )}
        </>
      )}
    </Stack>
  );
}
