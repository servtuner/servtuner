// Number formatting shared by tables and charts: units always shown, three
// significant figures, milliseconds below one second.

export function formatSeconds(seconds: number | null | undefined, digits = 3): string {
  if (seconds == null) return "–";
  if (seconds < 1) return `${trim((seconds * 1000).toPrecision(digits))} ms`;
  return `${trim(seconds.toPrecision(digits))} s`;
}

/** A range in one unit, chosen by its upper end: "125–126 ms", "1.2–1.4 s"; "125.3–125.4 ms" when three figures
 * would round both ends alike; empty when both ends are the same. */
export function formatSecondsRange(low: number | null | undefined, high: number | null | undefined): string {
  if (low == null || high == null) return "–";
  const [scale, unit] = high < 1 ? [1000, "ms"] : [1, "s"];
  const end = (value: number, digits: number) => trim((value * scale).toPrecision(digits));
  // An interval with no width adds nothing to the value its callers print beside it, so it is left out, as on
  // the experiment page.
  if (low === high) return "";
  const digits = distinctDigits(low, high, end, 3);
  return `${end(low, digits)}–${end(high, digits)} ${unit}`;
}

// Six significant figures tell apart any two interval ends worth showing; ends that still read alike are closer
// than a millionth of their size, and more figures would only show floating point's noise.
const MAX_INTERVAL_DIGITS = 6;

/**
 * The significant figures an interval's ends need to read differently, from digits up: the same digits when they
 * already differ, or when the numbers are equal, so a range like "−373 ms to −373 ms" never hides two ends.
 */
export function distinctDigits(
  low: number,
  high: number,
  format: (value: number, digits: number) => string,
  digits: number,
): number {
  while (low !== high && digits < MAX_INTERVAL_DIGITS && format(low, digits) === format(high, digits)) digits++;
  return digits;
}

/**
 * A value with a real minus sign when negative ("−125 ms"); plus marks a positive one too ("+40 RPS"), for a change
 * whose direction is the point. format writes the magnitude, unit included.
 */
export function formatSigned(value: number, format: (magnitude: number) => string, { plus = false } = {}): string {
  if (value < 0) return `−${format(-value)}`;
  return plus && value > 0 ? `+${format(value)}` : format(value);
}

/**
 * An interval of changes, each end signed, as it may cross zero: "−755 ms to +5.34 ms", with the figures its ends need
 * to differ ("−373.4 ms to −372.9 ms"); null when it has no width, as the value alone says it all. format writes a
 * magnitude, unit included, at the significant figures it is given.
 */
export function formatSignedRange(
  low: number,
  high: number,
  format: (magnitude: number, digits: number) => string,
): string | null {
  if (low === high) return null;
  const end = (value: number, digits: number) =>
    formatSigned(value, (magnitude) => format(magnitude, digits), { plus: true });
  const digits = distinctDigits(low, high, end, 3);
  return `${end(low, digits)} to ${end(high, digits)}`;
}

export function formatNumber(value: number | null | undefined, digits = 4): string {
  if (value == null) return "–";
  if (Math.abs(value) >= 10 ** digits) return formatWhole(value);
  const text = trim(value.toPrecision(digits));
  // Decimals after thousands group them as formatWhole does ("1,234.5", beside a "1,235" at fewer figures). A whole
  // number below 10^digits stays as written ("1235" at four figures), as every page has always shown it.
  const [whole, fraction] = text.split(".");
  return fraction == null ? text : `${Number(whole).toLocaleString("en-US")}.${fraction}`;
}

/** A whole number with thousands grouped ("5,000", "976,563"), so a column of large values reads alike. */
export function formatWhole(value: number | null | undefined): string {
  if (value == null) return "–";
  return Math.round(value).toLocaleString("en-US");
}

const BYTE_UNITS = ["B", "KiB", "MiB", "GiB", "TiB"];
const BYTES_PER_STEP = 1024; // binary units, like Kubernetes Mi and Gi

/**
 * Bytes in the largest binary unit that keeps the number at 1 or more, with
 * the number and unit apart so a caller can style the unit: 1536 → "1.5", "KiB".
 * Three significant figures, or four from 1000 up so 1023 B is not "1020 B".
 */
export function scaleBytes(bytes: number): { value: string; unit: string } {
  let value = bytes;
  let unit = 0;
  while (Math.abs(value) >= BYTES_PER_STEP && unit < BYTE_UNITS.length - 1) {
    value /= BYTES_PER_STEP;
    unit++;
  }
  return { value: formatNumber(value, Math.abs(value) >= 1000 ? 4 : 3), unit: BYTE_UNITS[unit]! };
}

export function formatBytes(bytes: number | null | undefined): string {
  if (bytes == null) return "–";
  const { value, unit } = scaleBytes(bytes);
  return `${value} ${unit}`;
}

/** A clock frequency in MHz below 1 GHz, else GHz: "1.9 GHz", "810 MHz". */
export function formatHertz(hertz: number | null | undefined): string {
  if (hertz == null) return "–";
  if (Math.abs(hertz) >= 1e9) return `${formatNumber(hertz / 1e9, 3)} GHz`;
  return `${formatNumber(hertz / 1e6, 3)} MHz`;
}

export function formatPercent(fraction: number | null | undefined): string {
  if (fraction == null) return "–";
  return `${formatNumber(fraction * 100, 2)}%`;
}

function trim(text: string): string {
  return text.includes("e") ? String(Number(text)) : text.replace(/(\.\d*?)0+$/, "$1").replace(/\.$/, "");
}

export function formatCores(cores: number | null | undefined): string {
  if (cores == null) return "–";
  return `${formatNumber(cores)} ${cores === 1 ? "core" : "cores"}`;
}

/** US dollars: cents from a dollar up, three significant figures below ($0.0178). */
export function formatUsd(usd: number | null | undefined): string {
  if (usd == null) return "–";
  const text =
    Math.abs(usd) >= 1
      ? usd.toLocaleString("en-US", { minimumFractionDigits: 2, maximumFractionDigits: 2 })
      : formatNumber(usd, 3);
  return "$" + text;
}

/** "1 run", "3 runs". */
export function plural(count: number, one: string, many = `${one}s`) {
  return `${count} ${count === 1 ? one : many}`;
}

// Seconds in each unit of a Go duration ("1m30s", "500ms").
const GO_DURATION_UNITS: Record<string, number> = { ns: 1e-9, us: 1e-6, µs: 1e-6, ms: 1e-3, s: 1, m: 60, h: 3600 };

/** A Go duration in seconds, or null when the text is not one. */
export function goDurationSeconds(text: string): number | null {
  const parts = [...text.trim().matchAll(/(\d+(?:\.\d+)?)(ns|us|µs|ms|s|m|h)/g)];
  if (parts.length === 0 || parts.map((part) => part[0]).join("") !== text.trim()) return null;
  return parts.reduce((total, [, value, unit]) => total + Number(value) * GO_DURATION_UNITS[unit!]!, 0);
}
