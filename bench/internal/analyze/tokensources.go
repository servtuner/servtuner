package analyze

import (
	"time"

	"github.com/servtuner/servtuner/bench/internal/analyze/aggregate"
	"github.com/servtuner/servtuner/bench/internal/analyze/input"
	"github.com/servtuner/servtuner/bench/internal/spec"
)

// promptTokenCounts is where one window's prompt tokens came from, in tokens.
type promptTokenCounts struct {
	Computed, GPUCache, KVOffload float64
	// HasTierSplit is set when LMCache's hit counters split KVOffload into
	// Memory and Storage.
	HasTierSplit    bool
	Memory, Storage float64
}

// stagePromptTokens reads a stage's prompt tokens by source between the first
// and last scrapes inside the stage trimmed by one mean end-to-end time at each
// end, the window responseTimeSplit uses:
// vLLM counts a request's prompt tokens when it prefills, so the edges of a
// stage hold requests the client scheduled in the stage next door. ok is false
// when the client measured no successful request, the trim leaves nothing, the
// server does not export prompt tokens by source, or it counted none.
func stagePromptTokens(series input.SignalSource, window input.Stage, interval time.Duration, meanE2ESeconds float64) (counts promptTokenCounts, ok bool, err error) {
	if meanE2ESeconds <= 0 {
		return counts, false, nil
	}
	start, end, ok := aggregate.TrimWindow(window, aggregate.Derived, interval, time.Duration(meanE2ESeconds*float64(time.Second)))
	if !ok {
		return counts, false, nil
	}
	for _, source := range []struct {
		signal input.Signal
		into   *float64
	}{
		{input.PromptTokensComputed, &counts.Computed},
		{input.PromptTokensGPUCache, &counts.GPUCache},
		{input.PromptTokensKVOffload, &counts.KVOffload},
	} {
		increase, found, err := signalIncrease(series, source.signal, start, end)
		if err != nil || !found {
			return counts, false, err
		}
		*source.into = increase
	}
	if counts.total() <= 0 {
		return counts, false, nil
	}
	memory, foundMemory, err := signalIncrease(series, input.LMCacheMemoryHitTokens, start, end)
	if err != nil {
		return counts, false, err
	}
	storage, foundStorage, err := signalIncrease(series, input.LMCacheStorageHitTokens, start, end)
	if err != nil {
		return counts, false, err
	}
	// LMCache counts hits at lookup and vLLM counts tokens at prefill, so the two
	// are not the same tokens: LMCache's counters give the tiers' proportions of
	// what vLLM loaded, not a count of their own.
	if foundMemory && foundStorage && memory+storage > 0 && counts.KVOffload > 0 {
		// The fraction first: KVOffload*memory/memory need not give KVOffload back
		// once the product passes 2^53, and Storage would go below zero.
		counts.HasTierSplit = true
		counts.Memory = counts.KVOffload * (memory / (memory + storage))
		counts.Storage = counts.KVOffload - counts.Memory
	}
	return counts, true, nil
}

// signalIncrease is a cumulative signal's increase between its first and last
// samples in [start, end): strictly inside the trimmed window, since with a
// scrape interval longer than the trim a baseline before start would take in
// the previous phase (warmup or priming, all recomputed).
func signalIncrease(series input.SignalSource, signal input.Signal, start, end time.Time) (float64, bool, error) {
	samples, found, err := series.Signal(signal)
	if err != nil || !found {
		return 0, false, err
	}
	increase, ok := aggregate.CounterIncreaseInside(samples, start, end)
	return increase, ok, nil
}

func (c promptTokenCounts) total() float64 { return c.Computed + c.GPUCache + c.KVOffload }

// add sums two windows' counts. The tier split survives only when both windows
// have one or loaded nothing through the connector, so a run's split never
// stands for tokens it could not attribute.
func (c promptTokenCounts) add(other promptTokenCounts) promptTokenCounts {
	sum := promptTokenCounts{
		Computed: c.Computed + other.Computed, GPUCache: c.GPUCache + other.GPUCache, KVOffload: c.KVOffload + other.KVOffload,
		Memory: c.Memory + other.Memory, Storage: c.Storage + other.Storage,
	}
	splitOrNone := func(one promptTokenCounts) bool { return one.HasTierSplit || one.KVOffload == 0 }
	sum.HasTierSplit = splitOrNone(c) && splitOrNone(other) && (c.HasTierSplit || other.HasTierSplit)
	return sum
}

// sources is the counts as shares of their total, which must be above zero.
func (c promptTokenCounts) sources() *spec.PromptTokenSources {
	total := c.total()
	sources := &spec.PromptTokenSources{
		PromptTokens:    total,
		GpuCacheShare:   c.GPUCache / total,
		KvOffloadShare:  c.KVOffload / total,
		RecomputedShare: c.Computed / total,
	}
	if c.HasTierSplit {
		memory, storage := c.Memory/total, c.Storage/total
		sources.KvOffloadMemoryShare, sources.KvOffloadStorageShare = &memory, &storage
	}
	return sources
}
