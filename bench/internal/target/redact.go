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
var secretNamePattern = regexp.MustCompile(`(key|token|secret|passw(or)?d|credential|auth|bearer)`)

// notSecretNameParts are removed from a name before it is tested. They contain
// "token" but are counts or file names, and vLLM's --max-num-batched-tokens is
// a knob the declared-vs-actual check needs to read.
var notSecretNameParts = []string{"tokens", "tokenizer"}

// urlWithPassword matches a URL carrying credentials, for example
// scheme://user:password@host or redis://:password@host.
var urlWithPassword = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^/\s:@]*:[^/\s@]+@`)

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

// hasEmbeddedCredentials reports whether a string value carries a URL with a
// password, whatever the name of the field holding it.
func hasEmbeddedCredentials(value string) bool {
	return urlWithPassword.MatchString(value)
}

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
// claiming the value was empty.
func RedactEnv(name, value string, isIndirect bool) EnvEntry {
	if isIndirect || IsSecretName(name) || hasEmbeddedCredentials(value) {
		return EnvEntry{Name: name, IsRedacted: true}
	}
	return EnvEntry{Name: name, Value: &value}
}

// RedactArgs returns a copy of container args with secret flag values replaced.
// It handles "--api-key value" and "--api-key=value".
func RedactArgs(args []string) []string {
	redacted := make([]string, 0, len(args))
	redactNext := false
	for _, argument := range args {
		switch {
		case redactNext:
			redactNext = false
			redacted = append(redacted, RedactedPlaceholder)
		case strings.HasPrefix(argument, "-"):
			flagName, _, hasValue := strings.Cut(strings.TrimLeft(argument, "-"), "=")
			switch {
			case IsSecretName(flagName) && hasValue:
				redacted = append(redacted, argument[:strings.Index(argument, "=")+1]+RedactedPlaceholder)
			case IsSecretName(flagName):
				redactNext = true
				redacted = append(redacted, argument)
			case hasEmbeddedCredentials(argument):
				redacted = append(redacted, RedactedPlaceholder)
			default:
				redacted = append(redacted, argument)
			}
		case hasEmbeddedCredentials(argument):
			redacted = append(redacted, RedactedPlaceholder)
		default:
			redacted = append(redacted, argument)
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
//   - a string holding a URL with a password is replaced.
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
		if hasEmbeddedCredentials(typed) {
			return RedactedPlaceholder
		}
		return typed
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
// names it: an sk- key (whole or masked), a Google key, an AWS access key id, a
// JWT and a UUID (a common key format).
var credentialShapes = regexp.MustCompile(`sk-[A-Za-z0-9_*.\-]*[A-Za-z0-9_*]|AIza[A-Za-z0-9_\-]{35}|AKIA[0-9A-Z]{16}|eyJ[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]*|\b[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}\b`)

// secretName is a name followed by ":" or "=", quoted or not, as in api_key=,
// "api_key": or Authorization:. It matches only up to the value, so a harmless
// name ("error: api_key=...", "http://...?key=...") never hides the next one.
var secretName = regexp.MustCompile(`([A-Za-z][\w-]*)["']?\s*[:=]\s*(["']?)`)

// certainSecretName is in a name that holds a credential and nothing else
// (db_password, OPENAI_API_KEY, access_token; a count such as token_count is
// not one, and an access_token that is all digits is let through); its
// value is redacted whatever it looks like: to the closing quote when quoted,
// a whole Cookie header, an Authorization value with its scheme.
var certainSecretName = regexp.MustCompile(`(?i:passw(or)?d|secret|api[-_]?key|private[-_]?key|authorization|cookie|[-_]token$)`)

// cookieValue is the rest of a Cookie header, every cookie in it.
var cookieValue = regexp.MustCompile(`^[^,"'\r\n]+`)

// schemedValue is a credential with whatever scheme word precedes it
// ("Bearer abc", "Token abc", "ApiKey abc", or the bare value).
var schemedValue = regexp.MustCompile(`^(?:[A-Za-z]+\s+)?[^\s"',;&?]+`)

// secretValue is the value after a secret name or an auth scheme word, with
// the scheme (Bearer, Basic) when there is one.
var secretValue = regexp.MustCompile(`^((?i:bearer|basic)\s+)?([^\s"',;&?]+)`)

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
// server sent, before it is kept in a run: each of the known secrets, URL
// passwords, secret-named values and credential-shaped strings. It is best
// effort, deliberately broad, because a leak into a bundle is permanent.
func RedactText(text string, secrets ...string) string {
	for _, secret := range secrets {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, RedactedPlaceholder)
		}
	}
	text = urlWithPassword.ReplaceAllString(text, RedactedPlaceholder+"@")
	text = redactSecretNamedValues(text)
	text = credentialShapes.ReplaceAllString(text, RedactedPlaceholder)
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

// redactSecretNamedValues replaces the value after each secret name. A name
// that can only hold a credential loses its whole value; a name that merely
// contains key, token or auth (KeyError:, token_count:, "Unauthorized:") keeps
// a value that reads as prose or a count.
func redactSecretNamedValues(text string) string {
	var out strings.Builder
	last := 0
	for _, match := range secretName.FindAllStringSubmatchIndex(text, -1) {
		name, quote, end := text[match[2]:match[3]], text[match[4]:match[5]], match[1]
		isCertain := certainSecretName.MatchString(name)
		// An exception's class name (AuthenticationError:, KeyError:) is not a field.
		isException := strings.HasSuffix(name, "Error") || strings.HasSuffix(name, "Exception")
		if end < last || isException || !isCertain && !IsSecretName(name) {
			continue
		}
		var length int
		lowered := strings.ToLower(name)
		switch {
		case quote != "" && isCertain && strings.Contains(text[end:], quote):
			length = strings.Index(text[end:], quote)
		case isCertain && strings.HasSuffix(lowered, "cookie"):
			length = len(cookieValue.FindString(text[end:]))
		case isCertain && strings.HasSuffix(lowered, "authorization"):
			length = len(schemedValue.FindString(text[end:]))
		default:
			value := secretValue.FindStringSubmatch(text[end:])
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

// looksRandom says whether a value mixes letters and digits, as generated keys
// do and words do not.
func looksRandom(value string) bool {
	return strings.ContainsAny(value, "0123456789") && strings.ContainsFunc(value, func(r rune) bool {
		return 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z'
	})
}
