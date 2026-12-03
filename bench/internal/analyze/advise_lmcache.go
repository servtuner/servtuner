package analyze

import (
	"fmt"
	"time"

	"github.com/servtuner/servtuner/bench/internal/analyze/advisors/lmcache"
	"github.com/servtuner/servtuner/bench/internal/analyze/aggregate"
	"github.com/servtuner/servtuner/bench/internal/analyze/input"
	"github.com/servtuner/servtuner/bench/internal/analyze/signals"
	"github.com/servtuner/servtuner/bench/internal/analyze/sizing"
	"github.com/servtuner/servtuner/bench/internal/spec"
	"github.com/servtuner/servtuner/bench/internal/target"
)

// adviseLMCache runs the LMCache advisor (K1 to K8) when the target is a vLLM
// whose snapshot recorded an LMCache connector or server.
func adviseLMCache(run input.Run, analysis spec.AnalysisResult, stages []input.Stage, interval aggregate.ScrapeInterval, outputs *sizing.Outputs) error {
	if run.Spec.Target.Type != spec.TargetTypeVllm {
		return nil
	}
	offload := lmcacheOffload(run.PreSnapshot, run.PostSnapshot)
	if offload == nil {
		return nil
	}
	in := lmcache.Input{
		Target: serverTarget(run, outputs.Usage), Confidence: spec.RecommendationConfidenceMedium,
		SharedPrefixShare: sharedPrefixShare(run.Spec.Workload.Dataset),
		Connector:         offload.Connector,
		IsThroughputBound: analysis.Capacity.Knee != nil,
	}
	if dataset := run.Spec.Workload.Dataset; dataset != nil && dataset.SharedPrefix != nil {
		in.PrefixTokens = dataset.SharedPrefix.Tokens
	}
	if fit := analysis.KvCacheFit; fit != nil {
		in.PoolTokens = fit.ReusedPoolTokens
		if fit.MemoryTierCapacityTokens != nil {
			in.MemoryTierTokens = *fit.MemoryTierCapacityTokens
		}
	}
	readLMCacheServer(&in, offload, run.Spec.Target.Model)
	if caching, ok := effectiveKnobs(run)[target.KnobVLLMEnablePrefixCaching].(bool); ok && !caching {
		in.PrefixCachingOff = true
	}
	if frontend := run.Spec.Target.KvOffload; frontend != nil {
		in.FrontendNamed, in.FrontendKey = true, frontend.Auth != nil
	}
	matrix := run.Matrix
	if matrix == nil {
		matrix = input.NoMatrix{}
	}
	series := signals.New(signals.Config{
		Matrix: matrix, BenchPod: run.BenchPod, ShardPods: run.ShardPods, TargetPods: signals.PodsOf(run.PreSnapshot, run.PostSnapshot),
		ReplicaPods: signals.ReplicaPodsOf(run.PreSnapshot, run.PostSnapshot),
	})
	knee := analysis.Capacity.Knee
	for i, stage := range stages {
		quality := analysis.Quality.Stages[i]
		if !quality.IsValid || quality.IsExcluded || (knee != nil && stage.Index > knee.StageIndex) {
			continue
		}
		view, err := lmcacheStageView(series, stage, analysis.Stages[i], interval.Duration)
		if err != nil {
			return fmt.Errorf("lmcache advisor, stage %d: %w", stage.Index, err)
		}
		in.Stages = append(in.Stages, view)
	}
	outputs.Recommendations.Recommendations = append(outputs.Recommendations.Recommendations, lmcache.Advise(in)...)
	return nil
}

// lmcacheLazyL1Key is where the snapshot's server config says whether the
// memory tier allocates lazily (--l1-use-lazy).
const lmcacheLazyL1Key = "storage_manager.l1_manager_config.memory_config.use_lazy"

// readLMCacheServer fills in what the snapshot recorded of the server: its
// chunk sizes, memory tier, eviction watermark and transfer path.
func readLMCacheServer(in *lmcache.Input, offload *spec.KvOffloadInfo, model string) {
	connectorMode := ""
	if offload.Connector != nil {
		connectorMode, _ = offload.Connector.Options[target.KnobLMCacheTransferMode].(string)
	}
	in.EngineDriven = connectorMode == target.LMCacheModeEngineDriven
	server := offload.Server
	if server == nil {
		return
	}
	if server.ChunkSizeTokens != nil {
		in.ChunkTokens = *server.ChunkSizeTokens
	}
	if configured, ok := server.Config[lmcacheConfiguredChunkKey].(float64); ok && configured > 0 {
		in.ConfiguredChunk = int(configured)
	}
	if server.MemoryTier != nil {
		in.MemoryTierBytes = server.MemoryTier.CapacityBytes
	}
	if perToken, ok := engineBytesPerToken(server.Engines, model); ok {
		in.BytesPerToken = perToken
	}
	if watermark, ok := server.Config[lmcacheWatermarkKey].(float64); ok {
		in.Watermark = watermark
	}
	in.LazyL1, _ = server.Config[lmcacheLazyL1Key].(bool)
	// A connector that names no mode (or auto) takes the one the server
	// accepts when it accepts only engine_driven.
	if (connectorMode == "" || connectorMode == lmcacheTransferAuto) && server.TransferMode != nil && *server.TransferMode == target.LMCacheModeEngineDriven {
		in.EngineDriven = true
	}
}

// lmcacheTransferAuto is the transfer mode that lets the two sides agree.
const lmcacheTransferAuto = "auto"

// lmcacheOffload is the target's LMCache kv_offload from the first snapshot
// whose frontend was read, else from the first that has one, or nil.
func lmcacheOffload(snapshots ...*spec.TargetSnapshot) *spec.KvOffloadInfo {
	var first *spec.KvOffloadInfo
	for _, workload := range targetWorkloads(snapshots...) {
		if workload.TargetInfo == nil || workload.TargetInfo.KvOffload == nil || workload.TargetInfo.KvOffload.Type != spec.KvOffloadKindLmcache {
			continue
		}
		if workload.TargetInfo.KvOffload.Server != nil {
			return workload.TargetInfo.KvOffload
		}
		if first == nil {
			first = workload.TargetInfo.KvOffload
		}
	}
	return first
}

// lmcacheConfiguredChunkKey is where the snapshot's server config holds --chunk-size.
const lmcacheConfiguredChunkKey = "mp.chunk_size"

// lmcacheStageView is a stage's prompt tokens by source (from the analysis)
// and LMCache's chunk counters, read inside the window the token sources use.
func lmcacheStageView(series input.SignalSource, stage input.Stage, aggregated spec.StageAggregate, interval time.Duration) (lmcache.StageView, error) {
	view := lmcache.StageView{Index: stage.Index}
	view.PromptTokens, view.GPUCacheTokens, view.KVOffloadTokens, view.HasSources = sourceTokens(aggregated)
	meanE2E := 0.0
	if aggregated.E2E != nil && aggregated.E2E.MeanSeconds != nil {
		meanE2E = *aggregated.E2E.MeanSeconds
	}
	if meanE2E <= 0 {
		return view, nil
	}
	start, end, ok := aggregate.TrimWindow(stage, aggregate.Derived, interval, time.Duration(meanE2E*float64(time.Second)))
	if !ok {
		return view, nil
	}
	written, foundWritten, err := signalIncrease(series, input.LMCacheWriteChunks, start, end)
	if err != nil {
		return view, err
	}
	// LMCache exports its read counter only after the first read, so a missing
	// one is none read.
	read, _, err := signalIncrease(series, input.LMCacheReadChunks, start, end)
	if err != nil {
		return view, err
	}
	view.WriteChunks, view.ReadChunks, view.HasChunks = written, read, foundWritten
	// The rest appear only once LMCache has counted one, so a missing series is none.
	for _, counter := range []struct {
		signal input.Signal
		into   *float64
	}{
		{input.LMCacheMemoryHitTokens, &view.MemoryHitTokens},
		{input.LMCacheStorageHitTokens, &view.StorageHitTokens},
		{input.LMCacheEvictedChunks, &view.EvictedChunks},
		{input.LMCacheAllocFailures, &view.AllocFailures},
		{input.LMCachePrefetchNoRoom, &view.PrefetchNoRoom},
		{input.LMCacheLoadGBpsSum, &view.LoadGBpsSum},
		{input.LMCacheLoadCount, &view.LoadCount},
		{input.LMCacheL2LoadGBpsSum, &view.StorageLoadGBpsSum},
		{input.LMCacheL2LoadCount, &view.StorageLoadCount},
	} {
		if *counter.into, _, err = signalIncrease(series, counter.signal, start, end); err != nil {
			return view, err
		}
	}
	return view, nil
}

// sourceTokens is a stage's prompt tokens, and those vLLM's own prefix cache
// served and a KV connector loaded, from its prompt_token_sources.
func sourceTokens(aggregated spec.StageAggregate) (prompt, gpu, offloaded float64, ok bool) {
	sources := aggregated.PromptTokenSources
	if sources == nil {
		return 0, 0, 0, false
	}
	return sources.PromptTokens, sources.GpuCacheShare * sources.PromptTokens, sources.KvOffloadShare * sources.PromptTokens, true
}
