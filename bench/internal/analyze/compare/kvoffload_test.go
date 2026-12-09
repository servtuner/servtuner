package compare

import (
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/servtuner/servtuner/bench/internal/analyze/aggregate"
	"github.com/servtuner/servtuner/bench/internal/spec"
	"github.com/servtuner/servtuner/bench/internal/target"
)

// lmcacheRun is a vLLM run whose snapshot found LMCache with a 20 GiB memory
// tier and 256-token chunks; tier and chunk 0 leave the server unread.
func lmcacheRun(id string, sloMax float64, tierGiB, chunk int) Run {
	run := serverFixture(id, spec.TargetTypeVllm, sloMax).run()
	run.KVOffload = &spec.KvOffloadInfo{Type: spec.KvOffloadKindLmcache}
	if tierGiB > 0 {
		run.KVOffload.Server = &spec.KvOffloadServer{
			MemoryTier: &spec.KvOffloadMemoryTier{CapacityBytes: tierGiB * target.LMCacheSizeBytesPerGB}, ChunkSizeTokens: &chunk,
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

// TestLMCachePlacementSeparatesConfigurations: the same LMCache in vLLM's
// container and in a sidecar is two configurations, the placement read from
// the snapshot or, without one, stated by the RunSpec; an LMCache run that
// says neither may repeat either, so it is excluded.
func TestLMCachePlacementSeparatesConfigurations(t *testing.T) {
	sidecar := lmcacheRun("A", 100, 20, 256)
	found := spec.KvOffloadPlacementSidecar
	sidecar.KVOffload.Placement = &found
	stated := lmcacheRun("B", 120, 20, 256)
	container := spec.KvOffloadPlacementContainer
	stated.Spec.Target.KvOffload = &spec.KvOffload{Type: spec.KvOffloadTypeLmcache, Placement: &container}
	result := mustExperiment(t, []Run{sidecar, stated, lmcacheRun("C", 110, 20, 256)}, "")
	if len(result.Configurations) != 2 || !slices.Equal(result.VariedKnobs, []string{kvOffloadPlacementKnob}) {
		t.Fatalf("configurations %+v, varied %v", result.Configurations, result.VariedKnobs)
	}
	if placement := configurationOf(t, result, "A").Knobs[kvOffloadPlacementKnob]; placement != "sidecar" {
		t.Errorf("A's placement %v", placement)
	}
	if placement := configurationOf(t, result, "B").Knobs[kvOffloadPlacementKnob]; placement != "container" {
		t.Errorf("B's placement %v", placement)
	}
	if len(result.ExcludedRuns) != 1 || result.ExcludedRuns[0].RunId != "C" {
		t.Errorf("excluded %+v", result.ExcludedRuns)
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

// withE2E gives a run a client mean end-to-end time at its top stage, the
// reference stage of runs with two valid stages.
func withE2E(run Run, e2e float64) Run {
	run.Analysis.Stages[len(run.Analysis.Stages)-1].E2E = &spec.LatencySummary{MeanSeconds: &e2e}
	return run
}

// withSplit gives a run that mean and a response time split at its top stage;
// other is what the parts leave.
func withSplit(run Run, e2e, queue, prefill, decode float64) Run {
	run = withE2E(run, e2e)
	top := len(run.Analysis.Stages) - 1
	run.Analysis.Stages[top].ResponseTimeSplit = &spec.ResponseTimeSplit{
		E2EMeanSeconds: e2e, QueueMeanSeconds: queue, PrefillMeanSeconds: prefill, DecodeMeanSeconds: decode,
		OtherMeanSeconds: e2e - queue - prefill - decode,
	}
	return run
}

func changeOf(t *testing.T, result spec.Comparison, runID string) spec.KvOffloadChange {
	t.Helper()
	id := configurationOf(t, result, runID).Id
	for _, change := range result.KvOffloadChanges {
		if change.ConfigurationId == id {
			return change
		}
	}
	t.Fatalf("no KV offload change for %s's configuration in %+v", runID, result.KvOffloadChanges)
	return spec.KvOffloadChange{}
}

// TestKVOffloadChangeSplitsTheEndToEndChange: two repeats with LMCache against
// two without. End to end fell 0.4s, all of it prefill; each side's spread of
// 0.0707 gives a standard error of 0.0707 with Welch's 2 degrees of freedom
// (t 4.303), so the interval is -0.4 +/- 0.304.
func TestKVOffloadChangeSplitsTheEndToEndChange(t *testing.T) {
	result := mustExperiment(t, []Run{
		withSplit(plainRun("A1", 100), 1.0, 0.1, 0.5, 0.3), withSplit(plainRun("A2", 100), 1.1, 0.1, 0.6, 0.3),
		withSplit(lmcacheRun("B1", 140, 20, 256), 0.6, 0.1, 0.1, 0.3), withSplit(lmcacheRun("B2", 140, 20, 256), 0.7, 0.1, 0.2, 0.3),
	}, "")
	if len(result.KvOffloadChanges) != 1 {
		t.Fatalf("changes %+v, want one", result.KvOffloadChanges)
	}
	change := changeOf(t, result, "B1")
	if change.BaselineConfigurationId != configurationOf(t, result, "A1").Id {
		t.Errorf("baseline %s, want A's configuration", change.BaselineConfigurationId)
	}
	for name, part := range map[string]struct {
		got        spec.ChangeInterval
		value, low float64
	}{
		"e2e":     {change.E2E, -0.4, -0.4 - 4.303*math.Sqrt(0.005)},
		"prefill": {change.Prefill, -0.4, -0.4 - 4.303*math.Sqrt(0.005)},
		"queue":   {change.Queue, 0, 0},
		"decode":  {change.Decode, 0, 0},
		"other":   {change.Other, 0, 0},
	} {
		got := part.got
		if got.Value == nil || math.Abs(*got.Value-part.value) > 1e-9 || got.Method == nil || *got.Method != spec.IntervalMethodRepeats ||
			got.CiLow == nil || math.Abs(*got.CiLow-part.low) > 1e-9 || got.Samples != 2 || got.BaselineSamples != 2 {
			t.Errorf("%s: %+v (value %v, ci_low %v), want %v from %v", name, got, deref(got.Value), deref(got.CiLow), part.value, part.low)
		}
	}
}

func derefInt(value *int) any {
	if value == nil {
		return nil
	}
	return *value
}

func deref(value *float64) any {
	if value == nil {
		return nil
	}
	return *value
}

// TestEachLMCacheConfigurationHasTheSameBaseline: two memory tiers are two
// configurations, each against the run without a layer; single runs have no
// interval.
func TestEachLMCacheConfigurationHasTheSameBaseline(t *testing.T) {
	result := mustExperiment(t, []Run{
		withSplit(plainRun("A", 100), 1.0, 0.1, 0.5, 0.3),
		withSplit(lmcacheRun("B", 140, 20, 256), 0.8, 0.1, 0.3, 0.3),
		withSplit(lmcacheRun("C", 150, 40, 256), 0.7, 0.1, 0.2, 0.3),
	}, "")
	if len(result.KvOffloadChanges) != 2 {
		t.Fatalf("changes %+v, want two", result.KvOffloadChanges)
	}
	baseline := configurationOf(t, result, "A").Id
	for runID, want := range map[string]float64{"B": -0.2, "C": -0.3} {
		change := changeOf(t, result, runID)
		if change.BaselineConfigurationId != baseline || change.E2E.Value == nil || math.Abs(*change.E2E.Value-want) > 1e-9 ||
			*change.E2E.Method != spec.IntervalMethodSingleSample || change.E2E.CiLow != nil {
			t.Errorf("%s: %+v, want %v against %s with no interval", runID, change, want, baseline)
		}
	}
}

// TestKVOffloadChangeNeedsEverySplit: a run without a split at the reference
// stage makes the server's parts unavailable, naming it, while end to end,
// the client's, stays; a comparison without a layer that varies, or that is
// not comparable, has no changes.
func TestKVOffloadChangeNeedsEverySplit(t *testing.T) {
	result := mustExperiment(t, []Run{withSplit(plainRun("A", 100), 1.0, 0.1, 0.5, 0.3), withE2E(lmcacheRun("B", 140, 20, 256), 0.8)}, "")
	change := changeOf(t, result, "B")
	if change.Prefill.Value != nil || change.Prefill.UnavailableReason == nil || !strings.Contains(*change.Prefill.UnavailableReason, "run B: no response time split") {
		t.Errorf("prefill %+v, want unavailable for run B", change.Prefill)
	}
	if change.E2E.Value == nil || math.Abs(*change.E2E.Value+0.2) > 1e-9 {
		t.Errorf("e2e %+v, want -0.2 from the client's means", change.E2E)
	}
	same := mustExperiment(t, []Run{withSplit(lmcacheRun("A", 100, 20, 256), 1.0, 0.1, 0.5, 0.3), withSplit(lmcacheRun("B", 140, 20, 128), 0.8, 0.1, 0.3, 0.3)}, "")
	if same.KvOffloadChanges != nil {
		t.Errorf("no baseline: %+v", same.KvOffloadChanges)
	}
	other := plainRun("A", 100)
	other.Model.Identity.WorkloadHash = "sha256:other"
	if result := mustExperiment(t, []Run{withSplit(other, 1.0, 0.1, 0.5, 0.3), withSplit(lmcacheRun("B", 140, 20, 256), 0.8, 0.1, 0.3, 0.3)}, ""); result.Comparability.IsComparable || result.KvOffloadChanges != nil {
		t.Errorf("not comparable: %+v, changes %+v", result.Comparability, result.KvOffloadChanges)
	}
}

// TestWelchWithUnequalSpreads: three runs spread 0.1 against three spread 0.2
// give a standard error of sqrt(0.01/3 + 0.04/3) and 2.94 Welch degrees of
// freedom, rounded down to 2 (t 4.303).
func TestWelchWithUnequalSpreads(t *testing.T) {
	change := welchChange(spec.ChangeInterval{}, []float64{0.5, 0.6, 0.7}, []float64{0.9, 1.1, 1.3})
	half := 4.303 * math.Sqrt(0.01/3+0.04/3)
	if change.Value == nil || math.Abs(*change.Value+0.5) > 1e-9 || change.CiLow == nil || math.Abs(*change.CiLow-(-0.5-half)) > 1e-9 ||
		math.Abs(*change.CiHigh-(-0.5+half)) > 1e-9 {
		t.Errorf("%v [%v, %v], want -0.5 +/- %v", deref(change.Value), deref(change.CiLow), deref(change.CiHigh), half)
	}
	if flat := welchChange(spec.ChangeInterval{}, []float64{1, 1}, []float64{2, 2}); *flat.CiLow != -1 || *flat.CiHigh != -1 {
		t.Errorf("no spread: [%v, %v], want the difference itself", *flat.CiLow, *flat.CiHigh)
	}
}

// TestBaselinesThatDifferOnlyInALayerKnobPool: a declared lmcache.* knob does
// nothing without a layer, so two such configurations are one baseline with
// both runs, under the first one's id.
func TestBaselinesThatDifferOnlyInALayerKnobPool(t *testing.T) {
	first, second := plainRun("A1", 100), plainRun("A2", 100)
	first.Spec.Knobs = spec.RunSpecKnobs{kvOffloadMemoryTierKnob: 10.0}
	second.Spec.Knobs = spec.RunSpecKnobs{kvOffloadMemoryTierKnob: 20.0}
	result := mustExperiment(t, []Run{withSplit(first, 1.0, 0.1, 0.5, 0.3), withSplit(second, 1.2, 0.1, 0.7, 0.3), withSplit(lmcacheRun("B", 140, 20, 256), 0.8, 0.1, 0.3, 0.3)}, "")
	change := changeOf(t, result, "B")
	if change.BaselineConfigurationId != configurationOf(t, result, "A1").Id || change.E2E.BaselineSamples != 2 || math.Abs(*change.E2E.Value+0.3) > 1e-9 {
		t.Errorf("%+v (e2e %v), want both A runs as one baseline, -0.3", change, deref(change.E2E.Value))
	}
}

// withRequests gives a run numbered requests at every stage: one per index,
// with the TTFT and end-to-end time latency gives it (an end-to-end time of 0
// is a failed request, which has neither).
func withRequests(run Run, indices []int64, latency func(index int64) (ttft, e2e float64)) Run {
	run.Requests = func(int) ([]Request, error) {
		requests := make([]Request, len(indices))
		for i, index := range indices {
			ttft, e2e := latency(index)
			requests[i] = Request{Index: &index}
			if e2e > 0 { // a failed request has no latency at all
				requests[i].TTFT, requests[i].E2E = &ttft, &e2e
			}
		}
		return requests, nil
	}
	return run
}

func indexRange(from, to int64) []int64 {
	var indices []int64
	for index := from; index < to; index++ {
		indices = append(indices, index)
	}
	return indices
}

// TestPairedDifferenceLeavesOutTheRequestsSpread: requests whose end-to-end
// times spread from 1s to 11s by shape, 0.2s faster with LMCache give or take
// 0.01s, pair to -0.2 with an interval far tighter than that spread.
func TestPairedDifferenceLeavesOutTheRequestsSpread(t *testing.T) {
	shape := func(index int64) float64 { return 1 + float64(index)/10 }
	jitter := func(index int64) float64 { return 0.01 * float64(1-2*(index%2)) }
	result := mustExperiment(t, []Run{
		withRequests(withSplit(plainRun("A", 100), 1.0, 0.1, 0.5, 0.3), indexRange(0, 100), func(i int64) (float64, float64) { return 0.5, shape(i) }),
		withRequests(withSplit(lmcacheRun("B", 140, 20, 256), 0.8, 0.1, 0.3, 0.3), indexRange(0, 100), func(i int64) (float64, float64) {
			return 0.3, shape(i) - 0.2 + jitter(i)
		}),
	}, "")
	e2e := changeOf(t, result, "B").PairedE2E
	if e2e.Pairs != 100 || e2e.Batches == nil || *e2e.Batches != aggregate.MeanBatches || e2e.Value == nil || math.Abs(*e2e.Value+0.2) > 1e-9 || *e2e.CiHigh-*e2e.CiLow > 0.01 {
		t.Errorf("paired e2e %+v (value %v [%v, %v]), want -0.2 over 100 pairs, within 0.01", e2e, deref(e2e.Value), deref(e2e.CiLow), deref(e2e.CiHigh))
	}
	if ttft := changeOf(t, result, "B").PairedTtft; ttft.Value == nil || math.Abs(*ttft.Value+0.2) > 1e-9 || *ttft.CiHigh-*ttft.CiLow > 1e-9 {
		t.Errorf("paired ttft %+v, want -0.2 with no spread", ttft)
	}
}

// Simulated paired differences for the batch means tests: replications of
// stages of requests, each difference's true mean 0.
const (
	simulatedStages   = 500  // replications: enough for coverage to within about 0.01
	simulatedRequests = 2000 // requests a stage, about a 20 s stage at 100 RPS
)

// differenceSeries is an AR(1) series of differences with lag-1
// autocorrelation phi and unit variance, from its stationary distribution:
// neighbouring requests that share the server's queues, or independent ones
// at phi 0.
func differenceSeries(random *rand.Rand, phi float64) []float64 {
	series := make([]float64, simulatedRequests)
	series[0] = random.NormFloat64()
	for i := 1; i < len(series); i++ {
		series[i] = phi*series[i-1] + math.Sqrt(1-phi*phi)*random.NormFloat64()
	}
	return series
}

// TestBatchMeansHoldUnderAutocorrelation: with lag-1 autocorrelation 0.8, as
// neighbouring requests under load have, batch means cover the true change
// about 95% of the time, where an interval that takes the requests as
// independent covers it about half the time.
func TestBatchMeansHoldUnderAutocorrelation(t *testing.T) {
	random := rand.New(rand.NewPCG(413, 1)) // seeded, so the coverage is the same every run
	var batched, naive int
	for range simulatedStages {
		differences := differenceSeries(random, 0.8)
		interval := batchMeansInterval(differences)
		if *interval.CiLow <= 0 && 0 <= *interval.CiHigh {
			batched++
		}
		if math.Abs(*interval.Value) <= aggregate.THalfWidth(differences) { // the requests as if independent
			naive++
		}
	}
	batchedCoverage, naiveCoverage := float64(batched)/simulatedStages, float64(naive)/simulatedStages
	t.Logf("coverage: batch means %.3f, independent %.3f", batchedCoverage, naiveCoverage)
	if batchedCoverage < 0.88 || batchedCoverage > 0.99 || naiveCoverage > 0.8 {
		t.Errorf("coverage: batch means %.3f, want 0.88 to 0.99; independent %.3f, want under 0.8", batchedCoverage, naiveCoverage)
	}
}

// TestBatchMeansOfIndependentDifferences: with no autocorrelation, batch
// means give about the width of the interval that takes the requests as
// independent, a little wider for their 19 degrees of freedom.
func TestBatchMeansOfIndependentDifferences(t *testing.T) {
	random := rand.New(rand.NewPCG(413, 2))
	var ratios float64
	for range simulatedStages {
		differences := differenceSeries(random, 0)
		interval := batchMeansInterval(differences)
		ratios += (*interval.CiHigh - *interval.CiLow) / 2 / aggregate.THalfWidth(differences) // over the requests as if independent
	}
	ratio := ratios / simulatedStages
	t.Logf("batch means half-width over the independent one: %.3f", ratio)
	if ratio < 0.95 || ratio > 1.15 {
		t.Errorf("batch means half-width %.3f times the independent one, want about 1", ratio)
	}
}

// TestPairsAreTheIndicesBothSidesSent: indices 0-59 against 10-69 pair fifty,
// 49 once index 59, which failed on both runs, has no latency; two runs on a
// side average each index.
func TestPairsAreTheIndicesBothSidesSent(t *testing.T) {
	result := mustExperiment(t, []Run{
		withRequests(withSplit(plainRun("A", 100), 1.0, 0.1, 0.5, 0.3), indexRange(10, 70), func(int64) (float64, float64) { return 0.5, 2 }),
		withRequests(withSplit(lmcacheRun("B1", 140, 20, 256), 0.8, 0.1, 0.3, 0.3), indexRange(0, 60), func(i int64) (float64, float64) {
			if i == 59 {
				return 0.3, 0 // failed
			}
			return 0.3, 1.5
		}),
		withRequests(withSplit(lmcacheRun("B2", 140, 20, 256), 0.8, 0.1, 0.3, 0.3), indexRange(0, 60), func(i int64) (float64, float64) {
			if i == 59 {
				return 0.4, 0
			}
			return 0.4, 1.7
		}),
	}, "")
	change := changeOf(t, result, "B1")
	if change.PairedTtft.Pairs != 49 || math.Abs(*change.PairedTtft.Value+0.15) > 1e-9 {
		t.Errorf("ttft %+v (value %v), want -0.15 over 49 pairs", change.PairedTtft, deref(change.PairedTtft.Value))
	}
	if change.PairedE2E.Pairs != 49 || math.Abs(*change.PairedE2E.Value+0.4) > 1e-9 {
		t.Errorf("e2e %+v (value %v), want -0.4 over 49 pairs (index 59 failed on both runs)", change.PairedE2E, deref(change.PairedE2E.Value))
	}
}

// TestPairingNeedsNumberedRequests: an engine that does not number its
// requests, a run without records, or too few pairs for two in each of the 20
// batches leave it unavailable.
func TestPairingNeedsNumberedRequests(t *testing.T) {
	numbered := withRequests(withSplit(plainRun("A", 100), 1.0, 0.1, 0.5, 0.3), indexRange(0, 40), func(int64) (float64, float64) { return 0.5, 2 })
	noRecords := withSplit(lmcacheRun("B", 140, 20, 256), 0.8, 0.1, 0.3, 0.3)
	noRecords.Requests = nil
	onePair := withRequests(withSplit(lmcacheRun("B", 140, 20, 256), 0.8, 0.1, 0.3, 0.3), indexRange(39, 50), func(int64) (float64, float64) { return 0.3, 1.5 })
	tooFew := withRequests(withSplit(lmcacheRun("B", 140, 20, 256), 0.8, 0.1, 0.3, 0.3), indexRange(0, 39), func(int64) (float64, float64) { return 0.3, 1.5 })
	for name, testCase := range map[string]struct {
		with Run
		want string
	}{
		"unnumbered": {withSplit(lmcacheRun("B", 140, 20, 256), 0.8, 0.1, 0.3, 0.3), "run B does not number its requests"},
		"no records": {noRecords, "run B has no request records"},
		"one pair":   {onePair, "1 request indices pair;"},
		"39 pairs":   {tooFew, "39 request indices pair; 40 are needed for an interval from 20 batches"},
	} {
		change := changeOf(t, mustExperiment(t, []Run{numbered, testCase.with}, ""), "B")
		if change.PairedE2E.UnavailableReason == nil || !strings.Contains(*change.PairedE2E.UnavailableReason, testCase.want) || change.PairedE2E.Value != nil {
			t.Errorf("%s: %+v, want %q", name, change.PairedE2E, testCase.want)
		}
	}
}

// censored makes a run's SLO-max the top stage's rate, a lower bound.
func censored(run Run) Run {
	sloMax := *run.Analysis.Capacity.SloMax // a copy: the run's own is shared with the caller's
	sloMax.FailedStageIndex, sloMax.IsInterpolated = nil, false
	run.Analysis.Capacity.SloMax = &sloMax
	return run
}

// TestKVOffloadChangeInCapacity: SLO-max rates of 100 and 104 against 140 and
// 144 change by +40, with an interval.
func TestKVOffloadChangeInCapacity(t *testing.T) {
	result := mustExperiment(t, []Run{
		withE2E(plainRun("A1", 100), 1), withE2E(plainRun("A2", 104), 1),
		withE2E(lmcacheRun("B1", 140, 20, 256), 1), withE2E(lmcacheRun("B2", 144, 20, 256), 1),
	}, "")
	rps := changeOf(t, result, "B1").SloMaxRps
	if rps.Value == nil || math.Abs(*rps.Value-40) > 1e-9 || rps.CiLow == nil || rps.Samples != 2 || rps.BaselineSamples != 2 || rps.IsLowerBound || rps.IsUpperBound {
		t.Errorf("slo_max_rps %+v, want +40 with an interval over 2 and 2 runs, not a bound", rps)
	}
}

// TestKVOffloadCapacityLeavesFloorsOut: a floor at or below its side's
// measured run is left out, as in the configuration's estimate, so the change
// is measured, not a bound; a floor above it stays and makes it one.
func TestKVOffloadCapacityLeavesFloorsOut(t *testing.T) {
	change := func(baselineFloor float64) spec.ChangeInterval {
		return changeOf(t, mustExperiment(t, []Run{
			withE2E(plainRun("A1", 100), 1), withE2E(censored(plainRun("A2", baselineFloor)), 1),
			withE2E(censored(lmcacheRun("B1", 90, 20, 256)), 1), withE2E(lmcacheRun("B2", 140, 20, 256), 1),
		}, ""), "B1").SloMaxRps
	}
	if rps := change(90); rps.Value == nil || math.Abs(*rps.Value-40) > 1e-9 || rps.Samples != 1 || rps.BaselineSamples != 1 || rps.IsLowerBound || rps.IsUpperBound {
		t.Errorf("floors below: slo_max_rps %+v, want +40 from the measured runs, not a bound", rps)
	}
	if rps := change(150); rps.Value == nil || math.Abs(*rps.Value-15) > 1e-9 || rps.Samples != 1 || rps.BaselineSamples != 2 || !rps.IsUpperBound {
		t.Errorf("a baseline floor above: slo_max_rps %+v, want +15 over 1 and 2 runs, an upper bound", rps)
	}
}

// TestKVOffloadCapacityBounds: the layer's runs holding their SLOs at every
// stage make the change a lower bound, the baseline's an upper one; both, or a
// run without an SLO-max, leave it unavailable.
func TestKVOffloadCapacityBounds(t *testing.T) {
	plain, layer := withE2E(plainRun("A", 100), 1), withE2E(lmcacheRun("B", 140, 20, 256), 1)
	noSLOMax := layer
	noSLOMax.Analysis.Capacity = spec.CapacityModel{}
	for name, testCase := range map[string]struct {
		without, with Run
		lower, upper  bool
		reason        string
	}{
		"layer censored":    {without: plain, with: censored(layer), lower: true},
		"baseline censored": {without: censored(plain), with: layer, upper: true},
		"both censored":     {without: censored(plain), with: censored(layer), reason: "both rates are only lower bounds"},
		"no SLO-max":        {without: plain, with: noSLOMax, reason: "run B: no stage is valid"},
	} {
		rps := changeOf(t, mustExperiment(t, []Run{testCase.without, testCase.with}, ""), "B").SloMaxRps
		if testCase.reason != "" {
			if rps.UnavailableReason == nil || !strings.Contains(*rps.UnavailableReason, testCase.reason) || rps.Value != nil {
				t.Errorf("%s: %+v, want unavailable: %q", name, rps, testCase.reason)
			}
		} else if rps.Value == nil || math.Abs(*rps.Value-40) > 1e-9 || rps.IsLowerBound != testCase.lower || rps.IsUpperBound != testCase.upper {
			t.Errorf("%s: %+v, want +40, lower bound %v, upper bound %v", name, rps, testCase.lower, testCase.upper)
		}
	}
}

// TestKVOffloadChangesSayWhetherTheWorkloadReuses: a workload with no shared
// prefix and no conversation gives the layer nothing to serve, so its changes
// are the cost; with a shared prefix they are not; without changes, nothing.
func TestKVOffloadChangesSayWhetherTheWorkloadReuses(t *testing.T) {
	runs := func() []Run {
		return []Run{withE2E(plainRun("A", 100), 1), withE2E(lmcacheRun("B", 140, 20, 256), 0.8)}
	}
	if reuses := mustExperiment(t, runs(), "").WorkloadReusesKvCache; reuses == nil || *reuses {
		t.Errorf("no reuse: workload_reuses_kv_cache %v, want false", reuses)
	}
	reusing := runs()
	for i := range reusing {
		reusing[i].Spec.Workload.Dataset = &spec.Dataset{SharedPrefix: &spec.SharedPrefix{Tokens: 1536, Groups: 96}}
	}
	if reuses := mustExperiment(t, reusing, "").WorkloadReusesKvCache; reuses == nil || !*reuses {
		t.Errorf("a shared prefix: workload_reuses_kv_cache %v, want true", reuses)
	}
	if reuses := mustExperiment(t, []Run{plainRun("A", 100), plainRun("C", 120)}, "").WorkloadReusesKvCache; reuses != nil {
		t.Errorf("no layer varies: workload_reuses_kv_cache %v, want absent", *reuses)
	}
}

// onLadder gives a run another ladder: these offered rates, every stage valid.
// Call it before giving the top stage its times.
func onLadder(run Run, offered ...float64) Run {
	run.Analysis.Stages, run.Analysis.Quality.Stages = nil, nil
	for i, rps := range offered {
		run.Analysis.Stages = append(run.Analysis.Stages, spec.StageAggregate{StageIndex: i, OfferedRps: rps, AchievedRps: rps, Requests: 2000})
		run.Analysis.Quality.Stages = append(run.Analysis.Quality.Stages, spec.StageQuality{StageIndex: i, IsValid: true})
	}
	return run
}

// ttftSLO is the TTFT SLO pastCapacity judges stages against, in seconds.
const ttftSLO = 2.0

// pastCapacity adds a stage above the run's top one, offering twice its rate,
// where the TTFT SLO failed: a backlog grew through it, so every request took
// backlog seconds longer. The stages below met the SLO. Call it after giving
// the top stage its times.
func pastCapacity(run Run, backlog float64) Run {
	met := []spec.SloResult{{Slo: spec.SloNameTtftP95, Threshold: ttftSLO, IsMet: true}}
	stages := slices.Clone(run.Analysis.Stages)
	for i := range stages {
		stages[i].SloResults = met
	}
	top := stages[len(stages)-1]
	e2e := *top.E2E.MeanSeconds + backlog
	observed := ttftSLO + backlog
	past := spec.StageAggregate{
		StageIndex: top.StageIndex + 1, OfferedRps: 2 * top.OfferedRps, AchievedRps: 2 * top.OfferedRps, Requests: top.Requests,
		E2E:        &spec.LatencySummary{MeanSeconds: &e2e},
		SloResults: []spec.SloResult{{Slo: spec.SloNameTtftP95, Threshold: ttftSLO, Observed: &observed}},
	}
	run.Analysis.Stages = append(stages, past)
	run.Analysis.Quality.Stages = append(slices.Clone(run.Analysis.Quality.Stages), spec.StageQuality{StageIndex: past.StageIndex, IsValid: true})
	sloMax := *run.Analysis.Capacity.SloMax // a copy: the run's own is shared with the caller's
	failed := past.StageIndex
	sloMax.ValidStageIndex, sloMax.FailedStageIndex = top.StageIndex, &failed
	run.Analysis.Capacity.SloMax = &sloMax
	requests := run.Requests
	run.Requests = func(stageIndex int) ([]Request, error) {
		got, err := requests(stageIndex)
		if err != nil || stageIndex != past.StageIndex {
			return got, err
		}
		slow := slices.Clone(got)
		for i, request := range slow {
			if request.E2E != nil {
				ttft, e2e := *request.TTFT+backlog, *request.E2E+backlog
				slow[i].TTFT, slow[i].E2E = &ttft, &e2e
			}
		}
		return slow, nil
	}
	return run
}

// TestKVOffloadChangesAreReadAtASustainedStage: runs that failed their SLOs at
// the top stage, the comparison's reference stage, give changes from the
// stage below, where every run held them, and say so; when no stage held in
// every run the changes that read a stage are unavailable, and the SLO-max
// change, which reads none, is not.
func TestKVOffloadChangesAreReadAtASustainedStage(t *testing.T) {
	paired := func(run Run, e2e float64) Run {
		return withRequests(run, indexRange(0, 100), func(int64) (float64, float64) { return e2e / 2, e2e })
	}
	without := pastCapacity(paired(withE2E(plainRun("A", 100), 1), 1), 8)
	with := pastCapacity(paired(withE2E(lmcacheRun("B", 140, 20, 256), 0.75), 0.75), 2)
	result := mustExperiment(t, []Run{without, with}, "")
	change := changeOf(t, result, "B")
	if derefInt(result.ReferenceStageIndex) != 2 || derefInt(change.ReferenceStageIndex) != 1 || deref(change.OfferedRps) != 100.0 {
		t.Errorf("comparison at stage %v, change at stage %v (%v RPS), want 2, and 1 (100 RPS)",
			derefInt(result.ReferenceStageIndex), derefInt(change.ReferenceStageIndex), deref(change.OfferedRps))
	}
	if change.SlosJudged == nil || !*change.SlosJudged {
		t.Errorf("slos_judged %v, want true: the runs have SLO results", change.SlosJudged)
	}
	if deref(change.E2E.Value) != -0.25 || deref(change.PairedE2E.Value) != -0.25 {
		t.Errorf("e2e %v, paired %v, want -0.25 from the sustained stage, not the backlog's -6", deref(change.E2E.Value), deref(change.PairedE2E.Value))
	}
	// The baseline missed its SLO at every stage: none was sustained by both sides.
	for i := range without.Analysis.Stages {
		without.Analysis.Stages[i].SloResults = []spec.SloResult{{Slo: spec.SloNameTtftP95, Threshold: ttftSLO}}
	}
	change = changeOf(t, mustExperiment(t, []Run{without, with}, ""), "B")
	const reason = "no stage where every run met its SLOs"
	for name, got := range map[string]*string{"e2e": change.E2E.UnavailableReason, "prefill": change.Prefill.UnavailableReason, "paired e2e": change.PairedE2E.UnavailableReason} {
		if got == nil || !strings.Contains(*got, reason) {
			t.Errorf("%s: reason %v, want %q", name, got, reason)
		}
	}
	if change.ReferenceStageIndex != nil || change.OfferedRps != nil || change.E2E.Value != nil || change.PairedTtft.Value != nil || change.SloMaxRps.Value == nil {
		t.Errorf("%+v, want no stage, no e2e or paired change, and an SLO-max change", change)
	}
	// Runs without SLO results judged none: the stage is the highest valid one, the top.
	change = changeOf(t, mustExperiment(t, []Run{withE2E(plainRun("A", 100), 1), withE2E(lmcacheRun("B", 140, 20, 256), 0.75)}, ""), "B")
	if change.SlosJudged == nil || *change.SlosJudged || derefInt(change.ReferenceStageIndex) != 1 {
		t.Errorf("slos_judged %v at stage %v, want false at the top stage, 1", change.SlosJudged, derefInt(change.ReferenceStageIndex))
	}
}

// TestKVOffloadChangesPairTheSharedLadder: runs on different ladders are not
// comparable, but the change pairs the runs that share one, the ladder most
// of them share, ties going to the ladder run latest, at its own reference
// stage; with no ladder on both sides there is no change.
func TestKVOffloadChangesPairTheSharedLadder(t *testing.T) {
	short, long := []float64{10, 20}, []float64{10, 20, 40}
	for name, testCase := range map[string]struct {
		input              []Run
		runs, baselineRuns []string
		reference          int
		offered            float64
	}{
		"most runs": {
			input: []Run{
				withE2E(onLadder(plainRun("A1", 100), short...), 1), withE2E(onLadder(lmcacheRun("B1", 140, 20, 256), short...), 0.5),
				withE2E(onLadder(plainRun("A2", 100), long...), 1), withE2E(onLadder(plainRun("A3", 100), long...), 1),
				withE2E(onLadder(lmcacheRun("B2", 140, 20, 256), long...), 0.5),
			},
			runs: []string{"B2"}, baselineRuns: []string{"A2", "A3"}, reference: 2, offered: 40,
		},
		"a tie goes to the later ladder": {
			input: []Run{
				withE2E(onLadder(plainRun("A1", 100), long...), 1), withE2E(onLadder(lmcacheRun("B1", 140, 20, 256), long...), 0.5),
				withE2E(onLadder(plainRun("A2", 100), short...), 1), withE2E(onLadder(lmcacheRun("B2", 140, 20, 256), short...), 0.5),
			},
			runs: []string{"B2"}, baselineRuns: []string{"A2"}, reference: 1, offered: 20,
		},
		"no shared ladder": {
			input: []Run{withE2E(onLadder(plainRun("A1", 100), short...), 1), withE2E(onLadder(lmcacheRun("B1", 140, 20, 256), long...), 0.5)},
		},
	} {
		result := mustExperiment(t, testCase.input, "")
		if result.Comparability.IsComparable || !hasIssue(result.Comparability, spec.ComparisonIssueCodeLadderDiffers) {
			t.Errorf("%s: comparability %+v, want ladder_differs", name, result.Comparability)
		}
		if testCase.runs == nil {
			if result.KvOffloadChanges != nil || result.WorkloadReusesKvCache != nil {
				t.Errorf("%s: changes %+v, want none", name, result.KvOffloadChanges)
			}
			continue
		}
		change := changeOf(t, result, "B1")
		if !slices.Equal(change.RunIds, testCase.runs) || !slices.Equal(change.BaselineRunIds, testCase.baselineRuns) ||
			change.ReferenceStageIndex == nil || *change.ReferenceStageIndex != testCase.reference || change.OfferedRps == nil || *change.OfferedRps != testCase.offered {
			t.Errorf("%s: runs %v against %v at stage %v (%v RPS), want %v against %v at stage %d (%v RPS)", name,
				change.RunIds, change.BaselineRunIds, derefInt(change.ReferenceStageIndex), deref(change.OfferedRps),
				testCase.runs, testCase.baselineRuns, testCase.reference, testCase.offered)
		}
		if change.E2E.Value == nil || *change.E2E.Value != -0.5 || change.E2E.Samples != len(testCase.runs) {
			t.Errorf("%s: e2e %+v, want -0.5 over the shared ladder's runs", name, change.E2E)
		}
	}
}

// TestOnlyTheLadderMayDiffer: runs on different ladders that differ in
// something else too, here the workload, still give no change.
func TestOnlyTheLadderMayDiffer(t *testing.T) {
	other := withE2E(onLadder(lmcacheRun("B2", 140, 20, 256), 10, 20), 0.5)
	other.Model = &spec.RunCapacityModel{Identity: spec.ModelIdentity{WorkloadHash: "sha256:other"}}
	result := mustExperiment(t, []Run{
		withE2E(onLadder(plainRun("A1", 100), 10, 20), 1), withE2E(onLadder(lmcacheRun("B1", 140, 20, 256), 10, 20), 0.5),
		withE2E(plainRun("A2", 100), 1), other,
	}, "")
	if !hasIssue(result.Comparability, spec.ComparisonIssueCodeWorkloadDiffers) || result.KvOffloadChanges != nil {
		t.Errorf("comparability %+v, changes %+v, want workload_differs and no change", result.Comparability, result.KvOffloadChanges)
	}
}

// TestASessionsKVOffloadChangeKeepsAnUnconfirmedBaseline: a session confirmed
// only its LMCache configuration; the baseline without offload was screened.
// The change still pairs the two configurations' screening runs, as the
// configurations' ids in the comparison name them.
func TestASessionsKVOffloadChangeKeepsAnUnconfirmedBaseline(t *testing.T) {
	screen, full := []float64{10, 20}, []float64{10, 20, 40}
	result := mustExperiment(t, []Run{
		onSessionLadder(withE2E(onLadder(plainRun("A1", 100), screen...), 1), spec.ProposalLadderKindScreen),
		onSessionLadder(withE2E(onLadder(lmcacheRun("B1", 140, 20, 256), screen...), 0.5), spec.ProposalLadderKindScreen),
		onSessionLadder(withE2E(onLadder(lmcacheRun("B2", 140, 20, 256), full...), 0.5), spec.ProposalLadderKindFull),
		onSessionLadder(withE2E(onLadder(lmcacheRun("B3", 140, 20, 256), full...), 0.5), spec.ProposalLadderKindFull),
	}, "")
	change := changeOf(t, result, "B2")
	if !slices.Equal(change.RunIds, []string{"B1"}) || !slices.Equal(change.BaselineRunIds, []string{"A1"}) {
		t.Errorf("change on %v against %v, want the screening runs B1 against A1", change.RunIds, change.BaselineRunIds)
	}
	if configurationOf(t, result, "A1").UnrankedReason == nil {
		t.Error("the screened baseline is listed but not ranked")
	}
}

// onSessionLadder labels a run with the ladder kind a tuning session gives it
// (LabelLadder).
func onSessionLadder(run Run, kind spec.ProposalLadderKind) Run {
	run.Spec.Labels = spec.RunSpecLabels{LabelLadder: string(kind)}
	return run
}
