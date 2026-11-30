import { Alert, Anchor } from "@mantine/core";
import { HTTPS_DOCS, INSECURE_PAGE_REASON } from "../../api/auth";

export function InsecurePageAlert() {
  return (
    <Alert color="red" role="alert" title={INSECURE_PAGE_REASON}>
      This page was opened over plain HTTP, where your browser won't keep servtuner's session cookie. Open servtuner
      over HTTPS, or at localhost.{" "}
      <Anchor href={HTTPS_DOCS} target="_blank" rel="noreferrer">
        Learn more
      </Anchor>
    </Alert>
  );
}
