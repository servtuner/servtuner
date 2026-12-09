package loadgen

import (
	"strings"
	"testing"
)

func TestErrorDetailKeepsTheMessageAndRedactsKeys(t *testing.T) {
	for _, c := range []struct{ message, want string }{
		{"The model is repeating the same chunk", "The model is repeating the same chunk"},
		{"Incorrect API key provided: sk-proj-****abcd. Check it.", "Incorrect API key provided: [redacted] Check it."},
		{"Authorization: Bearer abc.def rejected", "Authorization: [redacted] rejected"},
		{"token 0123456789abcdefABCDEF0123 expired", "token [redacted] expired"},
		{"model deepseek-r1-distill-qwen-32b-instruct-awq not found", "model deepseek-r1-distill-qwen-32b-instruct-awq not found"},
		{"key the-target-token\nis wrong", "key [redacted] is wrong"},
	} {
		if got := errorDetail(c.message, "the-target-token"); got != c.want {
			t.Errorf("errorDetail(%q) = %q, want %q", c.message, got, c.want)
		}
	}
	if got := []rune(errorDetail(strings.Repeat("word ", 100), "")); len(got) != maxErrorDetailRunes {
		t.Errorf("a long message keeps %d runes, want %d", len(got), maxErrorDetailRunes)
	}
}

func TestErrorBodyMessageReadsJSONErrorsOnly(t *testing.T) {
	for body, want := range map[string]string{
		`{"error":{"message":"rate limited","type":"rate_limit"}}`: "rate limited",
		`{"error":"upstream timed out"}`:                           "upstream timed out",
		`{"object":"error","message":"context too long"}`:          "context too long",
		`<html><body>502 Bad Gateway</body></html>`:                "",
	} {
		if got := errorBodyMessage([]byte(body)); got != want {
			t.Errorf("errorBodyMessage(%s) = %q, want %q", body, got, want)
		}
	}
}
