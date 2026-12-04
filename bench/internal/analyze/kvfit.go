package analyze

import (
	"math"
	"time"

	"github.com/servtuner/servtuner/bench/internal/analyze/aggregate"
	"github.com/servtuner/servtuner/bench/internal/analyze/input"
	"github.com/servtuner/servtuner/bench/internal/spec"
	"github.com/servtuner/servtuner/bench/internal/workload"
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
	if tokens, ok := memoryTierCapacityTokens(run.Spec.Target.Model, run.PreSnapshot, run.PostSnapshot); ok {
		fit.MemoryTierCapacityTokens = &tokens
	}
	return fit
}

// reusedPool is what a cache must hold for every reuse to hit, in tokens: the
// shared prefixes together, or every conversation in progress at its last
// turn. A turn resends the conversation so far, so what the server has seen
// before at the last turn is the turn before's prompt: turns - 1 user messages
// and turns - 2 replies (the last reply is new in that turn). The slots move in
// step, so all of them reach their last turn together.
func reusedPool(runWorkload spec.Workload) (spec.KvCacheFitReuse, float64) {
	if pool := prefixPoolTokens(runWorkload.Dataset); pool > 0 {
		return spec.KvCacheFitReuseSharedPrefix, pool
	}
	conversation, dataset := runWorkload.Conversation, runWorkload.Dataset
	if conversation == nil || dataset == nil || conversation.Turns < 2 {
		return "", 0
	}
	seen := float64(conversation.Turns-1)*dataset.InputTokens.Mean + float64(conversation.Turns-2)*dataset.OutputTokens.Mean
	return spec.KvCacheFitReuseConversation, float64(workload.ConcurrentConversations(conversation)) * seen
}

// lmcacheDefaultWatermark is LMCache's --eviction-trigger-watermark default:
// the share of its memory tier in use at which it starts evicting.
const lmcacheDefaultWatermark = 0.8

// LMCacheWatermarkKey is where the snapshot's server config holds the watermark.
const LMCacheWatermarkKey = "storage_manager.eviction_config.trigger_watermark"

// memoryTierCapacityTokens is MemoryTierTokens of the first snapshot whose
// LMCache server has the figures.
func memoryTierCapacityTokens(model string, snapshots ...*spec.TargetSnapshot) (float64, bool) {
	for _, target := range targetWorkloads(snapshots...) {
		if target.TargetInfo == nil || target.TargetInfo.KvOffload == nil {
			continue
		}
		if tokens, ok := MemoryTierTokens(target.TargetInfo.KvOffload.Server, model); ok {
			return tokens, true
		}
	}
	return 0, false
}

// MemoryTierTokens is how many tokens LMCache's memory tier holds before it
// starts evicting: its capacity in bytes times its eviction watermark, over
// the KV bytes per token of the engine serving model. An engine of another
// model on a shared server would give another size, so without one for this
// model the engines must agree. The boot probe reports it beside the GPU's
// KV capacity.
func MemoryTierTokens(server *spec.KvOffloadServer, model string) (float64, bool) {
	if server == nil || server.MemoryTier == nil || server.MemoryTier.CapacityBytes <= 0 {
		return 0, false
	}
	perToken, ok := engineBytesPerToken(server.Engines, model)
	if !ok {
		return 0, false
	}
	watermark := lmcacheDefaultWatermark
	if configured, isNumber := server.Config[LMCacheWatermarkKey].(float64); isNumber && configured > 0 && configured <= 1 {
		watermark = configured
	}
	return math.Floor(float64(server.MemoryTier.CapacityBytes) * watermark / float64(perToken)), true
}

// engineBytesPerToken is the KV bytes per token of the engine serving model,
// else the one size every engine that reports one agrees on.
func engineBytesPerToken(engines []spec.KvOffloadEngine, model string) (int, bool) {
	agreed := 0
	for _, engine := range engines {
		if engine.KvBytesPerToken != nil && *engine.KvBytesPerToken > 0 && engine.Model == model {
			return *engine.KvBytesPerToken, true
		}
	}
	for _, engine := range engines {
		if engine.KvBytesPerToken == nil || *engine.KvBytesPerToken <= 0 {
			continue
		}
		if agreed != 0 && agreed != *engine.KvBytesPerToken {
			return 0, false
		}
		agreed = *engine.KvBytesPerToken
	}
	return agreed, agreed > 0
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
