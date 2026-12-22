import { MantineProvider } from "@mantine/core";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { describe, expect, it } from "vitest";
import { NumberField } from "./NumberField";

/** A form that takes an empty field, or (keepsLast) keeps its last number over one. */
function Form({ reported, keepsLast = false }: { reported: (number | null)[]; keepsLast?: boolean }) {
  const [value, setValue] = useState<number | null>(8);
  return (
    <MantineProvider>
      <NumberField
        label="Hours"
        min={0.5}
        value={value}
        onChange={(next) => {
          reported.push(next);
          if (next !== null || !keepsLast) setValue(next);
        }}
      />
      <button onClick={() => setValue(3)}>Three</button>
    </MantineProvider>
  );
}

describe("NumberField", () => {
  it("keeps the text as typed, and reports the number so far", async () => {
    const reported: (number | null)[] = [];
    render(<Form reported={reported} />);
    const field = screen.getByRole("textbox", { name: "Hours" });
    await userEvent.clear(field);
    expect(field).toHaveValue("");
    await userEvent.type(field, "0.5");
    expect(field).toHaveValue("0.5");
    expect(reported.at(0)).toBeNull();
    expect(reported.at(-1)).toBe(0.5);
  });

  it("shows the form's number once left: none, the last one kept, or one set from outside", async () => {
    const { unmount } = render(<Form reported={[]} />);
    const field = () => screen.getByRole("textbox", { name: "Hours" });
    await userEvent.clear(field());
    await userEvent.tab();
    expect(field()).toHaveValue("");
    await userEvent.type(field(), "25");
    await userEvent.click(screen.getByRole("button", { name: "Three" }));
    expect(field()).toHaveValue("3");
    unmount();

    render(<Form reported={[]} keepsLast />);
    await userEvent.clear(field());
    expect(field()).toHaveValue("");
    await userEvent.tab();
    expect(field()).toHaveValue("8");
  });

  it("holds what is left in it to its limits", async () => {
    const reported: (number | null)[] = [];
    render(<Form reported={reported} />);
    const field = screen.getByRole("textbox", { name: "Hours" });
    await userEvent.clear(field);
    await userEvent.type(field, "0.1");
    await userEvent.tab();
    expect(field).toHaveValue("0.5");
    expect(reported.at(-1)).toBe(0.5);
  });
});
