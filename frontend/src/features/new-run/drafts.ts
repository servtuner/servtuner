/**
 * What was typed in New run, by the browser history entry it was typed in: going back to the page restores it,
 * and a new visit starts fresh. In memory only, so it ends with the page and is never stored.
 */
export const drafts = new Map<string, string>();
