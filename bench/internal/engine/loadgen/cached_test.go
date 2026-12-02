package loadgen

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// cachedUsage is a usage object whose prompt_tokens_details is details.
func cachedUsage(details string) string {
	return `"usage":{"prompt_tokens":20,"completion_tokens":8,"total_tokens":28,"prompt_tokens_details":` + details + `}`
}

// TestCachedInputTokensAreRecorded: a server that reports
// usage.prompt_tokens_details.cached_tokens gets it in every row, streamed or
// not; one that does not, or sends it null, leaves the column null, never 0.
func TestCachedInputTokensAreRecorded(t *testing.T) {
	for name, testCase := range map[string]struct {
		streaming bool
		details   string
		want      *int64
	}{
		"reported":              {false, `{"cached_tokens":12}`, new(int64(12))},
		"reported, streamed":    {true, `{"cached_tokens":12}`, new(int64(12))},
		"details null":          {false, `null`, nil},
		"details empty":         {false, `{}`, nil},
		"count null, streamed":  {true, `{"cached_tokens":null}`, nil},
		"not reported (no key)": {false, "", nil},
	} {
		t.Run(name, func(t *testing.T) {
			usage := `"usage":{"prompt_tokens":20,"completion_tokens":8,"total_tokens":28}`
			if testCase.details != "" {
				usage = cachedUsage(testCase.details)
			}
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				if testCase.streaming {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, strings.Join([]string{
						`data: {"choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":null}]}`,
						`data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
						`data: {"choices":[],` + usage + `}`,
						`data: [DONE]`,
					}, "\n\n")+"\n\n")
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],`+usage+`}`)
			})
			rows := runRows(t, Options{}, specFor(platformServer(t, handler), plainTLS, testCase.streaming, 10, 300*time.Millisecond))
			for _, row := range rows {
				if row.InputTokens == nil || *row.InputTokens != 20 {
					t.Fatalf("input_tokens %v, want 20", row.InputTokens)
				}
				got := row.CachedInputTokens
				if (got == nil) != (testCase.want == nil) || got != nil && *got != *testCase.want {
					t.Fatalf("cached_input_tokens %v, want %v", got, testCase.want)
				}
			}
		})
	}
}
