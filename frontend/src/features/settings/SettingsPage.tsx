import { Stack, Title } from "@mantine/core";
import { HostsSection } from "../hosts/HostsSection";
import { PriceBookSection } from "../hosts/PriceBookSection";
import { PageIntro } from "../../components/PageIntro";

/** The install's settings: what runs cost, and the machines host servers run on. */
export function SettingsPage() {
  return (
    <Stack>
      <Title order={2}>Settings</Title>
      <PageIntro docs="app/settings">
        What runs cost and the machines host servers run on: admins change them, everyone can read them.
      </PageIntro>
      <PriceBookSection />
      <HostsSection />
    </Stack>
  );
}
