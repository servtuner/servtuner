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

func mustExperiment(t *testing.T, input []Run, objective spec.ObjectiveName) spec.Comparison {
	t.Helper()
	return mustCompareWith(t, CompareExperiment, input, objective)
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
// varies.
func TestKVOffloadIsTheVariedDimension(t *testing.T) {
	result := mustExperiment(t, []Run{plainRun("A", 100), lmcacheRun("B", 140, 20, 256)}, "")
	if !result.Comparability.IsComparable || len(result.Configurations) != 2 {
		t.Fatalf("comparability %+v, configurations %+v", result.Comparability, result.Configurations)
	}
	if !slices.Equal(result.VariedKnobs, []string{KVOffloadKnob}) {
		t.Errorf("varied knobs %v, want [kv_offload]", result.VariedKnobs)
	}
	if knobs := configurationOf(t, result, "A").Knobs; knobs[KVOffloadKnob] != kvOffloadNone || len(knobs) != 1 {
		t.Errorf("without LMCache: %v", knobs)
	}
	if knobs := configurationOf(t, result, "B").Knobs; knobs[KVOffloadKnob] != "lmcache" || len(knobs) != 1 {
		t.Errorf("with LMCache: %v", knobs)
	}
}

// TestLMCacheSettingsSeparateConfigurations: two LMCache memory tiers are two
// configurations, though the RunSpecs declared no knobs; the same settings
// are repeats; storage tiers vary as text.
func TestLMCacheSettingsSeparateConfigurations(t *testing.T) {
	result := mustExperiment(t, []Run{lmcacheRun("A", 100, 10, 256), lmcacheRun("B", 120, 20, 256), lmcacheRun("C", 122, 20, 256)}, "")
	if len(result.Configurations) != 2 || !slices.Equal(result.VariedKnobs, []string{kvOffloadMemoryTierKnob}) {
		t.Errorf("configurations %+v, varied %v", result.Configurations, result.VariedKnobs)
	}
	if runs := configurationOf(t, result, "B").RunIds; !slices.Equal(runs, []string{"B", "C"}) {
		t.Errorf("repeats %v", runs)
	}
	if tier := configurationOf(t, result, "A").Knobs[kvOffloadMemoryTierKnob]; tier != 10.0 {
		t.Errorf("tier %v", tier)
	}
	disk := lmcacheRun("D", 120, 20, 256)
	disk.KVOffload.Server.StorageTiers = []string{"LocalDisk"}
	result = mustExperiment(t, []Run{lmcacheRun("A", 100, 20, 256), disk}, "")
	if !slices.Equal(result.VariedKnobs, []string{kvOffloadStorageKnob}) || configurationOf(t, result, "D").Knobs[kvOffloadStorageKnob] != "LocalDisk" {
		t.Errorf("storage tiers: varied %v, %+v", result.VariedKnobs, result.Configurations)
	}
}

// TestAnUnreadFrontendNeverSplitsRepeats: a run whose LMCache frontend was not
// read, or that only named it in its RunSpec, is unknown, not different, so
// it stays a repeat of runs whose frontend reported settings.
func TestAnUnreadFrontendNeverSplitsRepeats(t *testing.T) {
	named := plainRun("C", 104)
	named.Spec.Target.KvOffload = &spec.KvOffload{Type: spec.KvOffloadTypeLmcache}
	result := mustExperiment(t, []Run{lmcacheRun("A", 100, 20, 256), lmcacheRun("B", 102, 0, 0), named}, "")
	if len(result.Configurations) != 1 || len(result.VariedKnobs) != 0 {
		t.Errorf("configurations %+v, varied %v", result.Configurations, result.VariedKnobs)
	}
}

// TestAnUnreadRunAmongDifferentSettingsIsExcluded: when the LMCache runs
// that reported a setting differ, a run that did not report it may repeat
// either, so it takes no part and says why.
func TestAnUnreadRunAmongDifferentSettingsIsExcluded(t *testing.T) {
	result := mustExperiment(t, []Run{lmcacheRun("A", 100, 5, 256), lmcacheRun("B", 120, 10, 256), lmcacheRun("C", 110, 0, 0), plainRun("D", 90)}, "")
	if len(result.ExcludedRuns) != 1 || result.ExcludedRuns[0].RunId != "C" {
		t.Fatalf("excluded %+v", result.ExcludedRuns)
	}
	if len(result.Configurations) != 3 || !slices.Equal(result.VariedKnobs, []string{KVOffloadKnob, kvOffloadMemoryTierKnob}) {
		t.Errorf("configurations %+v, varied %v", result.Configurations, result.VariedKnobs)
	}
}

// TestADeclaredLMCacheKnobKeepsAnUnreadRun: a run whose frontend was not read
// but whose RunSpec declared the memory tier as a knob is known by it: it is
// compared, not excluded.
func TestADeclaredLMCacheKnobKeepsAnUnreadRun(t *testing.T) {
	declared := lmcacheRun("C", 110, 0, 0)
	declared.Spec.Knobs = spec.RunSpecKnobs{kvOffloadMemoryTierKnob: 10.0}
	result := mustExperiment(t, []Run{lmcacheRun("A", 100, 5, 256), lmcacheRun("B", 120, 10, 256), declared}, "")
	if len(result.ExcludedRuns) != 0 {
		t.Fatalf("excluded %+v", result.ExcludedRuns)
	}
	if knobs := configurationOf(t, result, "C").Knobs; knobs[kvOffloadMemoryTierKnob] != 10.0 {
		t.Errorf("C's knobs %v, want the declared memory tier", knobs)
	}
}

// TestOtherLayersDoNotHideLMCacheSettings: a layer that is not LMCache has no
// LMCache settings, which is not an unknown setting.
func TestOtherLayersDoNotHideLMCacheSettings(t *testing.T) {
	inProcess := plainRun("C", 90)
	inProcess.KVOffload = &spec.KvOffloadInfo{Type: spec.KvOffloadKindInProcess}
	result := mustExperiment(t, []Run{lmcacheRun("A", 100, 5, 256), lmcacheRun("B", 120, 10, 256), inProcess}, "")
	if len(result.Configurations) != 3 || len(result.ExcludedRuns) != 0 {
		t.Errorf("configurations %+v, excluded %+v", result.Configurations, result.ExcludedRuns)
	}
	if knobs := configurationOf(t, result, "C").Knobs; knobs[KVOffloadKnob] != "in_process" || len(knobs) != 1 {
		t.Errorf("in process: %v", knobs)
	}
}

// TestTheTuningLoopsComparisonHasNoPseudoKnobs: Compare groups by declared
// knobs only, as the tuning loop's configurations are.
func TestTheTuningLoopsComparisonHasNoPseudoKnobs(t *testing.T) {
	result := mustCompare(t, []Run{plainRun("A", 100), lmcacheRun("B", 140, 20, 256)}, "")
	if len(result.Configurations) != 1 || len(result.VariedKnobs) != 0 {
		t.Errorf("configurations %+v, varied %v", result.Configurations, result.VariedKnobs)
	}
}

// TestADeclaredKnobKeepsItsValue: a knob the RunSpec declared is not replaced
// by what the frontend reported.
func TestADeclaredKnobKeepsItsValue(t *testing.T) {
	declared := lmcacheRun("A", 100, 20, 256)
	declared.Spec.Knobs = spec.RunSpecKnobs{kvOffloadMemoryTierKnob: 19.5}
	result := mustExperiment(t, []Run{declared, lmcacheRun("B", 120, 10, 256)}, "")
	if tier := configurationOf(t, result, "A").Knobs[kvOffloadMemoryTierKnob]; tier != 19.5 {
		t.Errorf("declared tier replaced: %v", tier)
	}
	if tier := configurationOf(t, result, "B").Knobs[kvOffloadMemoryTierKnob]; tier != 10.0 {
		t.Errorf("reported tier: %v", tier)
	}
}

// TestTheSameLayerEverywhereAddsNoKnob: runs that all have the same LMCache,
// or none, keep their declared knobs exactly (tuning matches configurations
// by them).
func TestTheSameLayerEverywhereAddsNoKnob(t *testing.T) {
	for name, input := range map[string][]Run{
		"none":         {plainRun("A", 100), plainRun("B", 140)},
		"same LMCache": {lmcacheRun("A", 100, 20, 256), lmcacheRun("B", 140, 20, 256)},
	} {
		result := mustExperiment(t, input, "")
		for _, configuration := range result.Configurations {
			if len(configuration.Knobs) != 0 {
				t.Errorf("%s: pseudo-knobs added: %v", name, configuration.Knobs)
			}
		}
	}
}

// TestAColdStartIsNotComparedWithAPrimedRun: on a workload that reuses KV
// cache (shared prefixes or conversations), a run bench primed beside one it
// did not (load.prime off, or a sharded run, which does not prime) is not
// comparable. Two unprimed runs are, and so are runs without reuse.
func TestAColdStartIsNotComparedWithAPrimedRun(t *testing.T) {
	shards := 2
	sharing := func(run Run, prime spec.LoadPrime, sharded bool) Run {
		run.Spec.Workload.Dataset = &spec.Dataset{SharedPrefix: &spec.SharedPrefix{Tokens: 1536, Groups: 96}}
		run.Spec.Engine.Type = spec.EngineTypeLoadgen
		run.Spec.Load.Prime = prime
		if sharded {
			run.Spec.Engine.Shards = &shards
		}
		return run
	}
	for name, testCase := range map[string]struct {
		input      []Run
		comparable bool
	}{
		"primed beside load.prime off": {[]Run{sharing(plainRun("A", 100), spec.LoadPrimeAuto, false), sharing(lmcacheRun("B", 140, 20, 256), spec.LoadPrimeOff, false)}, false},
		"primed beside a sharded run":  {[]Run{sharing(plainRun("A", 100), spec.LoadPrimeAuto, false), sharing(lmcacheRun("B", 140, 20, 256), spec.LoadPrimeAuto, true)}, false},
		"two cold starts":              {[]Run{sharing(plainRun("A", 100), spec.LoadPrimeOff, false), sharing(lmcacheRun("B", 140, 20, 256), spec.LoadPrimeOff, false)}, true},
		"two primed runs":              {[]Run{sharing(plainRun("A", 100), spec.LoadPrimeAuto, false), sharing(lmcacheRun("B", 140, 20, 256), spec.LoadPrimeAuto, false)}, true},
	} {
		result := mustExperiment(t, testCase.input, "")
		if result.Comparability.IsComparable != testCase.comparable || hasIssue(result.Comparability, spec.ComparisonIssueCodePrimingDiffers) == testCase.comparable {
			t.Errorf("%s: %+v", name, result.Comparability)
		}
	}
	// What phases.json recorded wins over the RunSpec: a run from before
	// priming, or whose priming requests all failed, primed nothing.
	didNot := false
	unprimed := sharing(lmcacheRun("B", 140, 20, 256), spec.LoadPrimeAuto, false)
	unprimed.Primed = &didNot
	if result := mustExperiment(t, []Run{sharing(plainRun("A", 100), spec.LoadPrimeAuto, false), unprimed}, ""); !hasIssue(result.Comparability, spec.ComparisonIssueCodePrimingDiffers) {
		t.Errorf("recorded cold start: %+v", result.Comparability)
	}
	// Conversations are primed (one cycle) too.
	conversation := func(run Run, prime spec.LoadPrime) Run {
		run.Spec.Workload.Conversation = &spec.Conversation{Turns: 4}
		run.Spec.Engine.Type = spec.EngineTypeLoadgen
		run.Spec.Load.Prime = prime
		return run
	}
	if result := mustExperiment(t, []Run{conversation(plainRun("A", 100), spec.LoadPrimeAuto), conversation(plainRun("B", 140), spec.LoadPrimeOff)}, ""); !hasIssue(result.Comparability, spec.ComparisonIssueCodePrimingDiffers) {
		t.Errorf("conversations, primed beside cold: %+v", result.Comparability)
	}
	if result := mustExperiment(t, []Run{conversation(plainRun("A", 100), spec.LoadPrimeAuto), conversation(plainRun("B", 140), spec.LoadPrimeAuto)}, ""); !result.Comparability.IsComparable {
		t.Errorf("conversations, both primed: %+v", result.Comparability)
	}
	// A conversation run from before conversations were primed: its phases.json
	// has no prime record, so it is a cold start beside a new, primed one.
	old := conversation(plainRun("B", 140), spec.LoadPrimeAuto)
	old.Primed = &didNot
	if result := mustExperiment(t, []Run{conversation(plainRun("A", 100), spec.LoadPrimeAuto), old}, ""); !hasIssue(result.Comparability, spec.ComparisonIssueCodePrimingDiffers) {
		t.Errorf("an old conversation run beside a primed one: %+v", result.Comparability)
	}
	// Without reuse, priming changes nothing.
	if result := mustExperiment(t, []Run{plainRun("A", 100), plainRun("B", 140)}, ""); hasIssue(result.Comparability, spec.ComparisonIssueCodePrimingDiffers) {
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
