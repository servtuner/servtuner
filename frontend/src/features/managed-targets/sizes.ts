import { parse } from "yaml";

// The resources patch a sized run writes (bench's sizing package).
export const RESOURCES_PATCH = "patches/resources.yaml";
// The model server's container in every managed Deployment (the api's deployer names it).
const SERVER_CONTAINER = "vllm";

type Bounds = { requests?: Record<string, string>; limits?: Record<string, string> };
type ResourcesPatch = {
  workloads?: { role?: string; containers?: { name?: string; resources?: Bounds }[] }[];
};

/** What the newest sized run measured for the server's container: its requests and limits, as
 * the run's resources patch writes them. */
export type MeasuredSizes = {
  runId: string;
  runName: string;
  cpu: { request?: string; limit?: string };
  memory: { request?: string; limit?: string };
};

/** The server's container sizes from a run's resources patch, if it sized them. */
export function sizesFromPatch(text: string): Pick<MeasuredSizes, "cpu" | "memory"> | null {
  const patch = (parse(text) ?? {}) as ResourcesPatch;
  const container = patch.workloads
    ?.find((workload) => workload.role === "target")
    ?.containers?.find((candidate) => candidate.name === SERVER_CONTAINER);
  const { requests = {}, limits = {} } = container?.resources ?? {};
  const cpu = { request: requests.cpu, limit: limits.cpu };
  const memory = { request: requests.memory, limit: limits.memory };
  if (!cpu.request && !cpu.limit && !memory.request && !memory.limit) return null;
  return { cpu, memory };
}
