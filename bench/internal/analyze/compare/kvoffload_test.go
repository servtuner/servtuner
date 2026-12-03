package compare

import (
	"slices"
	"testing"

	"github.com/servtuner/servtuner/bench/internal/spec"
)

// lmcacheRun is a vLLM run whose snapshot found LMCache with a 20 GiB memory
// tier and 256-token chunks; tier and chunk 0 leave the server unread.
func lmcacheRun(id string, sloMax float64, tierGiB, chunk int) Run {
	run := serverFixture(id, spec.TargetTypeVllm, sloMax).run()
	run.KVOffload = &spec.KvOffloadInfo{Type: spec.KvOffloadKindLmcache}
	if tierGiB > 0 {
		run.KVOffload.Server = &spec.KvOffloadServer{
			MemoryTier: &spec.KvOffloadMemoryTier{CapacityBytes: tierGiB * gibibyte}, ChunkSizeTokens: &chunk,
		}
	}
	return run
}

func plainRun(id string, sloMax float64) Run {
	return serverFixture(id, spec.TargetTypeVllm, sloMax).run()
}

func configurationOf(t *testing.T, result spec.Comparison, runID string) spec.KnobConfiguration {
	t.Helper()
	for _, configuration := range result.Configurations {
		if slices.Contains(configuration.RunIds, runID) {
			return configuration
		}
	}
	t.Fatalf("no configuration holds %s", runID)
	return spec.KnobConfiguration{}
}

// TestKVOffloadIsTheVariedDimension: a run with LMCache against one without,
// on the same workload, model and GPU, is comparable, and KV offload is what
// varies, with LMCache's settings beside it.
func TestKVOffloadIsTheVariedDimension(t *testing.T) {
	result := mustCompare(t, []Run{plainRun("A", 100), lmcacheRun("B", 140, 20, 256)}, "")
	if !result.Comparability.IsComparable || len(result.Configurations) != 2 {
		t.Fatalf("comparability %+v, configurations %+v", result.Comparability, result.Configurations)
	}
	want := []string{KVOffloadKnob, kvOffloadChunkKnob, kvOffloadMemoryTierKnob} // sorted
	if !slices.Equal(result.VariedKnobs, want) {
		t.Errorf("varied knobs %v, want %v", result.VariedKnobs, want)
	}
	if knobs := configurationOf(t, result, "A").Knobs; knobs[KVOffloadKnob] != kvOffloadNone || len(knobs) != 1 {
		t.Errorf("without LMCache: %v", knobs)
	}
	knobs := configurationOf(t, result, "B").Knobs
	if knobs[KVOffloadKnob] != "lmcache" || knobs[kvOffloadMemoryTierKnob] != 20.0 || knobs[kvOffloadChunkKnob] != 256.0 {
		t.Errorf("with LMCache: %v", knobs)
	}
}

// TestLMCacheSettingsSeparateConfigurations: two LMCache memory tiers are two
// configurations, though the RunSpecs declared no knobs; the same settings
// are repeats.
func TestLMCacheSettingsSeparateConfigurations(t *testing.T) {
	result := mustCompare(t, []Run{lmcacheRun("A", 100, 10, 256), lmcacheRun("B", 120, 20, 256), lmcacheRun("C", 122, 20, 256)}, "")
	if len(result.Configurations) != 2 || !slices.Equal(result.VariedKnobs, []string{kvOffloadMemoryTierKnob}) {
		t.Errorf("configurations %+v, varied %v", result.Configurations, result.VariedKnobs)
	}
	if runs := configurationOf(t, result, "B").RunIds; !slices.Equal(runs, []string{"B", "C"}) {
		t.Errorf("repeats %v", runs)
	}
}

// TestADeclaredKnobKeepsItsValue: a knob the RunSpec declared is not replaced
// by what the frontend reported; a frontend that was not read adds only
// kv_offload; a RunSpec naming the frontend without a snapshot still counts.
func TestADeclaredKnobKeepsItsValue(t *testing.T) {
	declared := lmcacheRun("A", 100, 20, 256)
	declared.Spec.Knobs = spec.RunSpecKnobs{kvOffloadMemoryTierKnob: 19.5}
	unread := lmcacheRun("B", 100, 0, 0)
	named := plainRun("C", 100)
	named.Spec.Target.KvOffload = &spec.KvOffload{Type: spec.KvOffloadTypeLmcache}
	result := mustCompare(t, []Run{declared, unread, named}, "")
	if tier := configurationOf(t, result, "A").Knobs[kvOffloadMemoryTierKnob]; tier != 19.5 {
		t.Errorf("declared tier replaced: %v", tier)
	}
	for _, id := range []string{"B", "C"} {
		if knobs := configurationOf(t, result, id).Knobs; knobs[KVOffloadKnob] != "lmcache" || len(knobs) != 1 {
			t.Errorf("%s: %v", id, knobs)
		}
	}
}

// TestNoKVOffloadLeavesComparisonsUnchanged: without a KV offload layer in any
// run, no pseudo-knob is added.
func TestNoKVOffloadLeavesComparisonsUnchanged(t *testing.T) {
	result := mustCompare(t, []Run{plainRun("A", 100), plainRun("B", 140)}, "")
	for _, configuration := range result.Configurations {
		if _, ok := configuration.Knobs[KVOffloadKnob]; ok {
			t.Errorf("kv_offload added without KV offload: %v", configuration.Knobs)
		}
	}
}

// TestAColdStartIsNotComparedWithAPrimedRun: on a workload that reuses KV
// cache, a cold start beside a primed run is not comparable; without reuse,
// priming changes nothing.
func TestAColdStartIsNotComparedWithAPrimedRun(t *testing.T) {
	reusing := func(run Run, prime spec.LoadPrime) Run {
		run.Spec.Workload.Dataset = &spec.Dataset{SharedPrefix: &spec.SharedPrefix{Tokens: 1536, Groups: 96}}
		run.Spec.Load.Prime = prime
		return run
	}
	result := mustCompare(t, []Run{reusing(plainRun("A", 100), spec.LoadPrimeAuto), reusing(lmcacheRun("B", 140, 20, 256), spec.LoadPrimeOff)}, "")
	if result.Comparability.IsComparable || !hasIssue(result.Comparability, spec.ComparisonIssueCodePrimingDiffers) {
		t.Errorf("cold against primed: %+v", result.Comparability)
	}
	result = mustCompare(t, []Run{reusing(plainRun("A", 100), spec.LoadPrimeOff), reusing(lmcacheRun("B", 140, 20, 256), spec.LoadPrimeOff)}, "")
	if !result.Comparability.IsComparable {
		t.Errorf("two cold starts: %+v", result.Comparability)
	}
	noReuse := plainRun("B", 140)
	noReuse.Spec.Load.Prime = spec.LoadPrimeOff
	if result := mustCompare(t, []Run{plainRun("A", 100), noReuse}, ""); !result.Comparability.IsComparable {
		t.Errorf("no reuse: %+v", result.Comparability)
	}
}

// TestSnapshotKVOffloadPrefersAReadFrontend: the workload whose LMCache
// frontend was read wins.
func TestSnapshotKVOffloadPrefersAReadFrontend(t *testing.T) {
	unread := &spec.KvOffloadInfo{Type: spec.KvOffloadKindLmcache}
	read := &spec.KvOffloadInfo{Type: spec.KvOffloadKindLmcache, Server: &spec.KvOffloadServer{}}
	snapshot := &spec.TargetSnapshot{Workloads: []spec.Workload_2{
		{}, {TargetInfo: &spec.TargetInfo{KvOffload: unread}}, {TargetInfo: &spec.TargetInfo{KvOffload: read}},
	}}
	if got := SnapshotKVOffload(snapshot); got != read {
		t.Errorf("got %+v", got)
	}
	if SnapshotKVOffload(nil) != nil || SnapshotKVOffload(&spec.TargetSnapshot{}) != nil {
		t.Error("no snapshot or no layer gave one")
	}
}
