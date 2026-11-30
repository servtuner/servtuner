import { Button, type ButtonProps } from "@mantine/core";
import { Link } from "react-router";
import { useGate } from "../api/auth";
import type { Action } from "../api/types";

/**
 * A button that opens a page where the user starts a write. It is disabled, and says why on hover, when the install
 * can't do it (`blocked`, said first) or the user's role may not (`action`), as on a managed server's page.
 */
export function GatedLink({
  to,
  blocked = null,
  action,
  children,
  ...button
}: {
  to: string;
  blocked?: string | null;
  action: Action;
  children: React.ReactNode;
} & Pick<ButtonProps, "size" | "variant">) {
  const gate = useGate(action);
  if (blocked || gate.disabled)
    return (
      <Button {...button} disabled title={blocked ?? gate.title}>
        {children}
      </Button>
    );
  return (
    <Button {...button} component={Link} to={to}>
      {children}
    </Button>
  );
}
