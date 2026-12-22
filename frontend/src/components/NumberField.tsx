import { NumberInput, type NumberInputProps } from "@mantine/core";
import { useState } from "react";

/** The number a field holds, or null for none: empty, or only the start of one ("-"). */
function numberIn(typed: number | string): number | null {
  const value = typed === "" ? NaN : Number(typed);
  return Number.isNaN(value) ? null : value;
}

/**
 * A number input that never changes what is being typed. Until it is left it shows the text as typed
 * ("0." on the way to 0.5, or nothing on the way to another number) and reports the number so far, null for
 * none. Then it shows `value`, so a form that keeps its last number over a null shows that one again.
 */
export function NumberField({
  value,
  onChange,
  ...props
}: Omit<NumberInputProps, "value" | "onChange" | "defaultValue" | "onBlur"> & {
  value: number | null | undefined;
  onChange: (value: number | null) => void;
}) {
  const [typed, setTyped] = useState<number | string | null>(null);
  return (
    <NumberInput
      {...props}
      value={typed ?? value ?? ""}
      onChange={(next) => {
        setTyped(next);
        onChange(numberIn(next));
      }}
      onBlur={() => setTyped(null)} // after the input has held the number to its limits (onChange)
    />
  );
}
