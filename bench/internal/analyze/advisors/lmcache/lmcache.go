// Package lmcache is the advisor for a vLLM that offloads its KV cache to
// LMCache. Its rules read vLLM's prompt tokens by source, LMCache's own
// counters and what the snapshot recorded of the connector and the server.
// Each rule names its evidence and, where it can, a value.
package lmcache

import (
	"fmt"
	"strings"

	"github.com/servtuner/servtuner/bench/internal/analyze/derive"
	"github.com/servtuner/servtuner/bench/internal/spec"
	"github.com/servtuner/servtuner/bench/internal/target"
)

// Rule ids, as recommendations name them: K for KV offload, since LiteLLM's
// advisor has the L ids (and LMCache calls its own tiers L1 and L2).
const (
	RuleOffloadIdle       = "K1"
	RuleMemoryTierSmall   = "K2"
	RuleMemoryTierFailing = "K3"
	RuleChunkWaste        = "K4"
	RuleStoreCost         = "K5"
	RuleStorageSlow       = "K6"
	RuleSlowTransfer      = "K7"
	RuleSetupRisk         = "K8"
)

// Thresholds of the rules.
const (
	// OffloadIdleShare: below this share of prompt tokens loaded through
	// LMCache, it serves almost nothing (K1).
	OffloadIdleShare = 0.01
	// GPUHoldsShare: vLLM's own cache serving at least this share of the
	// workload's shared share holds the reused prefixes itself, so there is
	// nothing left for LMCache to serve (K1).
	GPUHoldsShare = 0.9
	// ChunkWasteShare: a chunk longer than this share of the shared prefix can
	// leave that much of it uncached, and the chunk K4 recommends is at most
	// this share. bench sizes prompts by characters, not by a tokenizer, and
	// the run tag and chat template add shared tokens in front, so the prefix's
	// length in tokens is nominal: where it ends inside a chunk is not known,
	// only that up to one chunk of it can go unserved.
	ChunkWasteShare = 0.25
	// MinChunkTokens: the smallest chunk K4 recommends, a vLLM KV block of 16
	// tokens; the connector rounds a chunk up to fit the block geometry anyway.
	MinChunkTokens = 16
	// ReadBackFloor: reading back less than this share of what the workload
	// could reuse means storing is mostly wasted work (K5). A request's own
	// text is stored and never read, so the chunks read back can at best be
	// about the shared share of those written.
	ReadBackFloor = 0.1
	// lazyPolicyEvictionAware is the lazy offload policy that stores a block
	// only when vLLM is about to evict it (LMCache's default).
	lazyPolicyEvictionAware = "EVICTION_AWARE"
)

// StageView is what the rules read of one usable stage.
type StageView struct {
	Index int
	// PromptTokens, GPUCacheTokens and KVOffloadTokens are vLLM's prompt tokens
	// by source in the stage (prompt_token_sources).
	PromptTokens, GPUCacheTokens, KVOffloadTokens float64
	HasSources                                    bool
	// WriteChunks and ReadChunks are LMCache's chunks written to and read from
	// its memory tier in the stage.
	WriteChunks, ReadChunks float64
	HasChunks               bool
	// MemoryHitTokens and StorageHitTokens are the tokens LMCache served from
	// its memory tier and added from its storage tiers in the stage.
	MemoryHitTokens, StorageHitTokens float64
	// EvictedChunks are the chunks LMCache evicted from its memory tier,
	// AllocFailures those it had no room to allocate, and PrefetchNoRoom those
	// a load from storage found no room for, in the stage.
	EvictedChunks, AllocFailures, PrefetchNoRoom float64
	// LoadGBpsSum and LoadCount are the increase of LMCache's memory tier to
	// GPU throughput histogram (GB/s per load) in the stage, and
	// StorageLoadGBpsSum and StorageLoadCount the same from storage to the
	// memory tier.
	LoadGBpsSum, LoadCount, StorageLoadGBpsSum, StorageLoadCount float64
}

// Input is everything the advisor reads.
type Input struct {
	Target     spec.RecommendationTarget
	Confidence spec.RecommendationConfidence
	// Stages are the usable stages at or below the knee, in order: past the
	// knee the server is saturated, as the vLLM advisor reads it.
	Stages []StageView
	// SharedPrefixShare is the share of each prompt the workload's shared
	// prefix makes cacheable, and PrefixTokens the prefix's nominal length;
	// both 0 without one.
	SharedPrefixShare float64
	PrefixTokens      int
	// ChunkTokens is the chunk size the connector negotiated (the server's
	// /status), and ConfiguredChunk the server's --chunk-size (its /config);
	// 0 when not read.
	ChunkTokens, ConfiguredChunk int
	// Connector is the KV connector vLLM runs, nil when it was not read.
	Connector *spec.KvConnector
	// PrefixCachingOff is true when vLLM's prefix caching is known to be off.
	PrefixCachingOff bool
	// FrontendNamed is true when the RunSpec names LMCache's frontend, and
	// FrontendKey when it gives a key for it.
	FrontendNamed, FrontendKey bool
	// IsThroughputBound is true when the run found a knee: load beyond it no
	// longer turns into throughput.
	IsThroughputBound bool
	// PoolTokens is what a cache must hold for every reuse to hit
	// (kv_cache_fit's reused pool), and MemoryTierTokens what the memory tier
	// holds before it evicts; 0 when not known.
	PoolTokens, MemoryTierTokens float64
	// BytesPerToken is the KV bytes per token of LMCache's engine for the run's
	// model across its tensor parallel ranks, which the one tier holds;
	// MemoryTierBytes the memory tier's capacity and Watermark its eviction
	// watermark, as the snapshot recorded them; 0 when not read.
	BytesPerToken   int
	MemoryTierBytes int
	Watermark       float64
	// EngineDriven is true when KV moves engine_driven, by the connector's
	// transfer mode or the only mode the server accepts, and LazyL1 when the
	// server's memory tier allocates lazily, so it cannot back a shared-memory
	// pool; both as the snapshot recorded them.
	EngineDriven, LazyL1 bool
}

// Advise applies K1 to K8 and returns their recommendations.
func Advise(in Input) []spec.Recommendation {
	var out []spec.Recommendation
	waste := chunkWaste(in)
	tooLong := in.chunkTooLong()
	if idle := offloadIdle(in); idle != nil && !tooLong {
		// A chunk too long for the prefix explains an idle LMCache better than a
		// GPU cache that needs no help, whether or not K4 has a smaller one.
		out = append(out, *idle)
	}
	var cost *spec.Recommendation
	if !tooLong {
		// The same chunk explains a cache that reads nothing back: lazy offload
		// is not the lever then.
		cost = storeCost(in)
	}
	var small *spec.Recommendation
	if !tooLong {
		// The chunk explains a missed reuse too: a larger tier would not help.
		small = memoryTierSmall(in)
	}
	sized := small != nil && small.Recommended != nil
	for _, recommendation := range []*spec.Recommendation{small, memoryTierFailing(in, sized), waste, cost, storageSlow(in, sized), slowTransfer(in), setupRisks(in)} {
		if recommendation != nil {
			out = append(out, *recommendation)
		}
	}
	return out
}

func (in Input) recommendation(rule string, subject spec.RecommendationSubject, recommended spec.RecommendationValue, evidence []spec.RecommendationEvidence, caveats []string) *spec.Recommendation {
	return &spec.Recommendation{
		Id: rule + "/" + string(in.Target.Role), Rule: rule, Target: in.Target, Subject: subject,
		Recommended: recommended, Tier: spec.RecommendationTierDiagnostic, Confidence: in.Confidence,
		Evidence: evidence, Caveats: append([]string{}, caveats...),
	}
}

func knobSubject(name string) spec.RecommendationSubject {
	return spec.RecommendationSubject{Kind: spec.RecommendationSubjectKindKnob, Name: name}
}

// adviceSubject is a recommendation without a knob: KV offload itself.
var adviceSubject = spec.RecommendationSubject{Kind: spec.RecommendationSubjectKindAdvice, Name: "kv_offload"}

// option is a connector setting as the snapshot recorded it.
func (in Input) option(name string) (spec.KnobValue, bool) {
	if in.Connector == nil {
		return nil, false
	}
	value, ok := in.Connector.Options[name]
	return value, ok
}

// enabled reports whether a connector setting is on as LMCache's connector
// reads it, by Python truth: a number other than 0 and any non-empty string
// are on, the string "false" included.
func (in Input) enabled(name string) bool {
	switch value, _ := in.option(name); typed := value.(type) {
	case bool:
		return typed
	case float64:
		return typed != 0
	case int:
		return typed != 0
	case string:
		return typed != ""
	}
	return false
}

// totals sums the stages' sources and chunk counters.
type totals struct {
	prompt, gpu, offloaded float64
	written, read          float64
	hasChunks              bool
}

func (in Input) totals() totals {
	var sum totals
	for _, stage := range in.Stages {
		if stage.HasSources {
			sum.prompt += stage.PromptTokens
			sum.gpu += stage.GPUCacheTokens
			sum.offloaded += stage.KVOffloadTokens
		}
		if stage.HasChunks {
			sum.written += stage.WriteChunks
			sum.read += stage.ReadChunks
			sum.hasChunks = true
		}
	}
	return sum
}

// offloadIdle is K1: LMCache serves almost nothing while vLLM's own prefix
// cache already serves about all the workload can reuse, and LMCache still
// stores chunks, which costs copies to CPU memory for nothing.
func offloadIdle(in Input) *spec.Recommendation {
	sum := in.totals()
	if in.SharedPrefixShare <= 0 || sum.prompt <= 0 || sum.offloaded/sum.prompt >= OffloadIdleShare || sum.gpu/sum.prompt < GPUHoldsShare*in.SharedPrefixShare {
		return nil
	}
	if sum.hasChunks && sum.written <= 0 {
		return nil // nothing stored, so nothing to save (lazy offload with nothing evicted)
	}
	evidence := []spec.RecommendationEvidence{
		{Text: fmt.Sprintf("LMCache loaded %.2f%% of prompt tokens (%s of %s) at or below the knee", 100*sum.offloaded/sum.prompt, derive.FormatNumber(sum.offloaded), derive.FormatNumber(sum.prompt))},
		{Text: fmt.Sprintf("vLLM's own prefix cache served %.1f%% against a shared share of %.1f%%: it holds what the workload reuses", 100*sum.gpu/sum.prompt, 100*in.SharedPrefixShare)},
	}
	if sum.hasChunks {
		evidence = append(evidence, spec.RecommendationEvidence{Text: fmt.Sprintf("LMCache stored %s chunks in its memory tier meanwhile", derive.FormatNumber(sum.written))})
	}
	return in.recommendation(RuleOffloadIdle, adviceSubject, nil, evidence, []string{
		"KV offload copies what it stores to CPU memory and returns nothing on this workload. Compare a run without it; it pays when the reused KV cache outgrows the GPU's.",
	})
}

// chunkWaste is K4: LMCache caches whole chunks only, and a lookup stops at the
// first chunk it misses. The chunk where the shared prefix ends also holds the
// request's own text, so it never matches another request: up to one chunk of
// the prefix is never served, and a prefix shorter than a chunk not at all.
func chunkWaste(in Input) *spec.Recommendation {
	if !in.chunkTooLong() {
		return nil
	}
	// Halve the size the user set, so Recommended follows Current; the
	// negotiated size stands in when the configured one was not read.
	base := in.ChunkTokens
	if in.ConfiguredChunk > 0 {
		base = in.ConfiguredChunk
	}
	var recommended spec.RecommendationValue
	for chunk := base / 2; chunk >= MinChunkTokens; chunk /= 2 {
		if float64(chunk) <= ChunkWasteShare*float64(in.PrefixTokens) {
			recommended = chunk
			break
		}
	}
	if recommended == nil {
		return nil // no chunk of at least one KV block is short enough to help
	}
	evidence := spec.RecommendationEvidence{Text: fmt.Sprintf("Chunks of %d tokens against a shared prefix of about %d: up to %d%% of the prefix, the part in the chunk it shares with each request's own text, is never served", in.ChunkTokens, in.PrefixTokens, min(100, 100*in.ChunkTokens/in.PrefixTokens))}
	if in.ChunkTokens >= in.PrefixTokens {
		evidence.Text = fmt.Sprintf("Chunks of %d tokens against a shared prefix of about %d: the prefix may not fill one whole chunk, and then LMCache never serves it", in.ChunkTokens, in.PrefixTokens)
	}
	unit := "tokens"
	recommendation := in.recommendation(RuleChunkWaste, knobSubject(target.KnobLMCacheChunkSize), recommended, []spec.RecommendationEvidence{evidence}, []string{
		"A lookup stops at the first chunk LMCache does not hold, so the chunk where the prefix ends, which also holds the request's own text, is stored but never matches another request.",
		fmt.Sprintf("The chunk size is a minimum: the connector rounds it up to fit the model's KV block geometry (it negotiated %d here), so check the negotiated size in the next run's snapshot.", in.ChunkTokens),
		"Smaller chunks mean more of them per prompt, each with its own lookup and copy.",
		"Saving partial chunks (lmcache.mp.save_unfull_chunk) caches only the trailing chunk of a prompt, the request's own text, so it does not help a shared prefix.",
	})
	if in.ConfiguredChunk > 0 {
		recommendation.Current = in.ConfiguredChunk
	}
	recommendation.Unit = &unit
	return recommendation
}

// chunkTooLong reports whether the negotiated chunk is longer than a quarter
// of the shared prefix, so up to that much of it is never served.
func (in Input) chunkTooLong() bool {
	return in.PrefixTokens > 0 && in.ChunkTokens > 0 && float64(in.ChunkTokens) > ChunkWasteShare*float64(in.PrefixTokens)
}

// storeCost is K5: LMCache reads back far less than the workload could reuse,
// on a run that is throughput-bound, so its copies cost GPU time for little.
// Lazy offload with its default policy stores a block only when vLLM is about
// to evict it. It needs vLLM's prefix caching and does not combine with saving
// partial chunks, so K5 is silent where it could not work.
func storeCost(in Input) *spec.Recommendation {
	if in.Connector == nil {
		return nil // the connector's settings were not read, so lazy offload may already be on
	}
	if !in.IsThroughputBound || in.PrefixCachingOff || in.enabled(target.KnobLMCacheLazyOffload) || in.enabled(target.KnobLMCacheSaveUnfullChunk) {
		return nil
	}
	if policy, ok := in.option(target.KnobLMCacheLazyOffloadPolicy); ok && policy != lazyPolicyEvictionAware {
		return nil
	}
	sum := in.totals()
	reusable := max(in.SharedPrefixShare, ReadBackFloor)
	if sum.written <= 0 || sum.read >= ReadBackFloor*reusable*sum.written {
		return nil
	}
	text := fmt.Sprintf("LMCache stored %s chunks and read back %s (%.1f%%) at or below the knee, on a run that reached its knee", derive.FormatNumber(sum.written), derive.FormatNumber(sum.read), 100*sum.read/sum.written)
	if in.SharedPrefixShare > 0 {
		text += fmt.Sprintf("; the workload could reuse about %.0f%% of each prompt", 100*in.SharedPrefixShare)
	} else {
		text += "; the workload shares no prefix, so there is little to read back"
	}
	recommendation := in.recommendation(RuleStoreCost, knobSubject(target.KnobLMCacheLazyOffload), true, []spec.RecommendationEvidence{{Text: text}}, []string{
		"Lazy offload stores a block only when vLLM is about to evict it, so blocks vLLM keeps are never copied.",
		"A knee says load stopped turning into throughput, not that the copies are what limits it: compare a run with lazy offload.",
	})
	recommendation.Current = false
	if current, ok := in.option(target.KnobLMCacheLazyOffload); ok {
		recommendation.Current = current
	}
	return recommendation
}

// setupRisks is K8: settings to fix before trusting or sharing results, with no
// direction to tune. Each risk carries its own consequence.
func setupRisks(in Input) *spec.Recommendation {
	var evidence []spec.RecommendationEvidence
	var caveats []string
	if in.Connector != nil && (in.Connector.ModulePath == nil || !strings.HasPrefix(*in.Connector.ModulePath, target.LMCacheShippedModulePrefix)) {
		evidence = append(evidence, spec.RecommendationEvidence{Text: fmt.Sprintf("vLLM runs the %s it vendors (no kv_connector_module_path from LMCache)", in.Connector.Name)})
		caveats = append(caveats, "The vendored connector follows vLLM's release, not the LMCache server's, so the two can drift apart; LMCache's own connector is kv_connector_module_path lmcache.integration.vllm.lmcache_mp_connector.")
	}
	if in.enabled(target.KnobLMCacheLazyOffload) && in.PrefixCachingOff {
		evidence = append(evidence, spec.RecommendationEvidence{Text: "Lazy offload is on with vLLM's prefix caching off"})
		caveats = append(caveats, "Lazy offload stores blocks as vLLM's prefix cache evicts them, so without that cache LMCache stores and serves nothing: this run measured vLLM without offload.")
	}
	if in.FrontendNamed && !in.FrontendKey {
		evidence = append(evidence, spec.RecommendationEvidence{Text: "LMCache's frontend has no key (target.kv_offload.auth)"})
		caveats = append(caveats, "Anyone who reaches the frontend can read its configuration and status and change its settings.")
	}
	if len(evidence) == 0 {
		return nil
	}
	return in.recommendation(RuleSetupRisk, adviceSubject, nil, evidence, caveats)
}
