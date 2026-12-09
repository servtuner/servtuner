import {
  Alert,
  Badge,
  Button,
  Code,
  Group,
  Modal,
  PasswordInput,
  Select,
  Stack,
  Table,
  Text,
  Textarea,
  TextInput,
  Title,
} from "@mantine/core";
import { type FormEvent, type ReactNode, useState } from "react";
import { useAudit, useAuthStatus, useCan, useUsers } from "../../api/auth";
import type { AuditEvent, Role, UserAdmin } from "../../api/types";
import { QueryError } from "../../components/QueryError";
import { PageIntro } from "../../components/PageIntro";
import { TimeValue } from "../../components/TimeValue";
import { isPermanentError } from "../../api/queryClient";

const ROLES: { value: Role; label: string }[] = [
  { value: "viewer", label: "Viewer: reads everything" },
  { value: "operator", label: "Operator: runs, schedules, tuning" },
  { value: "admin", label: "Admin: targets, secrets, deletes, users" },
];

/** One subject per line: DNs hold commas, so commas do not separate. */
function subjectsOf(text: string): string[] {
  return text
    .split("\n")
    .map((line) => line.trim())
    .filter(Boolean);
}

function NewUserForm() {
  const { create } = useUsers();
  const [username, setUsername] = useState("");
  const [role, setRole] = useState<Role>("viewer");
  const [password, setPassword] = useState("");
  const [subjects, setSubjects] = useState("");
  const submit = (event: FormEvent) => {
    event.preventDefault();
    create.mutate(
      { username, role, password: password || null, subjects: subjectsOf(subjects) },
      {
        onSuccess: () => {
          setUsername("");
          setPassword("");
          setSubjects("");
        },
      },
    );
  };
  return (
    <form onSubmit={submit}>
      <Stack gap="sm" maw={520}>
        <Title order={3}>Add a user</Title>
        <Group grow align="flex-start">
          <TextInput
            label="Username"
            required
            value={username}
            onChange={(event) => setUsername(event.currentTarget.value)}
          />
          <Select
            label="Role"
            data={ROLES}
            value={role}
            allowDeselect={false}
            onChange={(value) => value && setRole(value as Role)}
          />
        </Group>
        <PasswordInput
          label="Temporary password"
          description="They choose their own at first sign-in. Leave empty for a proxy-only user."
          autoComplete="new-password"
          value={password}
          onChange={(event) => setPassword(event.currentTarget.value)}
        />
        <Textarea
          label="Proxy identities"
          description="What the proxy sends as the user (username, email or DN), one per line."
          autosize
          minRows={2}
          spellCheck={false}
          value={subjects}
          onChange={(event) => setSubjects(event.currentTarget.value)}
        />
        {create.error && (
          <Alert color="red" role="alert">
            {create.error.message}
          </Alert>
        )}
        <Group>
          <Button type="submit" loading={create.isPending}>
            Add user
          </Button>
        </Group>
      </Stack>
    </form>
  );
}

function IdentityCell({ user }: { user: UserAdmin }) {
  const { link, unlink } = useUsers();
  const [subject, setSubject] = useState("");
  return (
    <Stack gap={4}>
      {user.identities.map((identity) => (
        <Group key={identity.subject} gap={4} wrap="nowrap">
          <Code>{identity.subject}</Code>
          <Button
            size="compact-xs"
            variant="subtle"
            color="red"
            aria-label={`Unlink ${identity.subject}`}
            onClick={() => unlink.mutate({ id: user.id, subject: identity.subject })}
          >
            ✕
          </Button>
        </Group>
      ))}
      <Group gap="xs" wrap="nowrap" align="center">
        {user.has_password && (
          <Badge variant="outline" style={{ flexShrink: 0 }}>
            Password
          </Badge>
        )}
        <TextInput
          size="xs"
          w={220}
          placeholder="Link a proxy identity"
          aria-label={`Proxy identity for ${user.username}`}
          value={subject}
          onChange={(event) => setSubject(event.currentTarget.value)}
        />
        <Button
          size="xs"
          variant="light"
          disabled={!subject.trim()}
          onClick={() => link.mutate({ id: user.id, subject: subject.trim() }, { onSuccess: () => setSubject("") })}
        >
          Link
        </Button>
      </Group>
    </Stack>
  );
}

function UsersTable() {
  const { users, update, resetPassword, revokeSessions } = useUsers();
  const { data: status } = useAuthStatus();
  const [temporary, setTemporary] = useState<{ username: string; password: string } | null>(null);
  const hasPasswords = status?.methods.includes("local") ?? false;
  // Account shows your password and sessions when you signed in with a password; signed in
  // through the proxy, your own row is where you manage them.
  const isOnAccount = (user: UserAdmin) => user.id === status?.user?.id && status.user.auth_method === "session";
  const failure = update.error ?? resetPassword.error ?? revokeSessions.error;
  if (users.isLoadingError || (users.isError && isPermanentError(users.error)))
    return <QueryError title="Users could not be loaded" error={users.error} />;
  return (
    <Stack gap="sm">
      {failure && (
        <Alert color="red" role="alert">
          {failure.message}
        </Alert>
      )}
      <Table.ScrollContainer minWidth={960}>
        <Table striped verticalSpacing="sm" styles={{ td: { verticalAlign: "middle" } }}>
          <Table.Thead>
            <Table.Tr>
              <Table.Th>User</Table.Th>
              <Table.Th>Role</Table.Th>
              <Table.Th>Signs in with</Table.Th>
              <Table.Th>Added</Table.Th>
              <Table.Th />
            </Table.Tr>
          </Table.Thead>
          <Table.Tbody>
            {(users.data ?? []).map((user) => (
              <Table.Tr key={user.id} opacity={user.is_disabled ? 0.6 : 1}>
                <Table.Td>
                  <Text size="sm" fw={500}>
                    {user.username}
                    {user.id === status?.user?.id && " (you)"}
                  </Text>
                  {user.display_name && (
                    <Text size="xs" c="dimmed">
                      {user.display_name}
                    </Text>
                  )}
                  {user.is_disabled && <Badge color="gray">Disabled</Badge>}
                  {user.must_change_password && <Badge variant="light">Must change password</Badge>}
                </Table.Td>
                <Table.Td>
                  <Select
                    size="xs"
                    w={130}
                    aria-label={`Role of ${user.username}`}
                    data={ROLES.map(({ value }) => value)}
                    value={user.role}
                    allowDeselect={false}
                    onChange={(value) => value && update.mutate({ id: user.id, body: { role: value as Role } })}
                  />
                </Table.Td>
                <Table.Td>
                  <IdentityCell user={user} />
                </Table.Td>
                <Table.Td>
                  <TimeValue timestamp={user.created_at} />
                </Table.Td>
                <Table.Td>
                  <Group gap={4} wrap="nowrap">
                    {/* Passwords and sessions exist only with password sign-in; see isOnAccount for your own. */}
                    {hasPasswords && !isOnAccount(user) && (
                      <Button
                        size="xs"
                        variant="subtle"
                        onClick={() =>
                          resetPassword.mutate(user.id, {
                            onSuccess: ({ password }) => setTemporary({ username: user.username, password }),
                          })
                        }
                      >
                        Reset password
                      </Button>
                    )}
                    {hasPasswords && user.has_password && !isOnAccount(user) && (
                      <Button size="xs" variant="subtle" onClick={() => revokeSessions.mutate(user.id)}>
                        Sign out
                      </Button>
                    )}
                    <Button
                      size="xs"
                      variant="subtle"
                      color={user.is_disabled ? "blue" : "red"}
                      onClick={() => update.mutate({ id: user.id, body: { is_disabled: !user.is_disabled } })}
                    >
                      {user.is_disabled ? "Enable" : "Disable"}
                    </Button>
                  </Group>
                </Table.Td>
              </Table.Tr>
            ))}
          </Table.Tbody>
        </Table>
      </Table.ScrollContainer>
      <Modal opened={temporary !== null} onClose={() => setTemporary(null)} title="Temporary password" centered>
        <Stack gap="sm">
          <Text size="sm">
            Give this to {temporary?.username}. It is shown once; they must change it when they sign in.
          </Text>
          <Code block>{temporary?.password}</Code>
        </Stack>
      </Modal>
    </Stack>
  );
}

function AuditLog() {
  // Where each page shown so far starts: undefined is the newest page, then the oldest id of the page
  // before. Newer drops the last; Older adds this page's oldest id.
  const [starts, setStarts] = useState<(number | undefined)[]>([undefined]);
  const audit = useAudit(starts[starts.length - 1]);
  const { users } = useUsers();
  const nameOf = new Map<string, string>((users.data ?? []).map((user) => [user.id, user.username]));
  const events = audit.data?.events ?? [];
  const isNewest = starts.length === 1;
  const oldest = events[events.length - 1];
  // While a page loads (or before the first one) neither button can know where it would go.
  const isLoading = audit.isPending || audit.isPlaceholderData;
  // A page that never loaded has no rows; a refresh that failed keeps the rows it had.
  const isPageMissing = audit.isError && audit.data === undefined;
  const canGoOlder = !isLoading && !isPageMissing && audit.data?.hasOlder === true && oldest !== undefined;
  const olderReason = isLoading ? "Loading…" : isPageMissing ? "This page could not be loaded" : "No older events";
  return (
    <Stack gap="sm">
      <Title order={3}>Audit log</Title>
      {/* The pager stays below either way, so Newer still leads back from a page that failed. */}
      {audit.isError && <QueryError title="The audit log could not be loaded" error={audit.error} />}
      {!isPageMissing && (
        <Table.ScrollContainer minWidth={AUDIT_TABLE_MIN_WIDTH}>
          <Table>
            <Table.Thead>
              <Table.Tr>
                <Table.Th>When</Table.Th>
                <Table.Th>Who</Table.Th>
                <Table.Th>What</Table.Th>
                <Table.Th>Outcome</Table.Th>
                <Table.Th>Details</Table.Th>
              </Table.Tr>
            </Table.Thead>
            <Table.Tbody>
              {events.map((event) => (
                <Table.Tr key={event.id}>
                  <Table.Td>
                    <TimeValue timestamp={event.at} />
                  </Table.Td>
                  <Table.Td>{actorOf(event, nameOf)}</Table.Td>
                  <Table.Td>
                    {event.action.replaceAll("_", " ")}
                    {event.target_id && (
                      <Text span c="dimmed">
                        {" "}
                        (
                        {event.target_kind === "user"
                          ? (nameOf.get(event.target_id) ?? event.target_id)
                          : `${event.target_kind} ${event.target_id}`}
                        )
                      </Text>
                    )}
                  </Table.Td>
                  <Table.Td>
                    <Badge color={event.outcome === "success" ? "green" : "red"} variant="light">
                      {event.outcome}
                    </Badge>
                  </Table.Td>
                  <Table.Td>
                    <Text size="sm">{detailOf(event.detail)}</Text>
                  </Table.Td>
                </Table.Tr>
              ))}
            </Table.Tbody>
          </Table>
        </Table.ScrollContainer>
      )}
      <Group justify="space-between" wrap="nowrap">
        <Button
          variant="default"
          size="xs"
          disabled={isNewest || isLoading}
          title={isLoading ? "Loading…" : isNewest ? "These are the newest events" : undefined}
          onClick={() => setStarts((shown) => shown.slice(0, -1))}
        >
          Newer
        </Button>
        <Text size="sm" c="dimmed">
          Page {starts.length}
        </Text>
        <Button
          variant="default"
          size="xs"
          disabled={!canGoOlder}
          title={canGoOlder ? undefined : olderReason}
          onClick={() => oldest && setStarts((shown) => [...shown, oldest.id])}
        >
          Older
        </Button>
      </Group>
    </Stack>
  );
}

// Wider than a phone: the audit log scrolls sideways inside its box, never the page.
const AUDIT_TABLE_MIN_WIDTH = 760;

/** Who did it: the signed-in user by name, else the subject a proxy named, else no one known. */
function actorOf(event: AuditEvent, nameOf: Map<string, string>): ReactNode {
  if (event.user_id) return nameOf.get(event.user_id) ?? event.user_id;
  if (event.subject) return <Code>{event.subject}</Code>;
  return "-";
}

// A user's fields as the audit log's "changed …" names them: the ones a column name says badly.
const FIELD_PHRASES: Record<string, string> = { disabled_at: "disabled or enabled", password_hash: "password" };

/** An event's details as "key: value" pairs, lists joined ("role: viewer"); changed fields as words
 * ("changed disabled or enabled", never "fields: disabled_at"). */
function detailOf(detail: AuditEvent["detail"]): string {
  return Object.entries(detail ?? {})
    .map(([key, value]) =>
      key === "fields" && Array.isArray(value)
        ? `changed ${value.map((field: unknown) => FIELD_PHRASES[String(field)] ?? String(field).replaceAll("_", " ")).join(", ")}`
        : `${key.replaceAll("_", " ")}: ${detailValue(value)}`,
    )
    .join("; ");
}

/** A detail's value as text: lists joined, anything nested as JSON (never "[object Object]"). */
function detailValue(value: unknown): string {
  if (Array.isArray(value)) return value.map(detailValue).join(", ");
  if (value !== null && typeof value === "object") return JSON.stringify(value);
  return String(value);
}

/** Users, roles, proxy identities, resets and the audit log (admins only). */
export function UsersPage() {
  // Only admins may list users or read the audit log: other roles get one line, not two refusals.
  const isAdmin = useCan("users.admin");
  return (
    <Stack gap="xl">
      <Title order={2}>Users</Title>
      <PageIntro docs="app/users">
        Who can sign in and with which role, and the audit log of sign-ins and changes.
      </PageIntro>
      {isAdmin ? (
        <>
          <UsersTable />
          <NewUserForm />
          <AuditLog />
        </>
      ) : (
        <Text size="sm" c="dimmed">
          Managing users and reading the audit log need an admin.
        </Text>
      )}
    </Stack>
  );
}
