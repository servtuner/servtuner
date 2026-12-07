package lmcache

import (
	"fmt"
	"math"

	"github.com/servtuner/servtuner/bench/internal/analyze/derive"
	"github.com/servtuner/servtuner/bench/internal/spec"
	"github.com/servtuner/servtuner/bench/internal/target"
)

// Thresholds of the tier rules.
const (
	// MissedReuseFloor: LMCache serving less than this share of what the
	// workload could reuse beyond vLLM's own cache misses most of it (K2).
	MissedReuseFloor = 0.5
	// MinMissedShare: less than this share of each prompt left for LMCache
	// after vLLM's own cache is too little to call missed (K2).
	MinMissedShare = 0.05
	// StorageDependShare: storage adding at least this share of LMCache's hit
	// tokens makes the hits depend on it (K6).
	StorageDependShare = 0.25
	// SlowStorageRatio: storage loading at less than this fraction of the
	// memory tier's speed to the GPU is what makes a hit slow (K6).
	SlowStorageRatio = 0.25
	// defaultWatermark is LMCache's --eviction-trigger-watermark default: the
	// share of its memory tier in use at which it starts evicting.
	defaultWatermark = 0.8
	// defaultPrefetchWatermark is LMCache's --l2-prefetch-inflight-watermark
	// default: the share of the memory tier prefetches may stage.
	defaultPrefetchWatermark = 0.5
)

// tierTotals sums the stages' memory tier, storage tier and transfer counters.
type tierTotals struct {
	evicted, allocFailures, prefetchNoRoom float64
	memoryHits, storageHits                float64
	loadSum, loadCount                     float64
	storageLoadSum, storageLoadCount       float64
}

func (in Input) tierTotals() tierTotals {
	var sum tierTotals
	for _, stage := range in.Stages {
		sum.evicted += stage.EvictedChunks
		sum.allocFailures += stage.AllocFailures
		sum.prefetchNoRoom += stage.PrefetchNoRoom
		sum.memoryHits += stage.MemoryHitTokens
		sum.storageHits += stage.StorageHitTokens
		sum.loadSum += stage.LoadGBpsSum
		sum.loadCount += stage.LoadCount
		sum.storageLoadSum += stage.StorageLoadGBpsSum
		sum.storageLoadCount += stage.StorageLoadCount
	}
	return sum
}

// watermark is the share of the memory tier in use at which LMCache evicts.
func (in Input) watermark() float64 {
	if in.Watermark > 0 && in.Watermark <= 1 {
		return in.Watermark
	}
	return defaultWatermark
}

// currentTierGB is the memory tier's size in LMCache's GB (GiB), 0 when not read.
func (in Input) currentTierGB() float64 {
	return math.Round(float64(in.MemoryTierBytes)/gibibyte*100) / 100 // to the 0.01 GB a user would type
}

// gibibyte is LMCache's GB in a size: --l1-size-gb allocates size x 2^30 bytes.
const gibibyte = target.LMCacheSizeBytesPerGB

// neededTokens is what the memory tier must hold before it evicts for every
// reuse to hit. For shared prefixes, a prefix comes back once every group of
// requests, and in between LMCache stores each request's whole prompt, so it
// must hold that many whole prompts: the prefixes over the share they make of
// a prompt. A conversation's pool already counts the whole history.
func (in Input) neededTokens() float64 {
	if in.PoolTokens <= 0 {
		return 0
	}
	if in.SharedPrefixShare > 0 {
		return in.PoolTokens / in.SharedPrefixShare
	}
	return in.PoolTokens
}

// tierForPool is the memory tier, in whole GB, that holds neededTokens below
// the eviction watermark; ok only when that is known and the tier the run had
// holds less (or, with tierUnknownOK, when the run's tier was not read). The
// need is compared unrounded: only the value shown is rounded up.
func (in Input) tierForPool(tierUnknownOK bool) (gb float64, ok bool) {
	needed := in.neededTokens()
	if needed <= 0 || in.BytesPerToken <= 0 {
		return 0, false
	}
	bytes := needed * float64(in.BytesPerToken) / in.watermark()
	gb = math.Ceil(bytes / gibibyte)
	if in.MemoryTierBytes <= 0 {
		return gb, tierUnknownOK
	}
	return gb, bytes > float64(in.MemoryTierBytes)
}

// raiseTier is a recommendation to raise the memory tier: to the size that
// holds the pool when that is known and larger, else without a value.
//
// tierUnknownOK lets it name a size when the run's tier was not read, for a
// rule whose own evidence says the tier is too small.
func (in Input) raiseTier(rule string, tierUnknownOK bool, evidence []spec.RecommendationEvidence, caveats []string) *spec.Recommendation {
	gb, ok := in.tierForPool(tierUnknownOK)
	if !ok {
		return in.recommendation(rule, adviceSubject, nil, evidence, caveats)
	}
	bytes := in.neededTokens() * float64(in.BytesPerToken)
	evidence = append(evidence, spec.RecommendationEvidence{Text: fmt.Sprintf("Holding every reuse takes about %s tokens: %s at %d KV bytes per token across the tensor parallel ranks, %s for a tier that starts evicting at %.0f%% full", derive.FormatNumber(in.neededTokens()), formatGB(bytes), in.BytesPerToken, formatGB(bytes/in.watermark()), 100*in.watermark())})
	recommendation := in.recommendation(rule, knobSubject(target.KnobLMCacheL1SizeGB), gb, evidence, caveats)
	if in.MemoryTierBytes > 0 {
		recommendation.Current = in.currentTierGB()
	}
	unit := "GB"
	recommendation.Unit = &unit
	return recommendation
}

func formatGB(bytes float64) string {
	return fmt.Sprintf("%.2f GB", bytes/gibibyte)
}

// memoryTierSmall is K2: LMCache evicts from its memory tier while it serves
// much less than the workload could reuse, so reused prefixes are evicted
// before they come back. With shared prefixes the missed share is the
// evidence; for conversations, the pool against the tier's capacity.
func memoryTierSmall(in Input) *spec.Recommendation {
	tiers := in.tierTotals()
	if tiers.evicted <= 0 {
		return nil
	}
	evidence := []spec.RecommendationEvidence{{Text: fmt.Sprintf("LMCache evicted %s chunks from its memory tier at or below the knee", derive.FormatNumber(tiers.evicted))}}
	sum := in.totals()
	switch {
	case in.SharedPrefixShare > 0:
		if sum.prompt <= 0 {
			return nil
		}
		gpuShare := sum.gpu / sum.prompt
		left := in.SharedPrefixShare - gpuShare
		served := sum.offloaded / sum.prompt
		// vLLM's own cache holding nearly all the reuse is K1's finding, not a
		// tier too small.
		if gpuShare >= GPUHoldsShare*in.SharedPrefixShare || left < MinMissedShare || served >= MissedReuseFloor*left {
			return nil
		}
		evidence = append(evidence, spec.RecommendationEvidence{Text: fmt.Sprintf("LMCache served %.1f%% of prompt tokens, against %.1f%% the workload shares beyond what vLLM's own cache served", 100*served, 100*left)})
	case in.PoolTokens > 0 && in.MemoryTierTokens > 0 && in.PoolTokens > in.MemoryTierTokens:
		evidence = append(evidence, spec.RecommendationEvidence{Text: fmt.Sprintf("The conversations in progress have sent about %s tokens; the memory tier holds %s before it evicts", derive.FormatNumber(in.PoolTokens), derive.FormatNumber(in.MemoryTierTokens))})
	default:
		return nil
	}
	if _, ok := in.tierForPool(true); !ok && in.neededTokens() > 0 && in.BytesPerToken > 0 {
		return nil // the tier already holds the pool: its size is not what misses
	}
	return in.raiseTier(RuleMemoryTierSmall, true, evidence, []string{
		"A reused prefix evicted before it comes back is computed again, so a memory tier smaller than the reuse turns hits into prefill.",
		"The memory tier is host memory: the size must fit beside vLLM and everything else on the node.",
		"With lazy offload on, LMCache stores only what vLLM evicts, so less is needed than this estimate.",
	})
}

// memoryTierFailing is K3: the memory tier had no room for chunks offered to
// it. Allocation fails when chunks arrive faster than eviction frees room; a
// chunk that fails is not stored, and a prefetch that fails leaves its hit to
// prefill.
//
// When K2 names the memory tier's size, K3 points at it.
func memoryTierFailing(in Input, sized bool) *spec.Recommendation {
	tiers := in.tierTotals()
	if tiers.allocFailures <= 0 && tiers.prefetchNoRoom <= 0 {
		return nil
	}
	var evidence []spec.RecommendationEvidence
	if tiers.allocFailures > 0 {
		evidence = append(evidence, spec.RecommendationEvidence{Text: fmt.Sprintf("LMCache's memory tier failed to allocate room for %s chunks at or below the knee", derive.FormatNumber(tiers.allocFailures))})
	}
	raise := "Raise the memory tier (lmcache.l1_size_gb)"
	if sized {
		raise += fmt.Sprintf(" to the size %s names", RuleMemoryTierSmall)
	}
	caveats := []string{raise + ": chunks it has no room for are not stored, and are computed again when they come back."}
	if tiers.prefetchNoRoom > 0 {
		evidence = append(evidence, spec.RecommendationEvidence{Text: fmt.Sprintf("%s chunks loaded from storage found no room in the memory tier", derive.FormatNumber(tiers.prefetchNoRoom))})
		caveats = append(caveats, fmt.Sprintf("Loads from storage stage in the memory tier, up to --l2-prefetch-inflight-watermark of it (%.1f by default): lowering it leaves more room for stores, at the cost of fewer loads in flight.", defaultPrefetchWatermark))
	}
	return in.recommendation(RuleMemoryTierFailing, adviceSubject, nil, evidence, caveats)
}

// storageSlow is K6: LMCache's hits depend on its storage tier, and storage
// loads run far slower than the memory tier's copies to the GPU, so those
// hits wait on the disk or the network.
//
// When K2 already names the memory tier's size, K6 does not repeat it.
func storageSlow(in Input, sized bool) *spec.Recommendation {
	tiers := in.tierTotals()
	hits := tiers.memoryHits + tiers.storageHits
	if hits <= 0 || tiers.storageHits/hits < StorageDependShare || tiers.storageLoadCount <= 0 || tiers.loadCount <= 0 {
		return nil
	}
	storageSpeed, memorySpeed := tiers.storageLoadSum/tiers.storageLoadCount, tiers.loadSum/tiers.loadCount
	if memorySpeed <= 0 || storageSpeed >= SlowStorageRatio*memorySpeed {
		return nil
	}
	evidence := []spec.RecommendationEvidence{
		{Text: fmt.Sprintf("Storage added %.0f%% of LMCache's hit tokens (%s of %s) at or below the knee", 100*tiers.storageHits/hits, derive.FormatNumber(tiers.storageHits), derive.FormatNumber(hits))},
		{Text: fmt.Sprintf("Storage loaded at %.2f GB/s per load against %.2f GB/s from the memory tier to the GPU", storageSpeed, memorySpeed)},
	}
	caveats := []string{
		"A larger memory tier keeps hot prefixes in memory, so fewer hits wait on storage.",
		"Storage speed is LMCache's per task measure: it spans the adapter's queue and the disk or network, not only the copy.",
	}
	if !in.enabled(target.KnobLMCacheEagerPrefetch) {
		caveats = append(caveats, "If requests wait in vLLM's queue, eager prefetch (lmcache.mp.eager_prefetch) looks a request up when it enters the queue, so loads from storage overlap the wait.")
	}
	if sized {
		caveats[0] = fmt.Sprintf("A larger memory tier keeps hot prefixes in memory, so fewer hits wait on storage: %s names the size.", RuleMemoryTierSmall)
		return in.recommendation(RuleStorageSlow, adviceSubject, nil, evidence, caveats)
	}
	return in.raiseTier(RuleStorageSlow, false, evidence, caveats)
}

// slowTransfer is K7: the engine_driven transfer path with a memory tier that
// allocates lazily, which cannot back a shared-memory pool, so every chunk
// travels pickled through the request channel.
func slowTransfer(in Input) *spec.Recommendation {
	if !in.EngineDriven || !in.LazyL1 {
		return nil
	}
	evidence := []spec.RecommendationEvidence{{Text: "KV moves engine_driven (vLLM's worker copies it) and the memory tier allocates lazily, so there is no shared-memory pool"}}
	tiers := in.tierTotals()
	if tiers.loadCount > 0 {
		evidence = append(evidence, spec.RecommendationEvidence{Text: fmt.Sprintf("Loads from the memory tier to the GPU ran at %.2f GB/s", tiers.loadSum/tiers.loadCount)})
	}
	return in.recommendation(RuleSlowTransfer, adviceSubject, nil, evidence, []string{
		"Without a shared-memory pool, each chunk is serialized through the request channel, which LMCache documents as much slower.",
		"Give the server --shm-name with --no-l1-use-lazy and share the memory volume (/dev/shm) between vLLM and LMCache; or run them in one container, where lmcache_driven transfer needs neither.",
	})
}
