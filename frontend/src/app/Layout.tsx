import {
  ActionIcon,
  AppShell,
  Burger,
  Drawer,
  Group,
  Menu,
  NavLink,
  Stack,
  Text,
  UnstyledButton,
  useComputedColorScheme,
  useMantineColorScheme,
} from "@mantine/core";
import { useDisclosure } from "@mantine/hooks";
import { Link, Outlet } from "react-router";
import { AuthGate } from "../features/auth/AuthGate";
import { UserMenu } from "../features/auth/UserMenu";
import { VersionBadge } from "./VersionBadge";

function ColorSchemeToggle() {
  const { setColorScheme } = useMantineColorScheme();
  // Read on the first render, so the toggle never shows the wrong icon first.
  const computedColorScheme = useComputedColorScheme("light", { getInitialValueInEffect: false });
  const nextColorScheme = computedColorScheme === "light" ? "dark" : "light";
  return (
    <ActionIcon
      variant="default"
      aria-label={`Switch to ${nextColorScheme} theme`}
      onClick={() => setColorScheme(nextColorScheme)}
    >
      {computedColorScheme === "light" ? "☾" : "☀"}
    </ActionIcon>
  );
}

type NavItem = [to: string, label: string];

// The two ways in up top: benchmark a target you run (Runs, Targets), or let servtuner deploy and
// tune a server (Managed Servers, Tuning); then compare. The rest is one menu away.
const NAV: NavItem[] = [
  ["/runs", "Runs"],
  ["/targets", "Targets"],
  ["/managed-targets", "Managed Servers"],
  ["/tuning", "Tuning"],
  ["/experiments", "Experiments"],
];
const MORE: NavItem[] = [
  ["/planner", "Planner"],
  ["/schedules", "Schedules"],
];

/** Below the sm breakpoint the header has no room for links: every page is in a drawer instead. */
function PhoneNav() {
  const [opened, { toggle, close }] = useDisclosure(false);
  return (
    <>
      <Burger opened={opened} onClick={toggle} hiddenFrom="sm" size="sm" aria-label="Open the menu" />
      <Drawer opened={opened} onClose={close} title="servtuner" size="xs" hiddenFrom="sm">
        <Stack gap={0}>
          {[...NAV, ...MORE].map(([to, label]) => (
            <NavLink key={to} component={Link} to={to} label={label} onClick={close} />
          ))}
        </Stack>
      </Drawer>
    </>
  );
}

export function Layout() {
  return (
    <AuthGate>
      <AppShell header={{ height: 56 }} padding="md">
        <AppShell.Header>
          <Group h="100%" px="md" justify="space-between" wrap="nowrap">
            <Group gap="lg" wrap="nowrap" style={{ minWidth: 0 }}>
              <PhoneNav />
              <Text component={Link} to="/" fw={700} size="lg" td="none" c="inherit" style={{ flexShrink: 0 }}>
                servtuner
              </Text>
              {NAV.map(([to, label]) => (
                <Text key={to} component={Link} to={to} size="sm" c="dimmed" td="none" visibleFrom="sm">
                  {label}
                </Text>
              ))}
              <Menu position="bottom-start" withinPortal>
                <Menu.Target>
                  <UnstyledButton aria-label="More pages" visibleFrom="sm">
                    <Text size="sm" c="dimmed">
                      More ▾
                    </Text>
                  </UnstyledButton>
                </Menu.Target>
                <Menu.Dropdown>
                  {MORE.map(([to, label]) => (
                    <Menu.Item key={to} component={Link} to={to}>
                      {label}
                    </Menu.Item>
                  ))}
                </Menu.Dropdown>
              </Menu>
            </Group>
            <Group gap="md" wrap="nowrap" style={{ flexShrink: 0 }}>
              <Group visibleFrom="sm">
                <VersionBadge />
              </Group>
              <UserMenu />
              <ColorSchemeToggle />
            </Group>
          </Group>
        </AppShell.Header>
        <AppShell.Main>
          <Outlet />
        </AppShell.Main>
      </AppShell>
    </AuthGate>
  );
}
