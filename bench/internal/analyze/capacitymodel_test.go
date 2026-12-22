package analyze_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/servtuner/servtuner/bench/internal/analyze"
	"github.com/servtuner/servtuner/bench/internal/analyze/analyzetest"
	"github.com/servtuner/servtuner/bench/internal/analyze/queueing"
	"github.com/servtuner/servtuner/bench/internal/bundle"
	"github.com/servtuner/servtuner/bench/internal/spec"
)

func TestTheCapacityModelIsWrittenPerReplica(t *testing.T) {
	dir := writeScenario(t, analyzetest.ScenarioNamed("clean-ladder"))
	result, err := analyze.AnalyzeBundle(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, bundle.CapacityModelJSON))
	if err != nil {
		t.Fatal(err)
	}
	model, err := spec.Parse[spec.RunCapacityModel](spec.SchemaCapacityModel, raw)
	if err != nil {
		t.Fatal(err)
	}
	if model.ReadyReplicas < 1 || len(model.Stages) != len(result.Stages) {
		t.Fatalf("model = %+v", model)
	}
	for i, stage := range model.Stages {
		want := result.Stages[i].AchievedRps / float64(model.ReadyReplicas)
		if stage.RpsPerReplica != want {
			t.Errorf("stage %d: %v RPS per replica, want %v", i, stage.RpsPerReplica, want)
		}
	}
	if model.Identity.QualityGrade != result.Quality.Grade || len(model.Identity.WorkloadHash) != 64 {
		t.Errorf("identity = %+v", model.Identity)
	}
}

// The planner sees only the model, so the model says which excluded stage the
// target fell behind in: the run's own SLO-max counts it as the failing stage.
func TestTheCapacityModelMarksASaturatedStage(t *testing.T) {
	excluded := func(index int, code spec.QualityIssueCode) spec.StageQuality {
		return spec.StageQuality{StageIndex: index, IsExcluded: true, Issues: []spec.QualityIssue{{Code: code}}}
	}
	analysis := spec.AnalysisResult{
		Stages: []spec.StageAggregate{{StageIndex: 0}, {StageIndex: 1}, {StageIndex: 2}},
		Quality: spec.RunQuality{Stages: []spec.StageQuality{
			{StageIndex: 0, IsValid: true}, excluded(1, spec.QualityIssueCodeClientBound), excluded(2, spec.QualityIssueCodeTargetSaturated),
		}},
	}
	model, err := analyze.BuildCapacityModel(spec.RunSpec{}, "run", "", analysis, analyze.Outputs{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []bool{false, false, true} {
		if marked := model.Stages[i].IsTargetSaturated; (marked != nil && *marked) != want {
			t.Errorf("stage %d: is_target_saturated %v, want %v", i, marked, want)
		}
	}
}

// The planner counts the streams past their first token as the run's page does,
// so the model carries the whole request's time when a slot is not held for it.
func TestTheCapacityModelCarriesTheWholeRequestWhenStreaming(t *testing.T) {
	for _, streaming := range []bool{true, false} {
		outputs := analyze.Outputs{}
		outputs.Queue = &queueing.Input{
			SlotIsFirstToken: streaming, MeanE2ESeconds: 4,
			Operating: queueing.StageStats{MeanSeconds: 1, P99Seconds: 2},
		}
		model, err := analyze.BuildCapacityModel(spec.RunSpec{}, "run", "", spec.AnalysisResult{}, outputs, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := model.Queueing.E2EMeanSeconds; (got != nil) != streaming || streaming && *got != 4 {
			t.Errorf("streaming %v: e2e_mean_seconds = %v", streaming, got)
		}
	}
}

func TestTheWorkloadHashIgnoresTheSeedButNotTheMix(t *testing.T) {
	var workload spec.Workload
	if err := json.Unmarshal([]byte(`{"streaming": true, "dataset": {"type": "synthetic", "input_tokens": {"mean": 128}, "output_tokens": {"mean": 32}}}`), &workload); err != nil {
		t.Fatal(err)
	}
	base, _ := analyze.WorkloadHash(workload, "")
	seeded := workload
	seeded.Seed = 42
	if hash, _ := analyze.WorkloadHash(seeded, ""); hash != base {
		t.Error("the seed changed the workload hash")
	}
	other := workload
	other.Streaming = false
	if hash, _ := analyze.WorkloadHash(other, ""); hash == base {
		t.Error("a different request mix has the same hash")
	}
	// The same conversation block sent staggered is another mix, so its runs
	// do not compare with aligned ones, which recorded no layout.
	if hash, _ := analyze.WorkloadHash(workload, spec.WorkloadInfoConversationLayoutStaggered); hash == base {
		t.Error("the conversation layout did not change the workload hash")
	}
}

// The router's memory line reaches capacity_model.json with the request size
// it was measured at, for the planner's m(s).
func TestTheCapacityModelCarriesTheMemoryLine(t *testing.T) {
	_, dir := analyzeGolden(t, "bifrost-throttled")
	encoded, err := os.ReadFile(filepath.Join(dir, bundle.CapacityModelJSON))
	if err != nil {
		t.Fatal(err)
	}
	var model spec.RunCapacityModel
	if err := json.Unmarshal(encoded, &model); err != nil {
		t.Fatal(err)
	}
	memory := model.Memory
	if memory == nil || memory.BytesPerInFlight <= 0 || memory.Stages < 2 {
		t.Fatalf("memory = %+v", memory)
	}
	if memory.RequestBytesMean == nil || *memory.RequestBytesMean != analyzetest.SyntheticRequestBytes {
		t.Errorf("request_bytes_mean = %v", memory.RequestBytesMean)
	}
	if memory.QueueSize == nil || memory.LimitHeadroom == nil {
		t.Errorf("B and h_lim missing: %+v", memory)
	}
}

// TestTheCapacityModelNamesItsPreset: the identity carries the run's preset,
// so a plan built from it can name the workload.
func TestTheCapacityModelNamesItsPreset(t *testing.T) {
	dir := writeScenario(t, analyzetest.ScenarioNamed("clean-ladder"))
	path := filepath.Join(dir, bundle.ResolvedSpecJSON)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var resolved map[string]any
	if err := json.Unmarshal(raw, &resolved); err != nil {
		t.Fatal(err)
	}
	resolved["workload_preset"] = map[string]any{"name": "chat-short", "version": 1}
	if raw, err = json.Marshal(resolved); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := analyze.AnalyzeBundle(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	modelRaw, err := os.ReadFile(filepath.Join(dir, bundle.CapacityModelJSON))
	if err != nil {
		t.Fatal(err)
	}
	model, err := spec.Parse[spec.RunCapacityModel](spec.SchemaCapacityModel, modelRaw)
	if err != nil {
		t.Fatal(err)
	}
	if preset := model.Identity.WorkloadPreset; preset == nil || preset.Name != "chat-short" || preset.Version != 1 {
		t.Errorf("identity preset = %v", preset)
	}
}
