package compare

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/servtuner/servtuner/bench/internal/spec"
)

const version = "test"

// fixture describes one synthetic analysed run.
type fixture struct {
	id        string
	knobs     spec.RunSpecKnobs
	sloMax    float64 // 0: no SLO-max
	cores     float64 // sized CPU request per replica
	ttftScale float64 // TTFTs are ttftScale * (1 + i/n) for i < n
	workload  string
	excluded  bool
	offered   []float64
	targetRPS float64
	gpus      int
	// neverFailed: every stage met the SLOs, so SLO-max is a lower bound.
	neverFailed bool
	// targetType defaults to bifrost; model and hardware to none.
	targetType spec.TargetType
	model      string
	// hardware is the GPU model of the run's hardware profile (gpus of them);
	// profileID its id, which defaults to the GPU model.
	hardware  string
	profileID string
}

func (f fixture) run() Run {
	offered := f.offered
	if offered == nil {
		offered = []float64{50, 100}
	}
	analysis := spec.AnalysisResult{
		AnalyzerVersion: version,
		Quality:         spec.RunQuality{Grade: spec.QualityGradeGood, IsExcludedFromComparison: f.excluded},
	}
	for i, rps := range offered {
		output := rps * 10
		analysis.Stages = append(analysis.Stages, spec.StageAggregate{StageIndex: i, OfferedRps: rps, AchievedRps: rps, Requests: 2000, OutputTokensPerSecond: &output})
		analysis.Quality.Stages = append(analysis.Quality.Stages, spec.StageQuality{StageIndex: i, IsValid: true})
	}
	if f.sloMax > 0 {
		analysis.Capacity.SloMax = &spec.SloMaxRps{Rps: f.sloMax, ValidStageIndex: len(offered) - 2, IsInterpolated: true}
		if f.neverFailed {
			analysis.Capacity.SloMax = &spec.SloMaxRps{Rps: f.sloMax, ValidStageIndex: len(offered) - 1}
		} else {
			failed := len(offered) - 1
			analysis.Capacity.SloMax.FailedStageIndex = &failed
		}
	}
	perReplica := &spec.PerReplica{ReadyReplicas: 1, RpsPerReplica: f.sloMax}
	if f.gpus > 0 {
		perReplica.TotalGpus = &f.gpus
	}
	analysis.Capacity.PerReplica = perReplica
	cores := f.cores
	if cores == 0 {
		cores = 1
	}
	workload := f.workload
	if workload == "" {
		workload = "sha256:w"
	}
	experiment := "exp"
	targetType := f.targetType
	if targetType == "" {
		targetType = spec.TargetTypeBifrost
	}
	if f.hardware != "" {
		id := f.profileID
		if id == "" {
			id = f.hardware
		}
		gpus := f.gpus
		analysis.HardwareProfileId = &id
		analysis.HardwareProfile = &spec.HardwareProfile{HardwareProfileId: &id, Accelerator: f.hardware, GpuCountPerPod: &gpus}
	}
	runSpec := spec.RunSpec{Experiment: &experiment, Knobs: f.knobs, Target: spec.Target{Type: targetType, Model: f.model}, Load: spec.Load{Pacing: spec.PacingPoisson}}
	if f.targetRPS > 0 {
		runSpec.Analysis = &spec.Analysis{TargetRps: &f.targetRPS}
	}
	scale := f.ttftScale
	if scale == 0 {
		scale = 0.1
	}
	return Run{
		ID: f.id, Spec: runSpec, Analysis: analysis,
		Model: &spec.RunCapacityModel{Identity: spec.ModelIdentity{WorkloadHash: workload}, PerReplica: &spec.ModelPerReplica{CpuRequestCores: cores}},
		Requests: func(int) ([]Request, error) {
			requests := make([]Request, 2000)
			for i := range requests {
				ttft := scale * (1 + float64(i)/float64(len(requests)))
				requests[i].TTFT = &ttft
			}
			return requests, nil
		},
	}
}

func knobs(concurrency int) spec.RunSpecKnobs {
	return spec.RunSpecKnobs{"bifrost.concurrency": float64(concurrency), "fixed": true}
}

func runs(fixtures ...fixture) []Run {
	result := make([]Run, len(fixtures))
	for i, f := range fixtures {
		result[i] = f.run()
	}
	return result
}

func mustCompare(t *testing.T, input []Run, objective spec.ObjectiveName) spec.Comparison {
	t.Helper()
	return mustCompareWith(t, Compare, input, objective)
}

func mustCompareWith(t *testing.T, compare func([]Run, spec.ObjectiveName, string) (spec.Comparison, error), input []Run, objective spec.ObjectiveName) spec.Comparison {
	t.Helper()
	result, err := compare(input, objective, version)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if err := spec.Validate(spec.SchemaComparison, encoded); err != nil {
		t.Fatalf("comparison.json breaks its schema: %v\n%s", err, encoded)
	}
	return result
}

func repeats(prefix string, concurrency int, values ...float64) []fixture {
	var fixtures []fixture
	for i, v := range values {
		fixtures = append(fixtures, fixture{id: fmt.Sprintf("%s%d", prefix, i), knobs: knobs(concurrency), sloMax: v})
	}
	return fixtures
}

func TestSeparatedRepeatsWinWithHighConfidence(t *testing.T) {
	input := runs(append(repeats("A", 100, 200, 210, 205), repeats("B", 400, 320, 330, 325)...)...)
	result := mustCompare(t, input, "")
	if result.Objective != spec.ObjectiveNameSloRpsPerCore {
		t.Errorf("default objective for bifrost = %s, want slo_rps_per_core", result.Objective)
	}
	if !reflect.DeepEqual(result.VariedKnobs, []string{"bifrost.concurrency"}) {
		t.Errorf("varied %v", result.VariedKnobs)
	}
	if len(result.Configurations) != 2 || result.Configurations[0].Id != "c1" || len(result.Configurations[0].RunIds) != 3 {
		t.Fatalf("configurations: %+v", result.Configurations)
	}
	primary := result.Rankings[0]
	if primary.Objective != result.Objective || primary.WinnerId == nil || *primary.WinnerId != "c2" || primary.Confidence != spec.ComparisonConfidenceHigh {
		t.Fatalf("primary ranking: %+v", primary)
	}
	recommendation := result.Recommendation
	if recommendation == nil || recommendation.ConfigurationId != "c2" || recommendation.Confidence != spec.ComparisonConfidenceHigh {
		t.Fatalf("recommendation: %+v", recommendation)
	}
	if !reflect.DeepEqual(map[string]spec.KnobValue(recommendation.Knobs), map[string]spec.KnobValue{"bifrost.concurrency": float64(400)}) {
		t.Errorf("recommended knobs %v: only the varied knob belongs there", recommendation.Knobs)
	}
	estimate, _ := objectiveOf(result.Configurations[0], spec.ObjectiveNameSloMaxRps)
	if *estimate.Value != 205 || *estimate.Method != spec.IntervalMethodRepeats || estimate.Samples != 3 {
		t.Errorf("c1 slo_max: %+v", estimate)
	}
	// mean 205, sd 5, t(2) = 4.303: half width 4.303 * 5 / sqrt(3) = 12.42
	if half := *estimate.CiHigh - 205; half < 12.41 || half > 12.43 {
		t.Errorf("c1 interval half width %g, want 12.42", half)
	}
}

func TestOverlappingRepeatsHaveNoWinner(t *testing.T) {
	input := runs(append(repeats("A", 100, 200, 260, 230), repeats("B", 400, 220, 280, 250)...)...)
	result := mustCompare(t, input, spec.ObjectiveNameSloMaxRps)
	primary := result.Rankings[0]
	if primary.IsSignificant || primary.WinnerId != nil || primary.Confidence != spec.ComparisonConfidenceLow {
		t.Fatalf("overlapping intervals must not win: %+v", primary)
	}
	if primary.Order[0].ConfigurationId != "c2" {
		t.Errorf("still ranked best first: %+v", primary.Order)
	}
	if result.Recommendation != nil || !strings.Contains(primary.Reason, "overlap") {
		t.Errorf("recommendation %+v, reason %q", result.Recommendation, primary.Reason)
	}
}

func TestSingleSamplesNeedTwiceTheNoiseFloor(t *testing.T) {
	cases := []struct {
		name   string
		b      float64
		winner bool
	}{{"20% lead", 240, true}, {"5% lead", 210, false}, {"exactly 10% lead", 220, false}}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			input := runs(fixture{id: "A", knobs: knobs(100), sloMax: 200}, fixture{id: "B", knobs: knobs(400), sloMax: c.b})
			result := mustCompare(t, input, spec.ObjectiveNameSloMaxRps)
			primary := result.Rankings[0]
			if primary.IsSignificant != c.winner {
				t.Fatalf("significant = %v, want %v: %s", primary.IsSignificant, c.winner, primary.Reason)
			}
			if c.winner && (primary.Confidence != spec.ComparisonConfidenceMedium || result.Recommendation == nil) {
				t.Errorf("a single-sample win is medium confidence: %+v", primary)
			}
			estimate, _ := objectiveOf(result.Configurations[0], spec.ObjectiveNameSloMaxRps)
			if *estimate.Method != spec.IntervalMethodSingleSample || estimate.CiLow != nil {
				t.Errorf("single sample estimate: %+v", estimate)
			}
		})
	}
}

func TestNotComparableIssuesNameWhatDiffersForPeople(t *testing.T) {
	preset := spec.PresetReference("chat-short@1")
	strict, loose := spec.Duration("500ms"), spec.Duration("1s")
	run := Run{ID: "A", Spec: spec.RunSpec{Slos: &spec.Slos{TtftP95: &strict}}}
	run.Spec.Workload.Preset = &preset
	if got := workloadLabel(run); got != "chat-short@1" {
		t.Errorf("workload label = %q", got)
	}
	if got := slosLabel(run); got != "TTFT p95 500ms, error rate 1%" {
		t.Errorf("SLOs label = %q", got)
	}
	other := run
	other.ID, other.Spec.Slos = "B", &spec.Slos{TtftP95: &loose}
	result, _ := comparability([]Run{run, other}, []Run{run, other})
	if !hasIssue(result, spec.ComparisonIssueCodeSlosDiffer) || !strings.Contains(result.Issues[0].Message, "TTFT p95 500ms, error rate 1% (A); TTFT p95 1s, error rate 1% (B)") {
		t.Errorf("issues: %+v", result.Issues)
	}
}

// An analysis stored before failures counted by default says a target that fails half its requests
// held its SLOs: compare says to analyse it again instead of ranking it.
func TestAnOldAnalysisThatIgnoredFailuresIsNotRanked(t *testing.T) {
	ttft := spec.Duration("500ms")
	run := fixture{id: "A", sloMax: 80}.run()
	run.Spec.Slos = &spec.Slos{TtftP95: &ttft}
	if rps, reason := sloMax(run); rps != 80 || reason != "" {
		t.Fatalf("a run without failures: %v, %q", rps, reason)
	}
	run.Analysis.Stages[run.Analysis.Capacity.SloMax.ValidStageIndex].Errors = 1000
	if _, reason := sloMax(run); !strings.Contains(reason, "50% of stage 0's requests failed") {
		t.Errorf("reason = %q", reason)
	}
	tolerant := 0.6
	run.Spec.Slos.MaxErrorRate = &tolerant
	if _, reason := sloMax(run); reason != "" {
		t.Errorf("within a stated bound: %q", reason)
	}
}

// The default error bound is the same SLO whether or not a RunSpec writes it out.
func TestAStatedDefaultErrorRateIsComparable(t *testing.T) {
	ttft, bound := spec.Duration("500ms"), 0.01
	run := Run{ID: "A", Spec: spec.RunSpec{Slos: &spec.Slos{TtftP95: &ttft}}}
	stated := run
	stated.ID, stated.Spec.Slos = "B", &spec.Slos{TtftP95: &ttft, MaxErrorRate: &bound}
	if result, _ := comparability([]Run{run, stated}, []Run{run, stated}); hasIssue(result, spec.ComparisonIssueCodeSlosDiffer) {
		t.Errorf("issues: %+v", result.Issues)
	}
}

func TestDifferentWorkloadsAreNotComparable(t *testing.T) {
	input := runs(fixture{id: "A", knobs: knobs(100), sloMax: 100}, fixture{id: "B", knobs: knobs(400), sloMax: 300, workload: "sha256:other"})
	result := mustCompare(t, input, spec.ObjectiveNameSloMaxRps)
	if result.Comparability.IsComparable || !hasIssue(result.Comparability, spec.ComparisonIssueCodeWorkloadDiffers) {
		t.Fatalf("comparability: %+v", result.Comparability)
	}
	if result.Recommendation != nil || result.Rankings[0].WinnerId != nil {
		t.Errorf("nothing wins across different workloads")
	}
	if len(result.Rankings[0].Order) != 2 {
		t.Errorf("not comparable runs are still ranked for inspection")
	}
}

func TestDifferentLaddersAreNotComparable(t *testing.T) {
	input := runs(fixture{id: "A", knobs: knobs(100), sloMax: 100}, fixture{id: "B", knobs: knobs(400), sloMax: 300, offered: []float64{50, 200}})
	result := mustCompare(t, input, spec.ObjectiveNameSloMaxRps)
	if result.Comparability.IsComparable || !hasIssue(result.Comparability, spec.ComparisonIssueCodeLadderDiffers) {
		t.Fatalf("comparability: %+v", result.Comparability)
	}
}

func TestExcludedRunsTakeNoPart(t *testing.T) {
	input := runs(fixture{id: "A", knobs: knobs(100), sloMax: 100}, fixture{id: "B", knobs: knobs(400), sloMax: 900, excluded: true})
	result := mustCompare(t, input, spec.ObjectiveNameSloMaxRps)
	if len(result.ExcludedRuns) != 1 || result.ExcludedRuns[0].RunId != "B" {
		t.Fatalf("excluded: %+v", result.ExcludedRuns)
	}
	if len(result.Configurations) != 1 || !hasIssue(result.Comparability, spec.ComparisonIssueCodeTooFewConfigurations) {
		t.Fatalf("configurations %+v issues %+v", result.Configurations, result.Comparability.Issues)
	}
	if result.Recommendation != nil {
		t.Errorf("one configuration cannot win")
	}
}

func TestTheBestConfigurationWinsWhenSeveralKnobsChangeTogether(t *testing.T) {
	// The comparison ranks whole configurations; it never needs every combination of knob values.
	a := spec.RunSpecKnobs{"x": float64(1), "y": "a"}
	b := spec.RunSpecKnobs{"x": float64(2), "y": "b"}
	result := mustCompare(t, runs(fixture{id: "A", knobs: a, sloMax: 100}, fixture{id: "B", knobs: b, sloMax: 300}), spec.ObjectiveNameSloMaxRps)
	if !result.Comparability.IsComparable || len(result.Comparability.Issues) != 0 {
		t.Fatalf("comparable %v issues %+v", result.Comparability.IsComparable, result.Comparability.Issues)
	}
	if result.Recommendation == nil || fmt.Sprint(result.Recommendation.Knobs["y"]) != "b" {
		t.Fatalf("recommendation %+v, want the configuration with x=2, y=b", result.Recommendation)
	}
}

func TestParetoKeepsTradeOffsAndDropsDominated(t *testing.T) {
	input := runs(
		fixture{id: "A", knobs: knobs(1), sloMax: 100, ttftScale: 0.05}, // slow but fast-responding
		fixture{id: "B", knobs: knobs(2), sloMax: 300, ttftScale: 0.20}, // fast but slower to respond
		fixture{id: "C", knobs: knobs(3), sloMax: 90, ttftScale: 0.25},  // dominated by both
	)
	result := mustCompare(t, input, spec.ObjectiveNameSloMaxRps)
	if !reflect.DeepEqual(result.ParetoConfigurationIds, []string{"c1", "c2"}) {
		t.Fatalf("pareto %v, want [c1 c2]", result.ParetoConfigurationIds)
	}
	if result.Configurations[2].IsPareto || !result.Configurations[0].IsPareto {
		t.Errorf("is_pareto flags disagree with the set")
	}
	if result.ReferenceStageIndex == nil || *result.ReferenceStageIndex != 1 {
		t.Errorf("reference stage %v, want 1", result.ReferenceStageIndex)
	}
	ttft := result.Configurations[0].ReferenceTtftP95Seconds
	if ttft == nil || *ttft.Method != spec.IntervalMethodBootstrap || ttft.Samples != 2000 {
		t.Errorf("reference TTFT: %+v", ttft)
	}
}

func TestLatencyObjectiveIsMinimizedFromPooledRecords(t *testing.T) {
	input := runs(
		fixture{id: "A0", knobs: knobs(1), sloMax: 100, ttftScale: 0.10, targetRPS: 100},
		fixture{id: "A1", knobs: knobs(1), sloMax: 100, ttftScale: 0.10, targetRPS: 100},
		fixture{id: "B0", knobs: knobs(2), sloMax: 100, ttftScale: 0.30, targetRPS: 100},
	)
	result := mustCompare(t, input, spec.ObjectiveNameP95TtftAtTargetRps)
	primary := result.Rankings[0]
	if primary.Direction != spec.ObjectiveDirectionMinimize || primary.WinnerId == nil || *primary.WinnerId != "c1" {
		t.Fatalf("primary: %+v", primary)
	}
	estimate, _ := objectiveOf(result.Configurations[0], spec.ObjectiveNameP95TtftAtTargetRps)
	if estimate.Samples != 4000 {
		t.Errorf("pooled samples %d, want both repeats' 4000", estimate.Samples)
	}
	if primary.Confidence != spec.ComparisonConfidenceMedium {
		t.Errorf("fewer than three repeats is medium confidence, got %s", primary.Confidence)
	}
}

func TestUnavailableObjectivesAreNotRanked(t *testing.T) {
	result := mustCompare(t, runs(fixture{id: "A", knobs: knobs(1), sloMax: 100}, fixture{id: "B", knobs: knobs(2), sloMax: 0}), spec.ObjectiveNameSloMaxRps)
	for _, ranking := range result.Rankings {
		if ranking.Objective == spec.ObjectiveNameSloMaxRps || ranking.Objective == spec.ObjectiveNameSloRpsPerGpu {
			t.Errorf("%s is unavailable for c2 and must not be ranked", ranking.Objective)
		}
	}
	estimate, _ := objectiveOf(result.Configurations[1], spec.ObjectiveNameSloMaxRps)
	if estimate.UnavailableReason == nil || strings.Contains(*estimate.UnavailableReason, "run B") || !strings.Contains(*estimate.UnavailableReason, "no SLO-max") {
		t.Errorf("the unavailable estimate says why in words, without a run id: %+v", estimate)
	}
	if result.Recommendation != nil {
		t.Errorf("no ranking on the primary objective means no recommendation")
	}
}

func TestTheResultDoesNotDependOnInputOrder(t *testing.T) {
	fixtures := append(repeats("A", 100, 200, 210, 205), repeats("B", 400, 320, 330, 325)...)
	forward := mustCompare(t, runs(fixtures...), "")
	reversed := make([]fixture, len(fixtures))
	for i, f := range fixtures {
		reversed[len(fixtures)-1-i] = f
	}
	backward := mustCompare(t, runs(reversed...), "")
	a, _ := json.Marshal(forward)
	b, _ := json.Marshal(backward)
	if string(a) != string(b) {
		t.Fatalf("input order changed the result:\n%s\n%s", a, b)
	}
}

func TestDuplicateRunsAreRefused(t *testing.T) {
	if _, err := Compare(runs(fixture{id: "A", sloMax: 1}, fixture{id: "A", sloMax: 1}), "", version); err == nil {
		t.Fatal("a run given twice must be refused")
	}
}

func TestALowerBoundRunnerUpCannotBeBeaten(t *testing.T) {
	censored := repeats("A", 100, 100, 100, 100)
	for i := range censored {
		censored[i].neverFailed = true
	}
	input := runs(append(censored, repeats("B", 400, 300, 310, 305)...)...)
	result := mustCompare(t, input, spec.ObjectiveNameSloMaxRps)
	primary := result.Rankings[0]
	if primary.IsSignificant || !strings.Contains(primary.Reason, "lower bound") {
		t.Fatalf("c1 never failed its SLOs; c2 cannot be called the winner: %+v", primary)
	}
	estimate, _ := objectiveOf(result.Configurations[0], spec.ObjectiveNameSloMaxRps)
	if !estimate.IsLowerBound {
		t.Errorf("c1's estimate is a lower bound: %+v", estimate)
	}
	// A lower-bound winner over a measured runner-up still wins: its true value is higher still.
	for i := range censored {
		censored[i].sloMax = 400
	}
	result = mustCompare(t, runs(append(censored, repeats("B", 400, 300, 310, 305)...)...), spec.ObjectiveNameSloMaxRps)
	if result.Rankings[0].WinnerId == nil || *result.Rankings[0].WinnerId != "c1" {
		t.Errorf("a lower-bound leader beats a measured runner-up: %+v", result.Rankings[0])
	}
}

// TestATopOfLadderSLOMaxIsAFloor: one run that held its SLOs at its top stage (the SLO-max is that
// stage's rate, not interpolated, no stage failed) has an SLO-max that is only a floor; a run that
// failed a stage has a measured one.
func TestATopOfLadderSLOMaxIsAFloor(t *testing.T) {
	floor := fixture{id: "A", knobs: knobs(1), offered: []float64{2, 4, 8}, sloMax: 8.24, neverFailed: true}
	measured := fixture{id: "B", knobs: knobs(2), offered: []float64{7.5, 10.71, 13.92}, sloMax: 13.4}
	result := mustCompare(t, runs(floor, measured), spec.ObjectiveNameSloMaxRps)
	if estimate, _ := objectiveOf(result.Configurations[0], spec.ObjectiveNameSloMaxRps); estimate.Value == nil || !estimate.IsLowerBound || estimate.Samples != 1 {
		t.Errorf("the run that never failed: %+v", estimate)
	}
	if estimate, _ := objectiveOf(result.Configurations[1], spec.ObjectiveNameSloMaxRps); estimate.Value == nil || estimate.IsLowerBound {
		t.Errorf("the run that failed a stage: %+v", estimate)
	}
}

// TestTheSharedPresetIsNamed: the comparison names the workload preset only
// when every run named the same one.
func TestTheSharedPresetIsNamed(t *testing.T) {
	named := func(fixtures []Run, presets ...*spec.PresetRef) []Run {
		for i := range fixtures {
			fixtures[i].Spec.WorkloadPreset = presets[i]
		}
		return fixtures
	}
	chat := &spec.PresetRef{Name: "chat-short", Version: 1}
	rag := &spec.PresetRef{Name: "rag-prefill", Version: 1}
	pair := func() []Run {
		return runs(fixture{id: "A", knobs: knobs(100), sloMax: 100}, fixture{id: "B", knobs: knobs(400), sloMax: 300})
	}
	same := mustCompare(t, named(pair(), chat, &spec.PresetRef{Name: "chat-short", Version: 1}), spec.ObjectiveNameSloMaxRps)
	if got := same.Comparability.WorkloadPreset; got == nil || *got != *chat {
		t.Errorf("both runs used chat-short@1: preset = %v", got)
	}
	for name, input := range map[string][]Run{
		"one without a preset": named(pair(), chat, nil),
		"different presets":    named(pair(), chat, rag),
		"no presets":           pair(),
	} {
		if got := mustCompare(t, input, spec.ObjectiveNameSloMaxRps).Comparability.WorkloadPreset; got != nil {
			t.Errorf("%s: preset = %v, want none", name, got)
		}
	}
}

// Model servers compare by SLO RPS per GPU, routers per core, anything else by SLO-max RPS.
func TestDefaultObjectivePerTargetType(t *testing.T) {
	for targetType, want := range map[spec.TargetType]spec.ObjectiveName{
		spec.TargetTypeVllm:             spec.ObjectiveNameSloRpsPerGpu,
		spec.TargetTypeSglang:           spec.ObjectiveNameSloRpsPerGpu,
		spec.TargetTypeBifrost:          spec.ObjectiveNameSloRpsPerCore,
		spec.TargetTypeLitellm:          spec.ObjectiveNameSloRpsPerCore,
		spec.TargetTypeOpenaiCompatible: spec.ObjectiveNameSloMaxRps,
	} {
		if got := DefaultObjective(targetType); got != want {
			t.Errorf("%s: objective %s, want %s", targetType, got, want)
		}
	}
}

// vLLM against SGLang: the same workload, model, hardware and SLOs make the
// server a compared dimension, a varied knob.
func serverFixture(id string, server spec.TargetType, sloMax float64) fixture {
	return fixture{id: id, sloMax: sloMax, gpus: 1, targetType: server, model: "qwen-0.5b", hardware: "NVIDIA-GeForce-RTX-3070"}
}

func TestVLLMAndSGLangCompareAsTheServerDimension(t *testing.T) {
	input := runs(serverFixture("A", spec.TargetTypeVllm, 100), serverFixture("B", spec.TargetTypeSglang, 140))
	result := mustCompare(t, input, "")
	if !result.Comparability.IsComparable {
		t.Fatalf("comparability: %+v", result.Comparability)
	}
	if len(result.VariedKnobs) != 1 || result.VariedKnobs[0] != ServerKnob {
		t.Errorf("varied knobs = %v, want [server]", result.VariedKnobs)
	}
	if result.Comparability.TargetType != nil {
		t.Errorf("a mixed comparison has no one target type: %v", *result.Comparability.TargetType)
	}
	servers := map[string]bool{}
	for _, configuration := range result.Configurations {
		server, _ := configuration.Knobs[ServerKnob].(string)
		servers[server] = true
	}
	if !servers["vllm"] || !servers["sglang"] || len(result.Configurations) != 2 {
		t.Errorf("configurations = %+v", result.Configurations)
	}
	if result.Rankings[0].Objective != spec.ObjectiveNameSloRpsPerGpu {
		t.Errorf("objective = %s, want the model servers' default", result.Rankings[0].Objective)
	}
}

func TestVLLMAndSGLangNeedTheSameModelAndKnownHardware(t *testing.T) {
	otherModel := serverFixture("B", spec.TargetTypeSglang, 140)
	otherModel.model = "llama-8b"
	result := mustCompare(t, runs(serverFixture("A", spec.TargetTypeVllm, 100), otherModel), "")
	if result.Comparability.IsComparable || !hasIssue(result.Comparability, spec.ComparisonIssueCodeTargetTypeDiffers) {
		t.Errorf("different models: %+v", result.Comparability)
	}
	otherGPU := serverFixture("B", spec.TargetTypeSglang, 140)
	otherGPU.hardware = "NVIDIA-A100-SXM4-80GB"
	result = mustCompare(t, runs(serverFixture("A", spec.TargetTypeVllm, 100), otherGPU), "")
	if result.Comparability.IsComparable || !hasIssue(result.Comparability, spec.ComparisonIssueCodeHardwareDiffers) {
		t.Errorf("different hardware: %+v", result.Comparability)
	}
	unknownA, unknownB := serverFixture("A", spec.TargetTypeVllm, 100), serverFixture("B", spec.TargetTypeSglang, 140)
	unknownA.hardware, unknownB.hardware = "", ""
	result = mustCompare(t, runs(unknownA, unknownB), "")
	if result.Comparability.IsComparable || !hasIssue(result.Comparability, spec.ComparisonIssueCodeHardwareDiffers) {
		t.Errorf("unknown hardware: %+v", result.Comparability)
	}
}

func TestVLLMAndSGLangMatchOnGPUModelAndCountOnly(t *testing.T) {
	// A Kubernetes run (a node label) against one declared from a host record
	// (nvidia-smi's name), with different drivers and so different profile ids.
	onCluster := serverFixture("A", spec.TargetTypeVllm, 100)
	onCluster.profileID = "hw-cluster"
	declared := serverFixture("B", spec.TargetTypeSglang, 140)
	declared.hardware, declared.profileID = "NVIDIA GeForce RTX 3070", "hw-declared"
	result := mustCompare(t, runs(onCluster, declared), "")
	if !result.Comparability.IsComparable || hasIssue(result.Comparability, spec.ComparisonIssueCodeHardwareDiffers) {
		t.Fatalf("the same GPU model and count: %+v", result.Comparability)
	}
	twoGPUs := declared
	twoGPUs.gpus = 2
	result = mustCompare(t, runs(onCluster, twoGPUs), "")
	if result.Comparability.IsComparable || !hasIssue(result.Comparability, spec.ComparisonIssueCodeHardwareDiffers) {
		t.Errorf("one GPU against two: %+v", result.Comparability)
	}
	unnamed := declared
	unnamed.hardware = "unknown"
	result = mustCompare(t, runs(onCluster, unnamed), "")
	if result.Comparability.IsComparable {
		t.Errorf("a GPU no label names is unknown hardware: %+v", result.Comparability)
	}
}

func TestRoutersAndModelServersStillNeverMix(t *testing.T) {
	router := serverFixture("B", spec.TargetTypeBifrost, 140)
	result := mustCompare(t, runs(serverFixture("A", spec.TargetTypeVllm, 100), router), "")
	if result.Comparability.IsComparable || !hasIssue(result.Comparability, spec.ComparisonIssueCodeTargetTypeDiffers) {
		t.Errorf("vllm and bifrost: %+v", result.Comparability)
	}
	if slices.Contains(result.VariedKnobs, ServerKnob) {
		t.Error("the server knob is only for vLLM against SGLang")
	}
}

func TestOneServerComparisonsAreUnchanged(t *testing.T) {
	result := mustCompare(t, runs(serverFixture("A", spec.TargetTypeSglang, 100), serverFixture("B", spec.TargetTypeSglang, 140)), "")
	if slices.Contains(result.VariedKnobs, ServerKnob) || result.Comparability.TargetType == nil || *result.Comparability.TargetType != spec.TargetTypeSglang {
		t.Errorf("varied %v, target type %v", result.VariedKnobs, result.Comparability.TargetType)
	}
}

// TestAFloorIsLeftOutBesideMeasuredRuns: a tuning session's runs of LMCache on and off. Each
// configuration's first run held its SLOs at its ladder's top (8.24 and 14.38 RPS, floors); the
// confirmation runs on a shared ladder measured 18.32 and 15.60 with LMCache, 13.42 and 13.38
// without. LMCache's floor is below its measured mean, so it says nothing: it is left out, counted,
// and the estimate is measured. Without LMCache, the floor is above the measured mean, a rate the
// configuration held: it stays pooled, and the estimate stays a lower bound. A configuration with
// only a floor is a lower bound too.
func TestAFloorIsLeftOutBesideMeasuredRuns(t *testing.T) {
	confirm := []float64{13.08, 18.69, 24.3}
	lmcache := []fixture{
		{id: "A0", knobs: knobs(1), offered: []float64{2, 4, 8}, sloMax: 8.24, neverFailed: true},
		{id: "A1", knobs: knobs(1), offered: confirm, sloMax: 18.32},
		{id: "A2", knobs: knobs(1), offered: confirm, sloMax: 15.60},
	}
	none := []fixture{
		{id: "B0", knobs: knobs(2), offered: []float64{7.5, 10.71, 13.92}, sloMax: 14.38, neverFailed: true},
		{id: "B1", knobs: knobs(2), offered: confirm, sloMax: 13.42},
		{id: "B2", knobs: knobs(2), offered: confirm, sloMax: 13.38},
	}
	result := mustCompare(t, runs(append(lmcache, none...)...), spec.ObjectiveNameSloMaxRps)
	for i, want := range []struct {
		value, low, high float64
		samples, left    int
		lowerBound       bool
	}{{16.96, 0, 34.24, 2, 1, false}, {13.7267, 12.32, 15.13, 3, 0, true}} {
		estimate, _ := objectiveOf(result.Configurations[i], spec.ObjectiveNameSloMaxRps)
		if estimate.Value == nil || math.Abs(*estimate.Value-want.value) > 0.005 || estimate.CiLow == nil ||
			math.Abs(*estimate.CiLow-want.low) > 0.01 || math.Abs(*estimate.CiHigh-want.high) > 0.01 ||
			estimate.Samples != want.samples || estimate.FloorsLeftOut != want.left || estimate.IsLowerBound != want.lowerBound {
			t.Errorf("%s: %+v, want %+v", result.Configurations[i].Id, estimate, want)
		}
	}
	if ranking := result.Rankings[0]; ranking.Order[0].ConfigurationId != "c1" {
		t.Errorf("LMCache ranks first: %+v", ranking)
	}
	only := mustCompare(t, runs(lmcache[0], none[1]), spec.ObjectiveNameSloMaxRps)
	if estimate, _ := objectiveOf(only.Configurations[0], spec.ObjectiveNameSloMaxRps); !estimate.IsLowerBound || estimate.FloorsLeftOut != 0 || estimate.Samples != 1 {
		t.Errorf("only a floor: %+v, want a lower bound from it", estimate)
	}
}

// sessionRun is a tuning session's run of the configuration seqs names, on a
// ladder of the given kind (LabelLadder).
func sessionRun(id string, sloMax float64, seqs int, kind spec.ProposalLadderKind, ladder ...float64) Run {
	f := serverFixture(id, spec.TargetTypeVllm, sloMax)
	f.knobs = spec.RunSpecKnobs{"vllm.max_num_seqs": float64(seqs)}
	return onSessionLadder(onLadder(f.run(), ladder...), kind)
}

// sessionRuns is a session's experiment: the baseline's probe, more screening
// runs than full-ladder ones (all on one screening ladder), and full-ladder
// repeats of the two configurations it confirmed, one of which was probed too.
func sessionRuns() []Run {
	probe, screen, full := []float64{5, 10}, []float64{8, 12, 16}, []float64{5, 10, 20, 40}
	const probeKind, screenKind, fullKind = spec.ProposalLadderKindProbe, spec.ProposalLadderKindScreen, spec.ProposalLadderKindFull
	runs := []Run{sessionRun("R00", 60, 64, probeKind, probe...), sessionRun("R01", 100, 128, probeKind, probe...)}
	for i, seqs := range []int{96, 160, 192, 224, 288, 320, 352} {
		runs = append(runs, sessionRun(fmt.Sprintf("R1%d", i), 80+float64(i), seqs, screenKind, screen...))
	}
	return append(runs,
		sessionRun("R21", 100, 128, fullKind, full...), sessionRun("R22", 102, 128, fullKind, full...),
		sessionRun("R23", 140, 256, fullKind, full...), sessionRun("R24", 142, 256, fullKind, full...))
}

// TestASessionsExperimentRanksItsConfirmedConfigurations: the experiment
// ranks the two configurations the session confirmed, on their full-ladder
// runs, though the screening runs outnumber them. The confirmed
// configuration's probe run is excluded; a configuration with only probe or
// screening runs, the baseline among them, is listed with its estimates but
// not ranked. Compare, the tuning loop's own, still calls the set not
// comparable.
func TestASessionsExperimentRanksItsConfirmedConfigurations(t *testing.T) {
	input := sessionRuns()
	result := mustExperiment(t, input, spec.ObjectiveNameSloMaxRps)
	if !result.Comparability.IsComparable || hasIssue(result.Comparability, spec.ComparisonIssueCodeLadderDiffers) {
		t.Fatalf("comparability %+v, want comparable on the full ladder", result.Comparability)
	}
	confirmed, other := configurationOf(t, result, "R23"), configurationOf(t, result, "R21")
	if !slices.Equal(confirmed.RunIds, []string{"R23", "R24"}) || !slices.Equal(other.RunIds, []string{"R21", "R22"}) {
		t.Errorf("confirmed runs %v and %v, want only the full-ladder ones", confirmed.RunIds, other.RunIds)
	}
	if len(result.ExcludedRuns) != 1 || result.ExcludedRuns[0].RunId != "R01" ||
		result.ExcludedRuns[0].Reason != "a probe-ladder run of a configuration the session ranks on its full-ladder runs" {
		t.Errorf("excluded %+v, want the confirmed configuration's probe run", result.ExcludedRuns)
	}
	if len(result.Rankings) == 0 || len(result.Rankings[0].Order) != 2 || result.Rankings[0].Order[0].ConfigurationId != confirmed.Id {
		t.Fatalf("rankings %+v, want the two confirmed configurations, %s first", result.Rankings, confirmed.Id)
	}
	if len(result.Configurations) != 10 {
		t.Errorf("%d configurations, want every one listed", len(result.Configurations))
	}
	baseline := configurationOf(t, result, "R00")
	if baseline.UnrankedReason == nil || baseline.ReferenceTtftP95Seconds != nil || baseline.IsPareto {
		t.Errorf("baseline %+v, want unranked, with no p95 TTFT at the full ladder's stage and off the Pareto set", baseline)
	}
	if estimate, _ := objectiveOf(baseline, spec.ObjectiveNameSloMaxRps); estimate.Value == nil || *estimate.Value != 60 {
		t.Errorf("baseline SLO-max %+v, want its probe run's 60: the session reads it for its progress", estimate)
	}
	for _, id := range result.ParetoConfigurationIds {
		if id != confirmed.Id && id != other.Id {
			t.Errorf("Pareto set %v holds an unranked configuration", result.ParetoConfigurationIds)
		}
	}
	if loop := mustCompare(t, input, spec.ObjectiveNameSloMaxRps); loop.Comparability.IsComparable || len(loop.ExcludedRuns) != 0 {
		t.Errorf("Compare: comparability %+v, excluded %+v, want ladder_differs and nothing excluded", loop.Comparability, loop.ExcludedRuns)
	}
}

// TestASessionsExperimentStillNeedsTheSameWorkload: the ladder is the only
// difference a session's labels excuse.
func TestASessionsExperimentStillNeedsTheSameWorkload(t *testing.T) {
	input := sessionRuns()
	input[len(input)-1].Model = &spec.RunCapacityModel{Identity: spec.ModelIdentity{WorkloadHash: "sha256:other"}}
	result := mustExperiment(t, input, spec.ObjectiveNameSloMaxRps)
	if result.Comparability.IsComparable || !hasIssue(result.Comparability, spec.ComparisonIssueCodeWorkloadDiffers) || len(result.ExcludedRuns) != 0 {
		t.Errorf("comparability %+v, excluded %+v, want workload_differs and nothing excluded", result.Comparability, result.ExcludedRuns)
	}
}

// TestASessionsFullLadderStragglerIsLeftOut: a full-ladder run that stopped a
// stage early does not send the experiment back to not comparable; it is left
// out, with its reason, and the others are ranked.
func TestASessionsFullLadderStragglerIsLeftOut(t *testing.T) {
	input := append(sessionRuns(), sessionRun("R25", 101, 128, spec.ProposalLadderKindFull, 5, 10, 20))
	result := mustExperiment(t, input, spec.ObjectiveNameSloMaxRps)
	if !result.Comparability.IsComparable {
		t.Fatalf("comparability %+v, want comparable on the full ladder most runs share", result.Comparability)
	}
	if !slices.ContainsFunc(result.ExcludedRuns, func(run spec.ExcludedRun) bool {
		return run.RunId == "R25" && strings.HasPrefix(run.Reason, "a full-ladder run whose load steps differ")
	}) {
		t.Errorf("excluded %+v, want R25 with its load steps", result.ExcludedRuns)
	}
}

// TestASessionsUnlabelledRunsSayWhat: a run without the ladder label, as a
// hand-made one would be, is named for what it is.
func TestASessionsUnlabelledRunsSayWhat(t *testing.T) {
	confirmed := sessionRun("R30", 100, 128, spec.ProposalLadderKindFull, 5, 10)
	other := sessionRun("R31", 90, 512, spec.ProposalLadderKindFull, 5, 10)
	confirmed.Spec.Labels, other.Spec.Labels = nil, nil
	result := mustExperiment(t, append(sessionRuns(), confirmed, other), spec.ObjectiveNameSloMaxRps)
	if !slices.ContainsFunc(result.ExcludedRuns, func(run spec.ExcludedRun) bool {
		return run.RunId == "R30" && run.Reason == "a run outside the session's full ladder of a configuration the session ranks on its full-ladder runs"
	}) {
		t.Errorf("excluded %+v, want R30 as a run outside the full ladder", result.ExcludedRuns)
	}
	if reason := configurationOf(t, result, "R31").UnrankedReason; reason == nil || *reason != unrankedReason {
		t.Errorf("R31's configuration unranked for %v, want %q", reason, unrankedReason)
	}
}

// missedAt gives a run without an SLO-max a measured TTFT miss at each stage from index on, and a
// result met below it.
func missedAt(run Run, index int) Run {
	observed := 9.0
	for i := range run.Analysis.Stages {
		run.Analysis.Stages[i].SloResults = []spec.SloResult{{Slo: spec.SloNameTtftP95, Threshold: 1, Observed: &observed, IsMet: i < index}}
	}
	return run
}

func sloMaxRanking(result spec.Comparison) *spec.ObjectiveRanking {
	for i := range result.Rankings {
		if result.Rankings[i].Objective == spec.ObjectiveNameSloMaxRps {
			return &result.Rankings[i]
		}
	}
	return nil
}

// Stages offer 50 and 100 RPS.
func TestAConfigurationThatNeverMeetsItsSLOsLoses(t *testing.T) {
	never := func(ids ...string) []Run {
		var failing []Run
		for _, id := range ids {
			failing = append(failing, missedAt(fixture{id: id, knobs: knobs(2)}.run(), 0))
		}
		return failing
	}
	best := func(values ...float64) []Run { return runs(repeats("A", 1, values...)...) }

	result := mustCompare(t, append(best(80, 81, 82), never("B0", "B1", "B2")...), spec.ObjectiveNameSloMaxRps)
	ranking := sloMaxRanking(result)
	if ranking == nil || ranking.WinnerId == nil || *ranking.WinnerId != "c1" || ranking.Confidence != spec.ComparisonConfidenceHigh {
		t.Fatalf("c1 holds 80 RPS and c2 fails at 50, so c1 wins: %+v", ranking)
	}
	if !strings.Contains(ranking.Reason, "c2 missed its SLOs in every run") || !strings.Contains(ranking.Reason, "below 50") || len(ranking.Order) != 1 {
		t.Errorf("ranking = %+v", ranking)
	}
	if result.Recommendation == nil || result.Recommendation.ConfigurationId != "c1" {
		t.Errorf("recommendation = %+v", result.Recommendation)
	}
	if estimate, _ := objectiveOf(result.Configurations[1], spec.ObjectiveNameSloMaxRps); estimate.Value != nil {
		t.Errorf("c2 still has no value: %+v", estimate)
	}

	// The best one's interval reaches down to 50.
	if ranking := sloMaxRanking(mustCompare(t, append(best(40, 80), never("B")...), spec.ObjectiveNameSloMaxRps)); ranking == nil || ranking.WinnerId != nil {
		t.Errorf("a wide interval wins nothing: %+v", ranking)
	}
	// Single samples need twice the noise floor.
	if ranking := sloMaxRanking(mustCompare(t, append(best(54), never("B")...), spec.ObjectiveNameSloMaxRps)); ranking == nil || ranking.WinnerId != nil {
		t.Errorf("8%% above the ceiling is noise: %+v", ranking)
	}
	if ranking := sloMaxRanking(mustCompare(t, append(best(60), never("B")...), spec.ObjectiveNameSloMaxRps)); ranking == nil || ranking.WinnerId == nil {
		t.Errorf("20%% above the ceiling wins: %+v", ranking)
	}
	// The winner among the measured ones still has to beat its runner-up.
	close := append(best(80, 81, 82), runs(repeats("C", 3, 80, 81, 82)...)...)
	if ranking := sloMaxRanking(mustCompare(t, append(close, never("B")...), spec.ObjectiveNameSloMaxRps)); ranking == nil || ranking.WinnerId != nil {
		t.Errorf("c1 and c3 overlap: %+v", ranking)
	}
	// Nothing held its SLOs.
	if ranking := sloMaxRanking(mustCompare(t, append(never("B"), missedAt(fixture{id: "D", knobs: knobs(4)}.run(), 0)), spec.ObjectiveNameSloMaxRps)); ranking != nil {
		t.Errorf("two configurations with no value are not ranked: %+v", ranking)
	}
}

// Without a measured miss at the lowest judged stage in every run there is no ceiling, and a
// missing value still means no ranking.
func TestAnUnexplainedMissingValueIsStillNotRanked(t *testing.T) {
	good := fixture{id: "A", knobs: knobs(1), sloMax: 90}.run()
	bad := func(id string) Run { return missedAt(fixture{id: id, knobs: knobs(2)}.run(), 0) }

	underpowered := bad("B")
	for i := range underpowered.Analysis.Stages {
		underpowered.Analysis.Stages[i].SloResults[0].Observed = nil
	}
	allFailed := bad("B")
	for i := range allFailed.Analysis.Quality.Stages {
		allFailed.Analysis.Quality.Stages[i] = spec.StageQuality{StageIndex: i, IsExcluded: true, Issues: []spec.QualityIssue{{Code: spec.QualityIssueCodeNoSuccessfulRequests}}}
	}
	mixed := fixture{id: "C", knobs: knobs(2), sloMax: 60}.run()
	// The first stage missed, but the one above met the SLOs; bench was its limit, so it counts for no SLO-max.
	coldStart := bad("B")
	coldStart.Analysis.Stages[1].SloResults[0].IsMet = true
	coldStart.Analysis.Quality.Stages[1].IsValid, coldStart.Analysis.Quality.Stages[1].IsExcluded = false, true
	for name, others := range map[string][]Run{
		"a higher stage met its SLOs": {coldStart},
		"too few samples to judge":    {underpowered}, "every request failed": {allFailed}, "one repeat has a value": {bad("B"), mixed},
	} {
		if ranking := sloMaxRanking(mustCompare(t, append([]Run{good}, others...), spec.ObjectiveNameSloMaxRps)); ranking != nil {
			t.Errorf("%s: %+v", name, ranking)
		}
	}
}

func TestACeilingPerGPUUsesTheRunsReplicas(t *testing.T) {
	good := fixture{id: "A", knobs: knobs(1), sloMax: 90, gpus: 2, hardware: "h"}.run()
	bad := missedAt(fixture{id: "B", knobs: knobs(2), gpus: 2, hardware: "h"}.run(), 0)
	per := func(result spec.Comparison) *spec.ObjectiveRanking {
		for i := range result.Rankings {
			if result.Rankings[i].Objective == spec.ObjectiveNameSloRpsPerGpu {
				return &result.Rankings[i]
			}
		}
		return nil
	}
	if ranking := per(mustCompare(t, []Run{good, bad}, spec.ObjectiveNameSloRpsPerGpu)); ranking != nil {
		t.Errorf("an unknown replica count gives no ceiling: %+v", ranking)
	}
	bad.Model.ReadyReplicas = 1
	ranking := per(mustCompare(t, []Run{good, bad}, spec.ObjectiveNameSloRpsPerGpu))
	if ranking == nil || ranking.WinnerId == nil || !strings.Contains(ranking.Reason, "below 25") {
		t.Errorf("50 RPS over 2 GPUs is a ceiling of 25: %+v", ranking)
	}
}

// A follow-up's source run may name no experiment: it is no other experiment's run.
func TestARunWithNoExperimentIsNotOfADifferentOne(t *testing.T) {
	differs := func(result spec.Comparison) bool {
		return slices.ContainsFunc(result.Comparability.Issues, func(issue spec.ComparisonIssue) bool {
			return issue.Code == spec.ComparisonIssueCodeExperimentDiffers
		})
	}
	source := fixture{id: "A", knobs: knobs(1), sloMax: 60}.run()
	source.Spec.Experiment = nil
	change := fixture{id: "B", knobs: knobs(2), sloMax: 90}.run()
	result := mustCompare(t, []Run{source, change}, spec.ObjectiveNameSloMaxRps)
	if differs(result) || result.Experiment == nil || *result.Experiment != "exp" {
		t.Errorf("experiment %v, issues %+v", result.Experiment, result.Comparability.Issues)
	}
	other := "other"
	source.Spec.Experiment = &other
	if result := mustCompare(t, []Run{source, change}, spec.ObjectiveNameSloMaxRps); !differs(result) || result.Experiment != nil {
		t.Errorf("two experiments differ: %v, %+v", result.Experiment, result.Comparability.Issues)
	}
}
