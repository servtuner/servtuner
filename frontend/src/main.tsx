import "@mantine/core/styles.css";
import "./app/responsive.css";
import { Alert, MantineProvider } from "@mantine/core";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { App } from "./app/App";
import { loadRuntimeConfig } from "./app/config";
import { reloadForNewBuild } from "./app/staleBuild";
import { theme } from "./app/theme";

// A lazily loaded file of the build this tab opened with is gone after an upgrade: reload once
// for the new build (Vite fires this event; the route's error element covers what it misses).
window.addEventListener("vite:preloadError", (event) => {
  if (reloadForNewBuild()) event.preventDefault();
});

const rootElement = document.getElementById("root");
if (rootElement === null) throw new Error("index.html has no #root element");
const root = createRoot(rootElement);

loadRuntimeConfig().then(
  (config) =>
    root.render(
      <StrictMode>
        <App config={config} />
      </StrictMode>,
    ),
  (error: unknown) =>
    root.render(
      <MantineProvider theme={theme}>
        <Alert color="red" title="servtuner could not start" m="md">
          {error instanceof Error ? error.message : String(error)}
        </Alert>
      </MantineProvider>,
    ),
);
