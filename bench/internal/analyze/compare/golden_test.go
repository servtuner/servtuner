package compare

import (
	"encoding/json"
	"flag"
	"path/filepath"
	"testing"

	"github.com/servtuner/servtuner/bench/internal/analyze/analyzetest"
	"github.com/servtuner/servtuner/bench/internal/spec"
)

var update = flag.Bool("update", false, "rewrite the expected comparisons under testdata/analysis/comparison")

// comparisonGoldens is where the expected comparisons live; the frontend reads
// them as fixtures.
const comparisonGoldens = "../../../testdata/analysis/comparison"

// sharingAPrefix gives a run a workload that reuses KV cache: a 1536-token
// prefix shared by each of 96 groups, as the other KV offload tests use.
func sharingAPrefix(run Run) Run {
	run.Spec.Workload.Dataset = &spec.Dataset{SharedPrefix: &spec.SharedPrefix{Tokens: 1536, Groups: 96}}
	return run
}

// pairedRequests numbers 100 requests (indices 0-99) whose times grow with
// their index, as requests of different shapes do, from ttft and e2e on this
// side; jitter seconds on every other request give the pairs a spread.
func pairedRequests(run Run, ttft, e2e, jitter float64) Run {
	return withRequests(run, indexRange(0, 100), func(index int64) (float64, float64) {
		shape := float64(index) / 100                       // up to a second a longer request adds
		noise := jitter * float64(index%2)                  // odd indices only
		return ttft + (shape+noise)/10, e2e + shape + noise // TTFT moves a tenth as much
	})
}

// TestKVOffloadComparisonGolden writes the comparisons the experiment page's
// KV offload section is tested against, and checks them byte for byte. After
// an intended change run
// `go test ./internal/analyze/compare -run Golden -update` and review the diff.
//
// kv-offload.json: baseline A (two runs without a layer), B (two runs with
// LMCache, 20 GiB: intervals from repeats, a paired difference, a plain
// SLO-max change) and C (one run with LMCache, 40 GiB and a disk tier: single
// runs, no response time split and unnumbered requests, so those parts are
// unavailable, and SLOs held at every stage, so its SLO-max change is a lower
// bound), on a shared prefix.
//
// kv-offload-no-reuse.json: one run without a layer against one with, on a
// workload that reuses nothing, LMCache slower; the baseline held its SLOs at
// every stage, so the SLO-max change is an upper bound.
//
// The times are sums of powers of two, so means and differences are exact and
// a part that did not change reads 0, not floating point's 1e-17.
func TestKVOffloadComparisonGolden(t *testing.T) {
	disk := lmcacheRun("C1", 150, 40, 256)
	disk.KVOffload.Server.StorageTiers = []string{"fs_native"}
	for name, input := range map[string][]Run{
		"kv-offload": {
			sharingAPrefix(pairedRequests(withSplit(plainRun("A1", 100), 1.0, 0.125, 0.5, 0.25), 0.5, 1.0, 0)),
			sharingAPrefix(pairedRequests(withSplit(plainRun("A2", 104), 1.125, 0.125, 0.625, 0.25), 0.625, 1.125, 0)),
			sharingAPrefix(pairedRequests(withSplit(lmcacheRun("B1", 140, 20, 256), 0.625, 0.125, 0.125, 0.25), 0.125, 0.625, 0.04)),
			sharingAPrefix(pairedRequests(withSplit(lmcacheRun("B2", 144, 20, 256), 0.75, 0.125, 0.25, 0.25), 0.25, 0.75, 0.04)),
			sharingAPrefix(censored(withE2E(disk, 0.5625))),
		},
		"kv-offload-no-reuse": {
			censored(withSplit(plainRun("A", 100), 1.0, 0.125, 0.5, 0.25)),
			withSplit(lmcacheRun("B", 90, 20, 256), 1.0625, 0.125, 0.5625, 0.25),
		},
	} {
		t.Run(name, func(t *testing.T) {
			encoded, err := json.Marshal(mustExperiment(t, input, ""))
			if err != nil {
				t.Fatal(err)
			}
			analyzetest.CompareGolden(t, encoded, filepath.Join(comparisonGoldens, name+".json"), *update)
		})
	}
}
