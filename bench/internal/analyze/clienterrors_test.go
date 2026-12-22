package analyze

import (
	"strings"
	"testing"

	"github.com/servtuner/servtuner/bench/internal/analyze/aggregate"
	"github.com/servtuner/servtuner/bench/internal/analyze/input"
	"github.com/servtuner/servtuner/bench/internal/analyze/sizing"
	"github.com/servtuner/servtuner/bench/internal/spec"
)

// A LiteLLM run whose requests nearly all failed, with no LiteLLM series to read: the client's own
// counts still raise X2, with the error classes and the message the server sent.
func TestClientErrorsRaiseAFindingWithoutServerMetrics(t *testing.T) {
	run := input.Run{Spec: spec.RunSpec{Target: spec.Target{Type: spec.TargetTypeLitellm}}}
	repeating := "The model is repeating the same chunk"
	analysis := spec.AnalysisResult{Stages: []spec.StageAggregate{
		{StageIndex: 0, Requests: 580, Errors: 571, ErrorsByClass: []spec.ErrorClassCount{{ErrorClass: "timeout", Count: 1}, {ErrorClass: "stream_error", Count: 570}}},
		{StageIndex: 1, Requests: 580, Errors: 576, ErrorsByClass: []spec.ErrorClassCount{{ErrorClass: "stream_error", Count: 576, Sample: &repeating}}},
	}}
	var outputs sizing.Outputs
	adviseClientErrors(run, analysis, &outputs)
	got := outputs.Recommendations.Recommendations
	if len(got) != 1 || got[0].Rule != RuleClientErrors || *got[0].Evidence[0].StageIndex != 1 {
		t.Fatalf("one X2 at the worst stage: %+v", got)
	}
	if text := got[0].Evidence[0].Text; text != "576 of 580 requests failed (99.3%, above the 1% bound): stream_error 576 (\"The model is repeating the same chunk\")" {
		t.Errorf("evidence = %q", text)
	}
	if got[0].Target.Namespace == "" {
		t.Error("the schema needs a namespace")
	}
}

func TestClientErrorsUseTheMaxErrorRateSLO(t *testing.T) {
	bound := 0.1
	run := input.Run{Spec: spec.RunSpec{Slos: &spec.Slos{MaxErrorRate: &bound}}}
	analysis := spec.AnalysisResult{Stages: []spec.StageAggregate{{Requests: 100, Errors: 5}}}
	var outputs sizing.Outputs
	if adviseClientErrors(run, analysis, &outputs); len(outputs.Recommendations.Recommendations) != 0 {
		t.Errorf("5%% is within a 10%% SLO: %+v", outputs.Recommendations.Recommendations)
	}
	analysis.Stages[0].Errors = 20
	if adviseClientErrors(run, analysis, &outputs); len(outputs.Recommendations.Recommendations) != 1 ||
		!strings.Contains(outputs.Recommendations.Recommendations[0].Evidence[0].Text, "above the 10% bound") {
		t.Errorf("20%% is above it: %+v", outputs.Recommendations.Recommendations)
	}
}

// TestErrorRateBound: analysis.json carries the bound X2 uses, the max_error_rate SLO or else 1%, so
// the web UI reads the same one.
func TestErrorRateBound(t *testing.T) {
	if got := errorRateBound(input.Run{}); got != aggregate.DefaultMaxErrorRate {
		t.Errorf("no SLO: %v, want %v", got, aggregate.DefaultMaxErrorRate)
	}
	slo := 0.05
	if got := errorRateBound(input.Run{Spec: spec.RunSpec{Slos: &spec.Slos{MaxErrorRate: &slo}}}); got != slo {
		t.Errorf("max_error_rate 5%%: %v", got)
	}
}
