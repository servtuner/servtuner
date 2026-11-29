import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http, HttpResponse } from "msw";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import type { ManagedTarget } from "../../api/types";
import { managedTarget } from "../../test/fixtures";
import { signedInAs } from "../../test/auth";
import { renderApp } from "../../test/render";
import { server, TEST_API_BASE_URL } from "../../test/server";

// Every request the page sends, so a test can say a refused one was never made.
let requested: string[] = [];
const record = ({ request }: { request: Request }) => {
  requested.push(`${request.method} ${new URL(request.url).pathname}`);
};
beforeEach(() => {
  requested = [];
  server.events.on("request:start", record);
});
afterEach(() => {
  server.events.removeListener("request:start", record);
});

describe("pages ask only for what the role may read", () => {
  it("a viewer's managed server page says the log needs an operator, and doesn't ask for it", async () => {
    signedInAs("viewer");
    const deployed: ManagedTarget = {
      ...managedTarget,
      deployment: { knobs: {}, args: ["--model=Qwen/Qwen3-32B"], deployed_at: "2026-11-24T09:00:00Z" },
    };
    server.use(http.get(`${TEST_API_BASE_URL}/managed-targets/:id`, () => HttpResponse.json(deployed)));
    renderApp(`/managed-targets/${managedTarget.id}`);
    expect(await screen.findByText(/log needs an operator or an admin/)).toBeInTheDocument();
    expect(requested.filter((r) => r.endsWith("/logs"))).toEqual([]);
  });

  it("an operator's Users page says it is for admins, and asks for no users or audit log", async () => {
    signedInAs("operator");
    renderApp("/users");
    expect(await screen.findByText("Managing users and reading the audit log need an admin.")).toBeInTheDocument();
    expect(requested.filter((r) => /\/(users|audit)$/.test(r))).toEqual([]);
  });

  it("a viewer's Users page says it is for admins too, and asks for no users or audit log", async () => {
    signedInAs("viewer");
    renderApp("/users");
    expect(await screen.findByText("Managing users and reading the audit log need an admin.")).toBeInTheDocument();
    expect(requested.filter((r) => /\/(users|audit)$/.test(r))).toEqual([]);
  });

  it("an operator's Tune a model asks for no fit estimate", async () => {
    signedInAs("operator");
    renderApp("/tune");
    await userEvent.type(await screen.findByRole("textbox", { name: /^Model/ }), "Qwen/Qwen2.5-0.5B-Instruct");
    await new Promise((resolve) => setTimeout(resolve, 900)); // past the estimate's debounce
    await waitFor(() => expect(requested.filter((r) => r.endsWith("/managed-targets/estimate"))).toEqual([]));
  });
});
