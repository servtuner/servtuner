import { MantineProvider } from "@mantine/core";
import { render, screen } from "@testing-library/react";
import { createMemoryRouter, RouterProvider } from "react-router";
import { describe, expect, it, vi } from "vitest";
import { RouteError } from "./RouteError";
import { routes } from "./routes";
import { isStaleBuildError, reloadForNewBuild } from "./staleBuild";

function memoryStorage() {
  const values = new Map<string, string>();
  return {
    getItem: (key: string) => values.get(key) ?? null,
    setItem: (key: string, value: string) => void values.set(key, value),
  };
}

describe("a page opened before an upgrade", () => {
  it("knows the browsers' words for a missing build file", () => {
    for (const message of [
      "Failed to fetch dynamically imported module: http://x/assets/a.js",
      "Importing a module script failed.",
      "error loading dynamically imported module: http://x/assets/a.js",
    ])
      expect(isStaleBuildError(new TypeError(message))).toBe(true);
    expect(isStaleBuildError(new Error("the api is down"))).toBe(false);
  });

  it("reloads once, then not again straight away", () => {
    const storage = memoryStorage();
    const reload = vi.fn();
    expect(reloadForNewBuild(storage, 1_000_000, reload)).toBe(true);
    expect(reloadForNewBuild(storage, 1_005_000, reload)).toBe(false); // a loop: the file is really gone
    expect(reloadForNewBuild(storage, 1_020_000, reload)).toBe(true); // a later upgrade reloads again
    expect(reload).toHaveBeenCalledTimes(2);
    const blocked = {
      getItem: () => {
        throw new Error("blocked");
      },
      setItem: () => undefined,
    };
    expect(reloadForNewBuild(blocked, 1, reload)).toBe(false);
  });

  function renderFailingPage(error: Error) {
    const Failing = () => {
      throw error;
    };
    const router = createMemoryRouter([{ path: "/", element: <Failing />, errorElement: <RouteError /> }]);
    render(
      <MantineProvider>
        <RouterProvider router={router} />
      </MantineProvider>,
    );
  }

  it("says servtuner was updated and offers Reload, not the raw error", async () => {
    renderFailingPage(
      new TypeError("Failed to fetch dynamically imported module: http://x/assets/ExperimentPage-old.js"),
    );
    expect(await screen.findByText("servtuner was updated")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Reload" })).toBeInTheDocument();
    expect(screen.queryByText(/Unexpected Application Error/)).toBeNull();
  });

  it("shows any other error plainly, with a way back", async () => {
    renderFailingPage(new Error("the chart could not be drawn"));
    expect(await screen.findByText("Something went wrong")).toBeInTheDocument();
    expect(screen.getByText("the chart could not be drawn")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Back to the overview" })).toHaveAttribute("href", "/");
  });

  it("is the error element of every page", () => {
    expect(routes[0]!.errorElement).toBeDefined();
  });
});
