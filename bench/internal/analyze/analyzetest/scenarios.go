package analyzetest

import (
	"strconv"
	"time"

	"github.com/servtuner/servtuner/bench/internal/analyze/input"
	"github.com/servtuner/servtuner/bench/internal/spec"
	"github.com/servtuner/servtuner/bench/internal/target"
)

// Scenarios are the golden bundles: one per quality check,
// the quality-independent parts of the capacity model, and a clean ladder. Each name is the
// bundle's directory under bench/testdata/analysis.
func Scenarios() []Scenario {
	scenarios := []Scenario{
		cleanLadder(), achievedRPSLow(), sendLagHigh(), clientBoundLagGrowth(), clientBoundCPU(),
		lowResolution(), insufficientSamples(), configDriftRestart(), configDriftUnknownTime(),
		oomRestart(), knobs(), coverage(), kneeQueueing(), kneePreemptionsWeakGPU(),
		excludedStageIgnored(), errorRateSLO(), errorsWithoutAnErrorSLO(), kvOffloadTokenSources(), kvOffloadColdFirstStage(), conversationColdFirstStage(), conversationAlignedColdFirstStage(), lmcacheSetupRisk(),
		lmcacheTierPressure(), lmcacheKnobs(), lmcacheSidecarRestart(), lmcacheHostKnobs(), lmcacheHostArgs(), hostKVOffloadNone(),
		bifrostConcurrencyBound(), bifrostQueueDrops(), bifrostUpstreamBound(), bifrostThrottled(), bifrostMemoryLeak(),
	}
	for i := range scenarios {
		if scenarios[i].Queries == nil && (len(scenarios[i].Signals) > 0 || scenarios[i].Bifrost != nil) {
			scenarios[i].Queries = QueriesFor(scenarios[i])
		}
	}
	return scenarios
}

// ScenarioNamed returns the scenario with the given name.
func ScenarioNamed(name string) Scenario {
	for _, scenario := range Scenarios() {
		if scenario.Name == name {
			return scenario
		}
	}
	panic("no scenario named " + name)
}

var (
	// defaultSLOs are met by a healthy target at about 0.3s TTFT.
	defaultSLOs = map[string]any{"ttft_p95": "500ms", "e2e_p95": "5s", "max_error_rate": 0.01}

	benchCPU      = input.BenchCPUUsage
	benchThrottle = input.BenchCPUThrottle
)

// jobs are the scrape jobs of the synthetic cluster: 5s everywhere, so a 60s
// stage satisfies the stage length rule.
func jobs() []spec.ScrapedJob {
	return []spec.ScrapedJob{
		{Job: "servtuner-targets", Role: spec.JobRoleTarget, ScrapeIntervalSeconds: 5, ScrapeTimeoutSeconds: 4},
		{Job: "servtuner-cadvisor", Role: spec.JobRoleCadvisor, ScrapeIntervalSeconds: 5, ScrapeTimeoutSeconds: 4},
	}
}

// healthy is a scenario of identical, healthy stages with every check's
// evidence present: bench series, snapshots, scrape targets and SLOs.
func healthy(name string, stages ...Stage) Scenario {
	return Scenario{
		Name: name, Stages: stages, SLOs: defaultSLOs, Targets: jobs(),
		Signals: map[input.Signal][]float64{benchCPU: {0.3}, benchThrottle: {0}},
		Pre:     Snapshot(spec.SnapshotPhasePre), Post: Snapshot(spec.SnapshotPhasePost),
	}
}

// stage60 is a 60s stage at the given rate, with healthy latencies.
func stage60(rate float64) Stage {
	return Stage{OfferedRPS: rate, DurationSeconds: 60, TTFT: 0.2, E2E: 2}
}

func cleanLadder() Scenario {
	ttft := []float64{0.20, 0.21, 0.22, 0.24, 0.42, 0.80}
	e2e := []float64{2.0, 2.0, 2.1, 2.2, 2.6, 3.5}
	var stages []Stage
	for i := range ttft {
		stages = append(stages, Stage{OfferedRPS: float64(4 + i), DurationSeconds: 60, TTFT: ttft[i], E2E: e2e[i]})
	}
	s := healthy("clean-ladder", stages...)
	s.Knobs = map[string]any{"vllm.max_num_seqs": 128, "vllm.enable_prefix_caching": true}
	s.Signals[benchCPU] = []float64{0.20, 0.25, 0.30, 0.35, 0.40, 0.45}
	s.Signals[input.TargetCPUUsage] = []float64{0.3, 0.35, 0.4, 0.5, 0.6, 0.7}
	s.Signals[input.TargetCPUThrottle] = []float64{0}
	s.Signals[input.KVCacheUsage] = []float64{0.2, 0.3, 0.4, 0.5, 0.93, 0.99}
	s.Signals[input.GPUEngineActive] = []float64{0.3, 0.4, 0.5, 0.6, 0.8, 0.9}
	s.Signals[input.RequestsWaiting] = []float64{0}
	s.Signals[input.Preemptions] = []float64{0}
	s.Signals[input.ReadyPods] = []float64{2}
	s.Queries = QueriesFor(s, spec.OptionalCatalogResult{Name: spec.CatalogNameDcgm, Result: spec.CatalogResultCollected})
	return s
}

// kvOffloadTokenSources: a vLLM with LMCache whose stages all cache three
// quarters of their prompt tokens (the caches are at steady state), the first
// mostly from vLLM's own cache and the later ones more through LMCache, a fifth of
// it from storage. LMCache's hit counters count lookups, not prefills, so they
// run at twice what vLLM loaded: only their proportion splits the connector's
// share. A pod outside the run counts tokens that must not be. Each stage's
// shares come from its trimmed window; the run's weigh the stages by their
// tokens.
func kvOffloadTokenSources() Scenario {
	s := healthy("kv-offload-token-sources", stage60(4), stage60(6), stage60(8))
	// The server reports cached tokens per request: a third are misses with only
	// the shared lead cached (16), the rest most of their 128-token prompt (the
	// stage's latency_by_cached_share has none and most, no some).
	for i := range s.Stages {
		s.Stages[i].CachedInputTokens = []int64{16, 96, 112}
	}
	s.Signals[input.ReadyPods] = []float64{1}
	// 50 ms of prefill a request: at 4, 6 and 8 RPS, 1000 computed tokens a second
	// prefill at 5000, 3333 and 2500 tokens a second, against loads of 12 GB/s at
	// 12288 bytes a token (976562.5 tokens a second).
	s.PhaseSeconds = []PhaseSeconds{{Queue: 0.01, Prefill: 0.05, Decode: 0.1}}
	s.PromptTokens = []PromptTokenRates{
		{Computed: 1000, GPUCache: 2500, KVOffload: 500, WithLMCache: true, Memory: 800, Storage: 200, Stores: 4, StoreGBps: 6, Loads: 2, LoadGBps: 12},
		{Computed: 1000, GPUCache: 1500, KVOffload: 1500, WithLMCache: true, Memory: 2400, Storage: 600, Stores: 2, StoreGBps: 6, Loads: 6, LoadGBps: 12},
	}
	// 1000 prefixes of 64 tokens (64000) overflow the GPU's 3328 blocks of 16 tokens
	// (53248) and fit LMCache's 1 GiB memory tier below its 0.8 eviction watermark
	// at 12288 bytes a token (69905).
	withSharedPrefixesAndLMCache(&s)
	return s
}

// withSharedPrefixesAndLMCache gives a scenario 1000 shared prefixes of 64 tokens and a vLLM with
// LMCache to hold them: 3328 GPU blocks of 16 tokens, and a 1 GiB memory tier at 12288 bytes a token.
func withSharedPrefixesAndLMCache(s *Scenario) {
	s.SharedPrefix = map[string]any{"tokens": 64, "groups": 1000}
	gpuBlocks, kvBytesPerToken := 3328, 12288
	for _, snapshot := range []*spec.TargetSnapshot{s.Pre, s.Post} {
		snapshot.Workloads[0].TargetInfo = &spec.TargetInfo{
			CacheConfig: map[string]string{"num_gpu_blocks": strconv.Itoa(gpuBlocks), "block_size": "16"},
			KvOffload: &spec.KvOffloadInfo{Type: spec.KvOffloadKindLmcache, Server: &spec.KvOffloadServer{
				Version: "0.5.8", MemoryTier: &spec.KvOffloadMemoryTier{CapacityBytes: 1 << 30},
				Engines: []spec.KvOffloadEngine{{Model: "example/model-8b", KvBytesPerToken: &kvBytesPerToken}},
			}},
		}
	}
}

// kvOffloadColdFirstStage: the same vLLM with LMCache, met with its caches still filling. The
// first stage caches a fifth of its prompt tokens and the later ones three quarters, so the
// steady-state check excludes the first (cache_not_steady) and two steady stages remain.
func kvOffloadColdFirstStage() Scenario {
	s := healthy("kv-offload-cold-first-stage", stage60(4), stage60(6), stage60(8))
	s.Signals[input.ReadyPods] = []float64{1}
	s.PromptTokens = []PromptTokenRates{
		{Computed: 3200, GPUCache: 400, KVOffload: 400, WithLMCache: true, Memory: 400, Stores: 4, StoreGBps: 6, Loads: 2, LoadGBps: 12},
		{Computed: 1000, GPUCache: 1500, KVOffload: 1500, WithLMCache: true, Memory: 1500, Stores: 2, StoreGBps: 6, Loads: 6, LoadGBps: 12},
	}
	withSharedPrefixesAndLMCache(&s)
	return s
}

// conversationColdFirstStage: a conversation workload with staggered turns and no priming
// (load.prime off), so the first stage met an empty cache: it caches a fifth of its prompt tokens
// and the later ones three quarters, all from vLLM's own cache (no offload layer). A cold slot
// misses only its first request, so the cold deficit is about one round of concurrent requests:
// 192 concurrent conversations against the 240 requests of stage 0 leave about a fifth of them
// cold, where a few conversations would dip the share by only a few points. The conversations
// outnumber the turns, so the staggered layout spreads them over every depth and the share should
// be level afterwards. The steady-state check
// excludes stage 0 (cache_not_steady) and two steady stages remain.
func conversationColdFirstStage() Scenario {
	s := healthy("conversation-cold-first-stage", stage60(4), stage60(6), stage60(8))
	s.Signals[input.ReadyPods] = []float64{1}
	s.PromptTokens = []PromptTokenRates{
		{Computed: 3200, GPUCache: 800},
		{Computed: 1000, GPUCache: 3000},
	}
	s.Conversation = map[string]any{"turns": 4, "concurrent": 192}
	s.ConversationLayout = spec.WorkloadInfoConversationLayoutStaggered
	s.PrimeOff = true
	return s
}

// conversationAlignedColdFirstStage: the same series from a run without the recorded layout (aligned,
// as before staggering). Its hit share swings per cycle by design, so the check does not run.
func conversationAlignedColdFirstStage() Scenario {
	s := conversationColdFirstStage()
	s.Name = "conversation-aligned-cold-first-stage"
	s.ConversationLayout = ""
	return s
}

// lmcacheTierPressure: a vLLM with LMCache whose memory tier is far smaller
// than its reuse. Half of each 128-token prompt is one of 1000 shared 64-token
// prefixes, so the tier must hold 1000 whole prompts (128000 tokens) to keep
// every prefix until it comes back: at 12288 bytes a token below the 0.8
// eviction watermark, 1.83 GiB, so 2 GB against the run's 0.25. The tier
// evicts and refuses chunks (K2, K3); half its hits come from storage at a
// twelfth of the memory tier's speed (K6); and KV moves engine_driven with a
// lazy memory tier, so through no shared-memory pool (K7). kv-offload-token-
// sources is the same advisor with none of these. The run declares its
// 0.25 GB tier, which the frontend's /config reports in bytes (0.25 x 2^30), so
// the knob is verified.
func lmcacheTierPressure() Scenario {
	s := healthy("lmcache-tier-pressure", stage60(4), stage60(6), stage60(8))
	s.Knobs = map[string]any{target.KnobLMCacheL1SizeGB: 0.25}
	s.Signals[input.ReadyPods] = []float64{1}
	s.PromptTokens = []PromptTokenRates{{
		Computed: 3000, GPUCache: 500, KVOffload: 500, WithLMCache: true, Memory: 600, Storage: 600,
		Stores: 4, StoreGBps: 6, Loads: 2, LoadGBps: 12, Evicted: 50, AllocFailures: 20, PrefetchNoRoom: 5,
		StorageLoads: 2, StorageLoadGBps: 1,
	}}
	s.SharedPrefix = map[string]any{"tokens": 64, "groups": 1000}
	kvBytesPerToken := 12288
	modulePath := "lmcache.integration.vllm.lmcache_mp_connector"
	for _, snapshot := range []*spec.TargetSnapshot{s.Pre, s.Post} {
		snapshot.Workloads[0].TargetInfo = &spec.TargetInfo{KvOffload: &spec.KvOffloadInfo{
			Type: spec.KvOffloadKindLmcache,
			Connector: &spec.KvConnector{Name: "LMCacheMPConnector", ModulePath: &modulePath, Options: spec.KvConnectorOptions{
				target.KnobLMCacheTransferMode: target.LMCacheModeEngineDriven,
			}},
			Server: &spec.KvOffloadServer{
				Version: "0.5.8", MemoryTier: &spec.KvOffloadMemoryTier{CapacityBytes: 1 << 28},
				Engines: []spec.KvOffloadEngine{{Model: "example/model-8b", KvBytesPerToken: &kvBytesPerToken}},
				Config:  lmcacheConfig(1 << 28),
			},
		}}
	}
	return s
}

// lmcacheConfig is what an LMCache frontend's /config reports, as the snapshot
// keeps it, for a memory tier of tierBytes, 256-token chunks and a lazy tier.
func lmcacheConfig(tierBytes int) spec.KvOffloadServerConfig {
	return spec.KvOffloadServerConfig{
		"storage_manager.l1_manager_config.memory_config.size_in_bytes": float64(tierBytes),
		"storage_manager.l1_manager_config.memory_config.use_lazy":      true,
		"mp.chunk_size": 256.0,
	}
}

// lmcacheKnobs: the knob check against a vLLM with LMCache, whose frontend's
// /config reports a 0.25 GB memory tier and 256-token chunks, and whose
// --kv-transfer-config turns eager prefetch on with the EVICTION_AWARE lazy
// offload policy. The run declares a 0.5 GB tier (a mismatch, so the run is
// excluded from comparisons), the chunk size it runs and eager prefetch
// (verified), the FIFO policy (a mismatch) and saving decode tokens, which the
// connector's settings do not name (unverified).
func lmcacheKnobs() Scenario {
	s := healthy("lmcache-knobs", stage60(4), stage60(4))
	s.Signals[input.ReadyPods] = []float64{1}
	s.Knobs = map[string]any{
		target.KnobLMCacheL1SizeGB:          0.5,
		target.KnobLMCacheChunkSize:         256,
		target.KnobLMCacheEagerPrefetch:     true,
		target.KnobLMCacheLazyOffloadPolicy: "FIFO",
		"lmcache.mp.save_decode_cache":      true,
	}
	modulePath := "lmcache.integration.vllm.lmcache_mp_connector"
	options := spec.KvConnectorOptions{target.KnobLMCacheEagerPrefetch: true, target.KnobLMCacheLazyOffloadPolicy: "EVICTION_AWARE"}
	for _, snapshot := range []*spec.TargetSnapshot{s.Pre, s.Post} {
		snapshot.Workloads[0].TargetInfo = &spec.TargetInfo{KvOffload: &spec.KvOffloadInfo{
			Type:      spec.KvOffloadKindLmcache,
			Connector: &spec.KvConnector{Name: "LMCacheMPConnector", ModulePath: &modulePath, Options: options},
			Server: &spec.KvOffloadServer{
				Version: "0.5.8", MemoryTier: &spec.KvOffloadMemoryTier{CapacityBytes: 1 << 28}, Config: lmcacheConfig(1 << 28),
			},
		}}
	}
	return s
}

// lmcacheHostKnobs: the knob check against a host target (a vLLM the launcher
// runs, outside Kubernetes), from a real host snapshot, trimmed: no pods, so no
// args, only target_info, where LMCache's frontend lists the engine registered
// with it and /config reports a 0.5 GB memory tier and 256-token chunks. The
// run declares LMCache and its 0.5 GB tier (both verified) and 512-token
// chunks (a mismatch, so the run is excluded from comparisons).
func lmcacheHostKnobs() Scenario {
	s := healthy("lmcache-host-knobs", stage60(4), stage60(4))
	s.Knobs = map[string]any{
		target.KnobKVOffload:        target.KVOffloadOn,
		target.KnobLMCacheL1SizeGB:  0.5,
		target.KnobLMCacheChunkSize: 512,
	}
	offload := &spec.KvOffloadInfo{Type: spec.KvOffloadKindLmcache, Server: hostLMCacheServer()}
	s.Pre, s.Post = hostSnapshot(spec.SnapshotPhasePre, nil, offload), hostSnapshot(spec.SnapshotPhasePost, nil, offload)
	return s
}

// lmcacheHostArgs: lmcacheHostKnobs's host with the args its launcher reported
// (target.launcher), so vLLM's own flags and the connector's settings are read
// too. The run declares LMCache, 64 sequences and unfull chunks saved (all
// verified) and 0.5 of the GPU's memory where vLLM was given 0.3 (a mismatch).
func lmcacheHostArgs() Scenario {
	s := healthy("lmcache-host-args", stage60(4), stage60(4))
	s.Knobs = map[string]any{
		target.KnobKVOffload:              target.KVOffloadOn,
		target.KnobVLLMMaxNumSeqs:         64,
		target.KnobLMCacheSaveUnfullChunk: true,
		"vllm.gpu_memory_utilization":     0.5,
	}
	args := append(hostVLLMArgs(), "--gpu-memory-utilization=0.3", "--max-num-seqs=64", "--kv-transfer-config",
		`{"kv_connector":"LMCacheMPConnector","kv_role":"kv_both","kv_connector_extra_config":{"lmcache.mp.host":"127.0.0.1","lmcache.mp.port":6555,"lmcache.mp.save_unfull_chunk":true}}`)
	offload := target.KVOffloadFromArgs(args)
	offload.Server, offload.ServerAbsentReason = hostLMCacheServer(), nil
	launcher := &spec.LauncherServer{Args: args}
	s.Pre, s.Post = hostSnapshot(spec.SnapshotPhasePre, launcher, offload), hostSnapshot(spec.SnapshotPhasePost, launcher, offload)
	return s
}

// hostKVOffloadNone: a host run that declares kv_offload none, with no LMCache
// to name, on a default deployment: its launcher's args set no knob and name no
// connector, so vLLM ran without one and the declared knob is verified.
func hostKVOffloadNone() Scenario {
	s := healthy("host-kv-offload-none", stage60(4), stage60(4))
	s.Knobs = map[string]any{target.KnobKVOffload: target.KVOffloadOff}
	launcher := &spec.LauncherServer{Args: hostVLLMArgs()}
	s.Pre, s.Post = hostSnapshot(spec.SnapshotPhasePre, launcher, nil), hostSnapshot(spec.SnapshotPhasePost, launcher, nil)
	return s
}

// hostVLLMArgs is a host vLLM's args as its launcher reports them for a
// default deployment: the model, where it listens and the api's base flags, no
// knob.
func hostVLLMArgs() []string {
	return []string{"example/model-8b", "--host=0.0.0.0", "--port=8000", "--enable-prompt-tokens-details"}
}

// hostSnapshot is a host target's snapshot: no pods, the target_info a real
// host's vLLM reported, the launcher's args when given, and its KV offload.
func hostSnapshot(phase spec.SnapshotPhase, launcher *spec.LauncherServer, offload *spec.KvOffloadInfo) *spec.TargetSnapshot {
	version := "0.34.0"
	return &spec.TargetSnapshot{
		Phase: phase, CapturedAt: spec.NewUTCTimestamp(StartTime),
		Workloads: []spec.Workload_2{{
			Role: spec.WorkloadRoleTarget, TargetType: spec.TargetTypeVllm, Pods: []spec.Pod{}, Launcher: launcher,
			TargetInfo: &spec.TargetInfo{
				Version: &version, Models: []string{"example/model-8b"},
				CacheConfig: map[string]string{
					"block_size": "64", "num_gpu_blocks": "576", "enable_prefix_caching": "True", "gpu_memory_utilization": "0.3",
				},
				KvOffload: offload,
			},
		}},
	}
}

// hostLMCacheServer is a real host's LMCache frontend, trimmed: the engine
// registered with it, a 0.5 GB memory tier and 256-token chunks.
func hostLMCacheServer() *spec.KvOffloadServer {
	chunkSize, kvBytesPerToken, worldSize, gpuBlocks, tokensPerBlock := 256, 12288, 1, 576, 64
	transferMode, evictionPolicy, backend := "lmcache_driven", "LRU", "dram"
	return &spec.KvOffloadServer{
		Version: "0.5.8-g651617ef", ChunkSizeTokens: &chunkSize, TransferMode: &transferMode, EvictionPolicy: &evictionPolicy,
		MemoryTier: &spec.KvOffloadMemoryTier{Backend: &backend, CapacityBytes: 1 << 29},
		Engines: []spec.KvOffloadEngine{{
			Model: "example/model-8b", KvBytesPerToken: &kvBytesPerToken, WorldSize: &worldSize, GpuBlocks: &gpuBlocks, TokensPerBlock: &tokensPerBlock,
		}},
		Config: spec.KvOffloadServerConfig{
			"mp.chunk_size": 256.0, "mp.engine_type": "default", "mp.hash_algorithm": "blake3", "mp.isolated_ipc": false,
			"mp.max_cpu_workers": 1.0, "mp.max_gpu_workers": 1.0, "mp.max_workers": 1.0,
			"mp.supported_transfer_mode": "lmcache_driven", "mp.transport": "zmq",
			"storage_manager.eviction_config.eviction_policy":               "LRU",
			"storage_manager.eviction_config.eviction_ratio":                0.2,
			"storage_manager.eviction_config.trigger_watermark":             0.8,
			"storage_manager.l1_manager_config.memory_config.size_in_bytes": float64(1 << 29),
			"storage_manager.l1_manager_config.memory_config.use_lazy":      true,
			"storage_manager.prefetch_inflight_watermark":                   0.5,
			"storage_manager.prefetch_policy":                               "default",
			"storage_manager.store_policy":                                  "default",
		},
	}
}

// lmcacheSidecarRestart: a vLLM with LMCache in a native sidecar, whose
// server restarted during the third stage while vLLM kept running. The
// snapshot found the server in the sidecar (placement sidecar) with its
// args, and the frontend was not read, so the declared 4 GB memory tier is
// verified from the sidecar's --l1-size-gb alone. The sidecar's restart is
// drift that says LMCache's cache started over, not a cold start, and the
// restarts series dates it, so only the third stage is excluded.
func lmcacheSidecarRestart() Scenario {
	s := healthy("lmcache-sidecar-restart", stage60(4), stage60(6), stage60(8))
	s.Knobs = map[string]any{target.KnobLMCacheL1SizeGB: 4}
	s.Signals[input.ReadyPods] = []float64{1}
	s.Signals[input.Restarts] = []float64{0, 0, 1}
	reason := target.KVOffloadNoFrontendReason
	modulePath := "lmcache.integration.vllm.lmcache_mp_connector"
	placement := spec.KvOffloadPlacementSidecar
	isSidecar := true
	for index, snapshot := range []*spec.TargetSnapshot{s.Pre, s.Post} {
		for podIndex := range snapshot.Workloads[0].Pods {
			restarts := 0
			if podIndex == 0 {
				restarts = index // the first pod's server: 0 before the run, 1 after
			}
			pod := &snapshot.Workloads[0].Pods[podIndex]
			pod.Containers = append(pod.Containers, spec.Container{
				Name: "lmcache", Image: "lmcache/standalone:v0.5.8", Sidecar: &isSidecar, RestartCount: &restarts,
				LmcacheServer: &spec.LmcacheServerProcess{
					Args:      []string{"--host=127.0.0.1", "--port=5555", "--l1-size-gb=4", "--eviction-policy=LRU"},
					Placement: spec.KvOffloadPlacementSidecar,
				},
			})
		}
		snapshot.Workloads[0].TargetInfo = &spec.TargetInfo{KvOffload: &spec.KvOffloadInfo{
			Type: spec.KvOffloadKindLmcache, Placement: &placement, ServerAbsentReason: &reason,
			Connector: &spec.KvConnector{Name: "LMCacheMPConnector", ModulePath: &modulePath},
		}}
	}
	return s
}

// lmcacheSetupRisk: a vLLM running the LMCache connector it vendors, so the
// LMCache advisor runs and names that risk (K8); its other rules have no
// evidence here.
func lmcacheSetupRisk() Scenario {
	s := healthy("lmcache-setup-risk", stage60(4), stage60(6), stage60(8))
	s.Signals[input.ReadyPods] = []float64{1}
	reason := target.KVOffloadNoFrontendReason
	for _, snapshot := range []*spec.TargetSnapshot{s.Pre, s.Post} {
		snapshot.Workloads[0].TargetInfo = &spec.TargetInfo{KvOffload: &spec.KvOffloadInfo{
			Type: spec.KvOffloadKindLmcache, Connector: &spec.KvConnector{Name: "LMCacheMPConnector"}, ServerAbsentReason: &reason,
		}}
	}
	return s
}

func achievedRPSLow() Scenario {
	s := healthy("achieved-rps-low", stage60(4), stage60(6), stage60(8))
	s.Stages[1].AchievedRatio = 0.9
	s.Signals = nil // no Prometheus: client_bound rests on the records alone
	return s
}

func sendLagHigh() Scenario {
	s := healthy("send-lag-high", stage60(4), stage60(4))
	s.Stages[1].LagBase = 0.08
	return s
}

func clientBoundLagGrowth() Scenario {
	s := healthy("client-bound-lag-growth", stage60(4), stage60(4))
	s.Stages[1].LagGrowth = 0.03
	return s
}

func clientBoundCPU() Scenario {
	s := healthy("client-bound-cpu", stage60(4), stage60(4), stage60(4))
	s.Signals[benchCPU] = []float64{0.3, 0.95, 0.3}
	s.Signals[benchThrottle] = []float64{0, 0, 0.2}
	return s
}

func lowResolution() Scenario {
	s := healthy("low-resolution", Stage{OfferedRPS: 8, DurationSeconds: 30, TTFT: 0.2, E2E: 2}, Stage{OfferedRPS: 8, DurationSeconds: 30, TTFT: 0.2, E2E: 2})
	s.Targets = []spec.ScrapedJob{
		{Job: "servtuner-targets", Role: spec.JobRoleTarget, ScrapeIntervalSeconds: 5, ScrapeTimeoutSeconds: 4},
		{Job: "servtuner-cadvisor", Role: spec.JobRoleCadvisor, ScrapeIntervalSeconds: 10, ScrapeTimeoutSeconds: 8},
	}
	stage := 0
	job := "servtuner-cadvisor"
	s.Warnings = []spec.StageLengthWarning{{
		StageIndex: &stage, Rule: spec.StageLengthRuleMinStageDuration, RequiredDurationSeconds: 100, ActualDurationSeconds: 30,
		ScrapeIntervalSeconds: 10, ScrapeIntervalSource: spec.ScrapeIntervalSourceDiscovered, Job: &job,
		Message: "stage 0 lasts 30s, 100s needed at the 10s interval of job servtuner-cadvisor",
	}}
	return s
}

func insufficientSamples() Scenario {
	return healthy("insufficient-samples",
		Stage{OfferedRPS: 5, DurationSeconds: 30, TTFT: 0.2, E2E: 2}, Stage{OfferedRPS: 5, DurationSeconds: 30, TTFT: 0.2, E2E: 2})
}

func configDriftRestart() Scenario {
	s := healthy("config-drift-restart", stage60(4), stage60(4), stage60(4), stage60(4))
	s.Signals[input.ReadyPods] = []float64{2, 2, 1, 1}
	s.Post.Workloads[0].Replicas = &spec.Replicas{Desired: 2, Ready: 1}
	return s
}

func configDriftUnknownTime() Scenario {
	s := healthy("config-drift-unknown-time", stage60(4), stage60(4))
	s.Post.Workloads[0].Pods[0].Containers[0].Image = "registry.invalid/vllm:v0.0.1"
	return s
}

func oomRestart() Scenario {
	s := healthy("oom-restart", stage60(4), stage60(4), stage60(4))
	restarts, reason := 1, "OOMKilled"
	container := &s.Post.Workloads[0].Pods[0].Containers[0]
	container.RestartCount, container.LastTerminationReason = &restarts, &reason
	s.Signals[input.Restarts] = []float64{0, 0, 1}
	return s
}

func knobs() Scenario {
	s := healthy("knobs", stage60(4), stage60(4))
	s.Knobs = map[string]any{
		"vllm.max_num_seqs":          256,  // the target runs 128: a mismatch
		"vllm.enable_prefix_caching": true, // --enable-prefix-caching: verified
		"vllm.block_size":            16,   // cache_config_info: verified
		"bifrost.concurrency":        1000, // not in the snapshot: unverified
	}
	return s
}

func coverage() Scenario {
	s := healthy("coverage", stage60(4), stage60(4))
	s.Signals[input.KVCacheUsage] = []float64{0.3}
	kvCache := ref(spec.CatalogNameVllm, "kv_cache_usage")
	s.Gaps = map[input.SeriesRef][2]time.Duration{kvCache: {40 * time.Second, 100 * time.Second}}
	window := spec.TimeWindow{Start: spec.NewUTCTimestamp(StartTime), End: spec.NewUTCTimestamp(StartTime.Add(120 * time.Second))}
	detail := "no DCGM exporter pods found"
	failure := "range query failed: context deadline exceeded"
	query := func(entry input.SeriesRef, result spec.QueryResult, detail *string) spec.Query {
		return spec.Query{Catalog: entry.Catalog, Name: spec.MetricName(entry.Name), Query: "synthetic_" + entry.Name, StepSeconds: 5, Window: window, Result: result, Detail: detail}
	}
	s.Queries = &spec.PrometheusQueries{
		Queries: []spec.Query{
			query(ref(spec.CatalogNameKubernetes, "cpu_cores"), spec.QueryResultCollected, nil),
			query(kvCache, spec.QueryResultCollected, nil),
			query(ref(spec.CatalogNameVllm, "num_requests_waiting"), spec.QueryResultError, &failure),
		},
		OptionalCatalogs: []spec.OptionalCatalogResult{{Name: spec.CatalogNameDcgm, Result: spec.CatalogResultAbsent, Detail: &detail}},
	}
	return s
}

func kneeQueueing() Scenario {
	s := healthy("knee-queueing", stage60(4), stage60(5), stage60(6), stage60(7))
	s.Signals[input.RequestsWaiting] = []float64{0, 0, 0, 3}
	s.Signals[input.KVCacheUsage] = []float64{0.3, 0.4, 0.5, 0.7}
	s.Signals[input.GPUEngineActive] = []float64{0.3, 0.4, 0.5, 0.6}
	return s
}

func kneePreemptionsWeakGPU() Scenario {
	s := healthy("knee-preemptions-weak-gpu", stage60(4), stage60(5), stage60(6), stage60(7))
	s.Signals[input.Preemptions] = []float64{0, 0, 0, 12}
	s.Signals[input.GPUUtil] = []float64{0.4, 0.5, 0.6, 0.97} // no profiling metrics: weak signal
	return s
}

func excludedStageIgnored() Scenario {
	s := healthy("excluded-stage-ignored", stage60(4), stage60(6), Stage{OfferedRPS: 8, DurationSeconds: 60, TTFT: 3, E2E: 9, LagBase: 0.2}, stage60(10))
	s.Signals[input.RequestsWaiting] = []float64{0, 0, 9, 0}
	s.Signals[input.KVCacheUsage] = []float64{0.3, 0.35, 0.99, 0.4}
	return s
}

func errorRateSLO() Scenario {
	s := healthy("error-rate-slo", stage60(4), stage60(6), stage60(8))
	s.Stages[1].ErrorEvery = 20
	return s
}

// errorsWithoutAnErrorSLO is errorRateSLO with only latency SLOs: the default bound applies.
func errorsWithoutAnErrorSLO() Scenario {
	s := errorRateSLO()
	s.Name = "errors-without-an-error-slo"
	s.SLOs = map[string]any{"ttft_p95": "500ms", "e2e_p95": "5s"}
	return s
}

// bifrostScenario is a healthy Bifrost run: four 120s stages from 20 to 80
// RPS, where the client's E2E is the upstream's time, Bifrost's overhead and
// 2 ms of network.
// recordSkew is the mean of 1 + variation: a record's latency over its base.
const recordSkew = 1.15

func bifrostScenario(name string, target BifrostTarget, rates ...float64) Scenario {
	if len(rates) == 0 {
		rates = []float64{20, 40, 60, 80}
	}
	stages := make([]Stage, len(rates))
	for i, rate := range rates {
		e2e := target.UpstreamSeconds[min(i, len(target.UpstreamSeconds)-1)] + 0.002
		if target.OverheadMicroseconds != nil {
			e2e += target.OverheadMicroseconds[min(i, len(target.OverheadMicroseconds)-1)] / 1e6
		}
		// 120s: cpu_cores is a 1-minute rate, so a 60s stage holds only the previous one.
		// Records vary 0 to +30% around the base, so the base is the mean / 1.15.
		stages[i] = Stage{OfferedRPS: rate, DurationSeconds: 120, TTFT: e2e / 4 / recordSkew, E2E: e2e / recordSkew}
	}
	if target.CPULimitCores == 0 {
		target.CPULimitCores = 1
	}
	if target.MemoryLimitBytes == 0 {
		target.MemoryLimitBytes = 1073741824 // 1 GiB
	}
	if target.CPUCores == nil {
		target.CPUCores = []float64{0.1, 0.2, 0.3, 0.4}
	}
	if target.WorkingSetBytes == nil {
		target.WorkingSetBytes = []float64{120 << 20, 140 << 20, 160 << 20, 180 << 20}
	}
	return Scenario{
		Name: name, Stages: stages, SLOs: map[string]any{"ttft_p95": "1s", "e2e_p95": "5s", "max_error_rate": 0.05}, Targets: jobs(),
		Signals: map[input.Signal][]float64{benchCPU: {0.3}, benchThrottle: {0}},
		Pre:     BifrostSnapshot(&target, spec.SnapshotPhasePre), Post: BifrostSnapshot(&target, spec.SnapshotPhasePost),
		Bifrost: &target,
	}
}

// bifrostConcurrencyBound (B1): the upstream holds at 0.5s while Bifrost's
// overhead climbs and its busiest pod runs at its concurrency knob.
func bifrostConcurrencyBound() Scenario {
	return bifrostScenario("bifrost-concurrency-bound", BifrostTarget{
		UpstreamSeconds: []float64{0.5}, OverheadMicroseconds: []float64{300, 2000, 8000, 20000},
		ActivePeak: []float64{6, 12, 18, 23.5}, Concurrency: 25, BufferSize: 100,
	})
}

// bifrostQueueDrops (B2): Bifrost drops what does not fit its queue, and the
// top stage sheds 5% of requests.
func bifrostQueueDrops() Scenario {
	scenario := bifrostScenario("bifrost-queue-drops", BifrostTarget{
		UpstreamSeconds: []float64{0.5, 0.5, 0.52, 0.55}, OverheadMicroseconds: []float64{300},
		ActivePeak: []float64{6, 12, 18, 24}, Concurrency: 1000, BufferSize: 0, DropExcess: true,
		DroppedShare: []float64{0, 0, 0, 0.05},
	})
	scenario.Stages[3].ErrorEvery = 20
	return scenario
}

// bifrostUpstreamBound (B3): the upstream slows from 0.5s to 1.4s while
// Bifrost's overhead stays at 300µs.
func bifrostUpstreamBound() Scenario {
	return bifrostScenario("bifrost-upstream-bound", BifrostTarget{
		UpstreamSeconds: []float64{0.5, 0.7, 1, 1.4}, OverheadMicroseconds: []float64{300},
		ActivePeak: []float64{6, 16, 34, 63}, Concurrency: 1000, BufferSize: 5000,
	})
}

// bifrostThrottled (B6): CPU reaches the 1-core limit and is throttled 15% at
// the top stage. Request logging is on (B8). This Bifrost exports no overhead
// histogram, as v1.5 does not.
func bifrostThrottled() Scenario {
	return bifrostScenario("bifrost-throttled", BifrostTarget{
		UpstreamSeconds: []float64{0.5}, ActivePeak: []float64{6, 12, 18, 24}, Concurrency: 1000, BufferSize: 5000,
		CPUCores: []float64{0.3, 0.5, 0.75, 0.95}, Throttle: []float64{0, 0, 0.02, 0.15}, Logging: true,
	})
}

// bifrostMemoryLeak: the working set grows 50 kB/s at constant load through
// two 6-minute stages (memory sizing needs at least two 5-minute stages).
func bifrostMemoryLeak() Scenario {
	scenario := bifrostScenario("bifrost-memory-leak", BifrostTarget{
		UpstreamSeconds: []float64{0.5}, ActivePeak: []float64{6}, Concurrency: 1000, BufferSize: 5000,
		CPUCores: []float64{0.2}, WorkingSetBytes: []float64{200 << 20}, WorkingSetGrowth: 50_000,
	}, 20, 20)
	for i := range scenario.Stages {
		scenario.Stages[i].DurationSeconds = 360
	}
	return scenario
}
