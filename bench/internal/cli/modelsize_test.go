package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/servtuner/servtuner/bench/internal/spec"
)

func writeRequest(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "request.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestModelSizeAnswersAnUnreadableSourceWithItsReason(t *testing.T) {
	path := writeRequest(t, `{"model": "Qwen/Qwen3-8B", "source": {"kind": "pvc", "claim": "qwen-weights"}}`)
	result := run("model-size", "--input", path)
	if result.code != 0 {
		t.Fatalf("exit %d: %s", result.code, result.stderr)
	}
	var answer spec.ModelSizeResult
	if err := json.Unmarshal([]byte(result.stdout), &answer); err != nil {
		t.Fatal(err)
	}
	if answer.Readable || !strings.Contains(*answer.Reason, "qwen-weights") {
		t.Fatalf("answer %+v", answer)
	}
}

func TestModelSizeRefusesAnInvalidRequest(t *testing.T) {
	for name, body := range map[string]string{
		"inline token":         `{"model": "m", "source": {"kind": "hub"}, "hf_token": "hf_abc"}`,
		"tls against its url":  `{"model": "org/m", "source": {"kind": "mirror", "endpoint": "https://mirror.example", "tls": false}}`,
		"mirror with no tls":   `{"model": "org/m", "source": {"kind": "mirror", "endpoint": "https://mirror.example"}}`,
		"hub with an endpoint": `{"model": "org/m", "source": {"kind": "hub", "endpoint": "https://huggingface.co", "tls": true}}`,
	} {
		t.Run(name, func(t *testing.T) {
			if result := run("model-size", "--input", writeRequest(t, body)); result.code != ExitInvalidSpec {
				t.Fatalf("exit %d, want %d: %s", result.code, ExitInvalidSpec, result.stdout)
			}
		})
	}
}
