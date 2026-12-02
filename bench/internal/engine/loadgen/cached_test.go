package loadgen

import (
	"io"
	"net/http"
	"testing"
	"time"
)

// TestCachedInputTokensAreRecorded: a server that reports
// usage.prompt_tokens_details.cached_tokens gets it in every row; one that
// does not leaves the column null, never 0.
func TestCachedInputTokensAreRecorded(t *testing.T) {
	for name, testCase := range map[string]struct {
		body string
		want *int64
	}{
		"reported":     {`{"choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":20,"completion_tokens":8,"total_tokens":28,"prompt_tokens_details":{"cached_tokens":12}}}`, new(int64(12))},
		"not reported": {chatUsageBody, nil},
	} {
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, testCase.body)
		})
		rows := runRows(t, Options{}, specFor(platformServer(t, handler), plainTLS, false, 10, 300*time.Millisecond))
		for _, row := range rows {
			got := row.CachedInputTokens
			if (got == nil) != (testCase.want == nil) || got != nil && *got != *testCase.want {
				t.Fatalf("%s: cached_input_tokens %v, want %v", name, got, testCase.want)
			}
		}
	}
}
