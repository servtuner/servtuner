import { useGate } from "../../api/auth";
import type { Action } from "../../api/types";
import { useTuningSessions } from "../../api/hooks";
import { isActive } from "../tuning/session";

/** The tuning session using the managed server now, if any: the api refuses a change while it runs. */
export function useHoldingSession(targetId: string) {
  return useTuningSessions().data?.find((session) => isActive(session) && session.managed_target_id === targetId);
}

/**
 * useGate for a control of one managed server: also disabled while a tuning session uses the
 * server, since a deploy, a stop or a benchmark of it would break the session's runs.
 */
export function useServerGate(action: Action, targetId: string): { disabled: boolean; title?: string } {
  const gate = useGate(action);
  const session = useHoldingSession(targetId);
  if (gate.disabled || !session) return gate;
  return { disabled: true, title: `Tuning session ${session.experiment} is using it: wait for it, or cancel it` };
}
