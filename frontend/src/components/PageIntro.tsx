import { Anchor, Text } from "@mantine/core";
import type { ReactNode } from "react";

// The user documentation; each page links its own guide.
export const DOCS_BASE = "https://docs.servtuner.dev";

/** A page's introduction: one sentence, then "Learn more" on its docs page (e.g. "guides/targets"). */
export function PageIntro({ docs, children }: { docs: string; children: ReactNode }) {
  return (
    <Text c="dimmed" size="sm" maw={720}>
      {children}{" "}
      <Anchor href={`${DOCS_BASE}/${docs}/`} target="_blank" rel="noreferrer" size="sm">
        Learn more
      </Anchor>
    </Text>
  );
}
