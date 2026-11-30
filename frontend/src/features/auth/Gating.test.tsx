import { screen, within } from "@testing-library/react";
import { http, HttpResponse } from "msw";
import { describe, expect, it } from "vitest";
import { managedTarget } from "../../test/fixtures";
import { signedInAs } from "../../test/auth";
import { renderApp } from "../../test/render";
import { server, TEST_API_BASE_URL } from "../../test/server";

const API = TEST_API_BASE_URL;

const VIEWER = "Not available to you as a viewer";
const OPERATOR = "Not available to you as an operator";

describe("controls a role may not use", () => {
  it("are disabled for a viewer on a managed server, saying why", async () => {
    signedInAs("viewer");
    renderApp(`/managed-targets/${managedTarget.id}`);
    for (const name of [/^(Deploy|Redeploy)$/, "Delete managed server", "Tune", "Benchmark"]) {
      const button = await screen.findByRole("button", { name });
      expect(button).toBeDisabled();
      expect(button).toHaveAttribute("title", VIEWER);
    }
  });

  it.each([
    ["viewer", VIEWER],
    ["operator", OPERATOR],
  ] as const)("show a %s the managed server's knobs read-only, saying why", async (role, reason) => {
    signedInAs(role);
    const deployed = {
      ...managedTarget,
      deployment: { knobs: { max_num_seqs: 64 }, args: [], deployed_at: "2026-11-25T09:00:00Z" },
    };
    server.use(http.get(`${API}/managed-targets/:id`, () => HttpResponse.json(deployed)));
    renderApp(`/managed-targets/${managedTarget.id}`);
    const knobs = await screen.findByRole("list", { name: /knobs$/ });
    const chip = await within(knobs).findByRole("listitem");
    // The chip can't be opened or removed, and says why; so does the picker, and a line under the chips.
    const edit = within(chip).getByRole("button");
    expect(edit).toBeDisabled();
    expect(edit).toHaveAttribute("title", reason);
    expect(within(knobs).queryByRole("button", { name: /^Remove / })).toBeNull();
    const add = within(knobs)
      .getAllByLabelText("Add a knob")
      .find((element) => element.tagName === "INPUT")!;
    expect(add).toBeDisabled();
    expect(add).toHaveAttribute("title", reason);
    expect(screen.getAllByText(reason).some((element) => element.tagName === "P")).toBe(true);
  });

  it("leave an operator what operators may do, and say why for the rest", async () => {
    signedInAs("operator");
    renderApp(`/managed-targets/${managedTarget.id}`);
    const deploy = await screen.findByRole("button", { name: /^(Deploy|Redeploy)$/ });
    expect(deploy).toBeDisabled();
    expect(deploy).toHaveAttribute("title", OPERATOR);
    expect(screen.getByRole("button", { name: "Delete managed server" })).toHaveAttribute("title", OPERATOR);
    expect(screen.queryByRole("button", { name: "Tune" })?.getAttribute("title") ?? "").not.toBe(OPERATOR);
  });

  it("disable Create run for a viewer", async () => {
    signedInAs("viewer");
    renderApp("/runs/new");
    const create = await screen.findByRole("button", { name: "Create run" });
    expect(create).toBeDisabled();
    expect(create).toHaveAttribute("title", VIEWER);
  });

  it("tell an operator that Tune a model needs an admin, and point to New session", async () => {
    signedInAs("operator");
    renderApp("/tune");
    expect(await screen.findByText("Adding a server needs an admin")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "New session" })).toHaveAttribute(
      "href",
      expect.stringContaining("/tuning/new"),
    );
    expect(screen.getByRole("button", { name: "Start" })).toBeDisabled();
  });

  it("hide the add-user form from anyone but an admin", async () => {
    signedInAs("operator");
    renderApp("/users");
    await screen.findByRole("heading", { name: "Users" });
    expect(screen.queryByRole("heading", { name: "Add a user" })).toBeNull();
  });
});
