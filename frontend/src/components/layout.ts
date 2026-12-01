import type { CSSProperties } from "react";

/**
 * For a grid of form fields: align its cells to the bottom, so inputs with a
 * description line sit level with their neighbours' boxes instead of below them.
 */
export const FIELD_GRID_STYLE: CSSProperties = { alignItems: "end" };

/**
 * The narrowest a table with several columns renders, in px: wider than a phone (390 px), so there the table scrolls
 * sideways inside `Table.ScrollContainer` and keeps its badges' words, instead of squeezing its cells.
 */
export const TABLE_MIN_WIDTH = 640;
