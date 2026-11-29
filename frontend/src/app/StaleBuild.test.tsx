import { MantineProvider } from "@mantine/core";
import { render, screen } from "@testing-library/react";
import { createMemoryRouter, RouterProvider } from "react-router";
import { describe, expect, it, vi } from "vitest";
import { RouteError } from "./RouteError";
import { routes } from "./routes";
import { isStaleBuildError, onPreloadError, reloadForNewBuild } from "./staleBuild";

function memoryStorage() {
  const values = new Map<string, string>();
  return {
    getItem: (key: string) => values.get(key) ?? null,
    setItem: (key: string, value: string) => void values.set(key, value),
  };
}

describe("a page opened before an upgrade", () => {
  it("knows the browsers' and Vite's words for a missing build file", () => {
    for (const message of [
      "Failed to fetch dynamically imported module: http://x/assets/a.js",
      "Importing a module script failed.",
      "error loading dynamically imported module: http://x/assets/a.js",
      "Unable to preload CSS for /assets/ExperimentPage-old.css",
    ])
      expect(isStaleBuildError(new TypeError(message))).toBe(true);
    expect(isStaleBuildError(new Error("the api is down"))).toBe(false);
  });

  const missing = (file: string) =>
    new TypeError(`Failed to fetch dynamically imported module: http://x/assets/${file}`);

  it("reloads once per missing file, so a file that is really gone cannot loop", () => {
    const storage = memoryStorage();
    const reload = vi.fn();
    expect(reloadForNewBuild(missing("a.js"), () => storage, reload)).toBe(true);
    expect(reloadForNewBuild(missing("a.js"), () => storage, reload)).toBe(false); // still missing
    expect(reloadForNewBuild(missing("b.js"), () => storage, reload)).toBe(true); // another file
    expect(reload).toHaveBeenCalledTimes(2);
  });

  it("does not reload when storage is blocked, even if reading it throws", () => {
    const reload = vi.fn();
    const throwing = () => {
      throw new DOMException("blocked", "SecurityError");
    };
    expect(reloadForNewBuild(missing("a.js"), throwing, reload)).toBe(false);
    const getItemThrows = () => ({
      getItem: () => {
        throw new Error("blocked");
      },
      setItem: () => undefined,
    });
    expect(reloadForNewBuild(missing("a.js"), getItemThrows, reload)).toBe(false);
    expect(reload).not.toHaveBeenCalled();
  });

  it("listens without preventing the default, so the import still fails into the error screen", () => {
    const reload = vi.fn();
    sessionStorage.clear();
    const event = Object.assign(new Event("vite:preloadError", { cancelable: true }), { payload: missing("c.js") });
    onPreloadError(event, reload);
    expect(event.defaultPrevented).toBe(false);
    expect(reload).toHaveBeenCalledTimes(1);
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

  it("shows a thrown value that is not an Error as text", async () => {
    renderFailingPage({ code: "broken" } as unknown as Error);
    expect(await screen.findByText('{"code":"broken"}')).toBeInTheDocument();
  });

  it("is the error element of every page", () => {
    expect(routes[0]!.errorElement).toBeDefined();
  });
});
