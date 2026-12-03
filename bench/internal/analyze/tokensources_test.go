package analyze

import (
	"testing"
	"time"

	"github.com/servtuner/servtuner/bench/internal/analyze/input"
)

// tokenStage is a 60s stage sampled every 5s.
var tokenStage = input.Stage{Index: 0, Start: splitStart, End: splitStart.Add(time.Minute)}

// tokenSignals are cumulative counters that grow by perSecond[signal] tokens
// each second from 5s before the stage, plus a burst of burst computed tokens
// between 0s and 5s: requests the previous stage scheduled, which the trim of
// one mean end-to-end time (10s here) must leave out.
func tokenSignals(perSecond map[input.Signal]float64, burst float64) input.MapSignals {
	signals := input.MapSignals{}
	for signal, rate := range perSecond {
		for second := -5; second <= 60; second += 5 {
			value := max(float64(second), 0) * rate
			if signal == input.PromptTokensComputed && second >= 5 {
				value += burst
			}
			signals[signal] = append(signals[signal], input.Sample{At: splitStart.Add(time.Duration(second) * time.Second), Value: value})
		}
	}
	return signals
}

func vllmSources(computed, gpuCache, kvOffload float64) map[input.Signal]float64 {
	return map[input.Signal]float64{
		input.PromptTokensComputed: computed, input.PromptTokensGPUCache: gpuCache, input.PromptTokensKVOffload: kvOffload,
	}
}

// TestStagePromptTokensReadsTheTrimmedWindow: the shares are each source's
// increase over [10s, 50s), so the burst at the stage's start is left out, and
// LMCache's hit counters split the connector's share 3:1 by tier.
func TestStagePromptTokensReadsTheTrimmedWindow(t *testing.T) {
	rates := vllmSources(500, 300, 200)
	rates[input.LMCacheMemoryHitTokens], rates[input.LMCacheStorageHitTokens] = 90, 30
	counts, ok, err := stagePromptTokens(tokenSignals(rates, 1e6), tokenStage, 5*time.Second, 10)
	if err != nil || !ok {
		t.Fatalf("ok %v, err %v", ok, err)
	}
	sources := counts.sources()
	if !near(sources.PromptTokens, 40*1000) || !near(sources.RecomputedShare, 0.5) || !near(sources.GpuCacheShare, 0.3) || !near(sources.KvOffloadShare, 0.2) {
		t.Errorf("sources %+v, want 40000 tokens at 0.5 recomputed, 0.3 GPU cache, 0.2 KV offload", sources)
	}
	if sources.KvOffloadMemoryShare == nil || !near(*sources.KvOffloadMemoryShare, 0.15) || !near(*sources.KvOffloadStorageShare, 0.05) {
		t.Errorf("tiers %v / %v, want 0.15 memory and 0.05 storage", sources.KvOffloadMemoryShare, sources.KvOffloadStorageShare)
	}
}

// TestStagePromptTokensWithoutTiers: with no lmcache catalog, with LMCache
// serving nothing, or with nothing loaded through the connector, the connector's
// share stands alone.
func TestStagePromptTokensWithoutTiers(t *testing.T) {
	idle := vllmSources(500, 300, 200)
	idle[input.LMCacheMemoryHitTokens], idle[input.LMCacheStorageHitTokens] = 0, 0
	noneLoaded := vllmSources(500, 300, 0)
	noneLoaded[input.LMCacheMemoryHitTokens], noneLoaded[input.LMCacheStorageHitTokens] = 90, 30
	for name, rates := range map[string]map[input.Signal]float64{
		"no lmcache catalog":  vllmSources(500, 300, 200),
		"LMCache served none": idle,
		"nothing loaded":      noneLoaded,
	} {
		counts, ok, err := stagePromptTokens(tokenSignals(rates, 0), tokenStage, 5*time.Second, 10)
		if err != nil || !ok {
			t.Fatalf("%s: ok %v, err %v", name, ok, err)
		}
		if sources := counts.sources(); sources.KvOffloadMemoryShare != nil || sources.KvOffloadStorageShare != nil {
			t.Errorf("%s: tiers %v / %v, want none", name, sources.KvOffloadMemoryShare, sources.KvOffloadStorageShare)
		}
	}
}

// TestNoStagePromptTokens: a vLLM without the by-source counter (or one source
// of it), a server that counted no prompt tokens, a stage with no successful
// request and a stage the trim empties.
func TestNoStagePromptTokens(t *testing.T) {
	partial := tokenSignals(vllmSources(500, 300, 200), 0)
	delete(partial, input.PromptTokensKVOffload)
	for name, testCase := range map[string]struct {
		signals input.SignalSource
		meanE2E float64
	}{
		"no by-source counter":    {input.NoSignals{}, 10},
		"one source missing":      {partial, 10},
		"no prompt tokens":        {tokenSignals(vllmSources(0, 0, 0), 0), 10},
		"no successful request":   {tokenSignals(vllmSources(500, 300, 200), 0), 0},
		"the trim leaves nothing": {tokenSignals(vllmSources(500, 300, 200), 0), 40},
	} {
		if _, ok, err := stagePromptTokens(testCase.signals, tokenStage, 5*time.Second, testCase.meanE2E); err != nil || ok {
			t.Errorf("%s: ok %v, err %v", name, ok, err)
		}
	}
}

// TestRunPromptTokensAddStages: a run's shares weigh each stage by its tokens,
// and its tier split survives only when every stage that loaded through the
// connector had one.
func TestRunPromptTokensAddStages(t *testing.T) {
	split := promptTokenCounts{Computed: 100, GPUCache: 100, KVOffload: 200, HasTierSplit: true, Memory: 150, Storage: 50}
	noLoads := promptTokenCounts{Computed: 600}
	unsplit := promptTokenCounts{Computed: 100, KVOffload: 100}

	var run promptTokenCounts
	run = run.add(split).add(noLoads)
	sources := run.sources()
	if !near(sources.PromptTokens, 1000) || !near(sources.RecomputedShare, 0.7) || !near(sources.GpuCacheShare, 0.1) || !near(sources.KvOffloadShare, 0.2) {
		t.Errorf("run %+v, want 1000 tokens at 0.7 / 0.1 / 0.2", sources)
	}
	if sources.KvOffloadMemoryShare == nil || !near(*sources.KvOffloadMemoryShare, 0.15) || !near(*sources.KvOffloadStorageShare, 0.05) {
		t.Errorf("run tiers %v / %v, want 0.15 / 0.05", sources.KvOffloadMemoryShare, sources.KvOffloadStorageShare)
	}
	if mixed := run.add(unsplit).sources(); mixed.KvOffloadMemoryShare != nil {
		t.Errorf("a stage loaded tokens LMCache's counters did not split, yet the run has tiers %v", *mixed.KvOffloadMemoryShare)
	}
	var none promptTokenCounts
	if only := none.add(noLoads).sources(); only.KvOffloadMemoryShare != nil || only.KvOffloadShare != 0 {
		t.Errorf("a run that loaded nothing: %+v", only)
	}
}
