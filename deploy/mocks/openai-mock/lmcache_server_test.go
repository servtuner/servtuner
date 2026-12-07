package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// startLMCacheServer runs the mock `lmcache server` on two loopback listeners; it stops with the test.
func startLMCacheServer(t *testing.T, offload *offloadEmulation) (requestURL, frontendURL string) {
	t.Helper()
	listen := func() net.Listener {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		return listener
	}
	requests, frontend := listen(), listen()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serveLMCache(ctx, offload, requests, frontend) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("serveLMCache: %v", err)
		}
	})
	return "tcp://" + requests.Addr().String(), "http://" + frontend.Addr().String()
}

func httpGet(t *testing.T, url, key string) (int, string) {
	t.Helper()
	request, _ := http.NewRequest(http.MethodGet, url, nil)
	if key != "" {
		request.Header.Set("Authorization", "Bearer "+key)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	return response.StatusCode, string(body)
}

// TestLMCacheServerFlags: the deployer's flags set the listeners, the memory tier and the key; LMCache's
// other flags are accepted.
func TestLMCacheServerFlags(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "api-key")
	if err := os.WriteFile(keyFile, []byte("k3y\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	flags, err := lmcacheServerArgs([]string{"server", "--host=127.0.0.1", "--port=5555", "--http-host=0.0.0.0", "--http-port", "8080",
		"--api-key-file=" + keyFile, "--l1-size-gb=0.5", "--chunk-size=128", "--eviction-policy=LRU", "--lazy"})
	if err != nil {
		t.Fatal(err)
	}
	if flags["--lazy"] != "true" || flags["--http-port"] != "8080" {
		t.Errorf("flags %v", flags)
	}
	offload, err := lmcacheServerOffload(flags, envOf(map[string]string{"LMCACHE_MOCK_LOAD_PER_TOKEN": "3us"}))
	if err != nil {
		t.Fatal(err)
	}
	if offload.MemoryBytes != 1<<29 || offload.ChunkTokens != 128 || offload.APIKey != "k3y" || offload.ListenAddress != "0.0.0.0:8080" || offload.LoadPerToken != 3*time.Microsecond {
		t.Errorf("offload %+v", offload)
	}
	for _, args := range [][]string{{"serve"}, {"server", "stray"}} {
		if _, err := lmcacheServerArgs(args); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
	for _, bad := range []map[string]string{{"--l1-size-gb": "0"}, {"--chunk-size": "x"}, {"--api-key-file": filepath.Join(t.TempDir(), "none")}} {
		if _, err := lmcacheServerOffload(bad, noEnv); err == nil {
			t.Errorf("%v was accepted", bad)
		}
	}
}

// TestServerURLsNameTheLMCacheServer: with lmcache.mp.server_urls, as servtuner's deployer renders it, the
// mock vLLM asks that server and keeps no memory tier of its own.
func TestServerURLsNameTheLMCacheServer(t *testing.T) {
	config := `{"kv_connector":"LMCacheMPConnector","kv_role":"kv_both","kv_connector_extra_config":{"lmcache.mp.server_urls":"tcp://127.0.0.1:5555"}}`
	offload, server, err := offloadFromKVTransferConfig(config, noEnv)
	if err != nil || offload != nil || server != "tcp://127.0.0.1:5555" {
		t.Errorf("offload %v, server %q, %v; want the server only", offload, server, err)
	}
}

// TestRemoteLMCacheServesWhatTheGPUCacheEvicted: the mock vLLM with the memory tier in an `lmcache server`
// process sees the same hits as with the tier in its own, and the server's frontend counts them under the
// registered model.
func TestRemoteLMCacheServesWhatTheGPUCacheEvicted(t *testing.T) {
	offload := &offloadEmulation{ChunkTokens: 64, MemoryBytes: 1 << 20, BytesPerToken: 1024, LoadPerToken: time.Microsecond, APIKey: "k3y"}
	requestURL, frontendURL := startLMCacheServer(t, offload)

	if code, body := httpGet(t, frontendURL+"/status", "k3y"); code != http.StatusOK || !strings.Contains(body, `"registered_gpu_ids":[]`) {
		t.Errorf("status before an engine registers: %d %s", code, body)
	}
	if _, body := httpGet(t, frontendURL+"/metrics", "k3y"); strings.Contains(body, "lmcache_mp_lookup_hit_tokens_total") {
		t.Error("lookup series before an engine registered")
	}
	client := newLMCacheClient(requestURL, "k3y")
	if err := client.register(lmcacheEngine{Model: "mock/vllm", GPUBlocks: 8, BlockSize: 16}); err != nil {
		t.Fatal(err)
	}
	kv := newKVCacheModel(8, 16, 10*time.Microsecond, nil) // GPU: 128 tokens; memory tier: 1024 tokens
	kv.remote = client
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
	if counters, _, _ := kv.snapshot(); counters.lookupHit != 256 {
		t.Errorf("vLLM's external_kv_transfer tokens %d, want 256", counters.lookupHit)
	}
	_, metrics := httpGet(t, frontendURL+"/metrics", "k3y")
	if !strings.Contains(metrics, `lmcache_mp_lookup_hit_tokens_total{cache_salt="",model_name="mock/vllm"} 256`) {
		t.Errorf("the server's hit tokens are not 256 for the registered model:\n%s", metrics)
	}
	if code, body := httpGet(t, frontendURL+"/status", "k3y"); code != http.StatusOK || !strings.Contains(body, `"model_name":"mock/vllm"`) {
		t.Errorf("status after registering: %d %s", code, body)
	}
	if code, _ := httpGet(t, frontendURL+"/metrics", ""); code != http.StatusUnauthorized {
		t.Errorf("metrics without the key: %d, want 401", code)
	}
	if code, _ := httpGet(t, frontendURL+"/healthcheck", ""); code != http.StatusOK {
		t.Errorf("healthcheck without the key: %d, want 200", code)
	}
}

// TestTheRequestPortNeedsTheKey: as LMCache 0.5.8, the server's --api-key-file guards the request port too.
// The mock vLLM sends the key from LMCACHE_API_KEY_FILE; without it, or with another, the server refuses it
// and vLLM fails to boot with the connector's PermissionError.
func TestTheRequestPortNeedsTheKey(t *testing.T) {
	offload := &offloadEmulation{ChunkTokens: 64, MemoryBytes: 1 << 20, BytesPerToken: 1024, APIKey: "k3y"}
	requestURL, _ := startLMCacheServer(t, offload)
	engine := lmcacheEngine{Model: "mock/vllm", GPUBlocks: 8, BlockSize: 16}
	for _, key := range []string{"", "other"} {
		if err := newLMCacheClient(requestURL, key).register(engine); !errors.Is(err, errLMCacheUnauthenticated) {
			t.Errorf("key %q: %v, want refused", key, err)
		}
	}
	if _, err := newLMCacheClient(requestURL, "k3y").lookup([]string{"a"}, 0); err != nil {
		t.Errorf("a lookup with the key: %v", err)
	}

	keyFile := filepath.Join(t.TempDir(), "lmcache-key")
	if err := os.WriteFile(keyFile, []byte("k3y\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	transfer := `{"kv_connector":"LMCacheMPConnector","kv_role":"kv_both","kv_connector_extra_config":{"lmcache.mp.server_urls":"` + requestURL + `"}}`
	args := []string{"serve", "mock/vllm", "--kv-transfer-config", transfer}
	parsed, err := parseVLLMArgs(args)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := vllmConfig(parsed, envOf(map[string]string{lmcacheKeyFileEnv: keyFile}))
	if err != nil || cfg.VLLM.LMCacheKey != "k3y" {
		t.Fatalf("vLLM's LMCache key %q (%v), want the file's", cfg.VLLM.LMCacheKey, err)
	}
	var stderr strings.Builder
	if code := runVLLM(args, noEnv, io.Discard, &stderr, noSleep); code != vllmFailureExit ||
		!strings.Contains(stderr.String(), "PermissionError: ZMQ request authentication failed") {
		t.Errorf("vLLM without LMCache's key: exit %d, %s", code, stderr.String())
	}
}

// TestRemoteLookupFailureIsAMiss: a server that does not answer leaves the prompt computed, not failed.
func TestRemoteLookupFailureIsAMiss(t *testing.T) {
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	kv := newKVCacheModel(8, 16, time.Microsecond, nil)
	kv.remote = newLMCacheClient("tcp://"+strings.TrimPrefix(gone.URL, "http://"), "")
	lookup := kv.serve(prompt("a", 64, "q"))
	if lookup.offloadTokens != 0 || lookup.computedTokens() != lookup.promptTokens {
		t.Errorf("lookup %+v, want every token computed", lookup)
	}
	if err := kv.remote.register(lmcacheEngine{Model: "m"}); err == nil {
		t.Error("registering with no server succeeded")
	}
}

// TestPythonHealthCheck: the deployer's `python3 -c <code> <url>` passes on 200 and fails on an error
// status or no answer, with urllib's message.
func TestPythonHealthCheck(t *testing.T) {
	status := http.StatusOK
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
	defer server.Close()
	var stderr strings.Builder
	code := "import sys, urllib.request; urllib.request.urlopen(sys.argv[1], timeout=2)"
	if exit := pythonHealthCheck([]string{code, server.URL}, &stderr); exit != 0 {
		t.Errorf("200: exit %d (%s)", exit, stderr.String())
	}
	status = http.StatusUnauthorized
	if exit := pythonHealthCheck([]string{code, server.URL}, &stderr); exit != 1 || !strings.Contains(stderr.String(), "HTTP Error 401") {
		t.Errorf("401: exit %d (%s)", exit, stderr.String())
	}
	server.Close()
	stderr.Reset()
	if exit := pythonHealthCheck([]string{code, server.URL}, &stderr); exit != 1 || !strings.Contains(stderr.String(), "urlopen error") {
		t.Errorf("no server: exit %d (%s)", exit, stderr.String())
	}
	if exit := pythonHealthCheck([]string{code}, &stderr); exit != 2 {
		t.Errorf("no URL: exit %d, want 2", exit)
	}
}
