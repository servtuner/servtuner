import { Badge, createTheme, Input } from "@mantine/core";

import classes from "./theme.module.css";

// The one theme definition. Mantine derives light and dark from it.
export const theme = createTheme({
  primaryColor: "indigo",
  defaultRadius: "sm",
  fontFamily: "system-ui, -apple-system, 'Segoe UI', Roboto, sans-serif",
  components: {
    // Badges are statuses read next to numbers: sentence case, not shouted. A badge keeps its words: in a
    // narrow table cell it would otherwise shrink to an ellipsis.
    Badge: Badge.extend({ styles: { root: { minWidth: "max-content" }, label: { textTransform: "none" } } }),
    // Every text-like input: placeholders that never look like entered values.
    Input: Input.extend({ classNames: { input: classes.input } }),
    // A field's error sits above its box, not below: field grids align their boxes to the bottom
    // (so a description line doesn't push one down), and an error below would push its box up.
    InputWrapper: Input.Wrapper.extend({
      defaultProps: { inputWrapperOrder: ["label", "description", "error", "input"] },
    }),
  },
});
