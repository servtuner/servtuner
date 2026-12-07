package target

import (
	"context"
	"encoding/json"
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
		*server.Engines[0].GpuBlocks != 3328 || *server.Engines[0].TokensPerBlock != 64 || server.Engines[0].WorldSize == nil || *server.Engines[0].WorldSize != 1 {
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
	// Fields that are no knob but that the analyzer reads are still copied.
	for _, key := range []string{"storage_manager.l1_manager_config.memory_config.use_lazy", "storage_manager.store_policy", "storage_manager.prefetch_policy"} {
		if _, copied := server.Config[key]; !copied {
			t.Errorf("config dropped %s", key)
		}
	}
	// The recorded server ran --l1-size-gb 1 --chunk-size 256, and its /config
	// reports every knob the table names.
	knobs := LMCacheKnobs(&spec.KvOffloadInfo{Server: server})
	if knobs[KnobLMCacheL1SizeGB] != 1.0 || knobs[KnobLMCacheChunkSize] != 256.0 || len(knobs) != len(lmcacheConfigKnobs) {
		t.Errorf("knobs %v, want all %d", knobs, len(lmcacheConfigKnobs))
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

// bodiesFrontend answers each path with its body, and 404 elsewhere.
func bodiesFrontend(t *testing.T, bodies map[string]string) Endpoint {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := bodies[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if body == "500" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return Endpoint{Client: server.Client(), BaseURL: server.URL}
}

// serverSnapshot is a pre snapshot whose vLLM target reports server.
func serverSnapshot(server *spec.KvOffloadServer) spec.TargetSnapshot {
	return spec.TargetSnapshot{Phase: spec.SnapshotPhasePre, CapturedAt: "2026-12-02T00:00:00Z", Workloads: []spec.Workload_2{{
		Role: spec.WorkloadRoleTarget, TargetType: spec.TargetTypeVllm, Pods: []spec.Pod{},
		TargetInfo: &spec.TargetInfo{KvOffload: &spec.KvOffloadInfo{Type: spec.KvOffloadKindLmcache, Server: server}},
	}}}
}

func validSnapshot(t *testing.T, snapshot spec.TargetSnapshot) {
	t.Helper()
	document, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := spec.Validate("target-snapshot", document); err != nil {
		t.Errorf("%v\n%s", err, document)
	}
}

// TestKVOffloadServerIsSchemaValid: what the recorded frontend gives passes the
// snapshot schema, and so does a frontend answering empty or odd values, since
// a snapshot that fails its schema fails the run. Nothing of where the server
// is, or which instance it is, is copied.
func TestKVOffloadServerIsSchemaValid(t *testing.T) {
	frontend, _ := lmcacheFrontend(t, "")
	recorded, err := FetchKVOffloadServer(context.Background(), Endpoint{Client: frontend.Client(), BaseURL: frontend.URL})
	if err != nil {
		t.Fatal(err)
	}
	validSnapshot(t, serverSnapshot(recorded))
	encoded, _ := json.Marshal(recorded)
	for _, leak := range []string{"127.0.0.1", "instance_id", "http_port", "00000000-0000"} {
		if strings.Contains(string(encoded), leak) {
			t.Errorf("the server carries %q: %s", leak, encoded)
		}
	}

	odd, err := FetchKVOffloadServer(context.Background(), bodiesFrontend(t, map[string]string{
		"/version":         `"0.5.8"`,
		"/config":          `{"mp":{"supported_transfer_mode":"","chunk_size":-1},"storage_manager":{"eviction_config":{"eviction_policy":""}}}`,
		"/config/adapters": `{"adapters":[{"type_name":""},{"index":0},"x"]}`,
		"/status":          `{"chunk_size":0,"storage_manager":{"l1_managers":{"_default":{"memory_total_bytes":-5}}},"cache_context_meta":{"a":{"model_name":""},"b":{"model_name":"m","kv_cache_layout":{"cache_size_per_token":0,"num_blocks":1.5}}}}`,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if odd.TransferMode != nil || odd.EvictionPolicy != nil || odd.StorageTiers != nil || odd.ChunkSizeTokens != nil || odd.MemoryTier != nil {
		t.Errorf("odd values kept: %+v", odd)
	}
	validSnapshot(t, serverSnapshot(odd))
}

// TestKVOffloadStorageTiers: each adapter's type_name, in order, never its settings.
func TestKVOffloadStorageTiers(t *testing.T) {
	server, err := FetchKVOffloadServer(context.Background(), bodiesFrontend(t, map[string]string{
		"/version":         `"0.5.8"`,
		"/config":          `{}`,
		"/config/adapters": `{"adapters":[{"index":0,"type_name":"LocalDiskL2Adapter","tier":"l2","primary":true,"reconfigurable":false},{"index":1,"type_name":"S3L2Adapter","tier":"l2","primary":false,"reconfigurable":true}]}`,
		"/status":          `{}`,
	}))
	if err != nil || strings.Join(server.StorageTiers, ",") != "LocalDiskL2Adapter,S3L2Adapter" {
		t.Errorf("storage tiers %v, err %v", server, err)
	}
}

// TestFetchKVOffloadServerFailures: no version string is no server; a page that
// fails beside a good /version leaves a partial server and says which page.
func TestFetchKVOffloadServerFailures(t *testing.T) {
	for name, bodies := range map[string]map[string]string{
		"version not a string": {"/version": `{"version":"0.5.8"}`},
		"version empty":        {"/version": `""`},
		"no version page":      {},
		"version fails":        {"/version": "500"},
	} {
		if server, err := FetchKVOffloadServer(context.Background(), bodiesFrontend(t, bodies)); server != nil || err == nil {
			t.Errorf("%s: server %+v, err %v", name, server, err)
		}
	}
	server, err := FetchKVOffloadServer(context.Background(), bodiesFrontend(t, map[string]string{
		"/version": `"0.5.8"`, "/config": "500", "/config/adapters": `not json`, "/status": `{"chunk_size":256}`,
	}))
	if server == nil || server.Version != "0.5.8" || server.ChunkSizeTokens == nil || err == nil ||
		!strings.Contains(err.Error(), "/config") || !strings.Contains(err.Error(), "/config/adapters") {
		t.Errorf("partial: server %+v, err %v", server, err)
	}
}

// TestCaptureKVOffloadRoles: an upstream's LMCache connector says it was not
// read, since only the target names a frontend; a target whose connector is not
// LMCache's is not read from an LMCache frontend, and the snapshot says why.
func TestCaptureKVOffloadRoles(t *testing.T) {
	frontend, asked := lmcacheFrontend(t, "")
	adapter, err := AdapterFor(spec.TargetTypeVllm)
	if err != nil {
		t.Fatal(err)
	}
	result := &Result{}
	upstream := spec.Workload_2{Pods: []spec.Pod{{Containers: []spec.Container{{Args: []string{"--kv-transfer-config", `{"kv_connector":"LMCacheMPConnector"}`}}}}}}
	offload := kvOffload(context.Background(), upstream, TargetRef{Adapter: adapter}, spec.WorkloadRoleUpstream, "upstream 0", result)
	if offload == nil || offload.ServerAbsentReason == nil || *offload.ServerAbsentReason != kvOffloadUpstreamReason {
		t.Errorf("upstream: %+v", offload)
	}

	other := spec.Workload_2{Pods: []spec.Pod{{Containers: []spec.Container{{Args: []string{"--kv-transfer-config", `{"kv_connector":"NixlConnector"}`}}}}}}
	ref := TargetRef{Adapter: adapter, KVOffload: &Endpoint{Client: frontend.Client(), BaseURL: frontend.URL}}
	offload = kvOffload(context.Background(), other, ref, spec.WorkloadRoleTarget, "target", result)
	if offload == nil || offload.Type != spec.KvOffloadKindOther || offload.Server != nil || len(asked()) != 0 ||
		len(result.Problems) != 1 || !strings.Contains(result.Problems[0], "NixlConnector") {
		t.Errorf("other connector: %+v, asked %v, problems %v", offload, asked(), result.Problems)
	}
}

// TestKVOffloadIsCapturedFromTheConnector: a vLLM's captured knobs say whether
// it ran with LMCache, from the connector in its args, so a declared
// kv_offload is verified. Without args (a host target), an engine registered
// with the LMCache frontend says it did; a frontend with none, or the RunSpec
// naming one alone, captures nothing. Args that name no connector win over a
// registered engine.
func TestKVOffloadIsCapturedFromTheConnector(t *testing.T) {
	connected := &spec.TargetInfo{KvOffload: &spec.KvOffloadInfo{Type: spec.KvOffloadKindLmcache, Connector: &spec.KvConnector{Name: "LMCacheMPConnector"}}}
	// A frontend the RunSpec named, with no connector in the args: vLLM ran without it.
	named := &spec.TargetInfo{KvOffload: &spec.KvOffloadInfo{Type: spec.KvOffloadKindLmcache}}
	registered := &spec.TargetInfo{KvOffload: &spec.KvOffloadInfo{Type: spec.KvOffloadKindLmcache, Server: &spec.KvOffloadServer{
		Version: "0.5.8", Engines: []spec.KvOffloadEngine{{Model: "example/model-8b"}},
	}}}
	idle := &spec.TargetInfo{KvOffload: &spec.KvOffloadInfo{Type: spec.KvOffloadKindLmcache, Server: &spec.KvOffloadServer{Version: "0.5.8"}}}
	for name, testCase := range map[string]struct {
		info     *spec.TargetInfo
		withArgs bool
		want     any
	}{
		"connected": {connected, true, KVOffloadOn}, "named only": {named, true, KVOffloadOff}, "plain": {nil, true, KVOffloadOff},
		"registered, args without connector": {registered, true, KVOffloadOff},
		"host, connected":                    {connected, false, KVOffloadOn},
		"host, registered":                   {registered, false, KVOffloadOn},
		"host, no engine":                    {idle, false, nil},
		"host, named only":                   {named, false, nil},
	} {
		snapshot := vllmSnapshot(testCase.info)
		if !testCase.withArgs {
			snapshot.Workloads[0].Pods = nil
		}
		knobs, err := SnapshotKnobs(spec.TargetTypeVllm, snapshot)
		if err != nil || knobs[KnobKVOffload] != testCase.want {
			t.Errorf("%s: kv_offload %v (%v), want %v", name, knobs[KnobKVOffload], err, testCase.want)
		}
	}
}

// TestArgsWithoutAKnobStillSayNoConnector: a default deployment's args set no
// knob, yet they were read, so naming no connector means vLLM ran without one,
// when every container has args. A container with none (vLLM from its command
// or image default, which the snapshot does not keep) leaves it uncaptured, even
// beside a proxy with args; a host's launcher args are its one container. An
// LMCache server in a container of its own is not vLLM: its args neither stand
// in for vLLM's nor, missing (lmcache server as its command), hide them.
func TestArgsWithoutAKnobStillSayNoConnector(t *testing.T) {
	proxy := spec.Container{Name: "proxy", Args: []string{"--listen=:9100"}}
	sidecar := func(args ...string) spec.Container {
		return spec.Container{Name: "lmcache", Args: args, LmcacheServer: &spec.LmcacheServerProcess{Placement: spec.KvOffloadPlacementSidecar}}
	}
	for name, testCase := range map[string]struct {
		containers []spec.Container
		want       any
	}{
		"default args":             {[]spec.Container{{Args: []string{"m", "--port=8000"}}}, KVOffloadOff},
		"no args":                  {[]spec.Container{{}}, nil},
		"vllm without args, proxy": {[]spec.Container{{Name: "vllm"}, proxy}, nil},
		"all with args":            {[]spec.Container{{Name: "vllm", Args: []string{"m"}}, proxy}, KVOffloadOff},
		"vllm args, lmcache sidecar without args": {[]spec.Container{{Name: "vllm", Args: []string{"m"}}, sidecar()}, KVOffloadOff},
		"vllm without args, lmcache sidecar args": {[]spec.Container{{Name: "vllm"}, sidecar("server", "--port=65432")}, nil},
		"lmcache sidecar alone":                   {[]spec.Container{sidecar("server", "--port=65432")}, nil},
	} {
		snapshot := vllmSnapshot(nil)
		snapshot.Workloads[0].Pods[0].Containers = testCase.containers
		if knobs, err := SnapshotKnobs(spec.TargetTypeVllm, snapshot); err != nil || knobs[KnobKVOffload] != testCase.want {
			t.Errorf("%s: kv_offload %v (%v), want %v", name, knobs[KnobKVOffload], err, testCase.want)
		}
	}
}

// TestLauncherArgsSayNoConnector: a host's launcher args are its one container's.
func TestLauncherArgsSayNoConnector(t *testing.T) {
	snapshot := vllmSnapshot(nil)
	snapshot.Workloads[0].Pods = nil
	snapshot.Workloads[0].Launcher = &spec.LauncherServer{Args: []string{"m", "--port=8000"}}
	if knobs, _ := SnapshotKnobs(spec.TargetTypeVllm, snapshot); knobs[KnobKVOffload] != KVOffloadOff {
		t.Errorf("launcher args: kv_offload %v, want off", knobs[KnobKVOffload])
	}
}

func vllmSnapshot(info *spec.TargetInfo) *spec.TargetSnapshot {
	return &spec.TargetSnapshot{Workloads: []spec.Workload_2{{
		Role: spec.WorkloadRoleTarget, TargetInfo: info,
		Pods: []spec.Pod{{Containers: []spec.Container{{Args: []string{"m", "--max-num-seqs=64"}}}}},
	}}}
}

// TestLMCacheKnobsAreCapturedFromTheFrontendConfig: the knobs LMCache's /config
// reports are captured under their catalog names, the memory tier in LMCache's
// GB (2^30 bytes), even with no pod args to read, and so are the connector's
// options and kv_offload, since the connector was read. Neither a setting
// that is no knob (mp.transport) nor one LMCache changes after parsing
// (use_lazy) is.
func TestLMCacheKnobsAreCapturedFromTheFrontendConfig(t *testing.T) {
	server := &spec.KvOffloadServer{Version: "0.5.8", Config: spec.KvOffloadServerConfig{
		lmcacheL1SizeKey: 268435456.0, "mp.chunk_size": 256.0, "mp.transport": "zmq",
		"storage_manager.l1_manager_config.memory_config.use_lazy": true,
		"storage_manager.eviction_config.eviction_policy":          "LRU",
	}}
	connector := &spec.KvConnector{Name: lmcacheConnector, Options: spec.KvConnectorOptions{KnobLMCacheEagerPrefetch: true}}
	info := &spec.TargetInfo{KvOffload: &spec.KvOffloadInfo{Type: spec.KvOffloadKindLmcache, Connector: connector, Server: server}}
	snapshot := vllmSnapshot(info)
	snapshot.Workloads[0].Pods = nil // a server outside Kubernetes: only the frontend was read
	knobs, err := SnapshotKnobs(spec.TargetTypeVllm, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	want := Knobs{KnobKVOffload: KVOffloadOn, KnobLMCacheL1SizeGB: 0.25, KnobLMCacheChunkSize: 256.0, "lmcache.eviction_policy": "LRU", KnobLMCacheEagerPrefetch: true}
	if len(knobs) != len(want) {
		t.Fatalf("knobs %v, want %v", knobs, want)
	}
	for name, value := range want {
		if knobs[name] != value {
			t.Errorf("%s = %v, want %v", name, knobs[name], value)
		}
	}
}

// TestLMCacheBooleanConnectorSettingsNeedBooleans: LMCache reads a boolean
// connector setting with Python's bool(), so the string "false" runs as on. A
// boolean setting written as a string is not captured, so a declared one stays
// unverified rather than verified against a value the connector did not run.
func TestLMCacheBooleanConnectorSettingsNeedBooleans(t *testing.T) {
	for _, text := range []string{"false", "true"} {
		connector := &spec.KvConnector{Name: lmcacheConnector, Options: spec.KvConnectorOptions{
			KnobLMCacheEagerPrefetch: text, KnobLMCacheLazyOffloadPolicy: "FIFO",
		}}
		knobs := LMCacheKnobs(&spec.KvOffloadInfo{Type: spec.KvOffloadKindLmcache, Connector: connector})
		if _, captured := knobs[KnobLMCacheEagerPrefetch]; captured {
			t.Errorf("%q: eager prefetch captured as %v, want not captured", text, knobs[KnobLMCacheEagerPrefetch])
		}
		if knobs[KnobLMCacheLazyOffloadPolicy] != "FIFO" {
			t.Errorf("%q: knobs %v, want the policy captured", text, knobs)
		}
	}
}

// TestLMCacheMemoryTierReadsBackAsTyped: LMCache allocates int(G x 2^30) bytes,
// so the size read back from those bytes is the G that was typed.
func TestLMCacheMemoryTierReadsBackAsTyped(t *testing.T) {
	for _, gb := range []float64{0.25, 0.1, 1.1, 2.5, 19.5, 0.123456, 512} {
		bytes := float64(int64(gb * LMCacheSizeBytesPerGB)) // Python's int() truncates
		if got, _ := lmcacheConfigKnobValue(lmcacheL1SizeKey, bytes); got != gb {
			t.Errorf("%v GB as %v bytes reads back as %v", gb, bytes, got)
		}
	}
	if _, ok := lmcacheConfigKnobValue(lmcacheL1SizeKey, "big"); ok {
		t.Error("a size that is not a number was converted")
	}
}

// TestLMCacheConfigKnobsAreCatalogKnobs: every knob /config reports is one the
// LMCache catalog offers, and every field that reports one is copied into the
// snapshot.
func TestLMCacheConfigKnobsAreCatalogKnobs(t *testing.T) {
	catalog, err := LMCacheKnobCatalog()
	if err != nil {
		t.Fatal(err)
	}
	offered := map[string]bool{}
	for _, knob := range catalog.Knobs {
		offered[knob.Name] = true
	}
	for key, name := range lmcacheConfigKnobs {
		if !offered[name] {
			t.Errorf("/config field %s reports %s, which the LMCache catalog does not offer", key, name)
		}
		if !lmcacheConfigKeys[key] {
			t.Errorf("/config field %s reports a knob but is not copied", key)
		}
	}
}
