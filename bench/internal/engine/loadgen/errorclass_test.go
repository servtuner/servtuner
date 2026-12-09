package loadgen

import (
	"strings"
	"testing"
)

// The redaction rules are target.RedactText's, tested there; this checks the token, the
// whitespace and the cap.
func TestSafeDetailRedactsTheTokenAndBoundsTheMessage(t *testing.T) {
	if got := safeDetail("key the-target-token\nis wrong", "the-target-token"); got != "key [REDACTED] is wrong" {
		t.Errorf("safeDetail = %q", got)
	}
	if got := []rune(safeDetail(strings.Repeat("word ", 100), "")); len(got) != maxErrorDetailRunes {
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
