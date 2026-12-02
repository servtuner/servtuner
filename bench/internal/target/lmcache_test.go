package target

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/servtuner/servtuner/bench/internal/spec"
)

// lmcacheFrontend serves LMCache v0.5.8's recorded frontend bodies, requiring
// key when it is set, and remembers every path asked for.
func lmcacheFrontend(t *testing.T, key string) (*httptest.Server, func() []string) {
	t.Helper()
	var mutex sync.Mutex
	var asked []string
	pages := map[string]string{"/version": "version", "/config": "config", "/config/adapters": "config-adapters", "/status": "status"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mutex.Lock()
		asked = append(asked, r.URL.Path)
		mutex.Unlock()
		if key != "" && r.Header.Get("Authorization") != "Bearer "+key {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		name, ok := pages[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		body, err := os.ReadFile(filepath.Join("testdata", "lmcache", name+".json"))
		if err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)
	return server, func() []string {
		mutex.Lock()
		defer mutex.Unlock()
		return append([]string(nil), asked...)
	}
}

// TestFetchKVOffloadServerReadsTheRecordedFrontend: the version, negotiated
// chunk, memory tier, engines and allowlisted settings come from LMCache's own
// pages; nothing outside the allowlist is copied, and /env is never asked for.
func TestFetchKVOffloadServerReadsTheRecordedFrontend(t *testing.T) {
	frontend, asked := lmcacheFrontend(t, "frontend-key")
	server, err := FetchKVOffloadServer(context.Background(), Endpoint{Client: frontend.Client(), BaseURL: frontend.URL, Authorization: "Bearer frontend-key"})
	if err != nil {
		t.Fatal(err)
	}
	if server.Version != "0.5.8-g651617ef" || server.ChunkSizeTokens == nil || *server.ChunkSizeTokens != 256 {
		t.Errorf("version %q, chunk %v", server.Version, server.ChunkSizeTokens)
	}
	if server.MemoryTier == nil || server.MemoryTier.CapacityBytes != 1<<30 || server.MemoryTier.UsedBytes == nil || *server.MemoryTier.Backend != "dram" {
		t.Errorf("memory tier %+v", server.MemoryTier)
	}
	if len(server.Engines) != 1 || server.Engines[0].Model != "Qwen/Qwen2.5-0.5B-Instruct" || *server.Engines[0].KvBytesPerToken != 12288 ||
		*server.Engines[0].GpuBlocks != 3328 || *server.Engines[0].TokensPerBlock != 64 {
		t.Errorf("engines %+v", server.Engines)
	}
	if server.TransferMode == nil || *server.TransferMode != "lmcache_driven" || server.EvictionPolicy == nil || *server.EvictionPolicy != "LRU" {
		t.Errorf("transfer mode %v, eviction policy %v", server.TransferMode, server.EvictionPolicy)
	}
	for name := range server.Config {
		if !lmcacheConfigKeys[name] {
			t.Errorf("config copied %s, which is not allowlisted", name)
		}
	}
	if server.Config["mp.chunk_size"] != float64(256) || server.Config["storage_manager.l1_manager_config.memory_config.size_in_bytes"] != float64(1<<30) {
		t.Errorf("config %v", server.Config)
	}
	if len(server.StorageTiers) != 0 {
		t.Errorf("storage tiers %v, want none (no adapter)", server.StorageTiers)
	}
	for _, path := range asked() {
		if path == "/env" {
			t.Error("/env was asked for")
		}
	}
}

// TestFetchKVOffloadServerProblems: no version is no server; a key the
// frontend refuses is reported without the key.
func TestFetchKVOffloadServerProblems(t *testing.T) {
	frontend, _ := lmcacheFrontend(t, "frontend-key")
	server, err := FetchKVOffloadServer(context.Background(), Endpoint{Client: frontend.Client(), BaseURL: frontend.URL, Authorization: "Bearer wrong"})
	if server != nil || err == nil || strings.Contains(err.Error(), "wrong") {
		t.Errorf("refused key: server %+v, err %v", server, err)
	}
}

// TestCaptureReadsTheKVOffloadFrontend: a vLLM target whose RunSpec names its
// LMCache frontend gets the connector from its args and the server from the
// frontend; without container args (a server outside Kubernetes) the server
// still lands, as type lmcache; an unreachable frontend says why.
func TestCaptureReadsTheKVOffloadFrontend(t *testing.T) {
	frontend, _ := lmcacheFrontend(t, "")
	adapter, err := AdapterFor(spec.TargetTypeVllm)
	if err != nil {
		t.Fatal(err)
	}
	reachable := &Endpoint{Client: frontend.Client(), BaseURL: frontend.URL}
	unreachable := &Endpoint{Client: frontend.Client(), BaseURL: "http://127.0.0.1:1"}
	for name, testCase := range map[string]struct {
		ref        TargetRef
		wantServer bool
	}{
		"reachable":   {TargetRef{Adapter: adapter, KVOffload: reachable}, true},
		"unreachable": {TargetRef{Adapter: adapter, KVOffload: unreachable}, false},
	} {
		result := Capture(context.Background(), Request{Phase: spec.SnapshotPhasePre, Target: testCase.ref})
		info := result.Snapshot.Workloads[0].TargetInfo
		if info == nil || info.KvOffload == nil || info.KvOffload.Type != spec.KvOffloadKindLmcache {
			t.Fatalf("%s: target_info %+v", name, info)
		}
		offload := info.KvOffload
		if testCase.wantServer && (offload.Server == nil || offload.ServerAbsentReason != nil) {
			t.Errorf("%s: server %+v, reason %v", name, offload.Server, offload.ServerAbsentReason)
		}
		if !testCase.wantServer && (offload.Server != nil || offload.ServerAbsentReason == nil || !strings.Contains(*offload.ServerAbsentReason, "reading the LMCache frontend failed")) {
			t.Errorf("%s: server %+v, reason %v", name, offload.Server, offload.ServerAbsentReason)
		}
	}
}
