import { screen } from "@testing-library/react";
import { http, HttpResponse } from "msw";
import { describe, expect, it } from "vitest";
import type { ManagedTarget } from "../../api/types";
import { managedTarget } from "../../test/fixtures";
import { renderApp } from "../../test/render";
import { server, TEST_API_BASE_URL as API } from "../../test/server";

describe("a managed server stopped on purpose", () => {
  it("shows Stopped with when, not a failure", async () => {
    const stopped: ManagedTarget = {
      ...managedTarget,
      deployment: {
        knobs: {},
        args: [],
        deployed_at: "2026-11-29T15:00:00Z",
        scaled_down_at: "2026-11-29T15:30:00Z",
      },
    };
    server.use(
      http.get(`${API}/managed-targets/:id`, () => HttpResponse.json(stopped)),
      http.get(`${API}/managed-targets/:id/readiness`, () =>
        HttpResponse.json({ state: "failed", reason: "vLLM is stopped on the host" }),
      ),
    );
    renderApp(`/managed-targets/${stopped.id}`);
    expect(await screen.findByText("Stopped")).toBeInTheDocument();
    expect(screen.getByText(/deploy it to run it again/)).toBeInTheDocument();
    expect(screen.queryByText("Failed")).toBeNull();
    // Nothing runs, so there is nothing to stop, and the deploy starts it rather than restarting it.
    expect(screen.getByRole("button", { name: "Scale to zero" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "Deploy" })).toBeInTheDocument();
    expect(screen.getByText(/^None: vLLM's defaults plus the base flags\./)).toBeInTheDocument();
  });
});
