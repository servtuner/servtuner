import { Stack, Text, Title } from "@mantine/core";
import { HostsSection } from "../hosts/HostsSection";
import { PriceBookSection } from "../hosts/PriceBookSection";

/** The install's settings: what runs cost, and the machines host servers run on. */
export function SettingsPage() {
  return (
    <Stack>
      <Title order={2}>Settings</Title>
      <Text c="dimmed" size="sm" maw={680}>
        What runs cost, and the machines host servers run on. Admins change them; everyone can read them.
      </Text>
      <PriceBookSection />
      <HostsSection />
    </Stack>
  );
}
