type NamedRun = { id: string; name: string };

/** A run by its name and the end of its ID, for a list where names repeat. */
export function nameWithId(run: NamedRun): string {
  return `${run.name} (…${run.id.slice(-6)})`;
}

/** Each run's name, in order, with the end of its ID where another run here has the same name. */
export function distinctNames(runs: NamedRun[]): string[] {
  const count = new Map<string, number>();
  for (const { name } of runs) count.set(name, (count.get(name) ?? 0) + 1);
  return runs.map((run) => (count.get(run.name) === 1 ? run.name : nameWithId(run)));
}
