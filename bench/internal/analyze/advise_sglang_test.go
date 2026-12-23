package analyze

import (
	"slices"
	"testing"
	"time"

	"github.com/servtuner/servtuner/bench/internal/analyze/advisors/sglang"
	"github.com/servtuner/servtuner/bench/internal/analyze/aggregate"
	"github.com/servtuner/servtuner/bench/internal/analyze/input"
	"github.com/servtuner/servtuner/bench/internal/analyze/signals"
	"github.com/servtuner/servtuner/bench/internal/analyze/sizing"
	"github.com/servtuner/servtuner/bench/internal/spec"
	"github.com/servtuner/servtuner/bench/internal/target"
)

func sglangRun(targetType spec.TargetType) (input.Run, spec.AnalysisResult, []input.Stage, *sizing.Outputs) {
	start := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	at := func(seconds int) time.Time { return start.Add(time.Duration(seconds) * time.Second) }
	gauge := func(values ...float64) []input.Series {
		one := input.Series{Labels: map[string]string{"pod": "sglang-0", "tp_rank": "0"}}
		for i, value := range values {
			one.Samples = append(one.Samples, input.Sample{At: at(10 * i), Value: value})
		}
		return []input.Series{one}
	}
	ref := func(name string) input.SeriesRef { return input.SeriesRef{Catalog: spec.CatalogNameSglang, Name: name} }
	run := input.Run{
		Spec: spec.RunSpec{Target: spec.Target{Type: targetType}},
		Matrix: input.MapMatrix{
			ref("num_running_reqs"): gauge(30, 60, 64),
			ref("num_queue_reqs"):   gauge(0, 5, 20),
			ref("token_usage"):      gauge(0.6, 0.97, 0.98),
		},
		CapturedKnobs: map[string]spec.KnobValue{
			target.KnobSGLangMemFractionStatic: 0.7,
			target.KnobSGLangSchedulePolicy:    "fcfs",
			target.KnobSGLangDisableRadixCache: false,
		},
	}
	stages := []input.Stage{{Index: 0, Start: at(0), End: at(30)}}
	analysis := spec.AnalysisResult{
		Quality: spec.RunQuality{Stages: []spec.StageQuality{{IsValid: true}}},
		Stages:  []spec.StageAggregate{{AchievedRps: 12}},
	}
	operating := 0
	outputs := &sizing.Outputs{}
	outputs.Recommendations.OperatingPoint.StageIndex = &operating
	return run, analysis, stages, outputs
}

func TestSGLangAdvisorRunsOnlyForSGLangTargets(t *testing.T) {
	run, analysis, stages, outputs := sglangRun(spec.TargetTypeVllm)
	if err := adviseSGLang(run, analysis, stages, outputs); err != nil || len(outputs.Recommendations.Recommendations) != 0 {
		t.Fatalf("a vLLM run got SGLang advice: %v %v", outputs.Recommendations.Recommendations, err)
	}
	run, analysis, stages, outputs = sglangRun(spec.TargetTypeSglang)
	if err := adviseSGLang(run, analysis, stages, outputs); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, recommendation := range outputs.Recommendations.Recommendations {
		got = append(got, recommendation.Rule)
	}
	if !slices.Equal(got, []string{sglang.RuleKVBound}) {
		t.Errorf("rules = %v", got)
	}
}

func TestSGLangKnobsReadTheCapturedFlags(t *testing.T) {
	knobs := sglangKnobs(map[string]spec.KnobValue{
		target.KnobSGLangMemFractionStatic:  0.8,
		target.KnobSGLangMaxRunningRequests: 128.0,
		target.KnobSGLangSchedulePolicy:     "lpm",
		target.KnobSGLangDisableRadixCache:  true,
	})
	want := sglang.Knobs{MemFractionStatic: 0.8, MaxRunningRequests: 128, SchedulePolicy: "lpm", IsRadixCacheDisabled: true, IsRadixCacheCaptured: true}
	if knobs != want {
		t.Errorf("knobs = %+v", knobs)
	}
	if empty := sglangKnobs(nil); empty != (sglang.Knobs{}) {
		t.Errorf("no captured knobs = %+v", empty)
	}
}

// An SGLang outside Kubernetes (a host server) has no sized workload, yet its
// recommendations name a namespace: the schema requires one, and analyze
// validates recommendations.json as it writes it.
func TestSGLangAdviceOffClusterNamesANamespace(t *testing.T) {
	run, analysis, stages, outputs := sglangRun(spec.TargetTypeSglang)
	if err := adviseSGLang(run, analysis, stages, outputs); err != nil {
		t.Fatal(err)
	}
	if got := outputs.Recommendations.Recommendations[0].Target.Namespace; got != offClusterNamespace {
		t.Errorf("namespace = %q, want %q", got, offClusterNamespace)
	}
	run, analysis, stages, outputs = sglangRun(spec.TargetTypeSglang)
	run.Spec.Target.Metrics = &spec.TargetMetrics{Namespace: "gpu-host"}
	if err := adviseSGLang(run, analysis, stages, outputs); err != nil {
		t.Fatal(err)
	}
	if got := outputs.Recommendations.Recommendations[0].Target.Namespace; got != "gpu-host" {
		t.Errorf("namespace = %q, want the one target.metrics labels it with", got)
	}
}

// A Kubernetes target that nothing was sized for (no stage valid and met the SLOs) is named by
// its RunSpec namespace, never "external".
func TestServerAdviceNamesTheWorkloadNamespaceWhenNothingWasSized(t *testing.T) {
	run, analysis, stages, outputs := sglangRun(spec.TargetTypeSglang)
	run.Spec.Target.Workload = &spec.WorkloadSelector{Namespace: "inference", Selector: map[string]string{"app": "sglang"}}
	if err := adviseSGLang(run, analysis, stages, outputs); err != nil {
		t.Fatal(err)
	}
	if got := outputs.Recommendations.Recommendations[0].Target.Namespace; got != "inference" {
		t.Errorf("namespace = %q, want the workload's", got)
	}
}

// A stage left out only because the server fell behind reaches the advisor, for the running cap alone.
func TestAnOverloadedStageStillShowsTheRunningCap(t *testing.T) {
	saturated := spec.StageQuality{IsExcluded: true, Issues: []spec.QualityIssue{{Code: spec.QualityIssueCodeTargetSaturated}, {Code: spec.QualityIssueCodeSendLagHigh}}}
	gauge := func(value float64) []input.Series {
		start := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
		one := input.Series{Labels: map[string]string{"pod": "p"}}
		for i := range 7 {
			one.Samples = append(one.Samples, input.Sample{At: start.Add(time.Duration(10*i) * time.Second), Value: value})
		}
		return []input.Series{one}
	}
	has := func(outputs *sizing.Outputs, knob string) bool {
		return slices.ContainsFunc(outputs.Recommendations.Recommendations, func(r spec.Recommendation) bool { return r.Subject.Name == knob && r.Recommended != nil })
	}

	run, analysis, stages, outputs := sglangRun(spec.TargetTypeSglang)
	analysis.Quality.Stages[0] = saturated
	run.CapturedKnobs[target.KnobSGLangMaxRunningRequests] = 64.0
	run.Matrix = input.MapMatrix{
		{Catalog: spec.CatalogNameSglang, Name: "num_running_reqs"}: gauge(64),
		{Catalog: spec.CatalogNameSglang, Name: "num_queue_reqs"}:   gauge(200),
		{Catalog: spec.CatalogNameSglang, Name: "token_usage"}:      gauge(0.1),
	}
	if err := adviseSGLang(run, analysis, stages, outputs); err != nil || !has(outputs, target.KnobSGLangMaxRunningRequests) {
		t.Errorf("S3 is missing: %v %+v", err, outputs.Recommendations.Recommendations)
	}

	run, analysis, stages, outputs = sglangRun(spec.TargetTypeVllm)
	stages[0].End = stages[0].Start.Add(time.Minute)
	analysis.Quality.Stages[0] = saturated
	run.CapturedKnobs = map[string]spec.KnobValue{target.KnobVLLMMaxNumSeqs: 4.0}
	run.Matrix = input.MapMatrix{
		{Catalog: spec.CatalogNameVllm, Name: signals.VLLMRunning.Name}:      gauge(4),
		{Catalog: spec.CatalogNameVllm, Name: signals.VLLMWaiting.Name}:      gauge(100),
		{Catalog: spec.CatalogNameVllm, Name: signals.VLLMKVCacheUsage.Name}: gauge(0.06),
	}
	interval := aggregate.ScrapeInterval{Duration: 5 * time.Second}
	if err := adviseVLLM(run, analysis, stages, interval, outputs); err != nil || !has(outputs, target.KnobVLLMMaxNumSeqs) {
		t.Errorf("V1 is missing: %v %+v", err, outputs.Recommendations.Recommendations)
	}
	analysis.Quality.Stages[0].Issues = append(analysis.Quality.Stages[0].Issues, spec.QualityIssue{Code: spec.QualityIssueCodeConfigDrift})
	outputs.Recommendations.Recommendations = nil
	if err := adviseVLLM(run, analysis, stages, interval, outputs); err != nil || has(outputs, target.KnobVLLMMaxNumSeqs) {
		t.Errorf("a stage with a restart is no evidence: %v %+v", err, outputs.Recommendations.Recommendations)
	}
}
