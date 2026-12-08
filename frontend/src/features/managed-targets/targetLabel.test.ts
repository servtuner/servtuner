import { describe, expect, it } from "vitest";
import { managedTargetLabel } from "./targetLabel";

describe("managedTargetLabel", () => {
  const names = new Map([["01LIVE", "qwen"]]);
  it("names a live server, and a deleted one by the name it kept, else its ID", () => {
    expect(managedTargetLabel(names, "01LIVE", "old-name")).toBe("qwen");
    expect(managedTargetLabel(names, "01GONE", "llama")).toBe("llama (deleted)");
    expect(managedTargetLabel(names, "01GONE")).toBe("01GONE (deleted)");
    expect(managedTargetLabel(undefined, "01GONE", "llama")).toBe("llama"); // the list is still loading
  });
});
