import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { describe, expect, it } from "vitest";
import type { AuditEvent, TemporaryPassword, UserAdmin, UserCreate } from "../../api/types";
import { renderApp } from "../../test/render";
import { signedInAs } from "../../test/auth";
import { TEST_API_BASE_URL as API, server } from "../../test/server";

const operator: UserAdmin = {
  id: "01USER0000000000000000000B",
  username: "ops",
  display_name: null,
  email: null,
  role: "operator",
  has_password: true,
  must_change_password: false,
  is_disabled: false,
  created_at: "2026-11-26T12:00:00Z",
  identities: [
    { provider: "forward_header", subject: "CN=Ops,O=Example", created_at: "2026-11-26T12:00:00Z", last_seen_at: null },
  ],
};

function serveUsers(users: UserAdmin[], audit: AuditEvent[] = []) {
  signedInAs("admin"); // with password sign-in, so passwords and sessions can be managed
  server.use(
    http.get(`${API}/users`, () => HttpResponse.json<UserAdmin[]>(users)),
    http.get(`${API}/audit`, () => HttpResponse.json<AuditEvent[]>(audit)),
  );
}

describe("the users page", () => {
  it("lists users with their roles and proxy identities", async () => {
    serveUsers([operator]);
    renderApp("/users");
    const row = (await screen.findByText("ops")).closest("tr");
    expect(row).not.toBeNull();
    expect(within(row as HTMLElement).getByText("CN=Ops,O=Example")).toBeInTheDocument();
    expect(within(row as HTMLElement).getByLabelText("Role of ops")).toHaveValue("operator");
  });

  it("offers Reset password and Sign out only where a password and a session can exist", async () => {
    const proxyOnly: UserAdmin = {
      ...operator,
      id: "01USER0000000000000000000C",
      username: "proxied",
      has_password: false,
    };
    const self: UserAdmin = { ...operator, id: "01USER0000000000000000000A", username: "admin" };
    serveUsers([operator, proxyOnly, self]);
    renderApp("/users");
    const rowOf = async (name: string) => within((await screen.findByText(name)).closest("tr")!);
    expect((await rowOf("ops")).getByRole("button", { name: "Sign out" })).toBeInTheDocument();
    expect((await rowOf("proxied")).queryByRole("button", { name: "Sign out" })).toBeNull(); // no password, no session
    expect((await rowOf("proxied")).getByRole("button", { name: "Reset password" })).toBeInTheDocument();
    // Your own password and sessions are on Account.
    for (const name of ["Reset password", "Sign out"])
      expect((await rowOf("admin (you)")).queryByRole("button", { name })).toBeNull();
  });

  it("keeps your own password controls on your row when you signed in through the proxy", async () => {
    const self: UserAdmin = { ...operator, id: "01USER0000000000000000000A", username: "admin" };
    serveUsers([self]);
    signedInAs("admin", { methods: ["local", "forward_header"], authMethod: "forward_header" });
    renderApp("/users");
    const row = within((await screen.findByText("admin (you)")).closest("tr")!);
    for (const name of ["Reset password", "Sign out"]) expect(row.getByRole("button", { name })).toBeInTheDocument();
  });

  it("offers neither on an install that signs in only through the proxy", async () => {
    serveUsers([operator]);
    signedInAs("admin", { methods: ["forward_header"], authMethod: "forward_header" });
    renderApp("/users");
    const row = within((await screen.findByText("ops")).closest("tr")!);
    expect(row.getByRole("button", { name: "Disable" })).toBeInTheDocument();
    for (const name of ["Reset password", "Sign out"]) expect(row.queryByRole("button", { name })).toBeNull();
  });

  it("adds a user with one proxy identity per line", async () => {
    serveUsers([]);
    const created: UserCreate[] = [];
    server.use(
      http.post(`${API}/users`, async ({ request }) => {
        created.push((await request.json()) as UserCreate);
        return HttpResponse.json<UserAdmin>(operator, { status: 201 });
      }),
    );
    const userAction = userEvent.setup();
    renderApp("/users");
    await userAction.type(await screen.findByLabelText(/^Username/), "new-person");
    await userAction.type(screen.getByLabelText(/Proxy identities/), "CN=A, O=Example{enter}a@example.com");
    await userAction.click(screen.getByRole("button", { name: "Add user" }));
    await screen.findByRole("button", { name: "Add user" });
    expect(created).toEqual([
      { username: "new-person", role: "viewer", password: null, subjects: ["CN=A, O=Example", "a@example.com"] },
    ]);
  });

  it("shows the server's message when adding a user is refused", async () => {
    serveUsers([operator]);
    server.use(
      http.post(`${API}/users`, () =>
        HttpResponse.json(
          { detail: { code: "conflict", message: "A user named ops already exists" } },
          { status: 409 },
        ),
      ),
    );
    const userAction = userEvent.setup();
    renderApp("/users");
    await userAction.type(await screen.findByLabelText(/^Username/), "ops");
    await userAction.click(screen.getByRole("button", { name: "Add user" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(/^A user named ops already exists\.?$/);
  });

  it("shows a reset's temporary password once", async () => {
    serveUsers([operator]);
    server.use(
      http.post(`${API}/users/:id/password`, () =>
        HttpResponse.json<TemporaryPassword>({ password: "temporary-secret-123" }),
      ),
    );
    const userAction = userEvent.setup();
    renderApp("/users");
    await userAction.click(await screen.findByRole("button", { name: "Reset password" }));
    expect(await screen.findByText("temporary-secret-123")).toBeInTheDocument();
  });

  it("shows the server's message when a row action is refused", async () => {
    serveUsers([operator]);
    server.use(
      http.post(`${API}/users/:id/password`, () =>
        HttpResponse.json(
          { detail: { code: "conflict", message: "Disabled users can't get a temporary password" } },
          { status: 409 },
        ),
      ),
    );
    const userAction = userEvent.setup();
    renderApp("/users");
    await userAction.click(await screen.findByRole("button", { name: "Reset password" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(/^Disabled users can't get a temporary password\.?$/);
  });
});

describe("the audit log", () => {
  it("pages the audit log 25 rows at a time, with Newer and Older", async () => {
    // 30 sign-ins, ids 1..30; the api answers newest first, `limit` of them below `before_id`.
    const events = Array.from(
      { length: 30 },
      (_, index) =>
        ({
          id: index + 1,
          at: "2026-11-29T15:28:37Z",
          user_id: operator.id,
          auth_method: "session",
          subject: null,
          action: `login_${index + 1}`,
          target_kind: null,
          target_id: null,
          outcome: "success",
          detail: {},
        }) as AuditEvent,
    ).reverse();
    const asked: string[] = [];
    serveUsers([operator]);
    server.use(
      http.get(`${API}/audit`, ({ request }) => {
        const url = new URL(request.url);
        asked.push(url.search);
        const before = Number(url.searchParams.get("before_id") ?? Infinity);
        const limit = Number(url.searchParams.get("limit") ?? 100);
        return HttpResponse.json<AuditEvent[]>(events.filter((event) => event.id < before).slice(0, limit));
      }),
    );
    const userAction = userEvent.setup();
    renderApp("/users");
    expect(await screen.findByText("login 30")).toBeInTheDocument();
    expect(screen.getByText("login 6")).toBeInTheDocument();
    expect(screen.queryByText("login 5")).toBeNull();
    expect(screen.getByText("Page 1")).toBeInTheDocument();
    const newer = screen.getByRole("button", { name: "Newer" });
    expect(newer).toBeDisabled();
    expect(newer).toHaveAttribute("title", "These are the newest events");

    await userAction.click(screen.getByRole("button", { name: "Older" }));
    expect(await screen.findByText("login 5")).toBeInTheDocument();
    expect(screen.getByText("login 1")).toBeInTheDocument();
    expect(screen.queryByText("login 6")).toBeNull();
    expect(screen.getByText("Page 2")).toBeInTheDocument();
    const older = screen.getByRole("button", { name: "Older" });
    expect(older).toBeDisabled();
    expect(older).toHaveAttribute("title", "No older events");

    await userAction.click(screen.getByRole("button", { name: "Newer" }));
    expect(await screen.findByText("login 30")).toBeInTheDocument();
    // One row more than a page, so the page knows whether an older one exists.
    expect(asked.slice(0, 2)).toEqual(["?limit=26", "?before_id=6&limit=26"]);
  });

  it("keeps Newer when an older page fails to load, so the log can be read again", async () => {
    const events = Array.from(
      { length: 30 },
      (_, index) =>
        ({
          id: 30 - index,
          at: "2026-11-29T15:28:37Z",
          user_id: operator.id,
          auth_method: "session",
          subject: null,
          action: `login_${30 - index}`,
          target_kind: null,
          target_id: null,
          outcome: "success",
          detail: {},
        }) as AuditEvent,
    );
    serveUsers([operator]);
    server.use(
      http.get(`${API}/audit`, ({ request }) =>
        new URL(request.url).searchParams.has("before_id")
          ? HttpResponse.json({ detail: "the database is restarting" }, { status: 503 })
          : HttpResponse.json<AuditEvent[]>(events.slice(0, 26)),
      ),
    );
    const userAction = userEvent.setup();
    renderApp("/users");
    await userAction.click(await screen.findByRole("button", { name: "Older" }));
    expect(await screen.findByText("The audit log could not be loaded")).toBeInTheDocument();
    const older = screen.getByRole("button", { name: "Older" });
    expect(older).toBeDisabled();
    expect(older).toHaveAttribute("title", "This page could not be loaded");
    await userAction.click(screen.getByRole("button", { name: "Newer" }));
    expect(await screen.findByText("login 30")).toBeInTheDocument();
  });

  it("keeps the rows it has when a refresh fails, with the error above them", async () => {
    let calls = 0;
    serveUsers([operator]);
    server.use(
      http.get(`${API}/audit`, () =>
        calls++ === 0
          ? HttpResponse.json<AuditEvent[]>([
              {
                id: 1,
                at: "2026-11-29T15:28:37Z",
                user_id: operator.id,
                auth_method: "session",
                subject: null,
                action: "login",
                target_kind: null,
                target_id: null,
                outcome: "success",
                detail: {},
              } as AuditEvent,
            ])
          : HttpResponse.json({ detail: "the database is restarting" }, { status: 503 }),
      ),
      http.post(`${API}/users/:id/password`, () =>
        HttpResponse.json<TemporaryPassword>({ password: "temporary-secret-123" }),
      ),
    );
    const userAction = userEvent.setup();
    renderApp("/users");
    expect(await screen.findByText("login")).toBeInTheDocument();
    // A user action refreshes the log; this refresh fails.
    await userAction.click(screen.getByRole("button", { name: "Reset password" }));
    expect(await screen.findByText("The audit log could not be loaded")).toBeInTheDocument();
    expect(screen.getByText("login")).toBeInTheDocument();
  });

  it("says who did what to whom, with the details", async () => {
    serveUsers(
      [operator],
      [
        {
          id: 1,
          at: "2026-11-29T15:28:37Z",
          user_id: operator.id,
          auth_method: "session",
          subject: null,
          action: "user_create",
          target_kind: "user",
          target_id: operator.id,
          outcome: "success",
          detail: { role: "viewer" },
        } as AuditEvent,
        {
          id: 2,
          at: "2026-11-29T15:28:42Z",
          user_id: null,
          auth_method: "forward_header",
          subject: "CN=Someone,O=Example",
          action: "login",
          target_kind: null,
          target_id: null,
          outcome: "failure",
          detail: { fields: ["a", "b"], limits: { tries: 5 } },
        } as AuditEvent,
      ],
    );
    renderApp("/users");
    const created = (await screen.findByText(/user create/)).closest("tr") as HTMLElement;
    expect(within(created).getAllByText("ops").length).toBeGreaterThan(0);
    expect(within(created).getByText("(ops)")).toBeInTheDocument();
    expect(within(created).getByText("role: viewer")).toBeInTheDocument();
    const login = screen.getByText("login").closest("tr") as HTMLElement;
    expect(within(login).getByText("CN=Someone,O=Example")).toBeInTheDocument();
    expect(within(login).getByText('changed a, b; limits: {"tries":5}')).toBeInTheDocument();
  });
});
