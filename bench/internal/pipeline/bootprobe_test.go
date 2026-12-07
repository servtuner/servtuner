package pipeline

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/servtuner/servtuner/bench/internal/spec"
	"github.com/servtuner/servtuner/bench/internal/tlstest"
)

// fakeBootedVLLM serves /metrics with a cache_config_info row; /version and
// /v1/models are missing, which must not hide the KV capacity.
func fakeBootedVLLM(cacheConfig string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/metrics" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("# TYPE vllm:cache_config_info gauge\nvllm:cache_config_info{" + cacheConfig + "} 1.0\n"))
	})
}

func bootProbeRequest(t *testing.T, endpoint, tls string) spec.BootProbeRequest {
	t.Helper()
	var request spec.BootProbeRequest
	document := `{"target": {"type": "vllm", "endpoint": "` + endpoint + `", "model": "m", "tls": ` + tls + `},
		"knobs": {"vllm.tensor_parallel_size": 2}, "tokens_per_request": 4096}`
	if err := json.Unmarshal([]byte(document), &request); err != nil {
		t.Fatal(err)
	}
	return request
}

func TestBootProbeComputesCKVFromTheCacheConfig(t *testing.T) {
	server := tlstest.NewPlainServer(t, fakeBootedVLLM(`block_size="16",engine="0",num_gpu_blocks="8192"`))
	result, err := BootProbe(context.Background(), t.TempDir(), bootProbeRequest(t, server.URL+"/v1", `{"enabled": false}`))
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != spec.TuningBootOutcomeFeasible || result.NumGpuBlocks == nil || *result.NumGpuBlocks != 8192 {
		t.Fatalf("result = %+v", result)
	}
	if result.CKv == nil || *result.CKv != 32 { // 8192 blocks x 16 tokens / 4096 tokens per request
		t.Errorf("c_kv = %v, want 32", result.CKv)
	}
	if result.Knobs["vllm.tensor_parallel_size"] != float64(2) {
		t.Errorf("knobs not copied: %v", result.Knobs)
	}
	if result.VllmVersion != nil {
		t.Errorf("no /version, no version: got %q", *result.VllmVersion)
	}
	encoded, _ := json.Marshal(result)
	if err := spec.Validate(spec.SchemaBootResults, []byte(`{"results": [`+string(encoded)+`]}`)); err != nil {
		t.Errorf("the result breaks boot-results.schema.json: %v", err)
	}
}

// TestBootProbeRecordsTheVLLMVersion: the version that measured the capacity travels with it, so a
// later session reuses the boot only on the same vLLM.
func TestBootProbeRecordsTheVLLMVersion(t *testing.T) {
	booted := fakeBootedVLLM(`block_size="16",engine="0",num_gpu_blocks="8192"`)
	server := tlstest.NewPlainServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/version" {
			_, _ = w.Write([]byte(`{"version": "0.34.0"}`))
			return
		}
		booted.ServeHTTP(w, r)
	}))
	result, err := BootProbe(context.Background(), t.TempDir(), bootProbeRequest(t, server.URL+"/v1", `{"enabled": false}`))
	if err != nil {
		t.Fatal(err)
	}
	if result.VllmVersion == nil || *result.VllmVersion != "0.34.0" {
		t.Errorf("vllm_version = %v, want 0.34.0", result.VllmVersion)
	}
}

func TestBootProbeNeedsAllocatedBlocks(t *testing.T) {
	server := tlstest.NewPlainServer(t, fakeBootedVLLM(`block_size="16",engine="0",num_gpu_blocks="None"`))
	_, err := BootProbe(context.Background(), t.TempDir(), bootProbeRequest(t, server.URL+"/v1", `{"enabled": false}`))
	if err == nil || !strings.Contains(err.Error(), "num_gpu_blocks") {
		t.Fatalf("err = %v, want the missing cache config named", err)
	}
}

// TestBootProbeOverTLS: the probe uses the target's own hop, so a tls target
// is read with its CA Secret and no client certificate.
func TestBootProbeOverTLS(t *testing.T) {
	authority := tlstest.NewAuthority(t)
	server := tlstest.NewTLSServer(t, authority, fakeBootedVLLM(`block_size="16",engine="0",num_gpu_blocks="1024"`))
	secretsDir := t.TempDir()
	writeSecret(t, secretsDir, "vllm-ca", "ca.crt", authority.CertPEM)
	result, err := BootProbe(context.Background(), secretsDir,
		bootProbeRequest(t, server.URL+"/v1", `{"enabled": true, "caSecretRef": {"name": "vllm-ca"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if *result.CKv != 4 {
		t.Errorf("c_kv = %v, want 4", *result.CKv)
	}
}

// fakeBootedSGLang serves /server_info with SGLang's KV pool.
func fakeBootedSGLang(serverInfo string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/server_info" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(serverInfo))
	})
}

func sglangProbeRequest(t *testing.T, endpoint string) spec.BootProbeRequest {
	t.Helper()
	var request spec.BootProbeRequest
	document := `{"target": {"type": "sglang", "endpoint": "` + endpoint + `", "model": "m", "tls": {"enabled": false}},
		"knobs": {"sglang.mem_fraction_static": 0.8}, "tokens_per_request": 4096}`
	if err := json.Unmarshal([]byte(document), &request); err != nil {
		t.Fatal(err)
	}
	return request
}

func TestBootProbeReadsSGLangsKVPool(t *testing.T) {
	server := tlstest.NewPlainServer(t, fakeBootedSGLang(`{"max_total_num_tokens": 409600, "page_size": 16, "version": "0.5.23"}`))
	result, err := BootProbe(context.Background(), t.TempDir(), sglangProbeRequest(t, server.URL+"/v1"))
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != spec.TuningBootOutcomeFeasible || result.CKv == nil || *result.CKv != 100 {
		t.Errorf("c_kv = %v, want 409600 / 4096 = 100", result.CKv)
	}
	if result.NumGpuBlocks == nil || *result.NumGpuBlocks != 25600 {
		t.Errorf("pages = %v, want 409600 / 16", result.NumGpuBlocks)
	}
	if result.Knobs["sglang.mem_fraction_static"] != 0.8 {
		t.Errorf("knobs = %v", result.Knobs)
	}
}

func TestBootProbeNeedsSGLangsKVPool(t *testing.T) {
	server := tlstest.NewPlainServer(t, fakeBootedSGLang(`{"version": "0.5.23"}`))
	_, err := BootProbe(context.Background(), t.TempDir(), sglangProbeRequest(t, server.URL+"/v1"))
	if err == nil || !strings.Contains(err.Error(), "max_total_num_tokens") {
		t.Errorf("err = %v", err)
	}
}

// TestBootProbeReadsTheMemoryTier: with KV offload, the probe asks LMCache's
// frontend with its own key and reports the tokens its memory tier holds
// before it evicts, with the watermark the server reports; a frontend it cannot
// read in full leaves the figure out and the GPU's capacity standing.
func TestBootProbeReadsTheMemoryTier(t *testing.T) {
	var failConfig, dropWatermark atomic.Bool
	pages := map[string]string{"/version": "version", "/config": "config", "/config/adapters": "config-adapters", "/status": "status"}
	frontend := tlstest.NewPlainServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer lmcache-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		name, ok := pages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == "/config" && failConfig.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		body, err := os.ReadFile(filepath.Join("..", "target", "testdata", "lmcache", name+".json"))
		if err != nil {
			t.Error(err)
		}
		if r.URL.Path == "/config" { // a deployed watermark, not LMCache's default of 0.8
			watermark := `"trigger_watermark": 0.5`
			if dropWatermark.Load() { // another version's config, without the key
				watermark = `"trigger_watermark_renamed": 0.5`
			}
			body = []byte(strings.ReplaceAll(string(body), `"trigger_watermark": 0.8`, watermark))
		}
		_, _ = w.Write(body)
	}))
	vllm := tlstest.NewPlainServer(t, fakeBootedVLLM(`block_size="16",engine="0",num_gpu_blocks="8192"`))
	secrets := lmcacheSecrets(t)
	withOffload := func(endpoint string) spec.BootProbeRequest {
		var request spec.BootProbeRequest
		document := `{"target": {"type": "vllm", "endpoint": "` + vllm.URL + `/v1", "model": "m", "tls": {"enabled": false},
			"kv_offload": {"type": "lmcache", "endpoint": "` + endpoint + `", "tls": {"enabled": false},
				"auth": {"secretRef": {"name": "lmcache", "key": "token"}}}},
			"knobs": {"vllm.tensor_parallel_size": 2}, "tokens_per_request": 4096}`
		if err := json.Unmarshal([]byte(document), &request); err != nil {
			t.Fatal(err)
		}
		return request
	}
	result, err := BootProbe(context.Background(), secrets, withOffload(frontend.URL))
	if err != nil {
		t.Fatal(err)
	}
	// 1 GiB below the deployed 0.5 watermark, at 12288 bytes a token.
	if result.MemoryTierTokens == nil || *result.MemoryTierTokens != 43690 {
		t.Errorf("memory_tier_tokens = %v, want 43690", result.MemoryTierTokens)
	}
	// Without /config the watermark is unknown: no figure rather than the default's.
	failConfig.Store(true)
	partial, err := BootProbe(context.Background(), secrets, withOffload(frontend.URL))
	if err != nil {
		t.Fatal(err)
	}
	if partial.MemoryTierTokens != nil {
		t.Errorf("a partial read: memory_tier_tokens = %v, want none", *partial.MemoryTierTokens)
	}
	// A config that does not report the watermark is no figure either.
	failConfig.Store(false)
	dropWatermark.Store(true)
	unreported, err := BootProbe(context.Background(), secrets, withOffload(frontend.URL))
	if err != nil {
		t.Fatal(err)
	}
	if unreported.MemoryTierTokens != nil {
		t.Errorf("no watermark reported: memory_tier_tokens = %v, want none", *unreported.MemoryTierTokens)
	}
	unread, err := BootProbe(context.Background(), secrets, withOffload(vllm.URL+"/nothing"))
	if err != nil {
		t.Fatal(err)
	}
	if unread.MemoryTierTokens != nil || unread.CKv == nil || *unread.CKv != 32 {
		t.Errorf("an unreadable frontend: memory_tier_tokens %v, c_kv %v; want none and 32", unread.MemoryTierTokens, unread.CKv)
	}
}

// TestBootProbeReadsTheSidecarsMemoryTier: LMCache in a sidecar answers its
// frontend as it does inside vLLM's container (the sidecar recordings, whose
// /version and /config/adapters matched the in-container ones), so the probe
// reads its memory tier the same way: 1 GiB below the recorded 0.8 watermark, at
// Qwen2.5-0.5B's 12288 bytes a token.
func TestBootProbeReadsTheSidecarsMemoryTier(t *testing.T) {
	testdata := filepath.Join("..", "target", "testdata")
	pages := map[string]string{
		"/version":         filepath.Join(testdata, "lmcache", "version.json"),
		"/config/adapters": filepath.Join(testdata, "lmcache", "config-adapters.json"),
		"/config":          filepath.Join(testdata, "lmcache-sidecar", "lmcache-driven", "config.json"),
		"/status":          filepath.Join(testdata, "lmcache-sidecar", "lmcache-driven", "status.json"),
	}
	frontend := tlstest.NewPlainServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer lmcache-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		path, ok := pages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		body, err := os.ReadFile(path)
		if err != nil {
			t.Error(err)
		}
		_, _ = w.Write(body)
	}))
	vllm := tlstest.NewPlainServer(t, fakeBootedVLLM(`block_size="16",engine="0",num_gpu_blocks="384"`))
	secrets := lmcacheSecrets(t)
	var request spec.BootProbeRequest
	document := `{"target": {"type": "vllm", "endpoint": "` + vllm.URL + `/v1", "model": "Qwen/Qwen2.5-0.5B-Instruct",
		"tls": {"enabled": false},
		"kv_offload": {"type": "lmcache", "placement": "sidecar", "endpoint": "` + frontend.URL + `",
			"tls": {"enabled": false}, "auth": {"secretRef": {"name": "lmcache", "key": "token"}}}},
		"knobs": {}, "tokens_per_request": 4096}`
	if err := json.Unmarshal([]byte(document), &request); err != nil {
		t.Fatal(err)
	}
	result, err := BootProbe(context.Background(), secrets, request)
	if err != nil {
		t.Fatal(err)
	}
	if result.MemoryTierTokens == nil || *result.MemoryTierTokens != 69905 {
		t.Errorf("memory_tier_tokens = %v, want 69905", result.MemoryTierTokens)
	}
}

// lmcacheSecrets is a secrets directory holding LMCache's frontend key
// (lmcache-key) as the Secret lmcache, key token.
func lmcacheSecrets(t *testing.T) string {
	t.Helper()
	secrets := t.TempDir()
	if err := os.MkdirAll(filepath.Join(secrets, "lmcache"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secrets, "lmcache", "token"), []byte("lmcache-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	return secrets
}
