import { CredentialsNotSavedError } from "../../api/hooks";
import { QueryError } from "../../components/QueryError";

/** Why a managed server was not saved (title), or that only its credentials were not. */
export function SaveError({ title, error }: { title: string; error: Error }) {
  if (error instanceof CredentialsNotSavedError)
    return <QueryError title="The server was saved, but not its credentials" error={error.cause} />;
  return <QueryError title={title} error={error} />;
}
