package main

// The mock as the LMCache server behind vLLM. When `vllm serve` gets a --kv-transfer-config naming LMCache's
// connector, the mock adds LMCache's memory tier behind its prefix cache (kvcache.go) and serves LMCache's
// HTTP frontend on a second listener, as LMCache v0.5.8 does (shapes recorded from a live server):
//   - /healthcheck, /version, /config, /config/adapters and /status;
//   - /metrics with the lmcache_mp_ series servtuner's lmcache catalog reads, driven by the cache model;
//   - with LMCACHE_MOCK_API_KEY_FILE, a bearer key on every route but /healthcheck, /metrics included.
// The memory tier and its speed come from LMCACHE_MOCK_* variables, since in a real deployment they are the
// LMCache server's flags, not vLLM's: L1_SIZE_GB (--l1-size-gb), CHUNK_SIZE (--chunk-size),
// BYTES_PER_TOKEN (the model's KV per token), LOAD_PER_TOKEN (how long a loaded token takes) and LISTEN.

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

const (
	lmcacheMockVersion      = "0.5.8-mock"
	lmcacheDefaultListen    = ":8090"    // not lmcache server's own default (8080), which the mock's examples already use
	lmcacheDefaultChunk     = 256        // lmcache server --chunk-size default, in tokens
	lmcacheDefaultL1GB      = 1.0        // a small memory tier, so a modest prefix pool overflows it
	lmcacheDefaultTokenSize = 12288      // KV bytes per token of Qwen2.5-0.5B, as LMCache v0.5.8 reported it
	lmcacheGiB              = 1 << 30    // LMCache sizes --l1-size-gb in GiB
	lmcacheNominalGBps      = 10.0       // transfer speed reported when LOAD_PER_TOKEN is 0
	lmcacheDevice           = "cuda:0"   // the device label of the per-device series
	lmcacheEngineID         = "1"        // the engine and worker id labels: one vLLM worker
	lmcacheTier             = "_default" // l1_tag of LMCache's single memory tier
	lmcacheConnectorMarker  = "LMCache"  // kv_connector values that name LMCache's connectors contain this
	lmcacheModeDefault      = "lmcache_driven"
)

// lmcacheServerURLsKey is where LMCache's connector reads the server it reaches; servtuner's deployer
// always sets it. The mock then asks that server (an `lmcache server` mock, lmcache_server.go) instead of
// keeping the memory tier itself.
const lmcacheServerURLsKey = "lmcache.mp.server_urls"

// offloadFromKVTransferConfig reads vLLM's --kv-transfer-config: the memory tier this process keeps, or the
// URL of the LMCache server that keeps it. Neither when there is none or it names another connector: the
// mock then has no offload tier, as vLLM with another connector would have none it can see.
func offloadFromKVTransferConfig(raw string, environment func(string) string) (*offloadEmulation, string, error) {
	if raw == "" {
		return nil, "", nil
	}
	var config struct {
		Connector   string         `json:"kv_connector"`
		ExtraConfig map[string]any `json:"kv_connector_extra_config"`
	}
	if err := json.Unmarshal([]byte(raw), &config); err != nil {
		return nil, "", fmt.Errorf("--kv-transfer-config is not JSON: %w", err)
	}
	if !strings.Contains(config.Connector, lmcacheConnectorMarker) {
		return nil, "", nil
	}
	if url, ok := config.ExtraConfig[lmcacheServerURLsKey].(string); ok && url != "" {
		return nil, url, nil
	}
	offload, err := offloadFromEnvironment(environment)
	if err != nil {
		return nil, "", err
	}
	if mode, ok := config.ExtraConfig["lmcache.mp.mp_transfer_mode"].(string); ok && mode != "auto" {
		offload.TransferMode = mode
	}
	return offload, "", nil
}

// offloadFromEnvironment is the memory tier the LMCACHE_MOCK_* variables describe.
func offloadFromEnvironment(environment func(string) string) (*offloadEmulation, error) {
	offload := &offloadEmulation{
		ChunkTokens:   lmcacheDefaultChunk,
		MemoryBytes:   int64(lmcacheDefaultL1GB * lmcacheGiB),
		BytesPerToken: lmcacheDefaultTokenSize,
		ListenAddress: lmcacheDefaultListen,
		TransferMode:  lmcacheModeDefault,
	}
	if value := environment("LMCACHE_MOCK_LISTEN"); value != "" {
		offload.ListenAddress = value
	}
	if value, err := strconv.ParseFloat(environment("LMCACHE_MOCK_L1_SIZE_GB"), 64); err == nil && value > 0 {
		offload.MemoryBytes = int64(value * lmcacheGiB)
	}
	if value, err := strconv.Atoi(environment("LMCACHE_MOCK_CHUNK_SIZE")); err == nil && value > 0 {
		offload.ChunkTokens = value
	}
	if value, err := strconv.ParseInt(environment("LMCACHE_MOCK_BYTES_PER_TOKEN"), 10, 64); err == nil && value > 0 {
		offload.BytesPerToken = value
	}
	if value := environment("LMCACHE_MOCK_LOAD_PER_TOKEN"); value != "" {
		duration, err := time.ParseDuration(value)
		if err != nil || duration < 0 {
			return nil, fmt.Errorf("LMCACHE_MOCK_LOAD_PER_TOKEN %q: want a non-negative duration", value)
		}
		offload.LoadPerToken = duration
	}
	if path := environment("LMCACHE_MOCK_API_KEY_FILE"); path != "" {
		key, err := readKeyFile("LMCACHE_MOCK_API_KEY_FILE", path)
		if err != nil {
			return nil, err
		}
		offload.APIKey = key
	}
	return offload, nil
}

// readKeyFile reads a key file (named for the error), refusing one that is missing or empty.
func readKeyFile(name, path string) (string, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	key := strings.TrimSpace(string(content))
	if key == "" {
		return "", fmt.Errorf("%s %s is empty", name, path)
	}
	return key, nil
}

// requireKey refuses, 401, a request to next without `Authorization: Bearer <key>`, except on the open
// path (none: ""); with no key every request passes.
func requireKey(key, open string, next http.Handler) http.Handler {
	if key == "" {
		return next
	}
	want := []byte("Bearer " + key)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != open && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), want) != 1 {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"detail": "Unauthorized"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// transferGBps is the speed the throughput histograms report for one transfer.
func (o offloadEmulation) transferGBps() float64 {
	if o.LoadPerToken <= 0 {
		return lmcacheNominalGBps
	}
	return float64(o.BytesPerToken) / o.LoadPerToken.Seconds() / 1e9
}

// lmcacheEngine is the vLLM engine registered with the LMCache server: what /status shows and the model
// the metrics are labelled with.
type lmcacheEngine struct {
	Model     string `json:"model"`
	GPUBlocks int    `json:"gpu_blocks"`
	BlockSize int    `json:"block_size"`
}

// lmcacheFrontend is LMCache's HTTP frontend. Until an engine registers, /status shows none and /metrics
// has no lmcache_mp_ series, as a server no vLLM has reached yet.
type lmcacheFrontend struct {
	handler  http.Handler
	engine   atomic.Pointer[lmcacheEngine]
	registry *prometheus.Registry
	kv       *kvCacheModel
	once     sync.Once
}

// register records the engine; the first one's model labels the metrics, as one server serves one model.
func (f *lmcacheFrontend) register(engine lmcacheEngine) {
	f.engine.Store(&engine)
	f.once.Do(func() { registerLMCacheMetrics(f.registry, f.kv, engine.Model) })
}

// lmcacheHandler is the LMCache frontend of the memory tier in kv, with the engine already registered.
func lmcacheHandler(kv *kvCacheModel, model string, gpuBlocks, blockSize int) http.Handler {
	frontend := newLMCacheFrontend(kv)
	frontend.register(lmcacheEngine{Model: model, GPUBlocks: gpuBlocks, BlockSize: blockSize})
	return frontend.handler
}

func newLMCacheFrontend(kv *kvCacheModel) *lmcacheFrontend {
	offload := kv.emulation
	frontend := &lmcacheFrontend{registry: prometheus.NewRegistry(), kv: kv}
	registry := frontend.registry
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthcheck", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "healthy"})
	})
	mux.HandleFunc("GET /version", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, lmcacheMockVersion) })
	mux.HandleFunc("GET /config", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"mp": map[string]any{
				"transport": "zmq", "chunk_size": offload.ChunkTokens, "max_workers": 1,
				"supported_transfer_mode": offload.TransferMode, "hash_algorithm": "blake3", "engine_type": "default",
			},
			"storage_manager": map[string]any{
				"l1_manager_config": map[string]any{
					"memory_config": map[string]any{"size_in_bytes": offload.MemoryBytes, "use_lazy": true},
					"tag":           lmcacheTier,
				},
				"eviction_config":   map[string]any{"eviction_policy": "LRU", "trigger_watermark": 0.8, "eviction_ratio": 0.2},
				"l2_adapter_config": map[string]any{"adapters": []any{}},
				"store_policy":      "default",
				"prefetch_policy":   "default",
			},
			"observability": map[string]any{"disable_metrics": false},
		})
	})
	mux.HandleFunc("GET /config/adapters", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"adapters": []any{}})
	})
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) {
		_, chunks, _ := kv.snapshot()
		gpuIDs, contexts := []string{}, map[string]any{}
		if engine := frontend.engine.Load(); engine != nil {
			gpuIDs = []string{lmcacheEngineID}
			contexts[lmcacheEngineID] = map[string]any{
				"model_name": engine.Model, "world_size": 1,
				"kv_cache_layout": map[string]any{
					"num_blocks": engine.GPUBlocks, "cache_size_per_token": offload.BytesPerToken,
					"kernel_groups": []any{map[string]any{"tokens_per_block": engine.BlockSize}},
				},
			}
		}
		used := int64(chunks*offload.ChunkTokens) * offload.BytesPerToken
		writeJSON(w, http.StatusOK, map[string]any{
			"is_healthy": true, "engine_type": "MPCacheServer", "chunk_size": offload.ChunkTokens, "hash_algorithm": "blake3",
			"active_sessions": 1,
			"storage_manager": map[string]any{
				"is_healthy": true,
				"l1_managers": map[string]any{lmcacheTier: map[string]any{
					"is_healthy": true, "memory_used_bytes": used, "memory_total_bytes": offload.MemoryBytes, "backend": "dram",
				}},
				"l2_adapters":                  []any{},
				"l1_capacity_bytes_by_backend": map[string]any{"dram": offload.MemoryBytes},
			},
			"registered_gpu_ids":   gpuIDs,
			"cache_context_meta":   contexts,
			"active_prefetch_jobs": 0,
		})
	})
	mux.Handle("GET /metrics", promhttp.HandlerFor(registry, promhttp.HandlerOpts{}))
	frontend.handler = requireKey(offload.APIKey, "/healthcheck", mux)
	return frontend
}

// registerLMCacheMetrics adds the lmcache_mp_ series, read from the cache model's counters. The token and
// lookup counters carry model_name and an empty cache_salt, as LMCache's do for a request without one.
func registerLMCacheMetrics(registry *prometheus.Registry, kv *kvCacheModel, model string) {
	start := time.Now()
	offload := kv.emulation
	read := func(pick func(kvCacheCounters) int) func() float64 {
		return func() float64 { counters, _, _ := kv.snapshot(); return float64(pick(counters)) }
	}
	lookup := prometheus.Labels{"model_name": model, "cache_salt": ""}
	tier := prometheus.Labels{"l1_tag": lmcacheTier}
	memory := prometheus.Labels{"backend": "dram", "l1_tag": lmcacheTier}
	device := prometheus.Labels{"device": lmcacheDevice}
	counter := func(name string, labels prometheus.Labels, value func() float64) prometheus.Collector {
		return prometheus.NewCounterFunc(prometheus.CounterOpts{Name: name, Help: name, ConstLabels: labels}, value)
	}
	gauge := func(name string, labels prometheus.Labels, value func() float64) prometheus.Collector {
		return prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: name, Help: name, ConstLabels: labels}, value)
	}
	usedBytes := func() float64 {
		_, chunks, _ := kv.snapshot()
		return float64(int64(chunks*offload.ChunkTokens) * offload.BytesPerToken)
	}
	registry.MustRegister(
		counter("lmcache_mp_lookup_prompt_tokens_total", lookup, read(func(c kvCacheCounters) int { return c.lookupPrompt })),
		counter("lmcache_mp_lookup_requested_tokens_total", lookup, read(func(c kvCacheCounters) int { return c.lookupRequested })),
		counter("lmcache_mp_lookup_hit_tokens_total", lookup, read(func(c kvCacheCounters) int { return c.lookupHit })),
		counter("lmcache_mp_lookup_hit_l1_tokens_total", lookup, read(func(c kvCacheCounters) int { return c.lookupHit })),
		counter("lmcache_mp_lookup_hit_l2_tokens_total", lookup, func() float64 { return 0 }),
		counter("lmcache_mp_lookup_request_hit_tokens_total", lookup, read(func(c kvCacheCounters) int { return c.gpuHits + c.lookupHit })),
		counter("lmcache_mp_lookups_requests_total", lookup, read(func(c kvCacheCounters) int { return c.lookups })),
		counter("lmcache_mp_l1_write_chunks_total", tier, read(func(c kvCacheCounters) int { return c.chunksWritten })),
		counter("lmcache_mp_l1_read_chunks_total", tier, read(func(c kvCacheCounters) int { return c.chunksRead })),
		counter("lmcache_mp_l1_evicted_chunks_total", tier, func() float64 { _, _, evicted := kv.snapshot(); return float64(evicted) }),
		// The eviction loop ticks once a second, idle or not; the mock evicts on insert, never in a pass.
		counter("lmcache_mp_l1_eviction_loop_ticks_total", nil, func() float64 { return float64(int(time.Since(start).Seconds())) }),
		counter("lmcache_mp_l1_eviction_loop_triggered_total", nil, func() float64 { return 0 }),
		gauge("lmcache_mp_l1_memory_usage_bytes", memory, usedBytes),
		gauge("lmcache_mp_l1_usage_ratio", memory, func() float64 { return usedBytes() / float64(offload.MemoryBytes) }),
		gauge("lmcache_mp_active_prefetch_jobs", nil, func() float64 { return 0 }),
		counter("lmcache_mp_num_submitted_stores_total", device, read(func(c kvCacheCounters) int { return c.stores })),
		counter("lmcache_mp_num_finished_stores_total", device, read(func(c kvCacheCounters) int { return c.stores })),
		counter("lmcache_mp_num_submitted_retrieves_total", device, read(func(c kvCacheCounters) int { return c.retrieves })),
		counter("lmcache_mp_num_finished_retrieves_total", device, read(func(c kvCacheCounters) int { return c.retrieves })),
		counter("lmcache_mp_num_chunks_loaded_total", prometheus.Labels{"model_name": model, "cache_salt": "", "worker_id": lmcacheEngineID},
			read(func(c kvCacheCounters) int { return c.chunksRead })),
	)
	speedLabels := prometheus.Labels{"device": lmcacheDevice, "engine_id": lmcacheEngineID, "model_name": model}
	buckets := []float64{0, 5, 10, 20, 40} // LMCache's buckets are 5 GB/s apart from 0
	kv.storeSpeed = prometheus.NewHistogram(prometheus.HistogramOpts{Name: "lmcache_mp_l0_l1_store_throughput_GB_per_second", Help: "GPU to memory, GB/s per store.", ConstLabels: speedLabels, Buckets: buckets})
	kv.loadSpeed = prometheus.NewHistogram(prometheus.HistogramOpts{Name: "lmcache_mp_l0_l1_load_throughput_GB_per_second", Help: "Memory to GPU, GB/s per load.", ConstLabels: speedLabels, Buckets: buckets})
	registry.MustRegister(kv.storeSpeed, kv.loadSpeed)
}
