import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import type { AuthStatus, SessionView } from "../../api/types";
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

// The run page loads several documents; under a full parallel test run it can take a few seconds.
const SLOW_MS = 10_000;

describe("signing out", () => {
  it("shows the sign-in form without asking for the open page's data again (no 401s)", async () => {
    signedInAs("operator");
    const session: SessionView = {
      id: "s1",
      created_at: "2026-11-29T10:00:00Z",
      expires_at: "2026-12-06T10:00:00Z",
      last_seen_at: "2026-11-29T10:00:00Z",
      user_agent: null,
      is_current: true,
    };
    server.use(
      http.get(`${API}/auth/sessions`, () => HttpResponse.json<SessionView[]>([session])),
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
    // The Account page has data of its own (the sessions list) and settles fast: once that list is
    // shown, nothing re-renders the header and closes the menu again.
    renderApp("/account");
    await screen.findByText("This one", undefined, { timeout: SLOW_MS });
    // A late re-render of the header (a query settling) can close the menu right after it opens, which is what
    // made this test flaky on slower runners: open it again until its Sign out item is there, then use it.
    const signOut = await waitFor(
      async () => {
        // Click only while the menu is closed: a click on an open menu (its item still fading in) closes it.
        const menu = screen.getByRole("button", { name: "Account menu" });
        if (menu.getAttribute("aria-expanded") !== "true") await userEvent.click(menu);
        return screen.getByRole("menuitem", { name: "Sign out" });
      },
      { timeout: SLOW_MS },
    );
    await userEvent.click(signOut);
    expect(await screen.findByRole("button", { name: "Sign in" }, { timeout: SLOW_MS })).toBeInTheDocument();
    expect(afterSignOut.filter((r) => !r.endsWith("/auth/status") && !r.endsWith("/auth/logout"))).toEqual([]);
  }, 15_000);
});
