// A tab opened before an upgrade asks for the old build's lazily loaded files, which the new
// frontend no longer serves. Browsers word that failure differently (Chrome, Safari, Firefox).
const STALE_BUILD_MESSAGES =
  /dynamically imported module|Importing a module script failed|error loading dynamically imported module/i;
// The sessionStorage key that remembers the last reload for a new build.
const RELOADED_AT_KEY = "servtuner.reloaded-for-new-build";
// A second failure this soon after a reload means the file is really missing: do not loop.
const RELOAD_GUARD_MILLISECONDS = 10_000;

/** Whether an error is a lazily loaded file of an older build failing to load. */
export function isStaleBuildError(error: unknown): boolean {
  const message = error instanceof Error ? error.message : String(error ?? "");
  return STALE_BUILD_MESSAGES.test(message);
}

/** Reload once to pick up the new build; false when a reload just happened (or storage is
 * blocked), so the caller shows the error instead of reloading again. */
export function reloadForNewBuild(
  storage: Pick<Storage, "getItem" | "setItem"> | undefined = globalThis.sessionStorage,
  now: number = Date.now(),
  reload: () => void = () => window.location.reload(),
): boolean {
  try {
    const last = Number(storage?.getItem(RELOADED_AT_KEY) ?? 0);
    if (now - last < RELOAD_GUARD_MILLISECONDS) return false;
    storage?.setItem(RELOADED_AT_KEY, String(now));
  } catch {
    return false; // no storage: no guard, so no automatic reload
  }
  reload();
  return true;
}
