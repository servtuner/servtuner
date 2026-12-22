package target

import (
	"regexp"
	"sort"
	"strings"
)

// RedactedPlaceholder replaces a secret value wherever a value must stay present
// in a document (CLAUDE.md rule 4: never store secrets in a run).
const RedactedPlaceholder = "[REDACTED]"

// secretNamePattern is the one definition of "this name holds a secret". Over-
// redacting a harmless value costs a little analysis detail; leaking a secret
// into a bundle is permanent, so the pattern is deliberately broad.
var secretNamePattern = regexp.MustCompile(`(key|token|secret|passw(or)?d|passphrase|(^|[-_])pass$|requirepass$|credential|auth|bearer|cookie)`)

// notSecretNameParts are removed from a name before it is tested. They contain
// "token" but are counts or file names, and vLLM's --max-num-batched-tokens is
// a knob the declared-vs-actual check needs to read.
var notSecretNameParts = []string{"tokens", "tokenizer"}

// urlWithCredentials matches a URL up to its credentials, for example
// scheme://user:password@host, redis://:password@host or https://token@host. A
// lone user name is taken too: nothing tells it from a token.
var urlWithCredentials = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)(?:[^/\s:@]*:[^/\s@]+|[^/\s:@?#]+)@`)

// IsSecretName reports whether a variable, flag, header or config field name
// says its value is a secret. Every redaction in this package decides through
// this function.
func IsSecretName(name string) bool {
	lowered := strings.ToLower(name)
	for _, part := range notSecretNameParts {
		lowered = strings.ReplaceAll(lowered, part, "")
	}
	return secretNamePattern.MatchString(lowered)
}

// harmlessFlags are the servers' flags whose names read as secret but whose
// values are not: counts, switches and file names. Any other flag with such a
// name loses its value, so a new one is hidden until it is listed here.
var harmlessFlags = map[string]bool{
	"allow-credentials": true, "enable-token-trace": true, "return-tokens-as-token-ids": true, "ssl-keyfile": true,
	"bucket-inter-token-latency": true, "bucket-time-to-first-token": true,
	"dbo-decode-token-threshold": true, "dbo-prefill-token-threshold": true,
	"long-prefill-token-threshold": true, "long-prefill-token-threshold-adaptive": true,
	"kt-max-deferred-experts-per-token": true, "prefill-delayer-token-usage-low-watermark": true,
	"speculative-token-map": true, "tbo-token-distribution-threshold": true,
}

// isSecretFlag is IsSecretName for a flag or field that a server's command line
// may hold, with or without its dashes.
func isSecretFlag(name string) bool {
	flag := strings.TrimPrefix(strings.ReplaceAll(strings.TrimLeft(name, "-"), "_", "-"), "no-")
	return IsSecretName(name) && !harmlessFlags[flag]
}

// anotherFlag matches a word that is a flag, not the value of the one before it.
// A generated key can start with a dash, but not read as --lower-case or -x.
var anotherFlag = regexp.MustCompile(`(?s)^(?:--[a-z][a-z0-9-]*(?:=.*)?|-[A-Za-z])$`)

// EnvEntry is one environment variable as stored in a snapshot. A redacted one
// carries no value (schema envVar).
type EnvEntry struct {
	Name       string  `json:"name"`
	IsRedacted bool    `json:"is_redacted"`
	Value      *string `json:"value,omitempty"`
}

// RedactEnv builds the stored form of an environment variable.
//
// isIndirect is true when the value comes from valueFrom (a secretKeyRef, but
// also a configMapKeyRef, fieldRef or resourceFieldRef). A secretKeyRef is
// always redacted. The others are redacted too, because snapshot does not
// resolve them: a stored value would be absent, and "redacted" says so without
// claiming the value was empty. A harmless name can hold a command line with a
// key in it (VLLM_ARGS="--api-key ..."), which loses only the key.
func RedactEnv(name, value string, isIndirect bool) EnvEntry {
	if isIndirect || IsSecretName(name) {
		return EnvEntry{Name: name, IsRedacted: true}
	}
	value = redactCredentials(value)
	return EnvEntry{Name: name, Value: &value}
}

// RedactArgs returns a copy of a server's args with credentials replaced: the
// value of a secret-named flag ("--api-key value", "--api-key=value"), and
// whatever redactCredentials finds inside any other argument, such as a URL, a
// header, a NAME=value pair or a whole shell script (sh -c "vllm serve ...
// --api-key value"). The rest stays as it was: the knobs are read from it.
func RedactArgs(args []string) []string {
	redacted := make([]string, 0, len(args))
	isValue := false // of the secret flag before it
	for _, argument := range args {
		if isValue && !anotherFlag.MatchString(argument) {
			redacted = append(redacted, RedactedPlaceholder)
			isValue = false
			continue
		}
		flag, _, hasValue := strings.Cut(argument, "=")
		// Several words in one argument are a command line, not one flag's name.
		isSecret := strings.HasPrefix(flag, "-") && !strings.ContainsAny(flag, whitespace) && isSecretFlag(flag)
		isValue = isSecret && !hasValue
		switch {
		case isValue:
			redacted = append(redacted, redactCredentials(argument)) // -HX-Api-Key:value is one word too
		case isSecret:
			redacted = append(redacted, flag+"="+RedactedPlaceholder)
		default:
			redacted = append(redacted, redactCredentials(argument))
		}
	}
	return redacted
}

// RedactJSON returns a redacted deep copy of a decoded JSON document (the
// result of json.Unmarshal into any), for example Bifrost's config:
//
//   - a string or number under a secret-named field is replaced;
//   - inside a secret-named object or array of objects (Bifrost's provider
//     "keys"), the "value" field is replaced, and so is any secret-named field;
//   - scalars in an array under a secret-named field are replaced;
//   - what redactCredentials finds in any other string is replaced.
//
// Booleans and nulls under secret-named fields stay: they hold no secret and
// say whether, for example, authentication is enabled.
func RedactJSON(document any) any {
	return redactJSONValue(document, false)
}

func redactJSONValue(value any, isUnderSecretName bool) any {
	switch typed := value.(type) {
	case map[string]any:
		copied := make(map[string]any, len(typed))
		for _, fieldName := range sortedKeys(typed) {
			child := typed[fieldName]
			isSecretField := IsSecretName(fieldName) || (isUnderSecretName && fieldName == "value")
			if isSecretField && isRedactableScalar(child) {
				copied[fieldName] = RedactedPlaceholder
				continue
			}
			copied[fieldName] = redactJSONValue(child, isSecretField)
		}
		return copied
	case []any:
		copied := make([]any, len(typed))
		for index, element := range typed {
			if isUnderSecretName && isRedactableScalar(element) {
				copied[index] = RedactedPlaceholder
				continue
			}
			copied[index] = redactJSONValue(element, isUnderSecretName)
		}
		return copied
	case string:
		return redactCredentials(typed)
	default:
		return value
	}
}

func isRedactableScalar(value any) bool {
	switch value.(type) {
	case string, float64:
		return true
	default:
		return false
	}
}

func sortedKeys[V any](mapping map[string]V) []string {
	keys := make([]string, 0, len(mapping))
	for key := range mapping {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// Shapes of a credential in free text (a server's error message), whatever
// names it: an sk- key (whole or masked, and never the end of a word: disk-size), a Google key, an AWS access key id, a
// Hugging Face or GitHub token, a JWT and a UUID (a common key format).
var credentialShapes = regexp.MustCompile(`\bsk-[A-Za-z0-9_*.\-]*[A-Za-z0-9_*]|AIza[A-Za-z0-9_\-]{35}|AKIA[0-9A-Z]{16}|\bhf_[A-Za-z0-9]{20,}|\bgh[pousr]_[A-Za-z0-9]{20,}|\bgithub_pat_\w{20,}|eyJ[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]*`)

// uuid is a common key format in an error message. In a command line it is more
// often a GPU's name, so only RedactText takes it for a key.
var uuid = regexp.MustCompile(`\b[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}\b`)

// secretName is a name followed by ":" or "=", quoted or not, as in api_key=,
// "api_key":, \"api_key\": (JSON inside a quoted string), ['API_KEY'] = or
// Authorization:. It matches only up to the value, so a harmless name ("error:
// api_key=...", "http://...?key=...") never hides the next one.
var secretName = regexp.MustCompile(`([A-Za-z][\w-]*)\\?["']?\]?\s*[:=]\s*(?:\$?(\\?["'])|)`)

// certainSecretName is in a name that holds a credential and nothing else
// (db_password, OPENAI_API_KEY, access_token, TOKEN; a count such as token_count
// is not one, nor is the "token:" of a sentence, and a token that is all digits
// is let through); its
// value is redacted whatever it looks like: to the closing quote when quoted,
// a whole Cookie header, an Authorization value with its scheme.
var certainSecretName = regexp.MustCompile(`(?i:passw(or)?d|passphrase|(^|[-_])pass$|requirepass$|secret|api[-_]?key|private[-_]?key|authorization|cookie|[-_](token|key|auth)$)|^TOKEN$`)

// whitespace separates the words of a command line.
const whitespace = " \t\r\n"

// flagWithValue is a flag of a command line inside a text and what stands
// before its value: space, which a script may break over lines with a backslash,
// or an "=" with space around it.
var flagWithValue = regexp.MustCompile(`(--?[A-Za-z][\w-]*)(?:\s|\\\r?\n)+(?:=(?:\s|\\\r?\n)*)?`)

// commandLineValue is a flag's value in a command line, quoted or not. The quotes
// are escaped (\"value\") when the command line is itself in double quotes.
var commandLineValue = regexp.MustCompile(`(?s)^(?:\\"(?:[^\\]|\\[^"])*\\"|\$?"(?:[^"\\]|\\.)*"|\$?'[^']*'|[^\s"']+)`)

// cookieValue is the rest of a Cookie header, every cookie in it.
var cookieValue = regexp.MustCompile(`^[^,"'\r\n]+`)

// schemedValue is a credential with whatever scheme word precedes it
// ("Bearer abc", "Token abc", "ApiKey abc", or the bare value).
var schemedValue = regexp.MustCompile(`^(?:[A-Za-z]+\s+)?[^\s"',;&?]+`)

// secretValue is the value after a secret name or an auth scheme word, with
// the scheme (Bearer, Basic) when there is one.
var secretValue = regexp.MustCompile(`^((?i:bearer|basic)\s+)?([^\s"',;&?]+)`)

// certainValue is secretValue after a certain name, where a list
// (API_KEYS=one,two) is all credentials.
var certainValue = regexp.MustCompile(`^((?i:bearer|basic)\s+)?([^\s"';&?]*[^\s"';&?,])`)

// isProse says whether a value under a loosely secret name (KeyError:,
// token_count:) reads as text or a count, not a credential: all digits, a
// field name (lowercase and underscores), or a short word with no digit.
func isProse(value string) bool {
	return strings.Trim(value, "0123456789") == "" || strings.Trim(value, "abcdefghijklmnopqrstuvwxyz_") == "" ||
		!looksRandom(value) && len(value) < 16
}

// schemeValue is a value after a word that introduces a credential ("Bearer
// abc", "Invalid API key 3f2b..."), redacted when it looks generated.
var schemeValue = regexp.MustCompile(`(?i:\b(bearer|basic|key|token|secret|passw(?:or)?d)\s+)([^\s"',;&?]+)`)

// longRun is an unbroken run that may be a key; it is one when a part between
// hyphens, underscores or slashes is long and mixes letters with digits, which
// a model name (deepseek-r1-distill-qwen-32b) or a path does not.
var longRun = regexp.MustCompile(`[A-Za-z0-9+/=_\-]{20,}`)

// RedactText replaces credentials in free text, such as an error message a
// server sent, before it is kept in a run: each of the known secrets, what
// redactCredentials finds, and anything that looks generated. It is best
// effort, deliberately broad, because a leak into a bundle is permanent.
func RedactText(text string, secrets ...string) string {
	for _, secret := range secrets {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, RedactedPlaceholder)
		}
	}
	text = redactCredentials(text)
	text = uuid.ReplaceAllString(text, RedactedPlaceholder)
	text = schemeValue.ReplaceAllStringFunc(text, func(match string) string {
		value := schemeValue.FindStringSubmatch(match)[2]
		if value == RedactedPlaceholder || !looksRandom(value) && len(value) < 16 {
			return match
		}
		return match[:len(match)-len(value)] + RedactedPlaceholder
	})
	return longRun.ReplaceAllStringFunc(text, func(run string) string {
		for _, part := range strings.FieldsFunc(run, func(r rune) bool { return r == '-' || r == '_' || r == '/' }) {
			if len(part) >= 20 && looksRandom(part) {
				return RedactedPlaceholder
			}
		}
		return run
	})
}

// redactCredentials replaces what is named or shaped as a credential in a text:
// URL credentials, the values of secret-named flags and fields, and known key
// formats. It guesses at nothing else, so a model path or a revision survives.
func redactCredentials(text string) string {
	text = urlWithCredentials.ReplaceAllString(text, "${1}"+RedactedPlaceholder+"@")
	text = redactSecretFlags(text)
	text = redactSecretNamedValues(text)
	return credentialShapes.ReplaceAllString(text, RedactedPlaceholder)
}

// redactSecretFlags replaces the value of each secret-named flag in a command
// line ("--api-key value"); "--api-key=value" is a secret-named value.
func redactSecretFlags(text string) string {
	var out strings.Builder
	last := 0
	for _, match := range flagWithValue.FindAllStringSubmatchIndex(text, -1) {
		start, end := match[2], match[1]
		// A flag starts a word: the -key of "api-key is wrong" is not one.
		isWordStart := start == 0 || strings.ContainsAny(text[start-1:start], whitespace+`"'(`)
		if start < last || !isWordStart || !isSecretFlag(text[start:match[3]]) {
			continue
		}
		if value := commandLineValue.FindString(text[end:]); value != "" && !anotherFlag.MatchString(value) {
			out.WriteString(text[last:end])
			out.WriteString(RedactedPlaceholder)
			last = end + len(value)
		}
	}
	return out.String() + text[last:]
}

// redactSecretNamedValues replaces the value after each secret name. A name
// that can only hold a credential loses its whole value; a name that merely
// contains key, token or auth (KeyError:, token_count:, "Unauthorized:") keeps
// a value that reads as prose or a count.
func redactSecretNamedValues(text string) string {
	var out strings.Builder
	last := 0
	for _, match := range secretName.FindAllStringSubmatchIndex(text, -1) {
		name, end := text[match[2]:match[3]], match[1]
		isCertain := certainSecretName.MatchString(name)
		closing := -1
		if isCertain && match[4] >= 0 {
			closing = closingQuote(text[end:], text[match[4]:match[5]])
		}
		// An exception's class name (AuthenticationError:, KeyError:) is not a field.
		isException := strings.HasSuffix(name, "Error") || strings.HasSuffix(name, "Exception")
		if end < last || isException || !isCertain && !isSecretFlag(name) {
			continue
		}
		if match[4] < 0 {
			if quote, value, isJSON := bareJSONField(text[match[3]:end], text[end:]); isJSON {
				// A number, or a list that may hold a key in quotes.
				isHidden := value != "" && (isCertain || strings.Contains(value, `"`))
				if isHidden {
					out.WriteString(text[last:end] + quote + RedactedPlaceholder + quote)
					last = end + len(value)
				}
				continue
			}
		}
		var length int
		lowered := strings.ToLower(name)
		switch {
		case closing >= 0:
			length = closing
		case isCertain && strings.HasSuffix(lowered, "cookie"):
			length = len(cookieValue.FindString(text[end:]))
		case isCertain && strings.HasSuffix(lowered, "authorization"):
			length = len(schemedValue.FindString(text[end:]))
		default:
			pattern := secretValue
			if isCertain {
				pattern = certainValue
			}
			value := pattern.FindStringSubmatch(text[end:])
			if value == nil {
				continue
			}
			isCount := strings.Trim(value[2], "0123456789") == ""
			if !isCertain && value[1] == "" && isProse(value[2]) || isCertain && isCount && strings.HasSuffix(lowered, "token") {
				continue
			}
			length = len(value[0])
		}
		if length == 0 {
			continue
		}
		out.WriteString(text[last:end])
		out.WriteString(RedactedPlaceholder)
		last = end + length
	}
	return out.String() + text[last:]
}

// bareJSON is a JSON value without quotes: a word or an object, which hold
// nothing to hide here (an object's own fields are read on their own), the start
// of a list, or a number.
var bareJSON = regexp.MustCompile(`^(?:(?:true|false|null)\b|\{|(\[|-?[0-9][0-9.eE+-]*))`)

// bareJSONField reads an unquoted value after a quoted field name in JSON,
// where separator stands between the two: the quote to put around a
// placeholder, so the document still parses and the knobs in it can be read,
// and the list or number, or "" for a value to keep.
func bareJSONField(separator, rest string) (quote, value string, isJSON bool) {
	quote = `"`
	if strings.HasPrefix(separator, `\"`) {
		quote = `\"`
	}
	found := bareJSON.FindStringSubmatch(rest)
	if found == nil || !strings.HasPrefix(separator, quote) || !strings.Contains(separator, ":") {
		return "", "", false
	}
	if found[1] == "[" {
		return quote, rest[:listLength(rest, quote)], true
	}
	return quote, found[1], true
}

// listLength is how long the JSON list that text starts with is, lists inside
// it included. One that never closes takes the rest of the text: that hides too
// much rather than too little, and no text is scanned twice.
func listLength(text, quote string) int {
	depth := 0
	for i := 0; i < len(text); i++ {
		switch {
		case strings.HasPrefix(text[i:], quote):
			start := i + len(quote)
			closing := closingQuote(text[start:], quote)
			if closing < 0 {
				return len(text)
			}
			i = start + closing + len(quote) - 1
		case text[i] == '[':
			depth++
		case text[i] == ']':
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return len(text)
}

// closingQuote is where the quote that opened a value closes, or -1. Inside
// plain double quotes a backslash escapes the next character; when the opening
// quote was itself escaped, so is the closing one.
func closingQuote(text, quote string) int {
	if quote != `"` {
		return strings.Index(text, quote)
	}
	for i := 0; i < len(text); i++ {
		switch text[i] {
		case '\\':
			i++
		case '"':
			return i
		}
	}
	return -1
}

// looksRandom says whether a value mixes letters and digits, as generated keys
// do and words do not.
func looksRandom(value string) bool {
	return strings.ContainsAny(value, "0123456789") && strings.ContainsFunc(value, func(r rune) bool {
		return 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z'
	})
}
