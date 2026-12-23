import { createContext, useContext } from "react";

/** What was typed in a form, by the browser history entry it was typed in: going back to the page restores it,
 * and a new visit starts fresh. In memory only (DraftsProvider). */
export const DraftsContext = createContext<Map<string, string>>(new Map());

export const useDrafts = () => useContext(DraftsContext);
