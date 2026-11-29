import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { describe, expect, it } from "vitest";
import type { Action, AuthStatus, RunDetail, RunResource } from "../../api/types";
import { runningRunDetail, succeededRun } from "../../test/fixtures";
import { renderApp } from "../../test/render";
import { server, TEST_API_BASE_URL as API } from "../../test/server";

const RUNNING = runningRunDetail.id;

function serveRun(run: RunDetail) {
  server.use(http.get(`${API}/runs/:runId`, () => HttpResponse.json(run)));
}

function signedInAs(role: "viewer" | "operator") {
  const actions: Action[] =
    role === "viewer" ? ["read"] : ["read", "runs.write", "tuning.write", "targets.check", "logs.read"];
  server.use(
    http.get(`${API}/auth/status`, () =>
      HttpResponse.json<AuthStatus>({
        mode: "local",
        methods: ["local"],
        setup_required: false,
        user: {
          id: "01USER0000000000000000000A",
          username: role,
          display_name: null,
          role,
          auth_method: "session",
          must_change_password: false,
          actions,
        },
      }),
    ),
  );
}

describe("cancelling a run", () => {
  it("asks first, then stops an unfinished run", async () => {
    serveRun(runningRunDetail);
    let cancelled = 0;
    server.use(
      http.post(`${API}/runs/:runId/cancel`, ({ params }) => {
        expect(params.runId).toBe(RUNNING);
        cancelled += 1;
        return HttpResponse.json<RunResource>({ ...runningRunDetail, status: "cancelled" });
      }),
    );
    renderApp(`/runs/${RUNNING}`);
    await userEvent.click(await screen.findByRole("button", { name: "Cancel run" }));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText(/stages it finished stay in the bundle/)).toBeInTheDocument();
    expect(cancelled).toBe(0);
    await userEvent.click(within(dialog).getByRole("button", { name: "Cancel run" }));
    await waitFor(() => expect(cancelled).toBe(1));
  });

  it("is offered to an operator, not to a viewer", async () => {
    serveRun(runningRunDetail);
    signedInAs("operator");
    const { unmount } = renderApp(`/runs/${RUNNING}`);
    expect(await screen.findByRole("button", { name: "Cancel run" })).toBeInTheDocument();
    unmount();
    signedInAs("viewer");
    renderApp(`/runs/${RUNNING}`);
    await screen.findByText(runningRunDetail.name);
    expect(screen.queryByRole("button", { name: "Cancel run" })).toBeNull();
  });

  it("is not offered once the run has finished", async () => {
    serveRun({ ...succeededRun, phase: null } as RunDetail);
    renderApp(`/runs/${succeededRun.id}`);
    await screen.findByText(succeededRun.name);
    expect(screen.queryByRole("button", { name: "Cancel run" })).toBeNull();
  });
});
