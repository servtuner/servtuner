import { expect, test } from "@playwright/test";
import { setKnobs } from "./knobs";
import { signIn } from "./signIn";

test.beforeEach(async ({ page }) => signIn(page));

// One pass through the views a user needs, against the real api and bench:
// New run (validated by bench) → the run succeeds → its detail tabs → the
// runs list → the planner → deleting the run. bench's null engine offers no load, so the run's
// analysis is degraded; the point is the wiring, not the numbers.
test("create a run, watch it finish, and read it", async ({ page }) => {
  // A fresh New run has no example values; the bundled mock is one link away.
  await page.goto("runs/new");
  await expect(page.getByRole("textbox", { name: "Endpoint" })).toHaveValue("");
  await page.getByRole("link", { name: "Try it against the bundled mock" }).click();
  await expect(page.getByRole("textbox", { name: "Endpoint" })).toHaveValue(/openai-mock/);
  const name = page.getByRole("textbox", { name: "Name" });
  await name.fill("smoke-run");
  // Create runs servtuner validate first, and creates only a spec it accepts.
  await page.getByRole("button", { name: "Create run" }).click();
  await expect(page.getByRole("heading", { name: "smoke-run" })).toBeVisible();
  // The header badge; the status timeline repeats it.
  // bench's null engine offers no load, so the run finishes with no usable result, and says so.
  await expect(page.getByText(/^(Succeeded|No usable result)$/).first()).toBeVisible({ timeout: 90_000 });
  await expect(page.getByText(/^No usable result: /)).toBeVisible({ timeout: 30_000 });

  for (const tab of ["Latency", "Config", "Files"]) {
    await page.getByRole("tab", { name: tab }).click();
    await expect(page.getByRole("tabpanel")).toBeVisible();
  }
  await expect(page.getByRole("link", { name: "manifest.json" })).toBeVisible();
  // The run page on a phone: the spec hash and the stage table stay inside the screen.
  await page.setViewportSize({ width: 390, height: 844 });
  await page.getByRole("tab", { name: "Overview" }).click();
  const overflow = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
  expect(overflow, `the run page scrolls sideways by ${overflow}px`).toBeLessThanOrEqual(0);
  // On a phone the pages are in a menu; the header's links are not shown.
  await expect(page.getByRole("banner").getByRole("link", { name: "Targets" })).toBeHidden();
  await page.getByRole("button", { name: "Open the menu" }).click();
  await expect(page.getByRole("dialog").getByRole("link", { name: "Targets" })).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("dialog")).toBeHidden();
  await page.setViewportSize({ width: 1280, height: 720 });
  // On a wide screen the header has the links, and there is no menu button.
  await expect(page.getByRole("banner").getByRole("link", { name: "Targets" })).toBeVisible();
  await expect(page.getByRole("button", { name: "Open the menu" })).toBeHidden();

  await page.getByRole("link", { name: "All runs" }).click();
  await expect(page.getByRole("link", { name: "smoke-run" })).toBeVisible();

  await page.getByRole("button", { name: "More pages" }).click();
  await page.getByRole("menuitem", { name: "Planner" }).click();
  await expect(page.getByRole("heading", { name: "Capacity planner" })).toBeVisible();
  // A user's delete, from the run's own page: the impact, then the run and its bundle are gone.
  await page.goto("runs");
  await page.getByRole("link", { name: "smoke-run" }).click();
  await page.getByRole("button", { name: "Delete run" }).click();
  const dialog = page.getByRole("dialog");
  await expect(dialog.getByText(/the run and its \d+ bundle files/)).toBeVisible();
  await dialog.getByRole("button", { name: "Delete" }).click();
  await expect(page.getByRole("heading", { name: "Runs" })).toBeVisible();
  await expect(page.getByRole("link", { name: "smoke-run" })).toHaveCount(0);
});

// A managed server from the nav's list to its own page. The smoke api has no
// Kubernetes runner, so Deploy must come back with the api's reason, shown.
test("save a managed server and open its page", async ({ page }) => {
  await page.goto("runs");
  await page.getByRole("link", { name: "Managed Servers" }).click();
  await page.getByRole("link", { name: "Add a managed server" }).click();
  await page.getByRole("textbox", { name: /^Name(?!space)/ }).fill("smoke-vllm");
  // No namespace to type: the api puts it in the managed namespace (SERVTUNER_MANAGED_NAMESPACE).
  await page.getByRole("textbox", { name: /^Image/ }).fill("vllm/vllm-openai:v0.34.0");
  await page.getByRole("textbox", { name: /^Model$/ }).fill("Qwen/Qwen3-0.6B");
  // KV offload offers LMCache in vLLM's container or a sidecar; with no deployer the api says why
  // there is no sidecar, and the form shows it on the disabled choice. Turned off again before saving.
  const offload = page.getByRole("switch", { name: /KV offload with LMCache/ });
  await offload.click();
  await expect(page.getByRole("radio", { name: "In vLLM's container" })).toBeChecked();
  await expect(page.getByRole("radio", { name: "In a sidecar" })).toBeDisabled();
  await expect(page.getByLabel("Why no sidecar")).toContainText(/can.t deploy servers on Kubernetes/);
  await offload.click();
  // Saving opens the new server's page.
  await page.getByRole("button", { name: "Save managed server" }).click();
  await expect(page.getByRole("heading", { name: "smoke-vllm" })).toBeVisible();
  await expect(page.getByText("Not deployed yet.")).toBeVisible();
  await expect(page.getByText("http://smoke-vllm.servtuner-smoke.svc:8000/v1")).toBeVisible();

  // Replacing two chips, as a redeploy does: the 3070 UI test hung here (every chip removed).
  await setKnobs(page, "vllm.gpu_memory_utilization: 0.75\nvllm.max_num_seqs: 32");
  await setKnobs(page, "vllm.max_num_seqs: 64");
  await expect(page.getByRole("list", { name: "vLLM knobs" }).getByRole("listitem")).toHaveCount(1);
  // The smoke api has no deployer: Deploy is disabled, and the page says why before anyone clicks.
  await expect(page.getByRole("button", { name: "Deploy" })).toBeDisabled();
  await expect(page.getByText("This install can't deploy managed servers")).toBeVisible();
  await expect(page.getByText(/For the operator: This install can't deploy servers on Kubernetes/)).toBeVisible();

  await page.getByRole("button", { name: "Details" }).click();
  await page.getByRole("button", { name: "Edit" }).click();
  await page.getByRole("textbox", { name: "Memory", exact: true }).fill("96Gi");
  await page.getByRole("button", { name: "Save changes" }).click();
  await expect(page.getByRole("cell", { name: "8, 96Gi" })).toBeVisible();

  // Benchmark waits for a deployment; New run still starts from the server's run block (the link
  // Benchmark follows once it runs), and bench accepts it.
  await expect(page.getByRole("button", { name: "Benchmark" })).toBeDisabled();
  const serverId = new URL(page.url()).pathname.split("/").pop();
  await page.goto(`runs/new?managed=${serverId}`);
  await expect(page.getByRole("textbox", { name: "Name" })).toHaveValue("smoke-vllm-bench");
  await page.getByRole("tab", { name: "YAML" }).click();
  await page.getByRole("button", { name: "Check YAML" }).click();
  await expect(page.getByText(/^Valid/)).toBeVisible();
});

// Tune a model: the smoke api can't deploy on Kubernetes, so the page offers a host, or says why not.
test("open Tune a model from Tuning", async ({ page }) => {
  await page.goto("tuning");
  await page.getByRole("link", { name: "Tune a model" }).click();
  await expect(page.getByRole("heading", { name: "Tune a model" })).toBeVisible();
  await expect(
    page.getByRole("radio", { name: "Kubernetes" }).or(page.getByText("This install can't deploy servers yet")),
  ).toBeAttached();
});

// A phone (390 px): every page fits the screen, and the menu reaches every page.
test("fits a phone, with every page in the menu", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  for (const path of [
    "./",
    "runs",
    "runs/new",
    "targets",
    "managed-targets",
    "tuning",
    "tuning/new",
    "tune",
    "planner",
    "schedules",
  ]) {
    await page.goto(path);
    await page.waitForLoadState("networkidle");
    const overflow = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
    expect(overflow, `${path} scrolls sideways by ${overflow}px`).toBeLessThanOrEqual(0);
  }
  await page.getByRole("button", { name: "Open the menu" }).click();
  await page.getByRole("dialog").getByRole("link", { name: "Targets" }).click();
  await expect(page.getByRole("heading", { name: "Targets" })).toBeVisible();
});
