import type { Plan } from "../../api/types";
import { formatNumber } from "../../components/format";

type DerivationBounds = NonNullable<Plan["derivation"]["nodes"][number]["bounds"]>;

/** A parameter's allowed range beside its default, from whichever ends it has. */
export function boundsHint(bounds: DerivationBounds): string {
  const { min, max } = bounds;
  if (min != null && max != null) return ` (${formatNumber(min)} to ${formatNumber(max)})`;
  if (min != null) return ` (at least ${formatNumber(min)})`;
  if (max != null) return ` (at most ${formatNumber(max)})`;
  return "";
}
