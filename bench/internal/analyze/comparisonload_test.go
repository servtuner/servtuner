package analyze_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/servtuner/servtuner/bench/internal/analyze"
	"github.com/servtuner/servtuner/bench/internal/bundle"
	"github.com/servtuner/servtuner/bench/internal/spec"
)

// TestLoadComparisonRunReadsTheKVOffloadLayer: the snapshot's KV offload layer
// reaches the comparison; a snapshot that cannot be read leaves it unset and
// never fails the load.
func TestLoadComparisonRunReadsTheKVOffloadLayer(t *testing.T) {
	_, dir := analyzeGolden(t, "kv-offload-token-sources")
	run, err := analyze.LoadComparisonRun(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if run.KVOffload == nil || run.KVOffload.Type != spec.KvOffloadKindLmcache {
		t.Fatalf("KV offload %+v", run.KVOffload)
	}
	if run.Primed == nil {
		t.Error("phases.json was not read for priming")
	}
	if err := os.WriteFile(filepath.Join(dir, bundle.SnapshotPreJSON), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	run, err = analyze.LoadComparisonRun(context.Background(), dir)
	if err != nil || run.KVOffload != nil {
		t.Errorf("an unreadable snapshot: %+v, %v", run.KVOffload, err)
	}
}
