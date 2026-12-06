package analyzetest

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// CompareGolden compares a written document, compacted, with its expected
// copy, or rewrites the expected copy when update is set. Goldens are compact
// JSON with a final newline, so a diff of one shows only what changed.
func CompareGolden(t testing.TB, written []byte, expected string, update bool) {
	t.Helper()
	var compact bytes.Buffer
	if err := json.Compact(&compact, written); err != nil {
		t.Fatal(err)
	}
	compact.WriteByte('\n')
	if update {
		if err := os.MkdirAll(filepath.Dir(expected), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(expected, compact.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(expected)
	if err != nil {
		t.Fatalf("no expected file (run with -update): %v", err)
	}
	if !bytes.Equal(want, compact.Bytes()) {
		t.Errorf("the result differs from %s; review and run with -update if intended", expected)
	}
}
