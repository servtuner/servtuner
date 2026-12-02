package pipeline

import (
	"slices"
	"testing"

	"github.com/servtuner/servtuner/bench/internal/spec"
)

// TestVLLMRunsProbeForLMCache: whether a vLLM uses LMCache shows only in its
// series, so every vllm run probes the lmcache catalog as optional, and other
// target types do not.
func TestVLLMRunsProbeForLMCache(t *testing.T) {
	for targetType, want := range map[spec.TargetType]bool{
		spec.TargetTypeVllm:             true,
		spec.TargetTypeSglang:           false,
		spec.TargetTypeOpenaiCompatible: false,
	} {
		r := &run{runSpec: spec.RunSpec{Target: spec.Target{Type: targetType}}}
		required, optional, err := r.catalogNames()
		if err != nil {
			t.Fatal(err)
		}
		if got := slices.Contains(optional, spec.CatalogNameLmcache); got != want {
			t.Errorf("%s: lmcache optional %v, want %v", targetType, got, want)
		}
		if slices.Contains(required, spec.CatalogNameLmcache) {
			t.Errorf("%s: lmcache must never be required", targetType)
		}
	}
}
