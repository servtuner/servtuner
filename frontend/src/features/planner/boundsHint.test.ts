import { describe, expect, it } from "vitest";
import { boundsHint } from "./boundsHint";

describe("boundsHint", () => {
  it("names only the ends a parameter has", () => {
    expect(boundsHint({ min: 0, max: 0.95 })).toBe(" (0 to 0.95)");
    expect(boundsHint({ min: 0, max: null })).toBe(" (at least 0)");
    expect(boundsHint({ max: 3 })).toBe(" (at most 3)");
    expect(boundsHint({})).toBe("");
  });
});
