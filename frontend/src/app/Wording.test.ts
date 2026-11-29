import { describe, expect, it } from "vitest";

// Every UI source file, as text: the strings people read live here (tests excluded).
const sources = import.meta.glob<string>(["../features/**/*.{ts,tsx}", "!../features/**/*.test.{ts,tsx}"], {
  query: "?raw",
  import: "default",
  eager: true,
});

/** The code without its comments, which may use the api's names. */
function withoutComments(text: string): string {
  return text.replace(/\/\*[\s\S]*?\*\//g, "").replace(/(^|[^:])\/\/.*$/gm, "$1");
}

describe("one name per thing", () => {
  it("reads every UI source file", () => {
    expect(Object.keys(sources).length).toBeGreaterThan(50);
  });

  it('says "managed server", never "managed target" (the api\'s name)', () => {
    const offenders = Object.entries(sources)
      .filter(([, text]) => /managed targets?\b/i.test(withoutComments(text)))
      .map(([path]) => path);
    expect(offenders).toEqual([]);
  });
});
