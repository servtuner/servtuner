import { describe, expect, it } from "vitest";
import { host } from "../../test/fixtures";
import { type HostFields, hostFields, hostFormError, hostNumberErrors } from "./summary";

const blank = { ...hostFields(), name: "gpu-box" };
const problems = (changes: Partial<HostFields>, from = blank) => {
  const fields = { ...from, ...changes };
  return { errors: hostNumberErrors(fields), blocks: hostFormError(fields) !== null };
};

describe("a host's numbers", () => {
  it("are marked when they cannot be read, and block the save", () => {
    const unread = {
      gpuModel: "RTX 3070",
      gpuCount: "two",
      gpuMemoryGib: "8",
      cpuCores: "16 cores",
      memoryGib: "64GB",
    };
    expect(problems(unread)).toEqual({
      errors: {
        gpuCount: "Give a whole number, 1 or more",
        cpuCores: "Give a whole number, 1 or more",
        memoryGib: "Give a number above 0",
      },
      blocks: true,
    });
    expect(
      problems({ priceKind: "owned", purchaseUsd: "500", amortizationHours: "8760", watts: "220 W", usdPerKwh: "0" }),
    ).toEqual({ errors: { watts: "Give a number, 0 or more" }, blocks: true });
  });

  it("may not say an existing host has 0 GPUs, or GPUs of no model", () => {
    const stored = hostFields(host);
    expect(problems({}, stored)).toEqual({ errors: {}, blocks: false });
    expect(problems({ gpuCount: "0" }, stored)).toMatchObject({
      errors: { gpuCount: expect.any(String) },
      blocks: true,
    });
    expect(problems({ gpuModel: "" }, stored)).toEqual({ errors: {}, blocks: true });
    expect(problems({ gpuModel: "", gpuCount: "", gpuMemoryGib: "" }, stored)).toEqual({ errors: {}, blocks: false });
  });

  it("may be left empty, and count only for the price that is shown", () => {
    expect(problems({})).toEqual({ errors: {}, blocks: false });
    expect(problems({ usdPerHour: "cheap" })).toEqual({ errors: {}, blocks: false });
    expect(problems({ priceKind: "given" })).toEqual({ errors: {}, blocks: true });
    expect(problems({ priceKind: "given", usdPerHour: "1.5" })).toEqual({ errors: {}, blocks: false });
  });
});
