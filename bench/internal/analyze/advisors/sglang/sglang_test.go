package sglang

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/servtuner/servtuner/bench/internal/analyze/input"
	"github.com/servtuner/servtuner/bench/internal/spec"
	"github.com/servtuner/servtuner/bench/internal/target"
)

func server() spec.RecommendationTarget {
	return spec.RecommendationTarget{Role: spec.WorkloadRoleTarget, TargetType: spec.TargetTypeSglang}
}

// calm is a healthy server: no queue, KV pool half full, no retraction,
// prefixes reused.
func calm() Input {
	stages := []StageView{
		{Index: 0, RPS: 10, RunningPeak: 20, HasScheduler: true, TokenUsagePeak: 0.3, HasTokenUsage: true, HasRetracted: true, PrefixReuse: 0.8, HasPrefixReuse: true},
		{Index: 1, RPS: 20, RunningPeak: 40, HasScheduler: true, TokenUsagePeak: 0.5, HasTokenUsage: true, HasRetracted: true, PrefixReuse: 0.8, HasPrefixReuse: true},
	}
	return Input{
		Target: server(), Stages: stages, Operating: stages[1],
		Knobs:      Knobs{MemFractionStatic: 0.82, MaxRunningRequests: 64, SchedulePolicy: "fcfs", IsRadixCacheCaptured: true},
		Confidence: spec.RecommendationConfidenceMedium,
	}
}

func rules(recommendations []spec.Recommendation) []string {
	var names []string
	for _, recommendation := range recommendations {
		names = append(names, recommendation.Rule)
	}
	return names
}

func only(t *testing.T, got []spec.Recommendation, rule string) spec.Recommendation {
	t.Helper()
	if !slices.Equal(rules(got), []string{rule}) {
		t.Fatalf("rules = %v, want only %s", rules(got), rule)
	}
	return got[0]
}

func TestACalmServerGetsNoAdvice(t *testing.T) {
	in := calm()
	in.IsSharedPrefixWorkload = true
	if got := Advise(in); len(got) != 0 {
		t.Errorf("rules = %v", rules(got))
	}
}

func TestKVBoundNeedsAFullPoolAndAQueue(t *testing.T) {
	in := calm()
	in.Stages[1].TokenUsagePeak = 0.97
	if got := Advise(in); len(got) != 0 {
		t.Errorf("a full pool with no queue: rules = %v", rules(got))
	}
	in.Stages[1].QueuePeak = 12
	s1 := only(t, Advise(in), RuleKVBound)
	// A knob recommendation with a direction only, so the tuning loop follows it.
	isKnob(t, s1, target.KnobSGLangMemFractionStatic, 0.82)
	if s1.Recommended != nil || !strings.Contains(s1.Caveats[0], "--mem-fraction-static above 0.82") || *s1.Evidence[0].StageIndex != 1 {
		t.Errorf("S1 = %v %v %v", s1.Recommended, s1.Caveats, s1.Evidence)
	}
}

// isKnob checks a rule the tuning loop follows: a knob subject, the captured value as current.
func isKnob(t *testing.T, got spec.Recommendation, knob string, current float64) {
	t.Helper()
	if got.Subject.Kind != spec.RecommendationSubjectKindKnob || got.Subject.Name != knob || got.Current != current {
		t.Errorf("%s: subject %+v, current %v; want knob %s, current %v", got.Rule, got.Subject, got.Current, knob, current)
	}
}

func TestRetractionAtTheOperatingPoint(t *testing.T) {
	in := calm()
	in.Operating.Retracted = 7
	s2 := only(t, Advise(in), RuleRetraction)
	isKnob(t, s2, target.KnobSGLangMaxRunningRequests, 64)
	if s2.Recommended != nil || !strings.Contains(s2.Caveats[0], "Lower --max-running-requests") ||
		!strings.Contains(s2.Evidence[0].Text, "7 requests were retracted") {
		t.Errorf("S2 = %v %v %v", s2.Recommended, s2.Caveats, s2.Evidence)
	}
	in.Knobs.MaxRunningRequests = 0 // not captured: no current value, still the move
	if s2 = only(t, Advise(in), RuleRetraction); s2.Current != nil {
		t.Errorf("S2 current without a captured cap = %v", s2.Current)
	}
}

func TestRunningCapNeedsTheCapturedCapAndRoomInThePool(t *testing.T) {
	in := calm()
	in.Stages[1].RunningPeak, in.Stages[1].QueuePeak = 64, 30
	s3 := only(t, Advise(in), RuleRunningCap)
	isKnob(t, s3, target.KnobSGLangMaxRunningRequests, 64)
	// C_kv = floor(0.9 x 64 running / 0.5 usage) = 115, under the doubling (128).
	if s3.Recommended != 115.0 || *s3.Min != 64 || s3.Max == nil || *s3.Max != 115 || *s3.Unit != "requests" ||
		!strings.Contains(s3.Caveats[0], "--max-running-requests above 64") || !strings.Contains(s3.Caveats[1], "C_kv 115") {
		t.Errorf("S3 = %v min %v max %v caveats %v", s3.Recommended, s3.Min, s3.Max, s3.Caveats)
	}
	in.Stages[1].TokenUsagePeak = 0.2 // room for far more: one step doubles, no further
	if s3 = only(t, Advise(in), RuleRunningCap); s3.Recommended != 128.0 || *s3.Max != 288 {
		t.Errorf("S3 with room = %v max %v", s3.Recommended, *s3.Max)
	}
	in.Stages[1].TokenUsagePeak = 0.79 // C_kv floor(0.9 x 64 / 0.79) = 72: a smaller step
	if s3 = only(t, Advise(in), RuleRunningCap); s3.Recommended != 72.0 {
		t.Errorf("S3 near the pool's limit = %v", s3.Recommended)
	}
	in.Stages[1].TokenUsagePeak = 0.9 // the pool is the limit too: not the cap alone
	if slices.Contains(rules(Advise(in)), RuleRunningCap) {
		t.Error("S3 fired with the KV pool near full")
	}
	in = calm()
	in.Knobs.MaxRunningRequests = 0
	in.Stages[1].RunningPeak, in.Stages[1].QueuePeak = 64, 30
	if slices.Contains(rules(Advise(in)), RuleRunningCap) {
		t.Error("S3 fired without a captured cap")
	}
	in = calm()
	in.Stages[1].RunningPeak, in.Stages[1].QueuePeak = 64, 30
	in.Stages[1].TokenUsagePeak, in.Stages[1].HasTokenUsage = 0, false // no usage series: room unknown
	if slices.Contains(rules(Advise(in)), RuleRunningCap) {
		t.Error("S3 fired without KV usage")
	}
}

func TestRunningCapReadsAStageTheTargetFellBehindOn(t *testing.T) {
	overloaded := calm().Stages[1]
	overloaded.Index, overloaded.RunningPeak, overloaded.QueuePeak, overloaded.TokenUsagePeak = 2, 64, 300, 0.2
	in := calm()
	in.Saturated = []StageView{overloaded}
	s3 := only(t, Advise(in), RuleRunningCap)
	if s3.Recommended != 128.0 || *s3.Evidence[0].StageIndex != 2 || s3.Confidence != spec.RecommendationConfidenceLow {
		t.Errorf("S3 = %+v", s3)
	}
	filled := overloaded
	filled.Index, filled.TokenUsagePeak = 3, 0.99
	in.Saturated = append(in.Saturated, filled)
	if slices.Contains(rules(Advise(in)), RuleRunningCap) {
		t.Error("S3 fired beside an overloaded stage that filled the pool")
	}
	in.Saturated = in.Saturated[:1]
	in.Stages[1].TokenUsagePeak, in.Stages[1].QueuePeak = 0.99, 5 // S1: the pool is full at a lower load
	if got := rules(Advise(in)); !slices.Contains(got, RuleKVBound) || slices.Contains(got, RuleRunningCap) {
		t.Errorf("S1 and S3 point opposite ways: %v", got)
	}
}

func TestPrefixReuseSuggestsLPMOnSharedPrefixWorkloads(t *testing.T) {
	in := calm()
	in.Operating.PrefixReuse = 0.2
	if got := Advise(in); len(got) != 0 {
		t.Errorf("not a shared-prefix workload: rules = %v", rules(got))
	}
	in.IsSharedPrefixWorkload = true
	s4 := only(t, Advise(in), RulePrefixReuse)
	if !strings.Contains(s4.Recommended.(string), "--schedule-policy lpm (now fcfs)") {
		t.Errorf("S4 = %v", s4.Recommended)
	}
	if s4.Subject.Kind != spec.RecommendationSubjectKindAdvice { // not a move the tuning loop takes
		t.Errorf("S4 subject = %+v", s4.Subject)
	}
	in.Knobs.SchedulePolicy = "lpm"
	if got := Advise(in); len(got) != 0 {
		t.Errorf("already lpm: rules = %v", rules(got))
	}
	in.Knobs.SchedulePolicy = ""
	s4 = only(t, Advise(in), RulePrefixReuse)
	if len(s4.Caveats) != 1 || !strings.Contains(s4.Caveats[0], "default (fcfs) is assumed") {
		t.Errorf("caveats = %v", s4.Caveats)
	}
}

func TestDisabledRadixCacheOnASharedPrefixWorkload(t *testing.T) {
	in := calm()
	in.IsSharedPrefixWorkload = true
	in.Knobs.IsRadixCacheDisabled = true
	s4 := only(t, Advise(in), RulePrefixReuse)
	if !strings.Contains(s4.Recommended.(string), "Drop --disable-radix-cache") || s4.Evidence[0].Series != nil {
		t.Errorf("S4 = %v %v", s4.Recommended, s4.Evidence)
	}
}

func TestViewStageAggregatesRanksAndGroups(t *testing.T) {
	start := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	at := func(seconds int) time.Time { return start.Add(time.Duration(seconds) * time.Second) }
	series := func(labels map[string]string, values ...float64) input.Series {
		one := input.Series{Labels: labels}
		for i, value := range values {
			one.Samples = append(one.Samples, input.Sample{At: at(5 * i), Value: value})
		}
		return one
	}
	rank := func(pod, dp, tp string) map[string]string {
		return map[string]string{"pod": pod, "dp_rank": dp, "tp_rank": tp}
	}
	matrix := input.MapMatrix{
		// Two TP ranks of one group report the same batch: counted once. A second DP group adds.
		runningReqs: {series(rank("a", "0", "0"), 3, 8, 5), series(rank("a", "0", "1"), 3, 8, 5), series(rank("a", "1", "2"), 2, 4, 6)},
		queueReqs:   {series(rank("a", "0", "0"), 0, 2, 1), series(rank("other", "0", "0"), 50, 50, 50)},
		tokenUsage:  {series(rank("a", "0", "0"), 0.4, 0.7, 0.6), series(rank("a", "1", "2"), 0.5, 0.9, 0.8)},
		// The counter every TP rank exports: one group's increase.
		retractedTotal: {series(rank("a", "0", "0"), 0, 2, 4), series(rank("a", "0", "1"), 0, 2, 4)},
		promptTokens:   {series(map[string]string{"pod": "a", "is_streaming": "true"}, 0, 500, 1000)},
		cachedTokens:   {series(map[string]string{"pod": "a", "cache_source": "device"}, 0, 200, 400), series(map[string]string{"pod": "a", "cache_source": "host"}, 0, 50, 100)},
	}
	stage := input.Stage{Index: 2, Start: at(0), End: at(15)}
	view, err := ViewStage(matrix, map[string]bool{"a": true}, stage, spec.StageAggregate{AchievedRps: 9})
	if err != nil {
		t.Fatal(err)
	}
	if view.RunningPeak != 14 || view.QueuePeak != 2 || view.TokenUsagePeak != 0.9 || !view.HasTokenUsage || !view.HasScheduler {
		t.Errorf("scheduler view = %+v", view)
	}
	if !view.HasRetracted || view.Retracted != 4 {
		t.Errorf("retracted = %v %v", view.Retracted, view.HasRetracted)
	}
	if !view.HasPrefixReuse || view.PrefixReuse != 0.5 {
		t.Errorf("prefix reuse = %v %v", view.PrefixReuse, view.HasPrefixReuse)
	}
}
