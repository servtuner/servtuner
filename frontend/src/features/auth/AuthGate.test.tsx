import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { afterEach, describe, expect, it } from "vitest";
import { AUTH_STATUS_KEY } from "../../api/auth";
import type { Action, AuthStatus, AuthUser } from "../../api/types";
import { renderApp } from "../../test/render";
import { TEST_API_BASE_URL as API, server } from "../../test/server";

const VIEWER_ACTIONS: Action[] = ["read"];
const ADMIN_ACTIONS: Action[] = [
  "logs.read",
  "read",
  "runs.delete",
  "runs.write",
  "secrets.write",
  "targets.check",
  "targets.write",
  "tuning.write",
  "users.admin",
];

function user(overrides: Partial<AuthUser> = {}): AuthUser {
  return {
    id: "01USER0000000000000000000A",
    username: "ada",
    display_name: null,
    role: "admin",
    auth_method: "session",
    must_change_password: false,
    actions: ADMIN_ACTIONS,
    ...overrides,
  };
}

function local(overrides: Partial<AuthStatus> = {}): AuthStatus {
  return { mode: "local", methods: ["local"], setup_required: false, user: null, ...overrides };
}

/** Serve a status that tests change as the server would after setup or sign-in. */
function serveStatus(initial: AuthStatus) {
  const state = { status: initial };
  server.use(http.get(`${API}/auth/status`, () => HttpResponse.json<AuthStatus>(state.status)));
  return state;
}

/** A page opened over plain HTTP at a hostname that isn't localhost. */
function openOverPlainHttp() {
  Object.defineProperty(window, "isSecureContext", { value: false, configurable: true });
}

describe("the auth gate", () => {
  afterEach(() => {
    Reflect.deleteProperty(window, "isSecureContext");
  });

  it("keeps the app when a background check of the status fails", async () => {
    serveStatus(local({ user: user() }));
    const { queryClient } = renderApp("/runs");
    expect(await screen.findByRole("button", { name: "Account menu" })).toBeInTheDocument();
    server.use(http.get(`${API}/auth/status`, () => HttpResponse.json({ detail: "down" }, { status: 503 })));
    await queryClient.refetchQueries({ queryKey: AUTH_STATUS_KEY });
    // waitFor flushes React when it resolves, so the page below is the one after the failed refetch.
    await waitFor(() => expect(queryClient.getQueryState(AUTH_STATUS_KEY)?.status).toBe("error"));
    expect(screen.getByRole("button", { name: "Account menu" })).toBeInTheDocument();
    expect(screen.queryByText("servtuner could not reach its api")).toBeNull();
  });

  it("says it could not reach the api when the first status check fails", async () => {
    server.use(http.get(`${API}/auth/status`, () => HttpResponse.json({ detail: "down" }, { status: 503 })));
    renderApp("/runs");
    expect(await screen.findByText("servtuner could not reach its api")).toBeInTheDocument();
  });

  it("creates the first admin with the setup token, then shows the app", async () => {
    const state = serveStatus(local({ setup_required: true }));
    const sent: { token: string | null; body: unknown }[] = [];
    server.use(
      http.post(`${API}/auth/setup`, async ({ request }) => {
        sent.push({ token: request.headers.get("X-Servtuner-Setup-Token"), body: await request.json() });
        state.status = local({ user: user() });
        return HttpResponse.json<AuthUser>(user(), { status: 201 });
      }),
    );
    const userAction = userEvent.setup();
    renderApp("/runs");
    await userAction.type(await screen.findByLabelText(/Setup token/), "the-token");
    await userAction.type(screen.getByLabelText(/Admin username/), "ada");
    await userAction.type(screen.getByLabelText(/^Password/), "correct horse battery");
    await userAction.type(screen.getByLabelText(/Repeat the password/), "correct horse battery");
    await userAction.click(screen.getByRole("button", { name: "Create admin" }));
    expect(await screen.findByRole("banner")).toBeInTheDocument();
    expect(sent).toEqual([{ token: "the-token", body: { username: "ada", password: "correct horse battery" } }]);
  });

  it("shows the server's message when sign-in fails, and the app once it works", async () => {
    const state = serveStatus(local());
    server.use(
      http.post(`${API}/auth/login`, async ({ request }) => {
        const body = (await request.json()) as { password: string };
        if (body.password !== "right password")
          return HttpResponse.json(
            { detail: { code: "invalid_credentials", message: "Invalid username or password" } },
            { status: 401 },
          );
        state.status = local({ user: user() });
        return HttpResponse.json<AuthUser>(user());
      }),
    );
    const userAction = userEvent.setup();
    renderApp("/runs");
    await userAction.type(await screen.findByLabelText(/Username/), "ada");
    await userAction.type(screen.getByLabelText(/Password/), "wrong password");
    await userAction.click(screen.getByRole("button", { name: "Sign in" }));
    // The api's message, not its JSON body.
    expect(await screen.findByRole("alert")).toHaveTextContent(/^Invalid username or password\.?$/);
    await userAction.clear(screen.getByLabelText(/Password/));
    await userAction.type(screen.getByLabelText(/Password/), "right password");
    await userAction.click(screen.getByRole("button", { name: "Sign in" }));
    expect(await screen.findByRole("banner")).toBeInTheDocument();
  });

  it.each([
    ["signs out", true],
    ["loses the session", false],
  ])("forgets what was typed in New run when the user %s, before the next one signs in", async (_, signsOut) => {
    const state = serveStatus(local({ user: user() }));
    server.use(
      http.post(`${API}/auth/logout`, () => {
        state.status = local();
        return new HttpResponse(null, { status: 204 });
      }),
      http.post(`${API}/auth/login`, () => {
        state.status = local({ user: user({ id: "01USER0000000000000000000B", username: "bob" }) });
        return HttpResponse.json<AuthUser>(user());
      }),
    );
    const { router, queryClient } = renderApp("/runs/new");
    const name = await screen.findByRole("textbox", { name: "Name" });
    await userEvent.clear(name);
    await userEvent.type(name, "adas-draft");
    await act(() => router.navigate("/targets"));
    if (signsOut) {
      await userEvent.click(await screen.findByRole("button", { name: "Account menu" }));
      await userEvent.click(await screen.findByRole("menuitem", { name: "Sign out", hidden: true }));
    } else {
      state.status = local();
      server.use(http.get(`${API}/targets`, () => HttpResponse.json({ detail: "no session" }, { status: 401 })));
      await act(() => queryClient.refetchQueries({ queryKey: ["targets"] }));
      server.use(http.get(`${API}/targets`, () => HttpResponse.json([])));
    }
    await userEvent.type(await screen.findByLabelText(/Username/), "bob");
    await userEvent.type(screen.getByLabelText(/Password/), "right password");
    await userEvent.click(screen.getByRole("button", { name: "Sign in" }));
    expect(await screen.findByRole("banner")).toBeInTheDocument();
    await act(() => router.navigate(-1));
    expect(await screen.findByRole("textbox", { name: "Name" })).not.toHaveValue("adas-draft");
  });

  it("says so when the api signs in but the browser drops the session cookie (plain HTTP)", async () => {
    serveStatus(local()); // the status never gets a user: the cookie was not kept
    server.use(http.post(`${API}/auth/login`, () => HttpResponse.json<AuthUser>(user())));
    const userAction = userEvent.setup();
    renderApp("/runs");
    await userAction.type(await screen.findByLabelText(/Username/), "ada");
    await userAction.type(screen.getByLabelText(/Password/), "right password");
    await userAction.click(screen.getByRole("button", { name: "Sign in" }));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("your browser didn't keep the session cookie");
    expect(alert).toHaveTextContent("needs HTTPS");
  });

  it("says so when the first admin is created but the browser drops the session cookie", async () => {
    serveStatus(local({ setup_required: true })); // setup goes through, but the status stays signed out
    server.use(http.post(`${API}/auth/setup`, () => HttpResponse.json<AuthUser>(user(), { status: 201 })));
    const userAction = userEvent.setup();
    renderApp("/runs");
    await userAction.type(await screen.findByLabelText(/Setup token/), "the-token");
    await userAction.type(screen.getByLabelText(/Admin username/), "ada");
    await userAction.type(screen.getByLabelText(/^Password/), "correct horse battery");
    await userAction.type(screen.getByLabelText(/Repeat the password/), "correct horse battery");
    await userAction.click(screen.getByRole("button", { name: "Create admin" }));
    expect(
      await screen.findByText(/The admin was created, but your browser didn.t keep the session cookie/),
    ).toBeInTheDocument();
  });

  it("says sign-in needs HTTPS on a plain-HTTP page, and sends no password", async () => {
    openOverPlainHttp();
    serveStatus(local());
    const sent: unknown[] = [];
    server.use(http.post(`${API}/auth/login`, async ({ request }) => void sent.push(await request.json())));
    renderApp("/runs");
    expect(await screen.findByRole("alert")).toHaveTextContent("Sign-in needs HTTPS");
    const signIn = screen.getByRole("button", { name: "Sign in" });
    expect(signIn).toBeDisabled();
    expect(signIn).toHaveAttribute("title", "Sign-in needs HTTPS");
    expect(sent).toEqual([]);
  });

  it("says the first admin needs HTTPS on a plain-HTTP page", async () => {
    openOverPlainHttp();
    serveStatus(local({ setup_required: true }));
    renderApp("/runs");
    expect(await screen.findByRole("alert")).toHaveTextContent("Sign-in needs HTTPS");
    expect(screen.getByRole("button", { name: "Create admin" })).toBeDisabled();
  });

  it("lets a proxy's first admin be made over plain HTTP: it needs no cookie", async () => {
    openOverPlainHttp();
    serveStatus(local({ methods: ["forward_header"], setup_required: true, refused_subject: "CN=Jo,O=Example" }));
    renderApp("/runs");
    expect(await screen.findByRole("button", { name: "Create admin" })).toBeEnabled();
    expect(screen.queryByText("Sign-in needs HTTPS")).toBeNull();
  });

  it("tells a proxy user with no account who the proxy said they are", async () => {
    serveStatus(local({ methods: ["forward_header"], refused_subject: "CN=Jo,O=Example" }));
    renderApp("/runs");
    expect(await screen.findByText(/CN=Jo,O=Example has no servtuner account/)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Sign in" })).toBeNull();
  });

  it("says the server failed when a proxy answers sign-in with an HTML page", async () => {
    serveStatus(local());
    server.use(
      http.post(`${API}/auth/login`, () =>
        HttpResponse.text("<html><body><h1>502 Bad Gateway</h1></body></html>", { status: 502 }),
      ),
    );
    const userAction = userEvent.setup();
    renderApp("/runs");
    await userAction.type(await screen.findByLabelText(/Username/), "ada");
    await userAction.type(screen.getByLabelText(/Password/), "a password");
    await userAction.click(screen.getByRole("button", { name: "Sign in" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(/^The server failed \(HTTP 502\)\.$/);
  });

  it("doesn't blame the install when a gateway answers 503 in plain text", async () => {
    serveStatus(local());
    server.use(http.post(`${API}/auth/login`, () => HttpResponse.text("no healthy upstream", { status: 503 })));
    const userAction = userEvent.setup();
    renderApp("/runs");
    await userAction.type(await screen.findByLabelText(/Username/), "ada");
    await userAction.type(screen.getByLabelText(/Password/), "a password");
    await userAction.click(screen.getByRole("button", { name: "Sign in" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(/^The server failed \(HTTP 503\)\.$/);
  });

  it("shows the server's message when setup is refused", async () => {
    serveStatus(local({ setup_required: true }));
    server.use(
      http.post(`${API}/auth/setup`, () =>
        HttpResponse.json(
          { detail: { code: "invalid_setup_token", message: "The setup token is wrong" } },
          { status: 403 },
        ),
      ),
    );
    const userAction = userEvent.setup();
    renderApp("/runs");
    await userAction.type(await screen.findByLabelText(/Setup token/), "a-wrong-token");
    await userAction.type(screen.getByLabelText(/Admin username/), "ada");
    await userAction.type(screen.getByLabelText(/^Password/), "correct horse battery");
    await userAction.type(screen.getByLabelText(/Repeat the password/), "correct horse battery");
    await userAction.click(screen.getByRole("button", { name: "Create admin" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(/^The setup token is wrong\.?$/);
  });

  it("shows the server's message when a new password is refused", async () => {
    serveStatus(local({ user: user({ must_change_password: true }) }));
    server.use(
      http.post(`${API}/auth/password`, () =>
        HttpResponse.json(
          { detail: { code: "invalid_credentials", message: "The current password is wrong" } },
          { status: 400 },
        ),
      ),
    );
    const userAction = userEvent.setup();
    renderApp("/runs");
    await userAction.type(await screen.findByLabelText(/Current password/), "not-the-password");
    await userAction.type(screen.getByLabelText(/^New password/), "correct horse battery");
    await userAction.type(screen.getByLabelText(/Repeat the new password/), "correct horse battery");
    await userAction.click(screen.getByRole("button", { name: "Change password" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(/^The current password is wrong\.?$/);
  });

  it("asks for a new password after a reset, before anything else", async () => {
    serveStatus(local({ user: user({ must_change_password: true }) }));
    renderApp("/runs");
    expect(await screen.findByRole("heading", { name: "Choose a new password" })).toBeInTheDocument();
    expect(screen.queryByRole("banner")).toBeNull();
  });

  it("goes back to sign-in when a session ends", async () => {
    const state = serveStatus(local({ user: user() }));
    server.use(
      http.get(`${API}/runs`, () => {
        state.status = local();
        return HttpResponse.json({ detail: { code: "session_ended", message: "sign in again" } }, { status: 401 });
      }),
    );
    renderApp("/runs");
    expect(await screen.findByRole("button", { name: "Sign in" })).toBeInTheDocument();
  });
});

describe("what a role sees", () => {
  it("shows an admin the Users page and Sign out", async () => {
    serveStatus(local({ user: user() }));
    const userAction = userEvent.setup();
    renderApp("/runs");
    await userAction.click(await screen.findByRole("button", { name: "Account menu" }));
    expect(await screen.findByRole("menuitem", { name: "Users", hidden: true })).toBeInTheDocument();
    expect(screen.getByRole("menuitem", { name: "Sign out", hidden: true })).toBeInTheDocument();
  });

  it("hides New run and Users from a viewer, and Sign out from a proxy user", async () => {
    serveStatus(local({ user: user({ role: "viewer", actions: VIEWER_ACTIONS, auth_method: "forward_header" }) }));
    const userAction = userEvent.setup();
    renderApp("/runs");
    const header = await screen.findByRole("banner");
    await screen.findByRole("heading", { name: "Runs" });
    expect(screen.queryByRole("link", { name: "New run" })).toBeNull();
    await userAction.click(within(header).getByRole("button", { name: "Account menu" }));
    await screen.findByRole("menuitem", { name: "Account", hidden: true });
    expect(screen.queryByRole("menuitem", { name: "Users", hidden: true })).toBeNull();
    expect(screen.queryByRole("menuitem", { name: "Sign out", hidden: true })).toBeNull();
  });

  it("shows everything under auth.mode none, with no account menu", async () => {
    renderApp("/runs");
    await waitFor(() => expect(screen.getByRole("link", { name: "New run" })).toBeInTheDocument());
    expect(screen.queryByRole("button", { name: "Account menu" })).toBeNull();
  });
});
