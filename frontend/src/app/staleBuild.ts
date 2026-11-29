// A tab opened before an upgrade asks for the old build's lazily loaded files, which the new
// frontend no longer serves. Browsers word a missing script differently (Chrome, Safari,
// Firefox: "dynamically imported module", "Importing a module script failed"), and Vite words a
// missing stylesheet "Unable to preload CSS".
const STALE_BUILD_MESSAGES = /dynamically imported module|Importing a module script failed|Unable to preload CSS/i;
// The sessionStorage key listing the files this tab already reloaded for.
const RELOADED_FOR_KEY = "servtuner.reloaded-for-files";
// A failure that names no file is guarded under this name.
const UNNAMED_FILE = "unnamed";

/** Whether an error is a lazily loaded file of an older build failing to load. */
export function isStaleBuildError(error: unknown): boolean {
  const message = error instanceof Error ? error.message : String(error ?? "");
  return STALE_BUILD_MESSAGES.test(message);
}

/** The missing file an error names, to reload for it once. */
function fileOf(error: unknown): string {
  const message = error instanceof Error ? error.message : String(error ?? "");
  return /https?:\/\/\S+/.exec(message)?.[0] ?? UNNAMED_FILE;
}

/** Reload once for a missing file, to pick up the new build; false when this tab already
 * reloaded for that file (it is really missing, so a reload would loop) or storage is blocked. */
export function reloadForNewBuild(
  error: unknown,
  storage: () => Pick<Storage, "getItem" | "setItem"> = () => window.sessionStorage,
  reload: () => void = () => window.location.reload(),
): boolean {
  const file = fileOf(error);
  try {
    const store = storage();
    const reloaded = JSON.parse(store.getItem(RELOADED_FOR_KEY) ?? "[]") as string[];
    if (reloaded.includes(file)) return false;
    store.setItem(RELOADED_FOR_KEY, JSON.stringify([...reloaded, file]));
  } catch {
    return false; // no storage: no guard, so no automatic reload
  }
  reload();
  return true;
}

/** Vite's vite:preloadError listener. It does not prevent the default: the import still fails,
 * so the page shows "servtuner was updated" while the reload starts, never a broken page. */
export function onPreloadError(
  event: Event & { payload?: unknown },
  reload: () => void = () => window.location.reload(),
): void {
  reloadForNewBuild(event.payload, () => window.sessionStorage, reload);
}
