import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import { renderApp } from "../test/render";

// A placeholder is an example ("e.g. …") or what an empty field means ("Default: …"), so it can
// never be mistaken for a value the user entered. A picker's prompt ("Pick a host") is not a
// value either: pickers (comboboxes) are left out.
const PLACEHOLDER = /^(e\.g\. |Default: )/;

function freeTextPlaceholders(): string[] {
  return Array.from(document.querySelectorAll<HTMLInputElement | HTMLTextAreaElement>("input, textarea"))
    .filter((element) => !element.hasAttribute("aria-haspopup") && element.getAttribute("role") !== "combobox")
    .map((element) => element.placeholder)
    .filter((placeholder) => placeholder !== "");
}

function expectExamplesOnly() {
  const placeholders = freeTextPlaceholders();
  expect(placeholders.filter((placeholder) => !PLACEHOLDER.test(placeholder))).toEqual([]);
  return placeholders;
}

describe("placeholders", () => {
  it("are examples or defaults on the target form", async () => {
    renderApp("/targets");
    await userEvent.click(await screen.findByRole("button", { name: "New target" }));
    expect(expectExamplesOnly()).toContain("e.g. http://vllm.llm.svc:8000/v1");
  });

  it("are examples or defaults on the managed server form, in each placement and weights source", async () => {
    const user = userEvent.setup();
    renderApp("/managed-targets");
    await user.click(await screen.findByRole("button", { name: "Add a managed server" }));
    await user.click(screen.getByRole("button", { name: /^Advanced:/ }));
    expect(expectExamplesOnly()).toContain("e.g. Qwen/Qwen3-32B");
    // Each weights source shows its own fields.
    for (const [source, example] of [
      ["Download from an internal mirror", "e.g. https://hf-mirror.example.internal"],
      ["Stream from an object store", "e.g. s3://models/qwen3-32b"],
    ]) {
      await user.click(screen.getByLabelText("Weights", { selector: "input" }));
      await user.click(await screen.findByRole("option", { name: source, hidden: true }));
      expect(expectExamplesOnly()).toContain(example);
    }

    await user.click(screen.getByText("A host with servtuner launcher"));
    await user.click(screen.getByRole("button", { name: /^Advanced: metrics labels/ }));
    expect(expectExamplesOnly()).toContain("Default: servtuner-external");
  });

  it("are examples or defaults on the host and price forms", async () => {
    const user = userEvent.setup();
    renderApp("/settings");
    await user.click(await screen.findByRole("button", { name: "Add a host" }));
    expect(expectExamplesOnly()).toContain("e.g. NVIDIA GeForce RTX 3070");
    await user.click(screen.getByRole("button", { name: "Edit prices" }));
    await user.click(screen.getByText("AWS Price List"));
    expect(expectExamplesOnly()).toContain("e.g. us-east-1");
  });

  it("are examples or defaults on New run", async () => {
    renderApp("/runs/new");
    await screen.findByLabelText("TTFT p95");
    expect(expectExamplesOnly()).toContain("e.g. 500ms");
  });

  it("are examples or defaults in the planner", async () => {
    renderApp("/planner");
    await screen.findByLabelText("TTFT p99");
    expect(expectExamplesOnly()).toEqual(expect.arrayContaining(["e.g. 1s", "Default: 20%"]));
  });
});
