import { Select, TextInput } from "@mantine/core";
import { useEffect } from "react";
import { useGrantedNamespaces } from "../../api/hooks";

const HELP = "One managed server per namespace, among those the chart grants (rbac.tuning.namespaces)";

/**
 * A Kubernetes managed server's namespace: one the chart granted and no other server uses. A new
 * server starts in the first free one; a namespace another server holds is shown, but disabled.
 */
export function NamespaceField({
  value,
  onChange,
  currentName,
}: {
  value: string;
  onChange: (namespace: string) => void;
  /** The server being edited, whose own namespace stays selectable. */
  currentName?: string;
}) {
  const granted = useGrantedNamespaces();
  const options = (granted.data ?? []).map((namespace) => {
    const holder = namespace.in_use_by && namespace.in_use_by !== currentName ? namespace.in_use_by : undefined;
    return {
      value: namespace.name,
      label: holder ? `${namespace.name} (used by ${holder})` : namespace.name,
      disabled: Boolean(holder),
    };
  });
  const firstFree = options.find((option) => !option.disabled)?.value;
  useEffect(() => {
    if (!value && firstFree) onChange(firstFree);
  }, [value, firstFree, onChange]);

  // No list to offer (an older api, or none granted): type it, and say how to grant one.
  if (!granted.data || options.length === 0)
    return (
      <TextInput
        label="Namespace"
        required
        description={
          granted.data
            ? "The chart grants no namespace: set rbac.tuning.namespaces"
            : "One managed server per namespace"
        }
        value={value}
        onChange={(event) => onChange(event.currentTarget.value)}
      />
    );
  return (
    <Select
      label="Namespace"
      required
      description={firstFree || value ? HELP : "Every granted namespace has a managed server: grant another"}
      data={options}
      value={value || null}
      onChange={(namespace) => onChange(namespace ?? "")}
      allowDeselect={false}
    />
  );
}
