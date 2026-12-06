import { Anchor, Text, type MantineSize } from "@mantine/core";
import type { ReactNode } from "react";

// The user documentation; each page links its own guide.
export const DOCS_BASE = "https://docs.servtuner.dev";
// The LMCache guide, which explains the run report's and the experiment page's KV offload numbers.
export const LMCACHE_GUIDE = "guides/targets/lmcache/";

/** "Learn more" on a docs page, from the docs root: "guides/targets/", "concepts/workloads/#measuring-a-cache". */
export function DocsLink({ path, size = "xs" }: { path: string; size?: MantineSize }) {
  return (
    <Anchor href={`${DOCS_BASE}/${path}`} target="_blank" rel="noreferrer" size={size}>
      Learn more
    </Anchor>
  );
}

/** A page's introduction: one sentence, then "Learn more" on its docs page (e.g. "guides/targets"). */
export function PageIntro({ docs, children }: { docs: string; children: ReactNode }) {
  return (
    <Text c="dimmed" size="sm" maw={720}>
      {children} <DocsLink path={`${docs}/`} size="sm" />
    </Text>
  );
}
