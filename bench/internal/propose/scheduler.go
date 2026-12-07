package propose

import (
	"fmt"
	"slices"

	"github.com/servtuner/servtuner/bench/internal/analyze/advisors/lmcache"
	"github.com/servtuner/servtuner/bench/internal/analyze/advisors/sglang"
	"github.com/servtuner/servtuner/bench/internal/analyze/advisors/vllm"
	"github.com/servtuner/servtuner/bench/internal/spec"
	"github.com/servtuner/servtuner/bench/internal/target"
)

// fineTuningGate names the advisor rule that must fire on the leader before a
// fine-tuning knob is screened: api_server_count only helps a frontend-bound
// target (V7).
var fineTuningGate = map[string]string{
	target.KnobVLLMAPIServerCount: vllm.RuleFrontendBound,
}

// advisorMove is what an advisor rule asks of a knob.
type advisorMove struct {
	knob      string
	direction int
	// useAdvised: the rule gives the value to move to (its recommended), not
	// only a direction.
	useAdvised bool
	// capByCKV: the move up is bounded by the KV cache (C_kv).
	capByCKV bool
	// turnOn: the rule turns a boolean knob on (direction and useAdvised do not apply).
	turnOn bool
	// finding is what the rule saw on the leader, in plain words for the session page.
	finding string
}

// advisorMoves are the rules the scheduler tier follows:
// V1 raises max_num_seqs, V2 lowers it, V3 lowers max_model_len, V4 raises
// max_num_batched_tokens and V5 lowers it; with LMCache, K2 raises the memory
// tier to the size it names, K4 lowers the chunk size to the one it names and
// K5 turns lazy offload on.
var advisorMoves = map[string]advisorMove{
	vllm.RuleSeqCapBound: {knob: target.KnobVLLMMaxNumSeqs, direction: +1, useAdvised: true, capByCKV: true,
		finding: "Requests queued at the max_num_seqs cap while the KV cache had room"},
	vllm.RuleKVBound: {knob: target.KnobVLLMMaxNumSeqs, direction: -1,
		finding: "The KV cache was nearly full or requests were preempted"},
	vllm.RuleModelLenSlack: {knob: target.KnobVLLMMaxModelLen, direction: -1, useAdvised: true,
		finding: "max_model_len reserves far more context than any request used"},
	vllm.RulePrefillHeavy: {knob: target.KnobVLLMMaxNumBatchedTokens, direction: +1,
		finding: "Time to first token broke its SLO while inter-token latency held"},
	vllm.RuleDecodeHeavy: {knob: target.KnobVLLMMaxNumBatchedTokens, direction: -1,
		finding: "Inter-token latency broke its SLO while time to first token held"},
	lmcache.RuleMemoryTierSmall: {knob: target.KnobLMCacheL1SizeGB, direction: +1, useAdvised: true,
		finding: "LMCache evicted reused prefixes from a memory tier too small for the workload's reuse"},
	lmcache.RuleChunkWaste: {knob: target.KnobLMCacheChunkSize, direction: -1, useAdvised: true,
		finding: "LMCache's chunks were too long for the shared prefix, so part of it was never served"},
	lmcache.RuleStoreCost: {knob: target.KnobLMCacheLazyOffload, turnOn: true,
		finding: "LMCache stored far more than it read back on a run that reached its knee"},
}

// sglangAdvisorMoves are the SGLang rules the scheduler tier follows: S3 raises
// max_running_requests to the value it advises (bounded by the KV cache), S2
// lowers it, and S1 gives the KV pool more memory. S2 and S1 name only a direction.
var sglangAdvisorMoves = map[string]advisorMove{
	sglang.RuleRunningCap: {knob: target.KnobSGLangMaxRunningRequests, direction: +1, useAdvised: true, capByCKV: true,
		finding: "Requests queued at the max_running_requests cap while the KV pool had room"},
	sglang.RuleRetraction: {knob: target.KnobSGLangMaxRunningRequests, direction: -1,
		finding: "Requests were retracted"},
	sglang.RuleKVBound: {knob: target.KnobSGLangMemFractionStatic, direction: +1,
		finding: "The KV pool was nearly full while requests waited"},
}

// serverProfile is what the scheduler tier knows of a model server: the knob
// that caps requests running at once (bounded by C_kv), the prefill chunk the
// coordinate step moves second, the advisor moves, and the rules whose Max
// bounds the running cap.
type serverProfile struct {
	runningCap, prefillChunk string
	moves                    map[string]advisorMove
	ceilingRules             map[string]bool
}

var (
	vllmProfile = serverProfile{
		runningCap: target.KnobVLLMMaxNumSeqs, prefillChunk: target.KnobVLLMMaxNumBatchedTokens,
		moves: advisorMoves, ceilingRules: map[string]bool{vllm.RuleSeqCapBound: true, vllm.RuleKVBound: true},
	}
	sglangProfile = serverProfile{
		runningCap: target.KnobSGLangMaxRunningRequests, prefillChunk: target.KnobSGLangChunkedPrefillSize,
		moves: sglangAdvisorMoves, ceilingRules: map[string]bool{sglang.RuleRunningCap: true},
	}
)

// profile is the server the space tunes.
func (s *state) profile() serverProfile {
	if s.space.Server() == spec.KnobCatalogServerSglang {
		return sglangProfile
	}
	return vllmProfile
}

// coordinateKnobs are the knobs the coordinate step moves, in order: concurrency first, since it
// moves capacity most, then the prefill chunk.
func (p serverProfile) coordinateKnobs() []string { return []string{p.runningCap, p.prefillChunk} }

// schedulerStep follows the advisors on the leader, then takes coordinate
// steps on max_num_seqs and max_num_batched_tokens around it, then A/Bs the
// other scheduler knobs (chunked prefill, gpu_memory_utilization).
func (s *state) schedulerStep() ([]Proposed, string, []string) {
	const converged = "no advisor move is left on the leader, every coordinate step around it has run and the other scheduler knobs are screened"
	b := newBatch(s)
	s.followAdvisors(b)
	if len(b.proposals) > 0 {
		return b.proposals, converged, b.notes
	}
	s.coordinateStep(b)
	if len(b.proposals) > 0 {
		return b.proposals, converged, b.notes
	}
	s.abTest(b, []Tier{TierScheduler}, KindSchedulerAB, func(knob KnobSpec) bool { return !target.IsRangeTunedKnob(knob.Name) })
	return b.proposals, converged, b.notes
}

// followAdvisors follows the advisor rules that fired on the leader.
func (s *state) followAdvisors(b *batch) {
	s.followAdvisorsOn(b, s.leader, TierScheduler, "the leader", func(advisorMove) bool { return true })
}

// followAdvisorsOn follows, on one configuration, the advisor rules that fired on its screening runs
// and that include admits. The move is still screened against the leader: subject says whose runs
// the rule fired on, in the rationale.
func (s *state) followAdvisorsOn(b *batch, config *configuration, tier Tier, subject string, include func(advisorMove) bool) {
	moves := s.profile().moves
	for _, advice := range s.adviceOf(config) {
		move, ok := moves[advice.Rule]
		if !ok || advice.Knob != move.knob || !include(move) {
			continue
		}
		knob, inSpace := s.space.knob(move.knob)
		if !inSpace {
			b.note("%s (advisor rule %s), but %s is not in the search space: add it to tune it", move.finding, advice.Rule, move.knob)
			continue
		}
		rationale := Rationale{Kind: KindAdvisor, Tier: ptr(tier), Advisor: ptr(advice.Rule), Against: ptr(s.leader.id), BasedOnRuns: screeningIDs(config)}
		if move.turnOn {
			s.turnOn(b, config, knob, advice.Rule, move, subject, rationale)
			continue
		}
		current, ok := s.currentValue(config, knob)
		if !ok {
			b.note("%s (advisor rule %s), but %s has no current value: set it in base or give it a default", move.finding, advice.Rule, move.knob)
			continue
		}
		var advised *float64
		if move.useAdvised {
			advised = advice.Recommended
		}
		var ceiling *float64
		if move.capByCKV {
			ceiling = s.ceiling(config)
		}
		next, ok := knob.step(current, move.direction, advised, ceiling)
		if !ok {
			b.note("%s (advisor rule %s), but %s is already at the edge of what the search space allows", move.finding, advice.Rule, move.knob)
			continue
		}
		moved := s.asProposed(config.knobs.with(move.knob, next))
		if why, unviable := s.whyNotViable(moved); unviable && !s.tried(moved) {
			b.note("%s (advisor rule %s): %s to %s would follow, but %s", move.finding, advice.Rule, move.knob, formatValue(next), why)
			continue
		}
		rationale.Text = fmt.Sprintf("%s on %s (advisor rule %s): move %s from %s to %s", move.finding, subject, advice.Rule, move.knob, formatValue(current), formatValue(next))
		b.admit(moved, rationale)
	}
}

// turnOn follows a rule that turns a boolean knob on: when the space allows true
// and the configuration runs it off.
func (s *state) turnOn(b *batch, config *configuration, knob KnobSpec, rule string, move advisorMove, subject string, rationale Rationale) {
	current, set := config.knobs[knob.Name]
	if !set {
		current = knob.Default
	}
	if current == true {
		return // already on: the rule fired on a configuration whose setting the snapshot did not show
	}
	if !slices.Contains(knob.Values, KnobValue(true)) {
		b.note("%s (advisor rule %s), but the search space does not allow %s true", move.finding, rule, knob.Name)
		return
	}
	moved := s.asProposed(config.knobs.with(knob.Name, true))
	if why, unviable := s.whyNotViable(moved); unviable && !s.tried(moved) {
		b.note("%s (advisor rule %s): %s on would follow, but %s", move.finding, rule, knob.Name, why)
		return
	}
	rationale.Text = fmt.Sprintf("%s on %s (advisor rule %s): turn %s on", move.finding, subject, rule, knob.Name)
	b.admit(moved, rationale)
}

// currentValue is the knob's value on the configuration, or its default.
func (s *state) currentValue(config *configuration, knob KnobSpec) (float64, bool) {
	if value, ok := config.knobs.number(knob.Name); ok {
		return value, true
	}
	value, ok := knob.Default.(float64)
	return value, ok
}

// ceiling is the most the running cap (vLLM's max_num_seqs, SGLang's
// max_running_requests) may reach on a configuration: the C_kv of the boot probe
// and the Max of the ceiling rules' advice (vLLM's V1 and V2, SGLang's S3: the
// requests the measured KV usage could hold), the smaller. The advisor step and the coordinate step
// both use it.
func (s *state) ceiling(config *configuration) *float64 {
	profile := s.profile()
	ceiling := s.boots.ckv(config.knobs)
	for _, advice := range s.adviceOf(config) {
		isKVRule := profile.ceilingRules[advice.Rule]
		if isKVRule && advice.Knob == profile.runningCap && advice.Max != nil && (ceiling == nil || *advice.Max < *ceiling) {
			ceiling = advice.Max
		}
	}
	return ceiling
}

// coordinateStep proposes one step of a coordinate search around the leader, once the advisors
// are spent (it replaced a 3x3 grid, 2026-11-24, which spent 8 runs and tried cells in a fixed
// order, down first). For each knob in coordinateKnobs it tries one neighbour of the leader's
// value: first in the direction the evidence points (on from a neighbour the leader beat, else
// up), then the other way once that has lost. A knob whose two neighbours have run, or lie
// outside the space, is converged and the next knob is tried. A winning step makes a new leader
// and the search goes on from it. One run per call: the next step depends on its result.
func (s *state) coordinateStep(b *batch) {
	// Both knobs, as the grid this replaced required: a space tuning only one of them leaves it
	// to the advisors.
	profile := s.profile()
	for _, name := range profile.coordinateKnobs() {
		if _, inSpace := s.space.knob(name); !inSpace {
			return
		}
	}
	// A leader with no SLO-max scores 0, and a step must beat it by the noise floor, so no step
	// could ever take the lead: it would only spend runs.
	if !s.leader.hasSLOMax {
		b.note("no coordinate steps: the leader met no SLO on its ladder, so a step could not be judged against it")
		return
	}
	ceiling := s.ceiling(s.leader)
	for _, name := range profile.coordinateKnobs() {
		knob, _ := s.space.knob(name)
		at, known := s.currentValue(s.leader, knob)
		if !known {
			b.note("the coordinate step skips %s: it has no current value; set it in base or give it a default", name)
			continue
		}
		var knobCeiling *float64
		if name == profile.runningCap {
			knobCeiling = ceiling
		}
		for _, direction := range s.directions(knob, at) {
			next, ok := knob.step(at, direction, nil, knobCeiling)
			if !ok {
				continue
			}
			moved := s.asProposed(s.leader.knobs.with(name, next))
			if s.tried(moved) {
				continue
			}
			if why, unviable := s.whyNotViable(moved); unviable {
				b.note("the coordinate step skips %s=%s: %s", name, formatValue(next), why)
				continue
			}
			cell := GridCell{MaxNumSeqs: PositionCentre, MaxNumBatchedTokens: PositionCentre}
			position := PositionUp
			if direction < 0 {
				position = PositionDown
			}
			// The cell names vLLM's knobs; for SGLang they stand for the running cap and the
			// prefill chunk.
			if name == profile.runningCap {
				cell.MaxNumSeqs = position
			} else {
				cell.MaxNumBatchedTokens = position
			}
			b.admit(moved, Rationale{
				Kind: KindGrid, Tier: ptr(TierScheduler), GridCell: &cell, Against: ptr(s.leader.id), BasedOnRuns: screeningIDs(s.leader),
				Text: fmt.Sprintf("coordinate step: %s from %s to %s (%s) around the leader %s, %s", name, formatValue(at), formatValue(next),
					position, s.leader.id, s.whyDirection(knob, at, direction)),
			})
			return
		}
	}
}

// directions orders the two steps of a knob: the way the leader was reached first. When a
// screened configuration that differs from the leader only in this knob sits below it (the
// leader beat it), up continues the climb; when only ones above it exist, down does. With no
// such neighbour the step goes up first.
func (s *state) directions(knob KnobSpec, at float64) []int {
	below, above := s.neighbours(knob, at)
	if above && !below {
		return []int{-1, +1}
	}
	return []int{+1, -1}
}

// neighbours reports whether screened configurations that differ from the leader only in this
// knob exist below and above its value.
func (s *state) neighbours(knob KnobSpec, at float64) (below, above bool) {
	for _, config := range s.screened {
		if config == s.leader || !sameExcept(s.asProposed(config.knobs), s.asProposed(s.leader.knobs), knob.Name) {
			continue
		}
		if value, ok := s.currentValue(config, knob); ok {
			below = below || value < at
			above = above || value > at
		}
	}
	return below, above
}

func (s *state) whyDirection(knob KnobSpec, at float64, direction int) string {
	below, above := s.neighbours(knob, at)
	switch {
	case direction > 0 && below && !above:
		return "continuing up from a lower value the leader beat"
	case direction < 0 && above && !below:
		return "continuing down from a higher value the leader beat"
	case direction > 0 && !below && !above:
		return "no neighbour has run yet, so up first"
	default:
		return "the other direction has already run and lost"
	}
}

// sameExcept reports whether two knob sets differ in at most the named knob.
func sameExcept(a, b Knobs, name string) bool {
	return without(a, name).key() == without(b, name).key()
}

func without(knobs Knobs, name string) Knobs {
	copied := knobs.clone()
	delete(copied, name)
	return copied
}
