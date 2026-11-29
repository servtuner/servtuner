import { screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { renderApp } from "../test/render";

// Each top-level page opens with one sentence and "Learn more" on its docs page (frontend/CLAUDE.md).
const PAGES: [string, string][] = [
  ["/", "overview/what-is-servtuner"],
  ["/runs", "guides/inspect-runs"],
  ["/runs/new", "guides/runspecs"],
  ["/experiments", "guides/experiments"],
  ["/planner", "guides/planner"],
  ["/tuning/new", "guides/tuning-sessions"],
  ["/users", "deployment/authentication"],
];

describe("page introductions", () => {
  it.each(PAGES)("%s links its docs page", async (path, docs) => {
    renderApp(path);
    const learn = await screen.findByRole("link", { name: "Learn more" });
    expect(learn).toHaveAttribute("href", `https://docs.servtuner.dev/${docs}/`);
  });
});
