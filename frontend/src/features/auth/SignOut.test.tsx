import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import type { AuthStatus } from "../../api/types";
import { succeededRun } from "../../test/fixtures";
import { signedInAs } from "../../test/auth";
import { renderApp } from "../../test/render";
import { server, TEST_API_BASE_URL as API } from "../../test/server";

let afterSignOut: string[] = [];
let signedOut = false;
const record = ({ request }: { request: Request }) => {
  if (signedOut) afterSignOut.push(`${request.method} ${new URL(request.url).pathname}`);
};
beforeEach(() => {
  afterSignOut = [];
  signedOut = false;
  server.events.on("request:start", record);
});
afterEach(() => {
  server.events.removeListener("request:start", record);
});

describe("signing out", () => {
  it("shows the sign-in form without asking for the open page's data again", async () => {
    signedInAs("operator");
    server.use(
      http.post(`${API}/auth/logout`, () => {
        signedOut = true;
        // From now on the api has no session: /auth/status says so.
        server.use(
          http.get(`${API}/auth/status`, () =>
            HttpResponse.json<AuthStatus>({
              mode: "local",
              methods: ["local"],
              setup_required: false,
              user: null,
              refused_subject: null,
            }),
          ),
        );
        return new HttpResponse(null, { status: 204 });
      }),
    );
    renderApp(`/runs/${succeededRun.id}`);
    await screen.findByText(succeededRun.name);
    await userEvent.click(screen.getByRole("button", { name: "Account menu" }));
    await userEvent.click(await screen.findByRole("menuitem", { name: "Sign out" }));
    expect(await screen.findByRole("button", { name: "Sign in" })).toBeInTheDocument();
    expect(afterSignOut.filter((r) => !r.endsWith("/auth/status") && !r.endsWith("/auth/logout"))).toEqual([]);
  });
});
