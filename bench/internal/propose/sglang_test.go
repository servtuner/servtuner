package propose

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/servtuner/servtuner/bench/internal/analyze/advisors/sglang"
	"github.com/servtuner/servtuner/bench/internal/analyze/compare"
	"github.com/servtuner/servtuner/bench/internal/bundle"
	"github.com/servtuner/servtuner/bench/internal/spec"
	"github.com/servtuner/servtuner/bench/internal/target"
)

const sglangSpace = `knobs:
  - {name: sglang.max_running_requests, tier: scheduler, min: 8, max: 512, default: 64}
  - {name: sglang.chunked_prefill_size, tier: scheduler, min: 1024, max: 16384, default: 4096}
  - {name: sglang.schedule_policy, tier: scheduler, values: [fcfs, lpm]}
`

func TestAnSGLangSpaceIsValidAndTunesSGLang(t *testing.T) {
	space := parseSpace(t, sglangSpace)
	if space.Server() != spec.KnobCatalogServerSglang {
		t.Errorf("server = %s", space.Server())
	}
	if parseSpace(t, `knobs: [{name: vllm.max_num_seqs, tier: scheduler, min: 1, max: 8}]`).Server() != spec.KnobCatalogServerVllm {
		t.Error("a vLLM space must tune vLLM")
	}
}

func TestASpaceTunesOneServer(t *testing.T) {
	for name, document := range map[string]string{
		"mixed knobs":     "knobs: [{name: vllm.max_num_seqs, tier: scheduler, values: [8]}, {name: sglang.max_running_requests, tier: scheduler, values: [8]}]",
		"mixed base":      "base: {vllm.max_model_len: 4096}\nknobs: [{name: sglang.max_running_requests, tier: scheduler, values: [8]}]",
		"half sequences":  "knobs: [{name: sglang.max_running_requests, tier: scheduler, values: [8.5]}]",
		"owned or secret": "knobs: [{name: sglang.api_key, tier: scheduler, values: [x]}]",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseSearchSpace([]byte(document)); err == nil {
				t.Errorf("%s accepted", name)
			}
		})
	}
}

func TestSGLangsTunedKnobsTakeBounds(t *testing.T) {
	for _, knob := range []string{target.KnobSGLangMaxRunningRequests, target.KnobSGLangChunkedPrefillSize} {
		if !target.IsRangeTunedKnob(knob) || !target.IsWholeNumberKnob(knob) {
			t.Errorf("%s: range tuned %t, whole %t", knob, target.IsRangeTunedKnob(knob), target.IsWholeNumberKnob(knob))
		}
	}
	if target.IsWholeNumberKnob(target.KnobSGLangMemFractionStatic) {
		t.Error("mem_fraction_static is a fraction")
	}
}

// sglangState is a state with one screened leader whose run carried the given advice.
func sglangState(t *testing.T, advice []Advice, boots BootResults) *state {
	t.Helper()
	space := parseSpace(t, sglangSpace)
	leader := &configuration{
		id: "c-leader", knobs: Knobs{target.KnobSGLangMaxRunningRequests: 64.0, target.KnobSGLangChunkedPrefillSize: 4096.0},
		screening: []compare.Run{{ID: "run-1"}}, hasSLOMax: true, score: 10, sloMaxRPS: 10,
	}
	return &state{
		space: space, boots: boots, leader: leader, screened: []*configuration{leader},
		byKey: map[string]*configuration{leader.knobs.key(): leader}, advice: map[string][]Advice{"run-1": advice},
	}
}

func TestSGLangAdviceMovesTheRunningCap(t *testing.T) {
	cases := map[string]struct {
		advice Advice
		boots  BootResults
		want   float64
	}{
		"S3 raises it":          {Advice{Rule: "S3", Knob: target.KnobSGLangMaxRunningRequests}, BootResults{}, 128},
		"S3 within C_kv":        {Advice{Rule: "S3", Knob: target.KnobSGLangMaxRunningRequests}, readBootsValue(t, `{"results": [{"knobs": {"sglang.chunked_prefill_size": 4096}, "outcome": "feasible", "c_kv": 96}]}`), 96},
		"S2 lowers it":          {Advice{Rule: "S2", Knob: target.KnobSGLangMaxRunningRequests}, BootResults{}, 32},
		"a vLLM rule is no use": {Advice{Rule: "V1", Knob: target.KnobVLLMMaxNumSeqs}, BootResults{}, 0},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			s := sglangState(t, []Advice{c.advice}, c.boots)
			b := newBatch(s)
			s.followAdvisors(b)
			if c.want == 0 {
				if len(b.proposals) != 0 {
					t.Fatalf("proposals %+v", b.proposals)
				}
				return
			}
			if len(b.proposals) != 1 {
				t.Fatalf("proposals %+v, notes %v", b.proposals, b.notes)
			}
			got, _ := Knobs(b.proposals[0].Knobs).number(target.KnobSGLangMaxRunningRequests)
			if got != c.want || !strings.Contains(b.proposals[0].Rationale.Text, c.advice.Rule) {
				t.Errorf("max_running_requests = %v, want %v (%s)", got, c.want, b.proposals[0].Rationale.Text)
			}
		})
	}
}

func TestSGLangsCoordinateStepMovesItsOwnKnobs(t *testing.T) {
	s := sglangState(t, nil, BootResults{})
	b := newBatch(s)
	s.coordinateStep(b)
	if len(b.proposals) != 1 {
		t.Fatalf("proposals %+v, notes %v", b.proposals, b.notes)
	}
	step := Knobs(b.proposals[0].Knobs)
	if running, _ := step.number(target.KnobSGLangMaxRunningRequests); running == 64 {
		if chunk, _ := step.number(target.KnobSGLangChunkedPrefillSize); chunk == 4096 {
			t.Errorf("the step moved nothing: %v", step)
		}
	}
	if cell := b.proposals[0].Rationale.GridCell; cell == nil || cell.MaxNumSeqs != PositionUp {
		t.Errorf("the running cap goes up first: %+v", cell)
	}
}

func readBootsValue(t *testing.T, document string) BootResults {
	t.Helper()
	return readBoots(t, document)
}

// advisedBundle writes what the SGLang advisor says about one stage as a whole
// recommendations.json, and reads it back the way propose reads a bundle.
func advisedBundle(t *testing.T, stage sglang.StageView, knobs sglang.Knobs) []Advice {
	t.Helper()
	recommendations := sglang.Advise(sglang.Input{
		Target: spec.RecommendationTarget{Role: spec.WorkloadRoleTarget, TargetType: spec.TargetTypeSglang, Namespace: "inference"},
		Stages: []sglang.StageView{stage}, Operating: stage, Knobs: knobs, Confidence: spec.RecommendationConfidenceMedium,
	})
	advice := make([]map[string]any, 0, len(recommendations))
	for _, recommendation := range recommendations {
		encoded, err := json.Marshal(recommendation)
		if err != nil {
			t.Fatal(err)
		}
		var item map[string]any
		if err := json.Unmarshal(encoded, &item); err != nil {
			t.Fatal(err)
		}
		advice = append(advice, item)
	}
	directory := t.TempDir()
	writeFixtureDocument(t, directory, bundle.RecommendationsJSON, spec.SchemaRecommendations, fixtureRecommendations(advice))
	read, err := readAdvice(directory)
	if err != nil {
		t.Fatal(err)
	}
	return read
}

// The advisor's own recommendations.json, not injected Advice, moves the scheduler tier (#167).
func TestSGLangAdvisorFilesMoveTheSchedulerTier(t *testing.T) {
	knobs := sglang.Knobs{MemFractionStatic: 0.8, MaxRunningRequests: 64}
	scheduler := func(running, queue, usage float64) sglang.StageView {
		return sglang.StageView{Index: 0, RPS: 10, RunningPeak: running, QueuePeak: queue, TokenUsagePeak: usage, HasTokenUsage: true, HasScheduler: true}
	}
	t.Run("S3 raises the cap to its advised value", func(t *testing.T) {
		// Queued at the cap of 64 with the pool at 50%: C_kv floor(0.9 x 64 / 0.5) = 115.
		advice := advisedBundle(t, scheduler(64, 30, 0.5), knobs)
		if len(advice) != 1 || advice[0].Rule != sglang.RuleRunningCap || advice[0].Recommended == nil || *advice[0].Max != 115 {
			t.Fatalf("advice read = %+v", advice)
		}
		s := sglangState(t, advice, BootResults{})
		b := newBatch(s)
		s.followAdvisors(b)
		if len(b.proposals) != 1 || *b.proposals[0].Rationale.Advisor != sglang.RuleRunningCap {
			t.Fatalf("proposals %+v, notes %v", b.proposals, b.notes)
		}
		if got, _ := Knobs(b.proposals[0].Knobs).number(target.KnobSGLangMaxRunningRequests); got != 115 {
			t.Errorf("max_running_requests = %v, want 115", got)
		}
		if ceiling := s.ceiling(s.leader); ceiling == nil || *ceiling != 115 {
			t.Errorf("S3's Max bounds the running cap: ceiling %v", ceiling)
		}
	})
	t.Run("S2 lowers the cap", func(t *testing.T) {
		stage := scheduler(40, 0, 0.6)
		stage.Retracted, stage.HasRetracted = 5, true
		s := sglangState(t, advisedBundle(t, stage, knobs), BootResults{})
		b := newBatch(s)
		s.followAdvisors(b)
		if len(b.proposals) != 1 || *b.proposals[0].Rationale.Advisor != sglang.RuleRetraction {
			t.Fatalf("proposals %+v, notes %v", b.proposals, b.notes)
		}
		if got, _ := Knobs(b.proposals[0].Knobs).number(target.KnobSGLangMaxRunningRequests); got != 32 {
			t.Errorf("max_running_requests = %v, want 32", got)
		}
	})
	t.Run("S1 gives the KV pool more memory", func(t *testing.T) {
		advice := advisedBundle(t, scheduler(50, 12, 0.97), knobs)
		s := sglangState(t, advice, BootResults{})
		b := newBatch(s)
		s.followAdvisors(b)
		// The test space does not tune mem_fraction_static: the step says so rather than moving silently.
		if len(b.proposals) != 0 || len(b.notes) != 1 || !strings.Contains(b.notes[0], "advisor rule S1") ||
			!strings.Contains(b.notes[0], "not in the search space") {
			t.Fatalf("proposals %+v, notes %v", b.proposals, b.notes)
		}
		s.space = parseSpace(t, sglangSpace+"  - {name: sglang.mem_fraction_static, tier: scheduler, values: [0.7, 0.8, 0.85, 0.9], default: 0.8}\n")
		b = newBatch(s)
		s.followAdvisors(b)
		if len(b.proposals) != 1 || *b.proposals[0].Rationale.Advisor != sglang.RuleKVBound {
			t.Fatalf("proposals %+v, notes %v", b.proposals, b.notes)
		}
		if got, _ := Knobs(b.proposals[0].Knobs).number(target.KnobSGLangMemFractionStatic); got != 0.85 {
			t.Errorf("mem_fraction_static = %v, want 0.85, the next value up", got)
		}
	})
}
