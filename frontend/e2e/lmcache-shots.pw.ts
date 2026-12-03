import { expect, test } from "@playwright/test";
import { signIn } from "./signIn";

const shots = process.env.LMC_SHOTS ?? "/tmp";

const runSpec = {
  apiVersion: "servtuner.dev/v2",
  kind: "RunSpec",
  name: "lmcache-mock",
  target: {
    type: "vllm",
    endpoint: "http://127.0.0.1:18000/v1",
    model: "example/model",
    tls: { enabled: false },
    metrics: { namespace: "servtuner-external", pod: "vllm-mock" },
    kv_offload: { type: "lmcache", endpoint: "http://127.0.0.1:18090", tls: { enabled: false } },
  },
  engine: { type: "loadgen" },
  workload: {
    api: "chat",
    streaming: true,
    dataset: {
      type: "synthetic",
      input_tokens: { mean: 320, stddev: 16 },
      output_tokens: { mean: 32, stddev: 4 },
      shared_prefix: { tokens: 256, groups: 24 },
    },
  },
  load: { warmup: "30s", stages: [{ rate: 2, duration: "60s" }, { rate: 4, duration: "60s" }, { rate: 6, duration: "60s" }] },
  prometheus: { url: "http://127.0.0.1:19090", tls: { enabled: false }, catalogs: ["lmcache"] },
};

test("LMCache analysis screenshots", async ({ page }) => {
  test.setTimeout(15 * 60_000);
  await page.setViewportSize({ width: 1440, height: 1000 });
  await signIn(page);
  const created = await page.request.post("api/runs", { data: runSpec });
  expect(created.status(), await created.text()).toBe(201);
  const run = await created.json();
  const id = run.id ?? run.run_id;
  await expect
    .poll(
      async () => {
        const body = await (await page.request.get(`api/runs/${id}`)).json();
        return body.state ?? body.status;
      },
      { timeout: 12 * 60_000, intervals: [10_000] },
    )
    .toMatch(/succeeded|failed/);
  await page.goto(`runs/${id}`);
  await page.waitForLoadState("networkidle");
  await page.screenshot({ path: `${shots}/01-overview.png`, fullPage: true });
  for (const tab of ["Server", "Recommendations", "Advisor", "Files"]) {
    const control = page.getByRole("tab", { name: new RegExp(`^${tab}`) });
    if ((await control.count()) === 0) continue;
    await control.first().click();
    await page.waitForLoadState("networkidle");
    await page.waitForTimeout(1500);
    await page.screenshot({ path: `${shots}/tab-${tab.toLowerCase()}.png`, fullPage: true });
  }
  console.log(`RUN_ID=${id}`);
});
