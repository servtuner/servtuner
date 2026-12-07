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
	reuse, pool := reusedPool(run.Spec.Workload, run.ConversationLayout)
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
// shared prefixes together, or the most the conversations in progress have
// sent and will resend at once. A turn resends the conversation so far, so
// after turn k a slot's next turn resends k + 1 user messages and k replies;
// after its last turn it resends nothing. How the slots line up (layout)
// decides which turns they are at together:
//   - staggered: in round r, slot s is at turn (r + SlotOffset(s)) mod turns,
//     so the pool is the largest, over the turns rounds of a cycle, of what
//     the slots keep in that round. With concurrent a multiple of turns every
//     round keeps the same.
//   - aligned, or "" for a bundle from before the layout was recorded: the
//     slots move in step and all reach their last turn together, whose prompt
//     the server has seen up to the turn before's: turns - 1 user messages and
//     turns - 2 replies, for every slot.
func reusedPool(runWorkload spec.Workload, layout spec.WorkloadInfoConversationLayout) (spec.KvCacheFitReuse, float64) {
	if pool := prefixPoolTokens(runWorkload.Dataset); pool > 0 {
		return spec.KvCacheFitReuseSharedPrefix, pool
	}
	conversation, dataset := runWorkload.Conversation, runWorkload.Dataset
	if conversation == nil || dataset == nil || conversation.Turns < 2 {
		return "", 0
	}
	turns, in, out := conversation.Turns, dataset.InputTokens.Mean, dataset.OutputTokens.Mean
	concurrent := workload.ConcurrentConversations(conversation)
	if layout != spec.WorkloadInfoConversationLayoutStaggered {
		seen := float64(turns-1)*in + float64(turns-2)*out
		return spec.KvCacheFitReuseConversation, float64(concurrent) * seen
	}
	kept := func(turn int) float64 {
		if turn == turns-1 {
			return 0
		}
		return float64(turn+1)*in + float64(turn)*out
	}
	var pool float64
	for round := range turns {
		var sum float64
		for slot := range concurrent {
			sum += kept((round + workload.SlotOffset(slot, turns)) % turns)
		}
		pool = max(pool, sum)
	}
	return spec.KvCacheFitReuseConversation, pool
}

// lmcacheDefaultWatermark is LMCache's --eviction-trigger-watermark default:
// the share of its memory tier in use at which it starts evicting.
const lmcacheDefaultWatermark = 0.8

// LMCacheWatermarkKey is where the snapshot's server config holds the watermark.
const LMCacheWatermarkKey = "storage_manager.eviction_config.trigger_watermark"

// memoryTierCapacityTokens is MemoryTierTokens of the first snapshot whose
// LMCache server has the figures.
func memoryTierCapacityTokens(model string, snapshots ...*spec.TargetSnapshot) (float64, bool) {
	return fromKVOffloadServer(snapshots, func(server *spec.KvOffloadServer) (float64, bool) {
		return MemoryTierTokens(server, model)
	})
}

// kvOffloadBytesPerToken is the KV bytes per token, per GPU, that the first snapshot's
// LMCache server reports for the engine serving model.
func kvOffloadBytesPerToken(model string, snapshots ...*spec.TargetSnapshot) (float64, bool) {
	return fromKVOffloadServer(snapshots, func(server *spec.KvOffloadServer) (float64, bool) {
		perToken, ok := engineBytesPerToken(server.Engines, model, rankBytes)
		return float64(perToken), ok
	})
}

// fromKVOffloadServer is read of the first snapshot's LMCache server for which it has an answer.
func fromKVOffloadServer(snapshots []*spec.TargetSnapshot, read func(*spec.KvOffloadServer) (float64, bool)) (float64, bool) {
	for _, target := range targetWorkloads(snapshots...) {
		if target.TargetInfo == nil || target.TargetInfo.KvOffload == nil || target.TargetInfo.KvOffload.Server == nil {
			continue
		}
		if value, ok := read(target.TargetInfo.KvOffload.Server); ok {
			return value, true
		}
	}
	return 0, false
}

// MemoryTierTokens is how many tokens LMCache's memory tier holds before it
// starts evicting: its capacity in bytes times its eviction watermark, over
// the KV bytes per token of the engine serving model across all its tensor
// parallel ranks, which the one tier holds. An engine of another
// model on a shared server would give another size, so without one for this
// model the engines must agree. The boot probe reports it beside the GPU's
// KV capacity.
func MemoryTierTokens(server *spec.KvOffloadServer, model string) (float64, bool) {
	if server == nil || server.MemoryTier == nil || server.MemoryTier.CapacityBytes <= 0 {
		return 0, false
	}
	perToken, ok := engineBytesPerToken(server.Engines, model, allRankBytes)
	if !ok {
		return 0, false
	}
	watermark := lmcacheDefaultWatermark
	if configured, isNumber := server.Config[LMCacheWatermarkKey].(float64); isNumber && configured > 0 && configured <= 1 {
		watermark = configured
	}
	return math.Floor(float64(server.MemoryTier.CapacityBytes) * watermark / float64(perToken)), true
}

// rankBytes is one GPU's KV bytes per token, as LMCache reports it; 0 without.
func rankBytes(engine spec.KvOffloadEngine) int {
	if engine.KvBytesPerToken == nil {
		return 0
	}
	return *engine.KvBytesPerToken
}

// allRankBytes is a token's KV bytes across the engine's tensor parallel
// ranks, as LMCache's own engine bench counts it (cache_size_per_token times
// world_size).
func allRankBytes(engine spec.KvOffloadEngine) int {
	if engine.WorldSize == nil {
		return rankBytes(engine)
	}
	return rankBytes(engine) * *engine.WorldSize
}

// engineBytesPerToken is bytes of the engine serving model, else the one size
// every engine that reports one agrees on.
func engineBytesPerToken(engines []spec.KvOffloadEngine, model string, bytes func(spec.KvOffloadEngine) int) (int, bool) {
	agreed := 0
	for _, engine := range engines {
		if bytes(engine) > 0 && engine.Model == model {
			return bytes(engine), true
		}
	}
	for _, engine := range engines {
		size := bytes(engine)
		if size <= 0 {
			continue
		}
		if agreed != 0 && agreed != size {
			return 0, false
		}
		agreed = size
	}
	return agreed, agreed > 0
}

const (
	LMCacheBytesPerGB = 1e9 // LMCache's GB in its throughput histograms (total_bytes / dt / 1e9); its sizes count 2^30 (target.LMCacheSizeBytesPerGB)
	msPer1KTokens     = 1e6 // 1,000 tokens times 1,000 ms per second: seconds per token to ms per 1,000 tokens
)

// stageTransfer is LMCache's mean store and load speed in a stage, read over
// the same window as stagePromptTokens, or nil when it made no transfer there.
// With the KV bytes per token (0 when unknown) the load speed is also in tokens,
// and with the stage's prefill speed (nil when unknown) set against it.
func stageTransfer(series input.SignalSource, window input.Stage, interval time.Duration, meanE2ESeconds, bytesPerToken float64, prefillTokensPerSecond *float64) (*spec.KvOffloadTransfer, error) {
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
	if load := transfer.LoadMeanGbPerSecond; load != nil && *load > 0 && bytesPerToken > 0 {
		tokens := *load * LMCacheBytesPerGB / bytesPerToken
		transfer.LoadTokensPerSecond = &tokens
		if prefillTokensPerSecond != nil {
			saved := msPer1KTokens/(*prefillTokensPerSecond) - msPer1KTokens/tokens
			transfer.SavedMsPer1KTokens = &saved
		}
	}
	return &transfer, nil
}
