/** How a list names a managed server: its name, or its ID marked deleted once the list loaded without it. */
export function managedTargetLabel(names: Map<string, string> | undefined, targetId: string): string {
  if (names === undefined) return targetId;
  return names.get(targetId) ?? deletedLabel(targetId);
}

export function deletedLabel(targetId: string): string {
  return `${targetId} (deleted)`;
}
