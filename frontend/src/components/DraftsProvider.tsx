import { type ReactNode, useState } from "react";
import { DraftsContext } from "./drafts";

/** Holds the forms' drafts. The auth gate mounts one per signed-in user: signing out, an ended session or
 * another user unmounts it, and the drafts go with it. */
export function DraftsProvider({ children }: { children: ReactNode }) {
  const [drafts] = useState(() => new Map<string, string>());
  return <DraftsContext.Provider value={drafts}>{children}</DraftsContext.Provider>;
}
