import { Button, Code, Group, Loader, ScrollArea, SegmentedControl, Stack, Text, Title } from "@mantine/core";
import type { UseQueryResult } from "@tanstack/react-query";
import { TAIL_CHOICES } from "./logTail";

const LOG_HEIGHT_PX = 420; // about 25 lines before the box scrolls

/** The end of a process's log, as the api reads it (a managed server's, or a run's bench). */
export function LogView({
  title,
  log,
  tailLines,
  onTailLines,
  following,
}: {
  title: string;
  log: UseQueryResult<{ source: string; lines: string[] }>;
  tailLines: string;
  onTailLines: (value: string) => void;
  /** What the log follows while it refreshes on its own ("the boot", "the run"), if anything. */
  following?: string;
}) {
  return (
    <Stack gap="xs">
      <Group justify="space-between" maw={900}>
        <Title order={4}>{title}</Title>
        <Group gap="xs">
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
      {log.isError && (
        <Text size="sm" c="red">
          Could not read the {title}: {log.error.message}
        </Text>
      )}
      {log.isSuccess && (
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
