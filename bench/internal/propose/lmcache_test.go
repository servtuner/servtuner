package propose

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/servtuner/servtuner/bench/internal/analyze/advisors/lmcache"
	"github.com/servtuner/servtuner/bench/internal/analyze/compare"
	"github.com/servtuner/servtuner/bench/internal/spec"
	"github.com/servtuner/servtuner/bench/internal/target"
)

// lmcacheSpace is the embedded lmcache-offload starting space, as JSON.
func lmcacheSpace(t *testing.T) string {
	t.Helper()
	templates, err := spec.SearchSpaceTemplates()
	if err != nil {
		t.Fatal(err)
	}
	for _, template := range templates {
		if template.Name == "lmcache-offload" {
			document, err := json.Marshal(template.Space)
			if err != nil {
				t.Fatal(err)
			}
			return string(document)
		}
	}
	t.Fatal("no lmcache-offload starting space")
	return ""
}

// lmcacheState is a state with one screened leader whose run carried the given advice.
func lmcacheState(t *testing.T, space string, knobs Knobs, advice []Advice) *state {
	t.Helper()
	leader := &configuration{
		id: "c-leader", knobs: knobs, screening: []compare.Run{{ID: "run-1"}}, hasSLOMax: true, score: 10, sloMaxRPS: 10,
	}
	return &state{
		space: parseSpace(t, space), boots: BootResults{}, leader: leader, screened: []*configuration{leader},
		byKey: map[string]*configuration{leader.knobs.key(): leader}, advice: map[string][]Advice{"run-1": advice},
	}
}

// TestLMCacheAdviceMovesItsKnobs: K2 raises the memory tier to the size it
// names, K4 lowers the chunk to the one it names, K5 turns lazy offload on.
func TestLMCacheAdviceMovesItsKnobs(t *testing.T) {
	base := Knobs{target.KnobVLLMMaxNumSeqs: 128.0, target.KnobLMCacheL1SizeGB: 8.0, target.KnobLMCacheChunkSize: 256.0}
	cases := map[string]struct {
		advice Advice
		knob   string
		want   any
	}{
		"K2 raises the memory tier": {Advice{Rule: lmcache.RuleMemoryTierSmall, Knob: target.KnobLMCacheL1SizeGB, Recommended: ptr(24.0)}, target.KnobLMCacheL1SizeGB, 24.0},
		"K2 within the space":       {Advice{Rule: lmcache.RuleMemoryTierSmall, Knob: target.KnobLMCacheL1SizeGB, Recommended: ptr(200.0)}, target.KnobLMCacheL1SizeGB, 64.0},
		"K4 lowers the chunk":       {Advice{Rule: lmcache.RuleChunkWaste, Knob: target.KnobLMCacheChunkSize, Recommended: ptr(128.0)}, target.KnobLMCacheChunkSize, 128.0},
		"K5 turns lazy offload on":  {Advice{Rule: lmcache.RuleStoreCost, Knob: target.KnobLMCacheLazyOffload}, target.KnobLMCacheLazyOffload, true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			s := lmcacheState(t, lmcacheSpace(t), base, []Advice{c.advice})
			b := newBatch(s)
			s.followAdvisors(b)
			if len(b.proposals) != 1 {
				t.Fatalf("proposals %+v, notes %v", b.proposals, b.notes)
			}
			if got := b.proposals[0].Knobs[c.knob]; got != c.want || !strings.Contains(b.proposals[0].Rationale.Text, c.advice.Rule) {
				t.Errorf("%s = %v, want %v (%s)", c.knob, got, c.want, b.proposals[0].Rationale.Text)
			}
		})
	}
}

// TestK5DoesNothingWhereItCannot: lazy offload already on, or a space that
// does not allow it on, proposes nothing (the latter with a note).
func TestK5DoesNothingWhereItCannot(t *testing.T) {
	k5 := []Advice{{Rule: lmcache.RuleStoreCost, Knob: target.KnobLMCacheLazyOffload}}
	on := lmcacheState(t, lmcacheSpace(t), Knobs{target.KnobLMCacheLazyOffload: true}, k5)
	b := newBatch(on)
	on.followAdvisors(b)
	if len(b.proposals) != 0 {
		t.Errorf("lazy offload already on: proposals %+v", b.proposals)
	}
	offOnly := strings.Replace(lmcacheSpace(t), `"values":[false,true]`, `"values":[false]`, 1)
	off := lmcacheState(t, offOnly, Knobs{}, k5)
	b = newBatch(off)
	off.followAdvisors(b)
	if len(b.proposals) != 0 || len(b.notes) != 1 || !strings.Contains(b.notes[0], "does not allow lmcache.mp.lazy_offload true") {
		t.Errorf("a space without true: proposals %+v, notes %v", b.proposals, b.notes)
	}
}

// TestTheLMCacheSpaceIsAVLLMSpace: the starting space holds LMCache's knobs as
// vLLM's, and suits only a target with KV offload.
func TestTheLMCacheSpaceIsAVLLMSpace(t *testing.T) {
	if space := parseSpace(t, lmcacheSpace(t)); space.Server() != "vllm" {
		t.Errorf("server = %s, want vllm", space.Server())
	}
	templates, err := spec.SearchSpaceTemplates()
	if err != nil {
		t.Fatal(err)
	}
	for _, template := range templates {
		wants := template.Name == "lmcache-offload"
		if offload := template.Fits.KvOffload; offload != wants {
			t.Errorf("%s: fits.kv_offload %v", template.Name, offload)
		}
	}
}

// TestACombinationLMCacheRefusesIsNotProposed: lazy offload with partial
// chunks, which LMCache refuses at boot, is never proposed (with a note).
func TestACombinationLMCacheRefusesIsNotProposed(t *testing.T) {
	k5 := []Advice{{Rule: lmcache.RuleStoreCost, Knob: target.KnobLMCacheLazyOffload}}
	s := lmcacheState(t, lmcacheSpace(t), Knobs{target.KnobLMCacheSaveUnfullChunk: true}, k5)
	b := newBatch(s)
	s.followAdvisors(b)
	if len(b.proposals) != 0 || len(b.notes) != 1 || !strings.Contains(b.notes[0], "partial chunks") {
		t.Errorf("proposals %+v, notes %v", b.proposals, b.notes)
	}
}

// TestLMCachesWholeNumberKnobsRefuseFractions: a chunk size of 64.5 fails the
// space, not the deploy.
func TestLMCachesWholeNumberKnobsRefuseFractions(t *testing.T) {
	if !target.IsWholeNumberKnob(target.KnobLMCacheChunkSize) || target.IsWholeNumberKnob(target.KnobLMCacheL1SizeGB) {
		t.Errorf("chunk size whole %t, memory tier whole %t", target.IsWholeNumberKnob(target.KnobLMCacheChunkSize), target.IsWholeNumberKnob(target.KnobLMCacheL1SizeGB))
	}
	if _, err := ParseSearchSpace([]byte(`{"knobs": [{"name": "lmcache.chunk_size", "tier": "scheduler", "values": [64.5, 128]}]}`)); err == nil || !strings.Contains(err.Error(), "64.5 is not a whole number") {
		t.Errorf("err = %v", err)
	}
}

// TestAnUnpinnableTierRulesOutLargerOnes: a probe that failed on its memory
// tier alone rules out that tier and larger ones, whatever the other knobs.
func TestAnUnpinnableTierRulesOutLargerOnes(t *testing.T) {
	boots := readBootsValue(t, `{"results": [{"knobs": {"lmcache.l1_size_gb": 32}, "outcome": "infeasible", "reason": "could not pin"}]}`)
	for tier, ruled := range map[float64]bool{16: false, 32: true, 64: true} {
		knobs := Knobs{target.KnobVLLMMaxNumSeqs: 256.0, target.KnobLMCacheL1SizeGB: tier}
		if _, infeasible := boots.infeasibleReason(knobs); infeasible != ruled {
			t.Errorf("tier %v: infeasible %v, want %v", tier, infeasible, ruled)
		}
	}
}

// TestAFractionalTierStaysInsideItsBounds: a number knob is not rounded past
// the space's bounds; a whole-number knob is rounded within them.
func TestAFractionalTierStaysInsideItsBounds(t *testing.T) {
	tier := KnobSpec{spec.TuningKnobSpec{Name: target.KnobLMCacheL1SizeGB, Min: ptr(0.5), Max: ptr(7.5)}}
	if got, ok := tier.step(4, +1, ptr(9.0), nil); !ok || got != 7.5 {
		t.Errorf("tier stepped to %v, want 7.5", got)
	}
	chunk := KnobSpec{spec.TuningKnobSpec{Name: target.KnobLMCacheChunkSize, Min: ptr(64.0), Max: ptr(250.0)}}
	if got, ok := chunk.step(128, +1, ptr(250.4), nil); !ok || got != 250 {
		t.Errorf("chunk stepped to %v, want 250", got)
	}
}

// TestKVOffloadIsAStructuralQuestion: the starting space A/Bs the server
// without LMCache, kv_offload takes lmcache or none only, and with it off,
// LMCache's settings cannot rule a configuration out.
func TestKVOffloadIsAStructuralQuestion(t *testing.T) {
	space := parseSpace(t, lmcacheSpace(t))
	knob, found := space.knob(target.KnobKVOffload)
	if !found || knob.Tier != TierStructural {
		t.Fatalf("kv_offload in the starting space: %+v %v", knob, found)
	}
	if _, err := ParseSearchSpace([]byte(`{"knobs": [{"name": "kv_offload", "tier": "structural", "values": ["lmcache", "mooncake"]}]}`)); err == nil || !strings.Contains(err.Error(), "mooncake is not lmcache or none") {
		t.Errorf("err = %v", err)
	}
	s := lmcacheState(t, lmcacheSpace(t), Knobs{}, nil)
	refused := Knobs{target.KnobLMCacheLazyOffload: true, target.KnobLMCacheSaveUnfullChunk: true}
	if _, unviable := s.whyNotViable(refused); !unviable {
		t.Error("lazy offload with partial chunks is viable with LMCache on")
	}
	refused[target.KnobKVOffload] = target.KVOffloadOff
	if why, unviable := s.whyNotViable(refused); unviable {
		t.Errorf("with LMCache off, its settings ruled it out: %s", why)
	}
}

// TestOffloadOffIsOneConfigurationWhateverLMCacheSays: with kv_offload none,
// LMCache's knobs are dropped as the deploy drops them, so sets that differ
// only in them are one configuration, proposed as it deploys, and an LMCache
// tier's infeasible boot rules out none of them.
func TestOffloadOffIsOneConfigurationWhateverLMCacheSays(t *testing.T) {
	off16 := Knobs{target.KnobKVOffload: target.KVOffloadOff, target.KnobLMCacheL1SizeGB: 16.0, target.KnobVLLMMaxNumSeqs: 128.0}
	off32 := off16.with(target.KnobLMCacheL1SizeGB, 32.0)
	if off16.key() != off32.key() {
		t.Errorf("keys differ: %s, %s", off16.key(), off32.key())
	}
	on16, on32 := off16.with(target.KnobKVOffload, target.KVOffloadOn), off32.with(target.KnobKVOffload, target.KVOffloadOn)
	if on16.key() == on32.key() {
		t.Error("with LMCache on, its tier is part of the configuration")
	}
	s := lmcacheState(t, lmcacheSpace(t), on16, nil)
	b := newBatch(s)
	b.admit(off32, Rationale{Kind: KindStructural})
	if len(b.proposals) != 1 {
		t.Fatalf("proposals %+v", b.proposals)
	}
	if _, kept := b.proposals[0].Knobs[target.KnobLMCacheL1SizeGB]; kept {
		t.Errorf("proposed with LMCache's knobs although it is off: %v", b.proposals[0].Knobs)
	}
	boots := readBootsValue(t, `{"results": [{"knobs": {"lmcache.l1_size_gb": 16}, "outcome": "infeasible"}]}`)
	if _, infeasible := boots.infeasibleReason(off16); infeasible {
		t.Error("an LMCache tier ruled out a configuration without LMCache")
	}
}

// TestTheABBackToLMCacheIsTheBaseline: a leader without offload carries none of LMCache's knobs,
// so the structural A/B back to lmcache fills them in at their defaults, as the baseline has
// them, and is recognised as the baseline that already ran instead of a new configuration.
func TestTheABBackToLMCacheIsTheBaseline(t *testing.T) {
	space := lmcacheSpace(t)
	s := lmcacheState(t, space, Knobs{}, nil)
	baseline := s.baseline(nil)
	if baseline[target.KnobLMCacheL1SizeGB] != 16.0 {
		t.Fatalf("baseline %v", baseline)
	}
	off := baseline.with(target.KnobKVOffload, target.KVOffloadOff).canonical()
	s = lmcacheState(t, space, off, nil)

	b := newBatch(s)
	b.admit(off.with(target.KnobKVOffload, target.KVOffloadOn), Rationale{Kind: KindStructural})
	if len(b.proposals) != 1 || b.proposals[0].ConfigId != baseline.id() {
		t.Fatalf("A/B back to lmcache proposed %+v, want the baseline %s %v", b.proposals, baseline.id(), baseline)
	}

	s.byKey[baseline.key()] = &configuration{id: baseline.id(), knobs: baseline}
	b = newBatch(s)
	s.abTest(b, []Tier{TierStructural}, KindStructural, everyKnob)
	if len(b.proposals) != 0 {
		t.Errorf("the baseline ran, yet the A/B proposed %+v", b.proposals)
	}

	// A knob the set gives keeps its value: only omitted ones take the default.
	b = newBatch(s)
	b.admit(off.with(target.KnobKVOffload, target.KVOffloadOn).with(target.KnobLMCacheL1SizeGB, 32.0), Rationale{Kind: KindStructural})
	if len(b.proposals) != 1 || b.proposals[0].Knobs[target.KnobLMCacheL1SizeGB] != 32.0 {
		t.Errorf("proposals %+v", b.proposals)
	}
}

// TestALeaderWithoutLMCachesKnobsKeepsStepping: a leader from evidence that lacks LMCache's knobs
// (an earlier session, or a run before they were filled in) still gets its coordinate search. The
// step that ran with the defaults filled in counts as tried, so the search moves on to the next
// step instead of re-proposing it, which admit would drop and leave the tier stalled.
func TestALeaderWithoutLMCachesKnobsKeepsStepping(t *testing.T) {
	leaderKnobs := Knobs{target.KnobKVOffload: target.KVOffloadOn, target.KnobVLLMMaxNumSeqs: 128.0, target.KnobVLLMMaxNumBatchedTokens: 8192.0}
	s := lmcacheState(t, lmcacheSpace(t), leaderKnobs, nil)

	b := newBatch(s)
	s.coordinateStep(b)
	if len(b.proposals) != 1 {
		t.Fatalf("first step: %+v, notes %v", b.proposals, b.notes)
	}
	first := Knobs(b.proposals[0].Knobs)
	if first[target.KnobLMCacheL1SizeGB] != 16.0 {
		t.Errorf("the step carries no LMCache defaults: %v", first)
	}

	// It ran and lost: the leader stays, and the step is a screened neighbour.
	lost := &configuration{id: first.id(), knobs: first, screening: []compare.Run{{ID: "run-2"}}, hasSLOMax: true, score: 5}
	s.byKey[first.key()] = lost
	s.screened = append(s.screened, lost)

	b = newBatch(s)
	s.coordinateStep(b)
	if len(b.proposals) != 1 {
		t.Fatalf("second step: %+v, notes %v", b.proposals, b.notes)
	}
	if b.proposals[0].ConfigId == first.id() {
		t.Errorf("re-proposed the step that ran: %s", first.id())
	}
	if text := b.proposals[0].Rationale.Text; !strings.Contains(text, "continuing down from a higher value the leader beat") {
		t.Errorf("the losing step is not seen as the leader's neighbour: %s", text)
	}
}

// TestOffloadDefaultsFollowTheBaseline: the fill gives each omitted LMCache knob what the baseline
// gives it: the default, a structural knob's first value; a feasibility knob, and a scheduler knob
// with no default, stay unset. With offload off nothing is filled.
func TestOffloadDefaultsFollowTheBaseline(t *testing.T) {
	space := `{"knobs": [
		{"name": "kv_offload", "tier": "structural", "values": ["lmcache", "none"]},
		{"name": "lmcache.l1_size_gb", "tier": "feasibility", "values": [8, 16]},
		{"name": "lmcache.chunk_size", "tier": "scheduler", "min": 64, "max": 256},
		{"name": "lmcache.mp.lazy_offload", "tier": "structural", "values": [true, false]}
	]}`
	s := lmcacheState(t, space, Knobs{}, nil)
	filled := s.withOffloadDefaults(Knobs{target.KnobKVOffload: target.KVOffloadOn})
	want := Knobs{target.KnobKVOffload: target.KVOffloadOn, target.KnobLMCacheLazyOffload: true}
	if filled.key() != want.key() {
		t.Errorf("filled %v, want %v", filled, want)
	}
	if off := (Knobs{target.KnobKVOffload: target.KVOffloadOff}); s.withOffloadDefaults(off).key() != off.key() {
		t.Errorf("filled a set with offload off: %v", s.withOffloadDefaults(off))
	}
}
