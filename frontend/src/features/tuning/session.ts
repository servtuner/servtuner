import { KV_OFFLOAD_KNOB, KV_OFFLOAD_OFF } from "../../api/kvOffload";
import type { TuningSession, WorkloadPreset } from "../../api/types";

type Status = TuningSession["status"];

/** How each session status reads. A Record, so a new status cannot go unlabelled. */
export const STATUS_BADGE: Record<Status, { label: string; color: string }> = {
  running: { label: "Running", color: "blue" },
  awaiting_approval: { label: "Awaiting approval", color: "yellow" },
  done: { label: "Done", color: "teal" },
  failed: { label: "Failed", color: "red" },
  cancelled: { label: "Cancelled", color: "gray" },
};

/** A host running servtuner launcher, added in host mode, then on to New session with it picked. */
export const ADD_HOST_FOR_TUNING = "/managed-targets/new?placement=host&next=tuning";
/** Why New session waits: a session tunes a managed server, so there must be one. */
export const NO_SERVER_TO_TUNE = "Add a managed server first";

export function isActive(session: Pick<TuningSession, "status">): boolean {
  return session.status === "running" || session.status === "awaiting_approval";
}

/** What servtuner propose asked for next (proposal.json's proposed entry), as the step carries it. */
export type Proposed = {
  action?: string;
  config_id?: string;
  knobs?: Record<string, unknown>;
  ladder?: { kind?: string; rps?: number[] };
  repeats?: number;
  rationale?: { kind?: string; text?: string };
};

export type Step = {
  phase?: string;
  proposed?: Proposed;
  waiting?: string;
  repeat?: number;
};

/** One line on what the session is doing now. */
export function describeStep(step: Step | null | undefined): string {
  if (!step) return "Finished";
  const proposed = step.proposed;
  const what =
    proposed?.action === "boot_probe" ? `boot probe of ${proposed.config_id}` : `runs of ${proposed?.config_id}`;
  switch (step.phase) {
    case "propose":
      return "Choosing the next configuration (servtuner propose)";
    case "approval":
      return `Waiting for approval: ${what}`;
    case "deploy":
      return step.waiting ? `Waiting to deploy: ${step.waiting}` : `Deploying for the ${what}`;
    case "booting":
      return `Starting the server for the ${what}${step.waiting ? `: ${step.waiting}` : ""}`;
    case "running":
      return `Running repeat ${(step.repeat ?? 0) + 1} of ${proposed?.config_id}`;
    default:
      return step.phase ?? "Unknown";
  }
}

/** A new session's budget, unless the user changes it. */
export const DEFAULT_MAX_RUNS = 40;
export const DEFAULT_MAX_HOURS = 8;

/** The SLOs a session form asks for, by the RunSpec's name. */
export const SLO_FIELDS = [
  ["ttft_p95", "TTFT p95"],
  ["itl_p95", "ITL p95"],
  ["e2e_p95", "E2E p95"],
] as const;

/** A preset's suggested SLOs, as the text fields hold them. */
export function slosOf(preset: WorkloadPreset): Record<string, string> {
  return Object.fromEntries(
    Object.entries(preset.slos)
      .filter(([, value]) => value != null)
      .map(([key, value]) => [key, String(value)]),
  );
}

/** The SLOs a session is sent: the fields the user filled. */
export function filledSlos(slos: Record<string, string>): Record<string, string> {
  return Object.fromEntries(Object.entries(slos).filter(([, value]) => value.trim()));
}

/** A configuration whose kv_offload knob turned LMCache off: the A/B baseline of a KV offload session. */
export function isWithoutOffload(knobs: Record<string, unknown>): boolean {
  return knobs[KV_OFFLOAD_KNOB.name] === KV_OFFLOAD_OFF;
}
