import type { Recommendations } from "../../../api/types";
import { formatBytes, formatNumber } from "../../../components/format";

type Recommendation = Recommendations["recommendations"][number];

/** A recommendation's value in its unit, as the cards and the overview show it. */
export function recommendationValue(
  raw: Recommendation["recommended"] | undefined,
  unit: string | null | undefined,
): string {
  if (raw == null) return "–";
  const number = typeof raw === "number" ? raw : /^\d+(\.\d+)?$/.test(String(raw)) ? Number(raw) : null;
  if (unit === "bytes" && number != null) return formatBytes(number);
  if (number == null) return String(raw);
  return unit ? `${formatNumber(number)} ${unit}` : formatNumber(number);
}
