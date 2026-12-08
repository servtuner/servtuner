/** How a list names a managed server: its name, or once the list loaded without it, the name it had
 * (``keptName``, when the session or run kept one) or its ID, marked deleted. */
export function managedTargetLabel(
  names: Map<string, string> | undefined,
  targetId: string,
  keptName?: string | null,
): string {
  if (names === undefined) return keptName ?? targetId;
  return names.get(targetId) ?? deletedLabel(keptName ?? targetId);
}

export function deletedLabel(name: string): string {
  return `${name} (deleted)`;
}
