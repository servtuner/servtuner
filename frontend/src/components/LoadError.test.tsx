import { screen } from "@testing-library/react";
import { http, HttpResponse } from "msw";
import { expect, it } from "vitest";
import { renderApp } from "../test/render";
import { server, TEST_API_BASE_URL } from "../test/server";

it.each([
  ["/schedules/x", "schedules/x", "Back to schedules", "/schedules"],
  ["/tuning/x", "tuning-sessions/x", "Back to Tuning", "/tuning"],
  ["/managed-targets/x", "managed-targets/x", "Back to managed servers", "/managed-targets"],
  ["/targets/x", "targets/x", "Back to targets", "/targets"],
])("links %s, which does not exist, back to its list", async (page, path, back, list) => {
  server.use(
    http.get(`${TEST_API_BASE_URL}/${path}`, () => HttpResponse.json({ detail: "No such x." }, { status: 404 })),
  );
  renderApp(page);
  expect(await screen.findByRole("link", { name: back })).toHaveAttribute("href", list);
});
