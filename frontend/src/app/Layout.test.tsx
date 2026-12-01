import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it } from "vitest";
import { renderApp } from "../test/render";

describe("navigation", () => {
  it("keeps both ways in up top, Targets included, and the rest under More", async () => {
    const user = userEvent.setup();
    const { router } = renderApp("/runs");
    const header = await screen.findByRole("banner");
    const links = within(header)
      .getAllByRole("link")
      .map((link) => link.textContent);
    expect(links).toEqual(["servtuner", "Runs", "Targets", "Managed Servers", "Tuning", "Experiments"]);
    expect(within(header).queryByRole("link", { name: "Planner" })).toBeNull();

    await user.click(within(header).getByRole("button", { name: "More pages" }));
    expect(screen.queryByRole("menuitem", { name: "Targets", hidden: true })).toBeNull();
    for (const page of ["Planner", "Schedules"])
      expect(await screen.findByRole("menuitem", { name: page, hidden: true })).toBeInTheDocument();
    await user.click(screen.getByRole("menuitem", { name: "Schedules", hidden: true }));
    expect(router.state.location.pathname).toBe("/schedules");
  });

  /**
   * jsdom applies stylesheet media queries at its fixed desktop width, so Mantine's phone-only parts
   * (`hiddenFrom="sm"`) are display: none here. This shows them, to test what the phone menu does; whether
   * it shows only on a phone is the browser's to check (e2e/smoke.pw.ts). Mantine's rule is !important too, and
   * jsdom lets it win a tie whatever the order, so this one is more specific.
   */
  function showPhoneOnlyParts() {
    const style = document.createElement("style");
    style.textContent = "html body .mantine-hidden-from-sm { display: block !important; }";
    document.head.append(style);
    afterEachCleanups.push(() => style.remove());
  }
  const afterEachCleanups: (() => void)[] = [];
  afterEach(() => afterEachCleanups.splice(0).forEach((cleanup) => cleanup()));

  it("puts every page in a menu on a phone, and closes it on the way", async () => {
    showPhoneOnlyParts();
    const user = userEvent.setup();
    const { router } = renderApp("/runs");
    await user.click(await screen.findByRole("button", { name: "Open the menu" }));
    const drawer = await screen.findByRole("dialog");
    for (const page of ["Managed Servers", "Tuning", "Runs", "Experiments", "Planner", "Schedules", "Targets"])
      expect(within(drawer).getByRole("link", { name: page })).toBeInTheDocument();
    await user.click(within(drawer).getByRole("link", { name: "Targets" }));
    expect(router.state.location.pathname).toBe("/targets");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });

  it("keeps the install's settings off Managed Servers, one link away", async () => {
    const user = userEvent.setup();
    const { router } = renderApp("/managed-targets");
    expect(await screen.findByRole("link", { name: "Settings" })).toHaveAttribute("href", "/settings");
    expect(screen.queryByRole("heading", { name: "Hosts" })).toBeNull();
    expect(screen.queryByRole("heading", { name: "Prices" })).toBeNull();
    await user.click(screen.getByRole("link", { name: "Settings" }));
    expect(router.state.location.pathname).toBe("/settings");
    expect(await screen.findByRole("heading", { name: "Hosts" })).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Prices" })).toBeInTheDocument();
  });
});
