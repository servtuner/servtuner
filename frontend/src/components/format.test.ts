import { describe, expect, it } from "vitest";
import {
  goDurationSeconds,
  formatBytes,
  formatHertz,
  formatNumber,
  formatSeconds,
  formatSecondsRange,
  distinctDigits,
  formatSigned,
  formatSignedRange,
  formatUsd,
  formatWhole,
  scaleBytes,
} from "./format";

describe("formatUsd", () => {
  it("shows cents from a dollar up and three significant figures below", () => {
    expect(formatUsd(4.2)).toBe("$4.20");
    expect(formatUsd(1234.5)).toBe("$1,234.50");
    expect(formatUsd(0.0178125)).toBe("$0.0178");
    expect(formatUsd(0.00020744)).toBe("$0.000207");
  });

  it("says nothing rather than zero when there is no price", () => {
    expect(formatUsd(null)).toBe("–");
    expect(formatUsd(undefined)).toBe("–");
  });
});

describe("formatBytes", () => {
  it("moves to the next binary unit at 1024", () => {
    expect(formatBytes(0)).toBe("0 B");
    expect(formatBytes(1023)).toBe("1023 B");
    expect(formatBytes(1024)).toBe("1 KiB");
    expect(formatBytes(1536)).toBe("1.5 KiB");
    expect(formatBytes(1024 * 1024 - 1)).toBe("1024 KiB");
    expect(formatBytes(2 * 1024 ** 3)).toBe("2 GiB");
    expect(formatBytes(2048 * 1024 ** 4)).toBe("2048 TiB"); // TiB is the largest unit
  });

  it("says nothing rather than zero when there is no value", () => {
    expect(formatBytes(null)).toBe("–");
    expect(formatBytes(undefined)).toBe("–");
  });

  it("keeps the number and unit apart for styling", () => {
    expect(scaleBytes(1536)).toEqual({ value: "1.5", unit: "KiB" });
  });
});

describe("formatHertz", () => {
  it("shows MHz below a gigahertz and GHz from there", () => {
    expect(formatHertz(810e6)).toBe("810 MHz");
    expect(formatHertz(1.905e9)).toBe("1.91 GHz");
    expect(formatHertz(null)).toBe("–");
  });
});

describe("formatWhole", () => {
  it("rounds to a whole number and groups thousands at any size", () => {
    expect(formatWhole(5000)).toBe("5,000");
    expect(formatWhole(3333.3333)).toBe("3,333");
    expect(formatWhole(976562.5)).toBe("976,563");
    expect(formatWhole(null)).toBe("–");
  });
});

describe("formatSigned", () => {
  it("writes a real minus sign before the magnitude, and plus only when asked", () => {
    expect(formatSigned(-0.375, formatSeconds)).toBe("−375 ms");
    expect(formatSigned(0.0625, formatSeconds)).toBe("62.5 ms");
    expect(formatSigned(0.0625, formatSeconds, { plus: true })).toBe("+62.5 ms");
    expect(formatSigned(-1.5, formatSeconds, { plus: true })).toBe("−1.5 s");
    expect(formatSigned(40, (rps) => `${formatNumber(rps, 3)} RPS`, { plus: true })).toBe("+40 RPS");
  });

  it("gives zero no sign", () => {
    expect(formatSigned(0, formatSeconds, { plus: true })).toBe("0 ms");
  });
});

describe("formatSignedRange", () => {
  it("signs each end, with the figures the ends need to differ, and drops a range with no width", () => {
    expect(formatSignedRange(-0.755, 0.00534, formatSeconds)).toBe("−755 ms to +5.34 ms");
    expect(formatSignedRange(-0.3734, -0.3729, formatSeconds)).toBe("−373.4 ms to −372.9 ms");
    expect(formatSignedRange(0.01, 0.01, formatSeconds)).toBeNull();
  });
});

describe("formatSeconds", () => {
  it("keeps three significant figures unless asked for more", () => {
    expect(formatSeconds(0.3734)).toBe("373 ms");
    expect(formatSeconds(0.3734, 4)).toBe("373.4 ms");
    expect(formatSeconds(1.23456, 5)).toBe("1.2346 s");
  });
});

describe("distinctDigits", () => {
  const seconds = (value: number, digits: number) => formatSeconds(value, digits);

  it("keeps the digits when the ends already read differently, or are the same number", () => {
    expect(distinctDigits(0.125, 0.126, seconds, 3)).toBe(3);
    expect(distinctDigits(0.2, 0.2, seconds, 3)).toBe(3);
  });

  it("adds figures until the ends differ", () => {
    expect(distinctDigits(0.3734, 0.3726, seconds, 3)).toBe(4);
    expect(distinctDigits(0.37341, 0.37344, seconds, 3)).toBe(5);
  });

  it("stops at six figures, past which only floating point's noise differs", () => {
    expect(distinctDigits(0.1, 0.1 + 1e-12, seconds, 3)).toBe(6);
  });
});

describe("formatSecondsRange", () => {
  it("shows three figures, and more only when they would round both ends alike", () => {
    expect(formatSecondsRange(0.125, 0.126)).toBe("125–126 ms");
    expect(formatSecondsRange(1.2, 1.4)).toBe("1.2–1.4 s");
    expect(formatSecondsRange(0.1253, 0.1254)).toBe("125.3–125.4 ms");
  });

  it("leaves out an interval with no width, which the value beside it already says", () => {
    expect(formatSecondsRange(0.2, 0.2)).toBe("");
    expect(formatSecondsRange(1.5, 1.5)).toBe("");
  });
});

describe("formatNumber", () => {
  it("groups thousands before decimals, and leaves a whole number below 10^digits as it always read", () => {
    expect(formatNumber(1234.2, 5)).toBe("1,234.2");
    expect(formatNumber(-12345.67, 7)).toBe("-12,345.67");
    expect(formatNumber(1234.5)).toBe("1235");
    expect(formatNumber(12345)).toBe("12,345");
    expect(formatNumber(1234.5, 3)).toBe("1,235");
    expect(formatNumber(0.001234)).toBe("0.001234");
    expect(formatNumber(12.5)).toBe("12.5");
  });
});

describe("goDurationSeconds", () => {
  it.each([
    ["90s", 90],
    ["1m30s", 90],
    ["500ms", 0.5],
    ["1.5h", 5400],
  ])("reads %s", (text, seconds) => expect(goDurationSeconds(text)).toBe(seconds));

  it.each(["", "90", "fast", "1m x"])("refuses %j", (text) => expect(goDurationSeconds(text)).toBeNull());
});
