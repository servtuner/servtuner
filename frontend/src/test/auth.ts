import { http, HttpResponse } from "msw";
import type { Action, AuthStatus } from "../api/types";
import { server, TEST_API_BASE_URL as API } from "./server";

/** Each role's actions, as the api's principal.py gives them. */
const ROLE_ACTIONS: Record<"viewer" | "operator" | "admin", Action[]> = {
  viewer: ["read"],
  operator: ["read", "runs.write", "tuning.write", "targets.check", "logs.read"],
  admin: [
    "read",
    "runs.write",
    "tuning.write",
    "targets.check",
    "logs.read",
    "targets.write",
    "secrets.write",
    "runs.delete",
    "users.admin",
  ],
};

/** Serve /auth/status as a local account of this role, so the UI gates its controls as for that user. */
export function signedInAs(role: keyof typeof ROLE_ACTIONS) {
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
          actions: ROLE_ACTIONS[role],
        },
      }),
    ),
  );
}
