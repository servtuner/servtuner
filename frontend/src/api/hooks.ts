import {
  isCancelledError,
  keepPreviousData,
  type QueryClient,
  useMutation,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { createContext, useContext, useEffect, useMemo, useRef } from "react";
import { ApiError, type ApiClient } from "./client";
import { pollIntervalFor } from "./runStatus";
import { KV_OFFLOAD_KNOB } from "./kvOffload";
import { withoutSessionProvenance } from "./labels";
import type {
  HostCredentialSlot,
  LogContainer,
  ManagedTarget,
  ManagedTargetCreate,
  HostCreate,
  HostReadInput,
  PriceBook,
  KnobDescription,
  KnobServer,
  VllmKnobs,
  TuningSession,
  TuningSessionCreate,
  AnalysisResult,
  CapacityTable,
  ExperimentAnalyze,
  FollowupCreate,
  ClientTimeseries,
  Environment,
  InFlightChart,
  Phases,
  ServerChart,
  LatencyHistograms,
  ListRunsQuery,
  PlanCreate,
  ScenarioCreate,
  ScheduleCreate,
  ScheduleUpdate,
  CredentialInput,
  SavedTargetCheck,
  TargetCreate,
  TargetCheckView,
  UnsavedTargetCheck,
  Recommendations,
  RunStatus,
  TargetSnapshot,
} from "./types";
import { isActive } from "../features/tuning/session";

export const ApiClientContext = createContext<ApiClient | null>(null);

export function useApiClient(): ApiClient {
  const client = useContext(ApiClientContext);
  if (client === null) throw new Error("useApiClient called outside ApiClientContext.Provider");
  return client;
}

export function useRuns(query: ListRunsQuery, isEnabled = true) {
  const client = useApiClient();
  return useQuery({
    queryKey: ["runs", query],
    queryFn: () => client.listRuns(query),
    enabled: isEnabled,
    refetchInterval: (state) => pollIntervalFor(state.state.data?.map((run) => run.status)),
  });
}

/** Cancel an unfinished run: the runner stops bench, which keeps what it collected. */
export function useRunCancel(runId: string) {
  const client = useApiClient();
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: () => client.cancelRun(runId),
    onSuccess: () => Promise.all(["run", "runs"].map((key) => queryClient.invalidateQueries({ queryKey: [key] }))),
  });
}

export function useRun(runId: string) {
  const client = useApiClient();
  return useQuery({
    queryKey: ["run", runId],
    queryFn: () => client.getRun(runId),
    refetchInterval: (state) => pollIntervalFor(state.state.data && [state.state.data.status]),
  });
}

// The run's status is part of the key, so the events refetch once when the run
// turns terminal and the final events land.
export function useRunEvents(runId: string, runStatus: RunStatus | undefined) {
  const client = useApiClient();
  return useQuery({
    queryKey: ["run", runId, "events", runStatus],
    queryFn: () => client.listRunEvents(runId),
    refetchInterval: pollIntervalFor(runStatus && [runStatus]),
  });
}

// An analysis output of a run. The API answers 404 until bench has analysed the
// run, which is a normal state, not an error: the data is then null.
interface RunDocuments {
  getAnalysis: AnalysisResult;
  getRecommendations: Recommendations;
  getCapacity: CapacityTable;
  getClientTimeseries: ClientTimeseries;
  getHistograms: LatencyHistograms;
  getEnvironment: Environment;
  getInFlight: InFlightChart;
  getServerChart: ServerChart;
  getSnapshot: TargetSnapshot;
  getPhases: Phases;
}

// The bundle file each document is read from (bench's bundle names): a document whose file is not
// in the run's bundle yet is null without a request, so an unanalysed run logs no 404s.
const RUN_DOCUMENT_FILES: Record<keyof RunDocuments, string> = {
  getAnalysis: "analysis.json",
  getRecommendations: "recommendations.json",
  getCapacity: "capacity.json",
  getClientTimeseries: "charts/client_timeseries.json",
  getHistograms: "charts/histograms.json",
  getEnvironment: "environment.json",
  getInFlight: "charts/inflight.json",
  getServerChart: "charts/server.json",
  getSnapshot: "target/snapshot-pre.json",
  getPhases: "phases.json",
};

// About one poll of an active run: the documents opened together share one listing.
const RUN_FILES_FRESH_MS = 5000;

export function useRunDocument<Name extends keyof RunDocuments>(
  name: Name,
  runId: string,
  runStatus: RunStatus | undefined,
) {
  const client = useApiClient();
  const queryClient = useQueryClient();
  return useQuery({
    queryKey: ["run", runId, name, runStatus],
    queryFn: async () => {
      // One listing serves the run's documents, refreshed once it is older than RUN_FILES_FRESH_MS:
      // bench writes documents while a run keeps its status. Unknown when the listing fails: ask
      // for the document, as without the list.
      const files = await queryClient
        .fetchQuery({
          queryKey: runFilesKey(runId, runStatus),
          queryFn: () => client.listFiles(runId),
          staleTime: RUN_FILES_FRESH_MS,
        })
        .catch((error: unknown) => {
          // A cancelled listing (the status changed, the page left) ends this query too.
          if (isCancelledError(error)) throw error;
          // The api answers 404 for a run it can't list (unknown here, or in another store), and the
          // document routes would answer 404 too: ask for none.
          if (error instanceof ApiError && error.status === 404) return [];
          return null;
        });
      if (files && !files.some((file) => file.path === RUN_DOCUMENT_FILES[name])) return null;
      try {
        return (await client[name](runId)) as RunDocuments[Name];
      } catch (error) {
        // Listed but gone (deleted meanwhile): still not an error to show.
        if (error instanceof ApiError && error.status === 404) return null;
        throw error;
      }
    },
  });
}

function runFilesKey(runId: string, runStatus: RunStatus | undefined) {
  return ["run", runId, "files", runStatus];
}

export function useRunFiles(runId: string, runStatus: RunStatus | undefined) {
  const client = useApiClient();
  return useQuery({
    queryKey: runFilesKey(runId, runStatus),
    queryFn: () => client.listFiles(runId),
  });
}

/** The preset catalog is immutable for a bench binary, so it is fetched once. */
/** What this install fills into a new RunSpec (its Prometheus); fixed for the api's life. */
export function useRunDefaults() {
  const client = useApiClient();
  return useQuery({ queryKey: ["run-defaults"], queryFn: () => client.getRunDefaults(), staleTime: Infinity });
}

/** The starting search spaces bench carries: immutable, like the presets. */
export function useSearchSpaces() {
  const client = useApiClient();
  return useQuery({ queryKey: ["search-spaces"], queryFn: () => client.listSearchSpaces(), staleTime: Infinity });
}

/** Every flag of a model server (vLLM by default, or SGLang) as a knob, with the server's own
 * description and limits (GET /knobs?server=); it changes only with the pinned version, so it is
 * read once per server. */
export function useKnobCatalog(server: KnobServer = "vllm") {
  const client = useApiClient();
  return useQuery({ queryKey: ["knobs", server], queryFn: () => client.getKnobCatalog(server), staleTime: Infinity });
}

/** GET /knobs by knob name (empty until it loads), with the query for its error. */
export function useKnobsByName(server: KnobServer = "vllm") {
  const query = useKnobCatalog(server);
  const catalog = useMemo(
    () => new Map<string, KnobDescription>((query.data?.knobs ?? []).map((knob) => [knob.name, knob])),
    [query.data],
  );
  return { query, catalog };
}

/** The knobs a target takes: its server's, and with KV offload beside vLLM, LMCache's too and the
 * kv_offload knob. query carries the first catalog's error. */
export function useTargetKnobs(server: KnobServer = "vllm", offloaded = false) {
  const own = useKnobsByName(server);
  const lmcache = useKnobsByName("lmcache");
  const withLMCache = offloaded && server === "vllm";
  const catalog = useMemo(
    () =>
      withLMCache && own.catalog.size > 0
        ? new Map([...own.catalog, ...lmcache.catalog, [KV_OFFLOAD_KNOB.name, KV_OFFLOAD_KNOB]])
        : own.catalog,
    [withLMCache, own.catalog, lmcache.catalog],
  );
  return { query: withLMCache && lmcache.query.isError ? lmcache.query : own.query, catalog };
}

export function useWorkloadPresets() {
  const client = useApiClient();
  return useQuery({
    queryKey: ["workload-presets"],
    queryFn: () => client.listWorkloadPresets(),
    staleTime: Infinity,
  });
}

export function useExperiments() {
  const client = useApiClient();
  return useQuery({
    queryKey: ["experiments"],
    queryFn: () => client.listExperiments(),
  });
}

export function useExperiment(name: string) {
  const client = useApiClient();
  return useQuery({
    queryKey: ["experiment", name],
    queryFn: () => client.getExperiment(name),
    refetchInterval: (state) => pollIntervalFor(state.state.data?.comparison.runs.map((run) => run.status)),
  });
}

/**
 * A user's delete of one run: the impact is read while the dialog is open (never
 * cached, since a block can clear at any moment), and a delete drops every list that showed it.
 */
export function useRunDeletion(runId: string, isOpen: boolean) {
  const client = useApiClient();
  const queryClient = useQueryClient();
  return {
    impact: useQuery({
      queryKey: ["run-delete-impact", runId],
      queryFn: () => client.getRunDeleteImpact(runId),
      enabled: isOpen,
      gcTime: 0,
    }),
    remove: useMutation({
      mutationFn: () => client.deleteRun(runId),
      onSuccess: () => {
        queryClient.removeQueries({ queryKey: ["run", runId] });
        return Promise.all(
          ["runs", "experiments", "experiment", "compare"].map((key) =>
            queryClient.invalidateQueries({ queryKey: [key] }),
          ),
        );
      },
    }),
  };
}

/** A user's delete of an experiment with what belongs to it. */
export function useExperimentDeletion(name: string, isOpen: boolean) {
  const client = useApiClient();
  const queryClient = useQueryClient();
  return {
    impact: useQuery({
      queryKey: ["experiment-delete-impact", name],
      queryFn: () => client.getExperimentDeleteImpact(name),
      enabled: isOpen,
      gcTime: 0,
    }),
    remove: useMutation({
      mutationFn: (deleteScenarios: boolean) => client.deleteExperiment(name, deleteScenarios),
      onSuccess: () => {
        queryClient.removeQueries({ queryKey: ["experiment", name] });
        return Promise.all(
          ["runs", "experiments", "tuning-sessions", "scenarios"].map((key) =>
            queryClient.invalidateQueries({ queryKey: [key] }),
          ),
        );
      },
    }),
  };
}

/** Runs servtuner compare over the experiment; the experiment view refetches to show it. */
export function useAnalyzeExperiment(name: string) {
  const client = useApiClient();
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (request: ExperimentAnalyze) => client.analyzeExperiment(name, request),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ["experiment", name] }),
  });
}

export function useRunComparison(runIds: string[]) {
  const client = useApiClient();
  return useQuery({
    queryKey: ["compare", runIds],
    queryFn: () => client.compareRuns(runIds),
    enabled: runIds.length > 0,
  });
}

export function useCreateFollowup(runId: string) {
  const client = useApiClient();
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (request: FollowupCreate) => client.createFollowup(runId, request),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ["runs"] }),
  });
}

/** Launches every given follow-up run: the user has applied the change. */
export function useConfirmApplied() {
  const client = useApiClient();
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (runIds: string[]) => Promise.all(runIds.map((runId) => client.confirmApplied(runId))),
    onSuccess: () => queryClient.invalidateQueries(),
  });
}

export function useValidateSpec() {
  const client = useApiClient();
  return useMutation({
    mutationFn: (text: string) => client.validateSpec(text),
  });
}

export function useCreateRun() {
  const client = useApiClient();
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (document: unknown) => client.createRun(document),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ["runs"] }),
  });
}

const submittedSpecQuery = (client: ApiClient, runId: string | null) => ({
  queryKey: ["run", runId, "spec.yaml"],
  queryFn: () => client.getSubmittedSpec(runId ?? ""),
  enabled: runId !== null,
});

export function useSubmittedSpec(runId: string | null) {
  return useQuery(submittedSpecQuery(useApiClient(), runId));
}

/** A run's spec to clone or schedule: the submitted spec without a tuning session's provenance. */
export function useCloneSpec(runId: string | null) {
  return useQuery({
    ...submittedSpecQuery(useApiClient(), runId),
    select: (spec: string | null) => spec && withoutSessionProvenance(spec),
  });
}

/** POST /scenarios/evaluate; the previous plan stays on screen while the next computes. */
export function useScenarioPlan(body: PlanCreate | null) {
  const client = useApiClient();
  return useQuery({
    queryKey: ["scenario-plan", body],
    queryFn: () => client.evaluateScenario(body!),
    enabled: body !== null,
    placeholderData: keepPreviousData,
    retry: false,
  });
}

export function useScenarios() {
  const client = useApiClient();
  return useQuery({
    queryKey: ["scenarios"],
    queryFn: () => client.listScenarios(),
  });
}

export function useScenario(id: string | undefined) {
  const client = useApiClient();
  return useQuery({
    queryKey: ["scenario", id],
    queryFn: () => client.getScenario(id!),
    enabled: id !== undefined,
  });
}

export function useDeleteScenario(id: string) {
  const client = useApiClient();
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: () => client.deleteScenario(id),
    onSuccess: () => {
      queryClient.removeQueries({ queryKey: ["scenario", id] });
      return queryClient.invalidateQueries({ queryKey: ["scenarios"] });
    },
  });
}

export function useSaveScenario() {
  const client = useApiClient();
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (body: ScenarioCreate) => client.saveScenario(body),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ["scenarios"] }),
  });
}

export function useSchedules() {
  const client = useApiClient();
  return useQuery({
    queryKey: ["schedules"],
    queryFn: () => client.listSchedules(),
  });
}

/** A schedule and its judged runs; polled while a run of it is unfinished. */
export function useSchedule(id: string) {
  const client = useApiClient();
  return useQuery({
    queryKey: ["schedule", id],
    queryFn: () => client.getSchedule(id),
    refetchInterval: (query) =>
      query.state.data?.runs.some((run) => run.verdict === "pending") ? SCHEDULE_POLL_MS : false,
  });
}

const SCHEDULE_POLL_MS = 5000;

export function useCreateSchedule() {
  const client = useApiClient();
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (body: ScheduleCreate) => client.createSchedule(body),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ["schedules"] }),
  });
}

/** PATCH, trigger and delete of one schedule: a change refreshes it and the list; a delete only the list. */
export function useScheduleActions(id: string) {
  const client = useApiClient();
  const queryClient = useQueryClient();
  const refresh = () =>
    Promise.all([
      queryClient.invalidateQueries({ queryKey: ["schedule", id] }),
      queryClient.invalidateQueries({ queryKey: ["schedules"] }),
    ]);
  return {
    update: useMutation({
      mutationFn: (body: ScheduleUpdate) => client.updateSchedule(id, body),
      onSuccess: refresh,
    }),
    trigger: useMutation({
      mutationFn: () => client.triggerSchedule(id),
      onSuccess: refresh,
    }),
    remove: useMutation({
      mutationFn: () => client.deleteSchedule(id),
      // Gone: only the list refreshes; the schedule's own query would ask for it again (a 404).
      onSuccess: () => queryClient.invalidateQueries({ queryKey: ["schedules"], exact: true }),
    }),
  };
}

export function useTargets() {
  const client = useApiClient();
  return useQuery({ queryKey: ["targets"], queryFn: () => client.listTargets() });
}

export function useTarget(id: string) {
  const client = useApiClient();
  return useQuery({ queryKey: ["target", id], queryFn: () => client.getTarget(id) });
}

export function useCreateTarget() {
  const client = useApiClient();
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (body: TargetCreate) => client.createTarget(body),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ["targets"] }),
  });
}

/** Edit, delete, keys and checks of one saved target; each refreshes it and the list. */
export function useTargetActions(id: string) {
  const client = useApiClient();
  const queryClient = useQueryClient();
  const refresh = () =>
    Promise.all([
      queryClient.invalidateQueries({ queryKey: ["target", id] }),
      queryClient.invalidateQueries({ queryKey: ["targets"] }),
    ]);
  return {
    update: useMutation({
      mutationFn: (body: TargetCreate) => client.updateTarget(id, body),
      onSuccess: refresh,
    }),
    remove: useMutation({
      mutationFn: () => client.deleteTarget(id),
      onSuccess: () => queryClient.invalidateQueries({ queryKey: ["targets"] }),
    }),
    setCredential: useMutation({
      mutationFn: ({ slot, body }: { slot: string; body: CredentialInput }) =>
        client.setTargetCredential(id, slot, body),
      onSuccess: refresh,
    }),
    clearCredential: useMutation({
      mutationFn: (slot: string) => client.clearTargetCredential(id, slot),
      onSuccess: refresh,
    }),
    check: useMutation({
      mutationFn: (body: SavedTargetCheck) => client.checkTarget(id, body),
      onSuccess: refresh,
    }),
  };
}

/** Check an unsaved target block (New run); nothing is stored. */
/** onSuccess is the mutation's own, so an answer arriving after the form unmounted (another tab)
 * still reaches it, unlike a callback given to mutate(). */
export function useCheckUnsavedTarget(onSuccess?: (view: TargetCheckView, body: UnsavedTargetCheck) => void) {
  const client = useApiClient();
  return useMutation({ mutationFn: (body: UnsavedTargetCheck) => client.checkUnsavedTarget(body), onSuccess });
}

export function useHosts() {
  const client = useApiClient();
  return useQuery({ queryKey: ["hosts"], queryFn: () => client.listHosts() });
}

export function useHost(id: string) {
  const client = useApiClient();
  return useQuery({ queryKey: ["hosts", id], queryFn: () => client.getHost(id) });
}

/** Create a host, or replace one (id given). */
export function useSaveHost(id?: string) {
  const client = useApiClient();
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (body: HostCreate) => (id ? client.updateHost(id, body) : client.createHost(body)),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ["hosts"] }),
  });
}

export function usePriceBook() {
  const client = useApiClient();
  return useQuery({ queryKey: ["price-book"], queryFn: () => client.getPriceBook() });
}

/** Replace the price book; new runs' defaults and managed targets' run_analysis follow it. */
export function useSavePriceBook() {
  const client = useApiClient();
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (body: PriceBook) => client.savePriceBook(body),
    onSuccess: (saved) => {
      // The saved book shows at once, even if the refetch below fails.
      queryClient.setQueryData(["price-book"], saved);
      for (const key of ["price-book", "run-defaults", "managed-targets", "managed-target"])
        queryClient.invalidateQueries({ queryKey: [key] });
    },
  });
}

/** Upload or remove the price book's datasheet; datasheet-priced targets and new runs follow it. */
export function useDatasheet() {
  const client = useApiClient();
  const queryClient = useQueryClient();
  const refresh = () => {
    for (const key of ["price-book", "run-defaults", "targets", "target"])
      queryClient.invalidateQueries({ queryKey: [key] });
  };
  return {
    upload: useMutation({ mutationFn: (file: Blob) => client.uploadDatasheet(file), onSuccess: refresh }),
    remove: useMutation({ mutationFn: () => client.deleteDatasheet(), onSuccess: refresh }),
  };
}

export function useDeleteHost() {
  const client = useApiClient();
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (id: string) => client.deleteHost(id),
    // Gone: only the list refreshes; the host's own query would ask for it again (a 404).
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ["hosts"], exact: true }),
  });
}

export function useReadHostMachine(id: string) {
  const client = useApiClient();
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: () => client.readHostMachine(id),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ["hosts"] }),
  });
}

/** Add a host by reading its machine through a launcher the add form names (Add this host). */
export function useCreateHostRead() {
  const client = useApiClient();
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (body: HostReadInput) => client.createHostRead(body),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ["hosts"] }),
  });
}

export function useManagedTargets() {
  const client = useApiClient();
  return useQuery({ queryKey: ["managed-targets"], queryFn: () => client.listManagedTargets() });
}

/**
 * One managed server read from the list every page shares, not fetched by id: a deleted one is
 * known by its absence, so it costs no request that fails. ``isDeleted`` waits for the list.
 */
export function useListedManagedTarget(id: string) {
  const targets = useManagedTargets();
  const target = targets.data?.find((candidate) => candidate.id === id);
  return { target, isDeleted: targets.data !== undefined && target === undefined };
}

export type ManagedTargetSave = {
  body: ManagedTargetCreate;
  // Pasted host credentials, sent after the target is saved (write-only, never in the body).
  credentials: Partial<Record<HostCredentialSlot, string>>;
};

/** The target was saved, but a pasted credential was not (cause: the api's refusal). */
export class CredentialsNotSavedError extends Error {
  constructor(readonly cause: Error) {
    super(cause.message);
  }
}

/** Create (no id) or edit a managed target, then send any pasted credentials; returns it fresh. */
export function useSaveManagedTarget(id?: string) {
  const client = useApiClient();
  const queryClient = useQueryClient();
  // The target this added: when only its credentials failed, saving again edits it, never adds a second.
  const addedId = useRef<string>(undefined);
  return useMutation({
    mutationFn: async ({ body, credentials }: ManagedTargetSave) => {
      const existing = id ?? addedId.current;
      const saved = existing
        ? await client.updateManagedTarget(existing, body)
        : await client.createManagedTarget(body);
      addedId.current = saved.id;
      const pasted = Object.entries(credentials) as [HostCredentialSlot, string][];
      try {
        for (const [slot, value] of pasted) await client.setManagedTargetCredential(saved.id, slot, value);
      } catch (error) {
        throw new CredentialsNotSavedError(error as Error);
      }
      // The save's warnings come only with its response: the fresh read keeps them.
      return pasted.length > 0 ? { ...(await client.getManagedTarget(saved.id)), warnings: saved.warnings } : saved;
    },
    // Also after a failure: the target may be saved without its credentials.
    onSettled: () =>
      Promise.all(
        [["managed-targets"], ["managed-target", id ?? addedId.current]].map((queryKey) =>
          queryClient.invalidateQueries({ queryKey }),
        ),
      ),
  });
}

export function useManagedTarget(id: string) {
  const client = useApiClient();
  return useQuery({ queryKey: ["managed-target", id], queryFn: () => client.getManagedTarget(id) });
}

/**
 * What New run copies for a managed server (GET /managed-targets/{id}/run-target): read once as
 * the page opens, never retried, so a host whose launcher does not answer falls back to the view's
 * run_target at once.
 */
export function useManagedRunTarget(id: string) {
  const client = useApiClient();
  return useQuery({
    queryKey: ["managed-target", id, "run-target"],
    queryFn: () => client.getManagedRunTarget(id),
    retry: false,
    staleTime: 0,
  });
}

/** A vLLM that is still booting is polled until it is ready or its boot ended. */
export const BOOTING_POLL_MS = 5000;

/**
 * One readiness poll per refetch (a servtuner check-target once the pods are up), so it runs only
 * while the target has a deployment and stops as soon as the boot has an answer. The answer is about
 * one deployment, so its time is in the key: a save that redeploys never keeps the old one's Ready.
 */
export function useManagedTargetReadiness({ id, deployment }: Pick<ManagedTarget, "id" | "deployment">) {
  const client = useApiClient();
  return useQuery({
    queryKey: [...readinessKeyOf(id), deployment?.deployed_at],
    queryFn: () => client.getManagedTargetReadiness(id),
    enabled: Boolean(deployment),
    refetchInterval: (query) => (query.state.data?.state === "pending" ? BOOTING_POLL_MS : false),
  });
}

/**
 * vLLM's log tail (or a sidecar's LMCache's); it follows a boot (polled while the target is starting), else on demand. The
 * boot state is in the key, so the end of a boot fetches once more: the last lines (the server's
 * startup) come after the final poll.
 */
export function useManagedTargetLogs(
  id: string,
  tailLines: number,
  isBooting: boolean,
  container: LogContainer = "vllm",
) {
  const client = useApiClient();
  return useQuery({
    queryKey: ["managed-target-logs", id, tailLines, isBooting, container],
    queryFn: () => client.getManagedTargetLogs(id, tailLines, container),
    refetchInterval: isBooting ? BOOTING_POLL_MS : false,
  });
}

/** A run's bench log from its runner, refreshed while the run is active. */
export function useRunLog(
  runId: string,
  tailLines: number,
  { enabled, isActive }: { enabled: boolean; isActive: boolean },
) {
  const client = useApiClient();
  return useQuery({
    queryKey: ["run-log", runId, tailLines],
    queryFn: () => client.getRunLog(runId, tailLines),
    enabled,
    refetchInterval: isActive ? BOOTING_POLL_MS : false,
  });
}

// What a page shows of one managed target: its readiness, and the rest.
const readinessKeyOf = (id: string) => ["managed-target-readiness", id];
const otherKeysOf = (id: string) => [["managed-target", id], ["managed-target-logs", id], ["managed-targets"]];

const invalidateAll = (queryClient: QueryClient, queryKeys: string[][]) =>
  Promise.all(queryKeys.map((queryKey) => queryClient.invalidateQueries({ queryKey })));

// A cancelled session ends before its server is stopped, and a host's launcher gives vLLM 30 s to stop: a few
// more reads after the first, the last past that.
const READS_AFTER_SESSION_MS = [5_000, 15_000, 45_000];

/** Reads a managed target again once the tuning session holding it (sessionId) ends, as the session redeployed it
 * and stops it, and a few times after, for a server that is still stopping. */
export function useRefreshAfterSession(id: string, sessionId: string | undefined) {
  const queryClient = useQueryClient();
  const heldBy = useRef(sessionId);
  useEffect(() => {
    const hasEnded = heldBy.current !== undefined && sessionId === undefined;
    heldBy.current = sessionId;
    if (!hasEnded) return;
    void invalidateAll(queryClient, [readinessKeyOf(id), ...otherKeysOf(id)]);
    const reads = READS_AFTER_SESSION_MS.map((delay) =>
      setTimeout(() => void queryClient.invalidateQueries({ queryKey: ["managed-target", id] }), delay),
    );
    return () => reads.forEach(clearTimeout);
  }, [queryClient, id, sessionId]);
}

/** Deploy, scale down, check the launcher of and delete one managed target; each refreshes it, its readiness and the list. */
export function useManagedTargetActions(id: string) {
  const client = useApiClient();
  const queryClient = useQueryClient();
  const readinessKey = readinessKeyOf(id);
  const others = otherKeysOf(id);
  const refresh = () => invalidateAll(queryClient, [readinessKey, ...others]);
  return {
    deploy: useMutation({
      mutationFn: (knobs: VllmKnobs) => client.deployManagedTarget(id, knobs),
      // The old answer is about the pod being replaced: drop it, so the page never shows its Ready.
      onSuccess: () =>
        Promise.all([queryClient.resetQueries({ queryKey: readinessKey }), invalidateAll(queryClient, others)]),
    }),
    scaleDown: useMutation({ mutationFn: () => client.scaleDownManagedTarget(id), onSuccess: refresh }),
    // Read-only: reaches the host's launcher with its token; nothing to refresh.
    checkLauncher: useMutation({ mutationFn: () => client.checkManagedTargetLauncher(id) }),
    remove: useMutation({
      mutationFn: () => client.deleteManagedTarget(id),
      onSuccess: () => queryClient.invalidateQueries({ queryKey: ["managed-targets"] }),
    }),
  };
}

/** Polls while a session is active, so a page waiting on one (a held managed server) sees it end. */
export function useTuningSessions() {
  const client = useApiClient();
  return useQuery({
    queryKey: ["tuning-sessions"],
    queryFn: () => client.listTuningSessions(),
    refetchInterval: (query) => (query.state.data?.some(isActive) ? ACTIVE_SESSION_POLL_MS : false),
  });
}

/** Sessions that are still active advance every few seconds, so their page polls. */
export const ACTIVE_SESSION_POLL_MS = 5000;

export function useTuningSession(id: string) {
  const client = useApiClient();
  return useQuery({
    queryKey: ["tuning-session", id],
    queryFn: () => client.getTuningSession(id),
    refetchInterval: (query) => (query.state.data && isActive(query.state.data) ? ACTIVE_SESSION_POLL_MS : false),
  });
}

export function useCreateTuningSession() {
  const client = useApiClient();
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (body: TuningSessionCreate) => client.createTuningSession(body),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ["tuning-sessions"] }),
  });
}

/** Approve (manual mode) or cancel; each refreshes the session and the list. */
export function useTuningSessionActions(id: string) {
  const client = useApiClient();
  const queryClient = useQueryClient();
  const refresh = (session: TuningSession) => {
    queryClient.setQueryData(["tuning-session", id], session);
    void queryClient.invalidateQueries({ queryKey: ["tuning-sessions"] });
  };
  return {
    approve: useMutation({ mutationFn: () => client.approveTuningSession(id), onSuccess: refresh }),
    cancel: useMutation({ mutationFn: () => client.cancelTuningSession(id), onSuccess: refresh }),
  };
}
