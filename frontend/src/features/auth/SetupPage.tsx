import { Alert, Button, Code, PasswordInput, Stack, Text, TextInput } from "@mantine/core";
import { type FormEvent, useState } from "react";
import { InsecurePageAlert } from "./InsecurePage";
import { INSECURE_PAGE_REASON, isInsecurePage, useSetup } from "../../api/auth";
import type { AuthStatus } from "../../api/types";
import { AuthScreen } from "./AuthScreen";

const MIN_PASSWORD_LENGTH = 12; // the api's (auth/passwords.py): said before the token is checked

/** The first admin: with local accounts a username and password; with only
 * the proxy, whoever the proxy names on this request. */
export function SetupPage({ status }: { status: AuthStatus }) {
  const setup = useSetup();
  const isLocal = status.methods.includes("local");
  // Only a password setup signs in with the cookie; a proxy's setup needs none.
  const isInsecure = isLocal && isInsecurePage();
  const [setupToken, setSetupToken] = useState("");
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [repeated, setRepeated] = useState("");
  const isMismatch = isLocal && repeated !== "" && repeated !== password;
  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (isMismatch) return;
    setup.mutate({ body: isLocal ? { username, password } : {}, setupToken });
  };
  return (
    <AuthScreen
      title="Create the first admin"
      intro={
        <Text size="sm">
          servtuner has no admin yet. Paste the setup token: the chart's install notes show the <Code>kubectl</Code>{" "}
          command that reads it.
        </Text>
      }
    >
      {!isLocal && (
        <Alert color={status.refused_subject ? "blue" : "red"}>
          {status.refused_subject
            ? `You will become the first admin as ${status.refused_subject}.`
            : "This request did not come through the proxy, so there is nobody to make admin."}
        </Alert>
      )}
      {isInsecure && <InsecurePageAlert />}
      <form onSubmit={submit}>
        <Stack gap="sm">
          <PasswordInput
            label="Setup token"
            required
            value={setupToken}
            onChange={(event) => setSetupToken(event.currentTarget.value)}
          />
          {isLocal && (
            <>
              <TextInput
                label="Admin username"
                autoComplete="username"
                required
                value={username}
                onChange={(event) => setUsername(event.currentTarget.value)}
              />
              <PasswordInput
                label="Password"
                minLength={MIN_PASSWORD_LENGTH}
                description={`At least ${MIN_PASSWORD_LENGTH} characters`}
                autoComplete="new-password"
                required
                value={password}
                onChange={(event) => setPassword(event.currentTarget.value)}
              />
              <PasswordInput
                label="Repeat the password"
                autoComplete="new-password"
                required
                value={repeated}
                error={isMismatch ? "The passwords differ" : undefined}
                onChange={(event) => setRepeated(event.currentTarget.value)}
              />
            </>
          )}
          {setup.error && (
            <Alert color="red" role="alert">
              {setup.error.message}
            </Alert>
          )}
          <Button
            type="submit"
            loading={setup.isPending}
            disabled={isInsecure || (!isLocal && !status.refused_subject)}
            title={isInsecure ? INSECURE_PAGE_REASON : undefined}
          >
            Create admin
          </Button>
        </Stack>
      </form>
    </AuthScreen>
  );
}
