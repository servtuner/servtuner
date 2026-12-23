// What the api refused, in words a person reads: field paths become the form's labels and pydantic's
// phrases become plain ones. "spec.kubernetes.model: String should have at least 1 character"
// reads "Model is required."

// Labels that differ from the field name's own words.
const LABELS: Record<string, string> = {
  launcher_url: "Launcher URL",
  served_model_name: "Served model name",
  base_flags: "Base flags",
  hf_token: "Hugging Face token",
  node_selector: "Node selector",
  shm_size: "Shared memory size",
  memory_tier_gb: "Memory tier (GB)",
  disk_tier_gb: "Disk tier (GB)",
  http_port: "LMCache frontend port",
  api_key: "API key",
  url: "URL",
  gpus: "GPUs",
  slos: "SLOs",
  ttft_p95: "TTFT p95",
  ttft_p99: "TTFT p99",
  itl_p95: "ITL p95",
  e2e_p95: "E2E p95",
  e2e_p99: "E2E p99",
  rate: "RPS",
};

// Path segments that name a branch of the spec, not a field: a placement tag or a list index.
const BRANCHES = new Set(["body", "spec", "kubernetes", "host", "target", "transport", "model_source"]);

// What a duration field wants (Go durations, as common.schema.json's duration pattern accepts). The
// patterns below spot that pattern by its unit group; if the schema's units ever change, the message
// falls back to the generic "isn't in the expected format", never to a wrong one.
const DURATION_PHRASE = "must be a duration such as 90s or 1m30s";

// Patterns the api and the RunSpec schema share between fields, by how they start, and what they want.
// The first that fits is used, so the longer ones come first.
const KNOWN_PATTERNS: [string, string][] = [
  [
    "^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\\.",
    "must be lower case letters, digits, dashes and dots, starting and ending with a letter or digit",
  ],
  ["^[a-z0-9]([-a-z0-9]", "must be lower case letters, digits and dashes (at most 63), with a dash at neither end"],
  ["^http://[^\\s]+/v1$", "must start with http:// and end in /v1"],
  ["^https?://[^/\\s]+/?$", "must be an address such as http://host:9123, with no path"],
  ["^https?://", "must start with http:// or https://"],
];

/** Matches a whole message that has ``lead`` and then ``pattern``'s start, taken literally. */
const startsWith = (lead: string, pattern: string) =>
  new RegExp(`^.*${(lead + pattern).replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}.*$`, "s");

const PHRASES: [RegExp, string][] = [
  [/^String should have at least 1 character$/, "is required"],
  [/^Field required$/i, "is required"],
  [/^String should have at least (\d+) characters$/, "needs at least $1 characters"],
  [/^String should have at most (\d+) characters$/, "is too long (at most $1 characters)"],
  // The schema's one duration pattern (common.schema.json), recognised by its units: say what it wants.
  [/^String should match pattern .*\(ns\|us\|ms\|s\|m\|h\).*$/, DURATION_PHRASE],
  ...KNOWN_PATTERNS.map(([start, phrase]): [RegExp, string] => [
    startsWith("String should match pattern '", start),
    phrase,
  ]),
  [/^String should match pattern .*$/, "isn't in the expected format"],
  [/^Input should be greater than or equal to (\S+)$/, "must be at least $1"],
  [/^Input should be greater than (\S+)$/, "must be more than $1"],
  [/^Input should be less than or equal to (\S+)$/, "must be at most $1"],
  [/^Input should be a valid integer.*$/, "must be a whole number"],
  [/^Input should be a valid number.*$/, "must be a number"],
  [/^Input should be (.+)$/, "must be $1"],
  [/^Extra inputs are not permitted$/, "isn't a setting servtuner knows"],
  // JSON Schema's words, as servtuner validate writes them.
  [/^minLength: got 0, want 1$/, "is required"],
  [/^got null, want \S+$/, "is required"],
  [/^minLength: got \d+, want (\d+)$/, "needs at least $1 characters"],
  [/^maxLength: got \d+, want (\d+)$/, "is too long (at most $1 characters)"],
  [/^'' does not match pattern .*$/s, "is required"],
  [/^'.*' does not match pattern .*\(ns\|us\|ms\|s\|m\|h\).*$/s, DURATION_PHRASE],
  ...KNOWN_PATTERNS.map(([start, phrase]): [RegExp, string] => [
    startsWith("' does not match pattern '", start),
    phrase,
  ]),
  [/^'.*' does not match pattern .*$/s, "isn't in the expected format"],
  [/^minimum: got \S+, want (\S+)$/, "must be at least $1"],
  [/^maximum: got \S+, want (\S+)$/, "must be at most $1"],
  [/^exclusiveMinimum: got \S+, want (\S+)$/, "must be more than $1"],
  [/^value must be one of (.+)$/, "must be one of $1"],
];

/** The field a path ends at, as the api names it (launcher_url), or undefined for a branch. */
export function fieldOf(path: string[]): string | undefined {
  return [...path].reverse().find((segment) => !BRANCHES.has(segment) && !/^\d+$/.test(segment));
}

function labelOf(field: string): string {
  const words = LABELS[field] ?? field.replace(/_/g, " ");
  return words.charAt(0).toUpperCase() + words.slice(1);
}

function label(path: string[]): string | undefined {
  const field = fieldOf(path);
  if (!field) return undefined;
  return labelOf(field);
}

function sentence(text: string): string {
  const trimmed = text.trim();
  // servtuner's name and a --flag keep their case.
  const keep = /^(servtuner\b|--)/.test(trimmed);
  const capital = keep ? trimmed : trimmed.charAt(0).toUpperCase() + trimmed.slice(1);
  return /[.!?]$/.test(capital) ? capital : `${capital}.`;
}

/** One problem the api named, at a path (dotted, or pydantic's loc), as a sentence. */
export function describeProblem(path: string[], message: string): string {
  // A model-level check's own words (pydantic prefixes them with "Value error, ").
  const own = message.replace(/^(Value|Assertion) error, /, "");
  if (own !== message) return sentence(own);
  const phrase = PHRASES.find(([pattern]) => pattern.test(message));
  const name = label(path);
  if (!phrase) return sentence(name ? `${name}: ${message}` : message);
  const words = message.replace(phrase[0], phrase[1]);
  return sentence(name ? `${name} ${words}` : words);
}

/** A violation's path, split, and its message: "spec.kubernetes.model: String should …". */
function parseViolation(violation: string): { path: string[]; text: string } {
  const match = /^([\w.[\]]+): (.+)$/s.exec(violation);
  if (!match) return { path: [], text: violation };
  const [, path = "", text = ""] = match;
  return { path: path.split(/[.[\]]+/).filter(Boolean), text };
}

/** "spec.kubernetes.model: String should …", as the api's violations list writes it. */
export function describeViolation(violation: string): string {
  const { path, text } = parseViolation(violation);
  if (path.length === 0) return sentence(text.replace(/^(Value|Assertion) error, /, ""));
  return describeProblem(path, text);
}

/** What an error body says: sentences, and the ones about a field by its api name (for forms). */
export type BodyProblems = { problems: string[]; fields: Record<string, string>; code?: string };

function byField(found: { path: string[]; problem: string }[]): BodyProblems {
  const fields: Record<string, string> = {};
  for (const { path, problem } of found) {
    const field = fieldOf(path);
    if (field && !(field in fields)) fields[field] = problem;
  }
  return { problems: found.map(({ problem }) => problem), fields };
}

/** What an error body says, as sentences: the api's three shapes and FastAPI's own 422. */
export function describeBody(body: unknown): BodyProblems {
  if (!body || typeof body !== "object" || !("detail" in body)) return { problems: [], fields: {} };
  const detail = (body as { detail: unknown }).detail;
  if (typeof detail === "string") return { problems: [sentence(detail)], fields: {} };
  if (Array.isArray(detail))
    return byField(
      detail.map((item) => {
        const { loc, msg } = (item ?? {}) as { loc?: unknown[]; msg?: unknown };
        const path = (loc ?? []).map(String);
        return { path, problem: describeProblem(path, String(msg ?? item)) };
      }),
    );
  if (detail && typeof detail === "object") {
    const { message, violations, code } = detail as { message?: unknown; violations?: unknown; code?: unknown };
    if (Array.isArray(violations) && violations.length > 0)
      return byField(
        violations.map((violation) => ({
          path: parseViolation(String(violation)).path,
          problem: describeViolation(String(violation)),
        })),
      );
    if (message !== undefined)
      return {
        problems: [sentence(String(message))],
        fields: {},
        code: code === undefined ? undefined : String(code),
      };
  }
  return { problems: [JSON.stringify(detail)], fields: {} };
}

// servtuner validate names a transport problem by its connection ("target: tls disabled needs an
// http:// url"); the field to fix is that connection's address.
const TRANSPORT_FIELD: Record<string, string> = { target: "endpoint", prometheus: "url" };

/** One problem servtuner validate listed: its spec path (dotted, as the form's fields name theirs) and sentence. */
function specProblems(line: string): { path: string[]; problem: string }[] {
  // A schema problem: "at '/target/model': minLength: got 0, want 1".
  const schema = /^at '([^']*)': (.+)$/s.exec(line);
  if (schema) {
    const [, pointer = "", text = ""] = schema;
    const path = pointer.split("/").filter(Boolean);
    const missing = /^missing propert(?:y|ies) (.+)$/.exec(text);
    if (missing)
      return [...(missing[1] ?? "").matchAll(/'([^']+)'/g)].map(([, name = ""]) => ({
        path: [...path, name],
        // By its own name, also a branch's: a RunSpec without a target.
        problem: `${labelOf(name)} is required.`,
      }));
    return [{ path, problem: describeProblem(path, text) }];
  }
  // A rule check: "target: tls disabled needs an http:// url, got …", or "load.stages[0].duration: …".
  const { path, text } = parseViolation(line);
  const [connection] = path;
  const field = path.length === 1 && connection ? TRANSPORT_FIELD[connection] : undefined;
  const at = field ? [...path, field] : path;
  const name = label(at);
  return [{ path: at, problem: sentence(name ? `${name}: ${text}` : text) }];
}

/** What servtuner validate refused, as sentences, and by the spec path of the field each is about. */
export function describeSpecErrors(errors: string[]): BodyProblems {
  // "at '/target': validation failed" only groups the problems listed under it.
  const grouping = /^at '[^']*': validation failed$/;
  const specific = errors.filter((line) => !grouping.test(line));
  const found = (specific.length > 0 ? specific : errors).flatMap(specProblems);
  const fields: Record<string, string> = {};
  for (const { path, problem } of found) {
    const key = path.join(".");
    if (key && !(key in fields)) fields[key] = problem;
  }
  return { problems: found.map(({ problem }) => problem), fields };
}

/** What the status alone says, when the body says nothing readable. */
/** A body that isn't the api's JSON came from something in between (a gateway, a proxy, an object
 * store), so describeStatus's sentences, which assume the api answered, would mislead. */
export function describeForeignStatus(status: number): string {
  return status >= 500 ? `The server failed (HTTP ${status}).` : `The request was refused (HTTP ${status}).`;
}

export function describeStatus(status: number): string {
  if (status === 401) return "Sign in again.";
  if (status === 403) return "Your role cannot do this.";
  if (status === 404) return "It no longer exists.";
  if (status === 409) return "It changed meanwhile: reload and try again.";
  if (status === 503) return "The service is not available on this install.";
  if (status >= 500) return `The server failed (HTTP ${status}).`;
  return `The request was refused (HTTP ${status}).`;
}
