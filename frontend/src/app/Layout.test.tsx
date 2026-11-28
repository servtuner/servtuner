import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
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
});
