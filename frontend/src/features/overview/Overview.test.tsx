import { screen, within } from "@testing-library/react";
import { http, HttpResponse } from "msw";
import { describe, expect, it } from "vitest";
import type { ManagedTarget, TuningSession } from "../../api/types";
import { managedTarget, succeededRun } from "../../test/fixtures";
import { renderApp } from "../../test/render";
import { signedInAs } from "../../test/auth";
import { server, TEST_API_BASE_URL } from "../../test/server";

const API = TEST_API_BASE_URL;

const deployed: ManagedTarget = {
  ...managedTarget,
  deployment: { knobs: {}, args: [], deployed_at: "2026-11-25T09:00:00Z" },
};

const running = {
  id: "01JSESSION0000000000000000B",
  managed_target_id: managedTarget.id,
  status: "running",
  experiment: "tune-qwen-00000b",
  request: { preset: "chat-short@1" },
  step: { phase: "propose" },
  runs_started: 2,
} as unknown as TuningSession;

describe("overview", () => {
  it("is the home page: managed servers with their state, sessions and the newest runs", async () => {
    server.use(
      http.get(`${API}/managed-targets`, () => HttpResponse.json([deployed])),
      http.get(`${API}/tuning-sessions`, () => HttpResponse.json([running])),
    );
    renderApp("/");
    expect(await screen.findByRole("heading", { name: "Overview" })).toBeInTheDocument();
    const vllm = (await screen.findByRole("link", { name: "qwen" })).closest("div")!.parentElement!;
    expect(within(vllm).getByText("Deployed")).toBeInTheDocument();
    const session = await screen.findByRole("link", { name: "tune-qwen-00000b" });
    expect(session).toHaveAttribute("href", `/tuning/${running.id}`);
    expect(screen.getByText(/Choosing the next configuration/)).toBeInTheDocument();
    expect(await screen.findByRole("link", { name: succeededRun.name })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Add a host server" })).toHaveAttribute(
      "href",
      "/managed-targets/new?placement=host&next=tuning",
    );
  });

  it("shows a freed server's time as small row text, so its badge is not squeezed", async () => {
    const stopped: ManagedTarget = {
      ...managedTarget,
      deployment: { knobs: {}, args: [], deployed_at: "2026-11-25T09:00:00Z", scaled_down_at: "2026-11-25T10:00:00Z" },
    };
    server.use(http.get(`${API}/managed-targets`, () => HttpResponse.json([stopped])));
    renderApp("/");
    const row = (await screen.findByRole("link", { name: "qwen" })).closest("div")!.parentElement!;
    expect(within(row).getByText("Scaled to zero")).toBeInTheDocument();
    const time = row.querySelector("time")!;
    expect(time.parentElement).toHaveAttribute("data-size", "xs");
    // The badge and its time keep their width; the server's description wraps instead.
    expect(time.parentElement!.parentElement).toHaveStyle({ flexShrink: "0" });
  });

  it("disables the panels' add and New session buttons for a viewer, saying why", async () => {
    signedInAs("viewer");
    server.use(http.get(`${API}/managed-targets`, () => HttpResponse.json([deployed])));
    renderApp("/");
    for (const name of ["Add on Kubernetes", "Add a host server", "New session"]) {
      const button = await screen.findByRole("button", { name });
      expect(button).toBeDisabled();
      expect(button).toHaveAttribute("title", "Not available to you as a viewer");
    }
  });

  it("offers an operator New run but not Add a target on a new install", async () => {
    signedInAs("operator");
    server.use(
      http.get(`${API}/managed-targets`, () => HttpResponse.json([])),
      http.get(`${API}/tuning-sessions`, () => HttpResponse.json([])),
      http.get(`${API}/runs`, () => HttpResponse.json([])),
    );
    renderApp("/");
    expect(await screen.findByRole("link", { name: "New run" })).toHaveAttribute("href", "/runs/new");
    expect(screen.queryByRole("link", { name: "Add a target" })).toBeNull();
  });

  it("keeps a session's badge whole beside a long name", async () => {
    server.use(http.get(`${API}/tuning-sessions`, () => HttpResponse.json([running])));
    renderApp("/");
    const session = await screen.findByRole("link", { name: "tune-qwen-00000b" });
    const row = session.closest("div")!.parentElement!;
    expect(within(row).getByText("Running").closest("[class*=Badge-root]")).toHaveStyle({ flexShrink: "0" });
    expect(session.closest("div")).toHaveStyle({ minWidth: "0" });
  });

  it("puts the recent runs in a scroll container, so a phone scrolls the table, not the page", async () => {
    renderApp("/");
    const run = await screen.findByRole("link", { name: succeededRun.name });
    expect(run.closest("table")!.closest("[class*=scrollContainer]")).not.toBeNull();
  });

  it("shows the two ways in when nothing exists yet, each one click away", async () => {
    server.use(
      http.get(`${API}/managed-targets`, () => HttpResponse.json([])),
      http.get(`${API}/tuning-sessions`, () => HttpResponse.json([])),
      http.get(`${API}/runs`, () => HttpResponse.json([])),
    );
    renderApp("/");
    expect(await screen.findByRole("heading", { name: "Benchmark an endpoint" })).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Deploy and tune a server" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Add a target" })).toHaveAttribute("href", "/targets?new");
    expect(screen.getByRole("link", { name: "Add on Kubernetes" })).toHaveAttribute(
      "href",
      "/managed-targets/new?placement=kubernetes",
    );
    expect(screen.getByRole("link", { name: "Add on a host" })).toHaveAttribute(
      "href",
      "/managed-targets/new?placement=host",
    );
    expect(screen.queryByText("Recent runs")).toBeNull(); // no empty panels
  });

  it("says why it can't deploy, with the api's reason, on an install without a deployer", async () => {
    const reason = "No bench runner is configured.";
    server.use(
      http.get(`${API}/managed-targets`, () => HttpResponse.json([])),
      http.get(`${API}/runs`, () => HttpResponse.json([])),
      http.get(`${API}/run-defaults`, () =>
        HttpResponse.json({ capabilities: { deploy_kubernetes: reason, deploy_hosts: reason } }),
      ),
    );
    renderApp("/");
    expect(await screen.findByText("This install can't deploy servers yet.")).toBeInTheDocument();
    expect(screen.getByText(reason)).toBeInTheDocument();
    for (const name of ["Add on Kubernetes", "Add on a host"]) {
      const button = screen.getByRole("button", { name });
      expect(button).toBeDisabled();
      expect(button).toHaveAttribute("title", reason);
    }
    // Benchmarking an endpoint needs no deployer.
    expect(screen.getByRole("link", { name: "Add a target" })).toBeInTheDocument();
  });

  it("says why New session waits when there is no managed server", async () => {
    server.use(
      http.get(`${API}/managed-targets`, () => HttpResponse.json([])),
      http.get(`${API}/tuning-sessions`, () => HttpResponse.json([])),
    );
    renderApp("/"); // the default runs: the panels show
    const button = await screen.findByRole("button", { name: "New session" });
    expect(button).toBeDisabled();
    expect(button).toHaveAttribute("title", "Add a managed server first");
    expect(await screen.findByText(/Add a managed server first\./)).toBeInTheDocument();
    expect(screen.getByText(/add a server for servtuner to deploy, benchmark and tune/)).toBeInTheDocument();
  });
});
