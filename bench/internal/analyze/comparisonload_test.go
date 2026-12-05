package analyze_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/servtuner/servtuner/bench/internal/analyze"
	"github.com/servtuner/servtuner/bench/internal/bundle"
	"github.com/servtuner/servtuner/bench/internal/engine"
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

// TestAFailedRequestHasNoLatency: a request that failed after its first token
// gives a comparison neither its TTFT nor its end-to-end time, as the stage's
// statistics count neither; its index stays, and a success keeps both.
func TestAFailedRequestHasNoLatency(t *testing.T) {
	ttft, index, class := 0.2, int64(7), "upstream_error"
	failed := analyze.ComparisonRequest(engine.RequestRow{RequestIndex: &index, TTFTSeconds: &ttft, E2ESeconds: 1, Status: 500, Error: &class})
	if failed.TTFT != nil || failed.E2E != nil || failed.Index == nil || *failed.Index != 7 {
		t.Errorf("failed: %+v", failed)
	}
	ok := analyze.ComparisonRequest(engine.RequestRow{RequestIndex: &index, TTFTSeconds: &ttft, E2ESeconds: 1, Status: 200})
	if ok.TTFT == nil || *ok.TTFT != 0.2 || ok.E2E == nil || *ok.E2E != 1 {
		t.Errorf("succeeded: %+v", ok)
	}
}
