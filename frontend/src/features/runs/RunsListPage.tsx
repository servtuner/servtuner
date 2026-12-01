import { showsData } from "../../api/queryClient";
import { Button, Group, Loader, Stack, Title } from "@mantine/core";
import { useCallback } from "react";
import { Link, useSearchParams } from "react-router";
import { useRuns } from "../../api/hooks";
import type { ListRunsQuery } from "../../api/types";
import { QueryFailure } from "../../components/QueryError";
import { RunsFilters } from "./RunsFilters";
import { RunsTable } from "./RunsTable";
import { Allowed } from "../auth/Allowed";
import { PageIntro } from "../../components/PageIntro";

// The filter names are the API's query parameters, so the URL is shareable.
const FILTER_NAMES = ["experiment", "target_type", "status"] as const;

function filtersFromSearchParams(searchParams: URLSearchParams): ListRunsQuery {
  const filters: Record<string, string> = {};
  for (const name of FILTER_NAMES) {
    const value = searchParams.get(name);
    if (value) filters[name] = value;
  }
  return filters as ListRunsQuery;
}

export function RunsListPage() {
  const [searchParams, setSearchParams] = useSearchParams();
  const filters = filtersFromSearchParams(searchParams);
  const runs = useRuns(filters);

  const changeFilters = useCallback(
    (next: ListRunsQuery) => {
      const params = new URLSearchParams();
      for (const name of FILTER_NAMES) {
        const value = next[name];
        if (value) params.set(name, value);
      }
      setSearchParams(params, { replace: true });
    },
    [setSearchParams],
  );

  return (
    <Stack>
      <Group justify="space-between">
        <Title order={2}>Runs</Title>
        <Allowed action="runs.write">
          <Button component={Link} to="/runs/new" size="sm">
            New run
          </Button>
        </Allowed>
      </Group>
      <PageIntro docs="guides/inspect-runs">
        Every benchmark run and the most load it held within its SLOs; select two or more to compare them.
      </PageIntro>
      <RunsFilters filters={filters} onChange={changeFilters} />
      {runs.isPending && <Loader aria-label="Loading runs" />}
      <QueryFailure query={runs} what="runs" />
      {showsData(runs) && <RunsTable runs={runs.data} hasFilters={Object.keys(filters).length > 0} />}
    </Stack>
  );
}
