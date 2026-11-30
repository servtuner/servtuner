import { keepPreviousData, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useApiClient } from "./hooks";
import type {
  Action,
  AuditEvent,
  AuthStatus,
  LoginRequest,
  PasswordChange,
  SetupRequest,
  UserCreate,
  UserUpdate,
} from "./types";

// User auth. The server is the only authority: these hooks only decide what
// the UI shows.

export const AUTH_STATUS_KEY = ["auth-status"] as const;

export function useAuthStatus() {
  const client = useApiClient();
  return useQuery({ queryKey: AUTH_STATUS_KEY, queryFn: () => client.getAuthStatus(), staleTime: 60_000 });
}

/** Whether the signed-in user may do `action`; auth.mode none allows everything. While the
 * status loads nothing is hidden, since a wrong guess only costs a 403 the page shows. */
export function useCan(action: Action): boolean {
  const { data: status } = useAuthStatus();
  if (status === undefined || status.mode === "none") return true;
  return status.user?.actions?.includes(action) ?? false;
}

/** After signing in or out every cached answer may be someone else's, so all of it goes. */
function useResetAfterAuthChange() {
  const queryClient = useQueryClient();
  return () => queryClient.resetQueries();
}

// Where the docs say how to open servtuner over HTTPS (the Gateway's listener, the private CA).
export const HTTPS_DOCS = "https://docs.servtuner.dev/deployment/helm/#5-sign-in";
const COOKIE_NEEDS = `servtuner's cookie needs HTTPS, or localhost: open servtuner over HTTPS (${HTTPS_DOCS})`;

/** Sign-in is HTTPS only: over plain HTTP (anywhere but localhost) the browser drops servtuner's Secure
 * session cookie, so a password sent from that page would sign no one in. Said before anyone types one. */
export function isInsecurePage(): boolean {
  return window.isSecureContext === false;
}

export const INSECURE_PAGE_REASON = "Sign-in needs HTTPS";

/** The browser drops servtuner's Secure session cookie over plain HTTP on any host but localhost: the
 * api says yes, but the next request has no session. Said plainly, instead of a silent return to the form. */
export const COOKIE_REFUSED_MESSAGE = `Signed in, but your browser didn't keep the session cookie: ${COOKIE_NEEDS}, or at localhost.`;
export const SETUP_COOKIE_REFUSED_MESSAGE = `The admin was created, but your browser didn't keep the session cookie: ${COOKIE_NEEDS}, then sign in.`;

class CookieRefusedError extends Error {}

/** After a sign-in the api accepted, check the browser kept the session. */
async function expectSession(client: ReturnType<typeof useApiClient>, message: string): Promise<void> {
  const status = await client.getAuthStatus();
  if (status.user === null) throw new CookieRefusedError(message);
}

export function useLogin() {
  const client = useApiClient();
  const reset = useResetAfterAuthChange();
  return useMutation({
    mutationFn: async (body: LoginRequest) => {
      await client.login(body);
      await expectSession(client, COOKIE_REFUSED_MESSAGE);
    },
    onSuccess: reset,
  });
}

export function useLogout() {
  const client = useApiClient();
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: () => client.logout(),
    onSuccess: () => {
      // Signed out first, so the sign-in form replaces the open page before its queries could refetch
      // without a session (401s); then nothing of the old session stays cached.
      queryClient.setQueryData<AuthStatus>(AUTH_STATUS_KEY, (status) => status && { ...status, user: null });
      queryClient.removeQueries({ predicate: (query) => query.queryKey[0] !== AUTH_STATUS_KEY[0] });
      return queryClient.invalidateQueries({ queryKey: AUTH_STATUS_KEY });
    },
  });
}

export function useSetup() {
  const client = useApiClient();
  const queryClient = useQueryClient();
  const reset = useResetAfterAuthChange();
  return useMutation({
    mutationFn: async ({ body, setupToken }: { body: SetupRequest; setupToken: string }) => {
      const created = await client.setup(body, setupToken);
      // A forwarded-subject admin has no cookie to keep; a local admin does.
      if (body.password) await expectSession(client, SETUP_COOKIE_REFUSED_MESSAGE);
      return created;
    },
    onSuccess: reset,
    // The admin exists although the cookie was refused: the status is refreshed, so the page no
    // longer offers setup (a second try would get the api's 409).
    onError: (error) =>
      error instanceof CookieRefusedError ? queryClient.invalidateQueries({ queryKey: AUTH_STATUS_KEY }) : undefined,
  });
}

export function useChangePassword() {
  const client = useApiClient();
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (body: PasswordChange) => client.changePassword(body),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: AUTH_STATUS_KEY }),
  });
}

export function useMySessions() {
  const client = useApiClient();
  const queryClient = useQueryClient();
  const refresh = () => queryClient.invalidateQueries({ queryKey: ["my-sessions"] });
  return {
    sessions: useQuery({ queryKey: ["my-sessions"], queryFn: () => client.listMySessions() }),
    revoke: useMutation({ mutationFn: (id: string) => client.revokeMySession(id), onSuccess: refresh }),
    revokeOthers: useMutation({ mutationFn: () => client.revokeMyOtherSessions(), onSuccess: refresh }),
  };
}

export function useUsers() {
  const client = useApiClient();
  const queryClient = useQueryClient();
  const refresh = () =>
    Promise.all([
      queryClient.invalidateQueries({ queryKey: ["users"] }),
      queryClient.invalidateQueries({ queryKey: ["audit"] }),
    ]);
  return {
    users: useQuery({ queryKey: ["users"], queryFn: () => client.listUsers() }),
    create: useMutation({ mutationFn: (body: UserCreate) => client.createUser(body), onSuccess: refresh }),
    update: useMutation({
      mutationFn: ({ id, body }: { id: string; body: UserUpdate }) => client.updateUser(id, body),
      onSuccess: refresh,
    }),
    resetPassword: useMutation({ mutationFn: (id: string) => client.resetUserPassword(id), onSuccess: refresh }),
    link: useMutation({
      mutationFn: ({ id, subject }: { id: string; subject: string }) => client.linkUserIdentity(id, { subject }),
      onSuccess: refresh,
    }),
    unlink: useMutation({
      mutationFn: ({ id, subject }: { id: string; subject: string }) => client.unlinkUserIdentity(id, subject),
      onSuccess: refresh,
    }),
    revokeSessions: useMutation({ mutationFn: (id: string) => client.revokeUserSessions(id), onSuccess: refresh }),
  };
}

// Rows on one page of the audit log: a screen's worth, not the api's default of 100.
export const AUDIT_PAGE_SIZE = 25;

/** One page of the audit log, newest first, starting below `beforeId` (none: the newest page). One row
 * more than a page is asked for, so the page knows whether an older one exists. */
export function useAudit(beforeId?: number) {
  const client = useApiClient();
  return useQuery({
    queryKey: ["audit", beforeId ?? null],
    queryFn: () => client.listAudit({ beforeId, limit: AUDIT_PAGE_SIZE + 1 }),
    select: (events): { events: AuditEvent[]; hasOlder: boolean } => ({
      events: events.slice(0, AUDIT_PAGE_SIZE),
      hasOlder: events.length > AUDIT_PAGE_SIZE,
    }),
    // Keep the page on screen while the next one loads, so the table doesn't jump.
    placeholderData: keepPreviousData,
  });
}

/** A control's props for a user who may not do `action`: disabled, with a title that says why
 * (frontend/CLAUDE.md: a disabled control says why). Spread it onto the control; combine
 * `disabled` with the control's own reasons. Protects nothing: the api checks every request. */
export function useGate(action: Action): { disabled: boolean; title?: string } {
  const can = useCan(action);
  const role = useAuthStatus().data?.user?.role;
  if (can) return { disabled: false };
  return { disabled: true, title: role ? `Not available to you as ${article(role)} ${role}` : "Not available to you" };
}

function article(word: string): string {
  return /^[aeiou]/.test(word) ? "an" : "a";
}
