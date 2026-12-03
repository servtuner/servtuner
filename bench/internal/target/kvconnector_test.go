package target

import (
	"encoding/json"
	"testing"

	"github.com/servtuner/servtuner/bench/internal/spec"
)

// TestKVOffloadFromArgs: LMCache's connector, the legacy in-process one and
// another connector, in both flag spellings; only setting keys become options,
// and the endpoint takes the connector's defaults.
func TestKVOffloadFromArgs(t *testing.T) {
	lmcache := `{"kv_connector":"LMCacheMPConnector","kv_connector_module_path":"lmcache.integration.vllm.lmcache_mp_connector","kv_role":"kv_both",` +
		`"kv_connector_extra_config":{"lmcache.mp.host":"127.0.0.1","lmcache.mp.port":6555,"lmcache.mp.lazy_offload":true,"lmcache.mp.autostart.server_args":"--secret x"}}`
	info := KVOffloadFromArgs([]string{"--model", "m", "--kv-transfer-config", lmcache})
	if info == nil || info.Type != spec.KvOffloadKindLmcache || info.Connector.Name != "LMCacheMPConnector" ||
		*info.Connector.ModulePath != "lmcache.integration.vllm.lmcache_mp_connector" || *info.Connector.Role != "kv_both" ||
		*info.Connector.Endpoint != "tcp://127.0.0.1:6555" || info.ServerAbsentReason == nil {
		encoded, _ := json.Marshal(info)
		t.Fatalf("LMCache: %s", encoded)
	}
	if len(info.Connector.Options) != 1 || info.Connector.Options["lmcache.mp.lazy_offload"] != true {
		t.Errorf("options %v, want only lazy_offload (no auto-start arguments)", info.Connector.Options)
	}
	defaults := KVOffloadFromArgs([]string{`--kv-transfer-config={"kv_connector":"LMCacheMPConnector","kv_role":"kv_both"}`})
	if defaults == nil || *defaults.Connector.Endpoint != "tcp://localhost:5555" || defaults.Connector.ModulePath != nil {
		t.Errorf("defaults: %+v", defaults)
	}
	if legacy := KVOffloadFromArgs([]string{"--kv-transfer-config", `{"kv_connector":"LMCacheConnectorV1","kv_role":"kv_both"}`}); legacy == nil || legacy.Type != spec.KvOffloadKindInProcess {
		t.Errorf("legacy: %+v", legacy)
	}
	if other := KVOffloadFromArgs([]string{"--kv-transfer-config", `{"kv_connector":"NixlConnector","kv_role":"kv_both"}`}); other == nil || other.Type != spec.KvOffloadKindOther || other.ServerAbsentReason != nil {
		t.Errorf("other: %+v", other)
	}
	for _, args := range [][]string{{"--model", "m"}, {"--kv-transfer-config", "{not json"}, {"--kv-transfer-config"}} {
		if info := KVOffloadFromArgs(args); info != nil {
			t.Errorf("%q: %+v, want none", args, info)
		}
	}
}

// TestKVOffloadInfoIsSchemaValid: what KVOffloadFromArgs writes passes the
// snapshot schema inside a workload.
func TestKVOffloadInfoIsSchemaValid(t *testing.T) {
	info := KVOffloadFromArgs([]string{"--kv-transfer-config", `{"kv_connector":"LMCacheMPConnector","kv_role":"kv_both","kv_connector_extra_config":{"lmcache.mp.mq_timeout":30}}`})
	snapshot := spec.TargetSnapshot{Phase: spec.SnapshotPhasePre, CapturedAt: "2026-12-02T00:00:00Z", Workloads: []spec.Workload_2{{
		Role: spec.WorkloadRoleTarget, TargetType: spec.TargetTypeVllm, Pods: []spec.Pod{},
		TargetInfo: &spec.TargetInfo{KvOffload: info},
	}}}
	document, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := spec.Validate("target-snapshot", document); err != nil {
		t.Fatalf("%v\n%s", err, document)
	}
}

// TestConnectorEndpoint: where each connector dials, as it works it out.
// LMCache's own connector (module path lmcache.*) reads server_urls and gives
// a bare URL tcp://; vLLM's vendored copy dials host:port as written. A setting
// of a type the connector cannot use leaves the endpoint out rather than
// recording a wrong one.
func TestConnectorEndpoint(t *testing.T) {
	for name, testCase := range map[string]struct {
		extra   map[string]any
		shipped bool
		want    string
	}{
		"defaults":                   {map[string]any{}, false, "tcp://localhost:5555"},
		"shipped, bare host":         {map[string]any{"lmcache.mp.host": "10.0.0.1", "lmcache.mp.port": float64(6555)}, true, "tcp://10.0.0.1:6555"},
		"vendored, bare host":        {map[string]any{"lmcache.mp.host": "10.0.0.1", "lmcache.mp.port": "6555"}, false, "10.0.0.1:6555"},
		"shipped, server_urls list":  {map[string]any{"lmcache.mp.server_urls": []any{" tcp://a:1 ", "", "b:2"}}, true, "tcp://a:1,tcp://b:2"},
		"shipped, server_urls text":  {map[string]any{"lmcache.mp.server_urls": "tcp://a:1, b:2,"}, true, "tcp://a:1,tcp://b:2"},
		"shipped, empty server_urls": {map[string]any{"lmcache.mp.server_urls": []any{}, "lmcache.mp.port": float64(7000)}, true, "tcp://localhost:7000"},
		"vendored ignores urls":      {map[string]any{"lmcache.mp.server_urls": "tcp://a:1"}, false, "tcp://localhost:5555"},
		"null host":                  {map[string]any{"lmcache.mp.host": nil}, true, ""},
		"object port":                {map[string]any{"lmcache.mp.port": map[string]any{}}, true, ""},
	} {
		if got := connectorEndpoint(testCase.extra, testCase.shipped); got != testCase.want {
			t.Errorf("%s: %q, want %q", name, got, testCase.want)
		}
	}
	info := KVOffloadFromArgs([]string{"--kv-transfer-config", `{"kv_connector":"LMCacheMPConnector","kv_connector_extra_config":{"lmcache.mp.host":null}}`})
	if info == nil || info.Connector.Endpoint != nil {
		t.Errorf("an unusable host leaves the endpoint out: %+v", info)
	}
}

// TestKVOffloadFromServerInfo: a server outside Kubernetes in dev mode reports
// its connector in /server_info's vllm_config.
func TestKVOffloadFromServerInfo(t *testing.T) {
	configuration := map[string]any{"kv_transfer_config": map[string]any{
		"kv_connector": "LMCacheMPConnector", "kv_role": "kv_both", "kv_connector_module_path": "lmcache.integration.vllm.lmcache_mp_connector",
		"kv_connector_extra_config": map[string]any{"lmcache.mp.port": float64(6555), "lmcache.mp.lazy_offload": true},
	}}
	info := kvOffloadFromServerInfo(configuration)
	if info == nil || info.Type != spec.KvOffloadKindLmcache || *info.Connector.Endpoint != "tcp://localhost:6555" || info.Connector.Options["lmcache.mp.lazy_offload"] != true {
		t.Errorf("from /server_info: %+v", info)
	}
	for _, none := range []any{nil, map[string]any{}, map[string]any{"kv_transfer_config": nil}, map[string]any{"kv_transfer_config": map[string]any{"kv_role": "kv_both"}}} {
		if info := kvOffloadFromServerInfo(none); info != nil {
			t.Errorf("%v: %+v, want none", none, info)
		}
	}
}
