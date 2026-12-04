package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// words returns n tokens named after prefix, so two prompts share exactly the tokens they share by name.
func words(prefix string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("%s%d", prefix, i)
	}
	return out
}

func prompt(prefix string, shared int, question string) []string {
	return append(words(prefix, shared), words(question, 8)...)
}

// TestGPUPrefixCacheHitsWholeSharedBlocks: a second prompt with the same prefix hits its whole blocks, and a
// different prefix misses.
func TestGPUPrefixCacheHitsWholeSharedBlocks(t *testing.T) {
	kv := newKVCacheModel(100, 16, 0, nil)
	if first := kv.serve(prompt("doc", 100, "a")); first.cachedTokens() != 0 {
		t.Fatalf("a cold cache hit %d tokens", first.cachedTokens())
	}
	again := kv.serve(prompt("doc", 100, "b"))
	if again.gpuHitTokens != 96 || again.offloadTokens != 0 {
		t.Errorf("same prefix: GPU hit %d (want the 6 whole blocks of 100 shared tokens, 96), offload %d", again.gpuHitTokens, again.offloadTokens)
	}
	if other := kv.serve(prompt("other", 100, "c")); other.cachedTokens() != 0 {
		t.Errorf("a new prefix hit %d tokens", other.cachedTokens())
	}
}

// TestGPUCacheEvictsLeastRecentlyUsed: with room for two prompts' blocks, the oldest prefix is gone after
// a third.
func TestGPUCacheEvictsLeastRecentlyUsed(t *testing.T) {
	kv := newKVCacheModel(14, 16, 0, nil) // seven blocks per 112-token prompt: two fit
	kv.serve(prompt("a", 104, "q"))
	kv.serve(prompt("b", 104, "q"))
	kv.serve(prompt("c", 104, "q"))
	if hit := kv.serve(prompt("a", 104, "r")).gpuHitTokens; hit != 0 {
		t.Errorf("the least recently used prefix still hit %d tokens", hit)
	}
	if hit := kv.serve(prompt("c", 104, "r")).gpuHitTokens; hit != 96 {
		t.Errorf("the most recent prefix hit %d tokens, want 96", hit)
	}
}

// TestOffloadServesWhatTheGPUCacheEvicted: a pool larger than the GPU cache but within the memory tier is
// served from LMCache after the GPU cache has evicted it, and TTFT follows computed and loaded tokens.
func TestOffloadServesWhatTheGPUCacheEvicted(t *testing.T) {
	offload := &offloadEmulation{ChunkTokens: 64, MemoryBytes: 1 << 20, BytesPerToken: 1024, LoadPerToken: time.Microsecond}
	kv := newKVCacheModel(8, 16, 10*time.Microsecond, offload) // GPU: 128 tokens; memory tier: 1024 tokens
	for _, document := range []string{"a", "b", "c"} {
		kv.serve(prompt(document, 256, "prime"))
	}
	lookup := kv.serve(prompt("a", 256, "question"))
	if lookup.gpuHitTokens != 0 || lookup.offloadTokens != 256 {
		t.Fatalf("evicted from the GPU cache: GPU hit %d, offload %d, want 0 and the 4 whole chunks (256)", lookup.gpuHitTokens, lookup.offloadTokens)
	}
	if want := 8*10*time.Microsecond + 256*time.Microsecond; kv.prefillDelay(lookup) != want {
		t.Errorf("prefill delay %v, want 8 computed tokens at 10µs and 256 loaded at 1µs (%v)", kv.prefillDelay(lookup), want)
	}
	counters, chunks, _ := kv.snapshot()
	if counters.lookupHit != 256 || counters.retrieves != 1 || counters.lookups != 4 || chunks != 12 {
		t.Errorf("counters %+v, %d chunks held; want 256 hit tokens, 1 retrieve, 4 lookups, 12 chunks", counters, chunks)
	}
}

// TestOffloadMemoryTierEvictsToo: a pool larger than the memory tier loses its oldest chunks there as well.
func TestOffloadMemoryTierEvictsToo(t *testing.T) {
	offload := &offloadEmulation{ChunkTokens: 64, MemoryBytes: 512 * 1024, BytesPerToken: 1024} // 8 chunks
	kv := newKVCacheModel(4, 16, 0, offload)
	for _, document := range []string{"a", "b", "c"} {
		kv.serve(prompt(document, 256, "prime"))
	}
	if lookup := kv.serve(prompt("a", 256, "question")); lookup.offloadTokens != 0 {
		t.Errorf("the oldest prefix still came from the memory tier: %d tokens", lookup.offloadTokens)
	}
	if _, _, evicted := kv.snapshot(); evicted == 0 {
		t.Error("the memory tier evicted nothing")
	}
}

const lmcacheTransferConfig = `{"kv_connector":"LMCacheMPConnector","kv_connector_module_path":"lmcache.integration.vllm.lmcache_mp_connector","kv_role":"kv_both","kv_connector_extra_config":{"lmcache.mp.port":6555}}`

// TestKVTransferConfigTurnsOnTheOffloadTier: LMCache's connector adds the tier, sized from LMCACHE_MOCK_*;
// another connector adds none; a malformed config fails like vLLM's argument checks.
func TestKVTransferConfigTurnsOnTheOffloadTier(t *testing.T) {
	env := envOf(map[string]string{"LMCACHE_MOCK_L1_SIZE_GB": "0.5", "LMCACHE_MOCK_CHUNK_SIZE": "128", "LMCACHE_MOCK_LOAD_PER_TOKEN": "2us"})
	offload, _, err := offloadFromKVTransferConfig(lmcacheTransferConfig, env)
	if err != nil || offload == nil {
		t.Fatalf("LMCache connector: %v, %v", offload, err)
	}
	if offload.MemoryBytes != 1<<29 || offload.ChunkTokens != 128 || offload.LoadPerToken != 2*time.Microsecond || offload.TransferMode != "lmcache_driven" {
		t.Errorf("offload %+v", offload)
	}
	if other, _, err := offloadFromKVTransferConfig(`{"kv_connector":"NixlConnector","kv_role":"kv_both"}`, noEnv); err != nil || other != nil {
		t.Errorf("another connector: %v, %v; want no tier", other, err)
	}
	if _, _, err := offloadFromKVTransferConfig(`{not json`, noEnv); err == nil {
		t.Error("a malformed --kv-transfer-config was accepted")
	}
	parsed, err := parseVLLMArgs([]string{"serve", "m", "--kv-transfer-config", lmcacheTransferConfig, "--enable-prompt-tokens-details"})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := vllmConfig(parsed, noEnv)
	if err != nil || cfg.VLLM.Offload == nil || !cfg.VLLM.PromptTokensDetails {
		t.Fatalf("vllm serve with LMCache: %+v, %v", cfg.VLLM, err)
	}
}

// TestUsageReportsCachedTokens: with --enable-prompt-tokens-details a repeated prefix comes back as
// cached_tokens in usage, and the prefix-cache counters move.
func TestUsageReportsCachedTokens(t *testing.T) {
	parsed, _ := parseVLLMArgs([]string{"serve", "m", "--enable-prompt-tokens-details"})
	cfg, err := vllmConfig(parsed, noEnv)
	if err != nil {
		t.Fatal(err)
	}
	cfg.TimeToFirstToken, cfg.InterTokenLatency, cfg.OutputTokens = 0, 0, 1
	handler, _, _ := newHandlers(cfg)
	server := httptest.NewServer(handler)
	defer server.Close()
	shared := strings.Join(words("doc", 64), " ")
	cached := func(question string) int {
		body := fmt.Sprintf(`{"model":"m","prompt":%q,"max_tokens":1}`, shared+" "+question)
		response, err := http.Post(server.URL+completionsPath, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		var decoded struct {
			Usage usage `json:"usage"`
		}
		if err := json.NewDecoder(response.Body).Decode(&decoded); err != nil || decoded.Usage.PromptTokensDetails == nil {
			t.Fatalf("usage without prompt_tokens_details: %+v, %v", decoded, err)
		}
		return decoded.Usage.PromptTokensDetails.CachedTokens
	}
	if first := cached("one"); first != 0 {
		t.Errorf("first request: %d cached tokens", first)
	}
	if second := cached("two"); second != 64 {
		t.Errorf("second request: %d cached tokens, want the 64 shared tokens", second)
	}
	metrics := scrape(t, server.URL+"/metrics")
	for _, want := range []string{
		"vllm:prefix_cache_queries_total 130", "vllm:prefix_cache_hits_total 64",
		`vllm:prompt_tokens_by_source_total{source="local_compute"} 66`, `vllm:prompt_tokens_by_source_total{source="local_cache_hit"} 64`,
		`vllm:prompt_tokens_by_source_total{source="external_kv_transfer"} 0`,
	} {
		if !strings.Contains(metrics, want) {
			t.Errorf("/metrics lacks %q", want)
		}
	}
}

func scrape(t *testing.T, url string) string {
	t.Helper()
	response, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	return string(body)
}

// TestLMCacheFrontend: the endpoints carry the fields servtuner reads, /metrics has every series its
// lmcache catalog reads, and a key guards every route but /healthcheck.
func TestLMCacheFrontend(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(keyFile, []byte("secret-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	offload, _, err := offloadFromKVTransferConfig(lmcacheTransferConfig, envOf(map[string]string{"LMCACHE_MOCK_API_KEY_FILE": keyFile}))
	if err != nil {
		t.Fatal(err)
	}
	kv := newKVCacheModel(8, 16, 0, offload)
	frontend := httptest.NewServer(lmcacheHandler(kv, "m", 8, 16))
	defer frontend.Close()
	for _, document := range []string{"a", "b", "a"} {
		kv.serve(prompt(document, 512, "q"))
	}
	get := func(path string, withKey bool) (int, string) {
		request, _ := http.NewRequest(http.MethodGet, frontend.URL+path, nil)
		if withKey {
			request.Header.Set("Authorization", "Bearer secret-key")
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		return response.StatusCode, string(body)
	}
	for _, path := range []string{"/version", "/config", "/config/adapters", "/status", "/metrics"} {
		if code, _ := get(path, false); code != http.StatusUnauthorized {
			t.Errorf("%s without the key: %d, want 401", path, code)
		}
	}
	if code, _ := get("/healthcheck", false); code != http.StatusOK {
		t.Errorf("/healthcheck without the key: %d, want 200", code)
	}
	_, status := get("/status", true)
	var decoded struct {
		ChunkSize      int `json:"chunk_size"`
		StorageManager struct {
			L1Managers map[string]struct {
				MemoryTotalBytes int64 `json:"memory_total_bytes"`
				MemoryUsedBytes  int64 `json:"memory_used_bytes"`
			} `json:"l1_managers"`
		} `json:"storage_manager"`
		CacheContextMeta map[string]struct {
			ModelName     string `json:"model_name"`
			KVCacheLayout struct {
				CacheSizePerToken int64 `json:"cache_size_per_token"`
			} `json:"kv_cache_layout"`
		} `json:"cache_context_meta"`
	}
	if err := json.Unmarshal([]byte(status), &decoded); err != nil {
		t.Fatal(err)
	}
	tier := decoded.StorageManager.L1Managers["_default"]
	engine := decoded.CacheContextMeta["1"]
	if decoded.ChunkSize != 256 || tier.MemoryTotalBytes != 1<<30 || tier.MemoryUsedBytes == 0 || engine.ModelName != "m" || engine.KVCacheLayout.CacheSizePerToken != 12288 {
		t.Errorf("/status %s", status)
	}
	_, metrics := get("/metrics", true)
	for _, series := range lmcacheCatalogSeries {
		if !strings.Contains(metrics, series) {
			t.Errorf("/metrics lacks %s", series)
		}
	}
	if !strings.Contains(metrics, `lmcache_mp_lookup_hit_tokens_total{cache_salt="",model_name="m"} 512`) {
		t.Errorf("the repeated prefix's 2 chunks are not counted as hits:\n%s", metrics)
	}
}

// lmcacheCatalogSeries are the series bench's lmcache catalog reads (bench/internal/prometheus/catalogs).
var lmcacheCatalogSeries = []string{
	"lmcache_mp_lookup_prompt_tokens_total", "lmcache_mp_lookup_requested_tokens_total", "lmcache_mp_lookup_hit_tokens_total",
	"lmcache_mp_lookup_hit_l1_tokens_total", "lmcache_mp_lookup_hit_l2_tokens_total", "lmcache_mp_lookup_request_hit_tokens_total",
	"lmcache_mp_lookups_requests_total", "lmcache_mp_l1_write_chunks_total", "lmcache_mp_l1_read_chunks_total",
	"lmcache_mp_l1_evicted_chunks_total", "lmcache_mp_l1_eviction_loop_ticks_total", "lmcache_mp_l1_eviction_loop_triggered_total",
	"lmcache_mp_l1_memory_usage_bytes", "lmcache_mp_l1_usage_ratio", "lmcache_mp_active_prefetch_jobs",
	"lmcache_mp_num_submitted_stores_total", "lmcache_mp_num_finished_stores_total", "lmcache_mp_num_submitted_retrieves_total",
	"lmcache_mp_num_finished_retrieves_total", "lmcache_mp_num_chunks_loaded_total",
	"lmcache_mp_l0_l1_store_throughput_GB_per_second_bucket", "lmcache_mp_l0_l1_load_throughput_GB_per_second_bucket",
}

// TestPromptHeadsOutliveTheirTails: blocks go in tail first, so when a cache evicts part of a prompt it is the
// tail, and the head that lookups start from still hits; a prompt longer than the cache keeps its head.
func TestPromptHeadsOutliveTheirTails(t *testing.T) {
	kv := newKVCacheModel(8, 16, 0, nil)
	kv.serve(words("a", 96)) // 6 blocks
	kv.serve(words("b", 96)) // 6 more: 4 of a's go
	if hit := kv.serve(words("a", 96)).gpuHitTokens; hit != 32 {
		t.Errorf("a's head after b: %d tokens hit, want its 2 surviving head blocks (32)", hit)
	}
	long := newKVCacheModel(8, 16, 0, nil)
	long.serve(words("c", 160)) // 10 blocks into 8
	if hit := long.serve(words("c", 160)).gpuHitTokens; hit != 128 {
		t.Errorf("a prompt longer than the cache: %d tokens hit, want its first 8 blocks (128)", hit)
	}
}

// TestChatMessageBoundariesAreKept: the same words split into messages differently are different prefixes.
func TestChatMessageBoundariesAreKept(t *testing.T) {
	decode := func(body string) []string {
		request, err := decodeChatRequest(strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		return request.promptWords
	}
	first := decode(`{"model":"m","messages":[{"role":"user","content":"a b"},{"role":"user","content":"c"}]}`)
	second := decode(`{"model":"m","messages":[{"role":"user","content":"a"},{"role":"user","content":"b c"}]}`)
	if len(first) != 3 || len(second) != 3 {
		t.Fatalf("token counts %d and %d, want 3: the boundary must not add tokens", len(first), len(second))
	}
	if blockHashes(first, 3)[0] == blockHashes(second, 3)[0] {
		t.Error("two different message splits hash the same")
	}
}

// TestEmptyLMCacheKeyFileIsRefused: a key file that holds no key must not leave the frontend open.
func TestEmptyLMCacheKeyFileIsRefused(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(keyFile, []byte(" \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := offloadFromKVTransferConfig(lmcacheTransferConfig, envOf(map[string]string{"LMCACHE_MOCK_API_KEY_FILE": keyFile})); err == nil {
		t.Error("an empty key file was accepted")
	}
}

// bySource scrapes vLLM's metrics for an emulation over kv and returns the three prompt token sources.
func bySource(t *testing.T, kv *kvCacheModel, m *metrics) map[string]string {
	t.Helper()
	registerVLLMMetrics(m, VLLMEmulation{BlockSize: 16, GPUBlocks: 8, GPUMemoryUtil: 0.9}, kv)
	server := httptest.NewServer(m.handler())
	defer server.Close()
	metrics := scrape(t, server.URL)
	values := map[string]string{}
	for _, source := range []string{"local_compute", "local_cache_hit", "external_kv_transfer"} {
		prefix := fmt.Sprintf(`vllm:prompt_tokens_by_source_total{source=%q} `, source)
		for _, line := range strings.Split(metrics, "\n") {
			if value, ok := strings.CutPrefix(line, prefix); ok {
				values[source] = value
			}
		}
	}
	return values
}

// TestPromptTokensBySourceWithLMCache: a prompt served twice through a GPU cache of 128 tokens and an
// LMCache memory tier of 256-token chunks. The first time all 520 tokens are prefilled; the second time
// the GPU holds the first 128, LMCache the rest of its two whole chunks (384), and 8 are prefilled.
func TestPromptTokensBySourceWithLMCache(t *testing.T) {
	offload, _, err := offloadFromKVTransferConfig(lmcacheTransferConfig, envOf(nil))
	if err != nil {
		t.Fatal(err)
	}
	kv := newKVCacheModel(8, 16, 0, offload)
	kv.serve(prompt("a", 512, "q"))
	kv.serve(prompt("a", 512, "q"))
	got := bySource(t, kv, newMetrics())
	want := map[string]string{"local_compute": "528", "local_cache_hit": "128", "external_kv_transfer": "384"}
	for source, value := range want {
		if got[source] != value {
			t.Errorf("%s = %q, want %s (all: %v)", source, got[source], value, got)
		}
	}
}

// TestPromptTokensBySourceWithoutPrefixCaching: vLLM still exports the counter, every token prefilled.
func TestPromptTokensBySourceWithoutPrefixCaching(t *testing.T) {
	m := newMetrics()
	m.promptTokens.Add(300)
	got := bySource(t, nil, m)
	if got["local_compute"] != "300" || got["local_cache_hit"] != "0" || got["external_kv_transfer"] != "0" {
		t.Errorf("sources %v, want 300 prefilled and nothing cached", got)
	}
}
