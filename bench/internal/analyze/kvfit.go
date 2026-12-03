package analyze

import (
	"time"

	"github.com/servtuner/servtuner/bench/internal/analyze/aggregate"
	"github.com/servtuner/servtuner/bench/internal/analyze/input"
	"github.com/servtuner/servtuner/bench/internal/spec"
)

// kvCacheFit is the KV cache the workload reuses against the caches that could
// hold it, or nil for a workload that reuses none.
func kvCacheFit(run input.Run) *spec.KvCacheFit {
	reuse, pool := reusedPool(run.Spec.Workload)
	if pool <= 0 {
		return nil
	}
	fit := &spec.KvCacheFit{Reuse: reuse, ReusedPoolTokens: pool}
	if tokens, ok := kvCapacityTokens(run.PreSnapshot, run.PostSnapshot); ok {
		fit.GpuKvCapacityTokens = &tokens
	}
	if tokens, ok := memoryTierCapacityTokens(run.PreSnapshot, run.PostSnapshot); ok {
		fit.MemoryTierCapacityTokens = &tokens
	}
	return fit
}

// reusedPool is what a cache must hold for every reuse to hit, in tokens: the
// shared prefixes together, or every conversation in progress at its last
// turn, whose history repeats the earlier turns' messages and replies.
func reusedPool(workload spec.Workload) (spec.KvCacheFitReuse, float64) {
	if pool := prefixPoolTokens(workload.Dataset); pool > 0 {
		return spec.KvCacheFitReuseSharedPrefix, pool
	}
	conversation, dataset := workload.Conversation, workload.Dataset
	if conversation == nil || dataset == nil || conversation.Turns < 2 {
		return "", 0
	}
	history := float64(conversation.Turns-1) * (dataset.InputTokens.Mean + dataset.OutputTokens.Mean)
	return spec.KvCacheFitReuseConversation, float64(conversation.Concurrent) * history
}

// memoryTierCapacityTokens is LMCache's memory tier in tokens: its capacity in
// bytes over the KV bytes per token of the first engine it reports, from the
// first snapshot that has both.
func memoryTierCapacityTokens(snapshots ...*spec.TargetSnapshot) (float64, bool) {
	for _, workload := range targetWorkloads(snapshots...) {
		if workload.TargetInfo == nil || workload.TargetInfo.KvOffload == nil || workload.TargetInfo.KvOffload.Server == nil {
			continue
		}
		server := workload.TargetInfo.KvOffload.Server
		if server.MemoryTier == nil || server.MemoryTier.CapacityBytes <= 0 {
			continue
		}
		for _, engine := range server.Engines {
			if engine.KvBytesPerToken != nil && *engine.KvBytesPerToken > 0 {
				return float64(server.MemoryTier.CapacityBytes) / float64(*engine.KvBytesPerToken), true
			}
		}
	}
	return 0, false
}

// stageTransfer is LMCache's mean store and load speed in a stage, read over
// the same window as stagePromptTokens, or nil when it made no transfer there.
func stageTransfer(series input.SignalSource, window input.Stage, interval time.Duration, meanE2ESeconds float64) (*spec.KvOffloadTransfer, error) {
	if meanE2ESeconds <= 0 {
		return nil, nil
	}
	start, end, ok := aggregate.TrimWindow(window, aggregate.Derived, interval, time.Duration(meanE2ESeconds*float64(time.Second)))
	if !ok {
		return nil, nil
	}
	var transfer spec.KvOffloadTransfer
	for _, direction := range []struct {
		sum, count input.Signal
		into       **float64
	}{
		{input.LMCacheStoreGBpsSum, input.LMCacheStoreCount, &transfer.StoreMeanGbPerSecond},
		{input.LMCacheLoadGBpsSum, input.LMCacheLoadCount, &transfer.LoadMeanGbPerSecond},
	} {
		sum, foundSum, err := signalIncrease(series, direction.sum, start, end)
		if err != nil {
			return nil, err
		}
		count, foundCount, err := signalIncrease(series, direction.count, start, end)
		if err != nil {
			return nil, err
		}
		if foundSum && foundCount && count > 0 {
			mean := sum / count
			*direction.into = &mean
		}
	}
	if transfer.StoreMeanGbPerSecond == nil && transfer.LoadMeanGbPerSecond == nil {
		return nil, nil
	}
	return &transfer, nil
}
