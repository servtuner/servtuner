package target

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/servtuner/servtuner/bench/internal/spec"
)

const testServerURL = "tcp://127.0.0.1:6555"

// required are the server knobs LMCache will not start without, plus extra.
func required(extra Knobs) Knobs {
	knobs := Knobs{"lmcache.l1_size_gb": 20.0, "lmcache.eviction_policy": "LRU"}
	for name, value := range extra {
		knobs[name] = value
	}
	return knobs
}

// TestRenderLMCacheServerArgs: server knobs become flags in name order; a
// boolean false is its negative spelling, a switch false nothing; and each
// reads back through the catalog as the knob it came from.
func TestRenderLMCacheServerArgs(t *testing.T) {
	knobs := required(Knobs{
		"lmcache.chunk_size": 256.0, "lmcache.l1_use_lazy": false, "lmcache.isolated_ipc": true, "lmcache.mp.isolated_ipc": true,
		"lmcache.enable_gc_monitor": false, "lmcache.hash_algorithm": "blake3",
	})
	rendered, err := RenderLMCache(knobs, testServerURL, false)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"--chunk-size=256", "--eviction-policy=LRU", "--hash-algorithm=blake3", "--isolated-ipc", "--l1-size-gb=20", "--no-l1-use-lazy"}
	if !slices.Equal(rendered.ServerArgs, want) {
		t.Fatalf("server args %q, want %q", rendered.ServerArgs, want)
	}
	catalog := lmcacheKnobsByName()
	for name, value := range knobs {
		if strings.HasPrefix(name, lmcacheConnectorPrefix) {
			continue
		}
		flag := catalog[name]
		var found bool
		switch typed := value.(type) {
		case bool:
			switch {
			case typed:
				found = slices.Contains(rendered.ServerArgs, flag.Flag)
			case len(flag.NegativeFlags) > 0:
				found = slices.Contains(rendered.ServerArgs, flag.NegativeFlags[0])
			default: // a switch's false is its default, so nothing
				found = !slices.Contains(rendered.ServerArgs, flag.Flag)
			}
		case float64:
			raw, ok := flagValue(rendered.ServerArgs, []string{flag.Flag})
			found = ok && raw == strconv.FormatFloat(typed, 'f', -1, 64)
		case string:
			raw, ok := flagValue(rendered.ServerArgs, []string{flag.Flag})
			found = ok && raw == typed
		}
		if !found {
			t.Errorf("%s = %v does not read back from %q", name, value, rendered.ServerArgs)
		}
	}
	again, _ := RenderLMCache(knobs, testServerURL, false)
	if !slices.Equal(again.ServerArgs, rendered.ServerArgs) || !slices.Equal(again.VLLMArgs, rendered.VLLMArgs) {
		t.Error("the same knobs rendered differently")
	}
}

// TestRenderLMCacheConnectorReadsBack: every connector setting and the
// server's URL land in one --kv-transfer-config for LMCache's own connector,
// which the vLLM adapter reads back as the same connector, endpoint and
// options. The settings servtuner renders are the ones the adapter records.
func TestRenderLMCacheConnectorReadsBack(t *testing.T) {
	connector := Knobs{}
	for key, setting := range lmcacheConnectorSettings {
		if !kvConnectorOptionKeys[key] {
			t.Errorf("connector setting %s is rendered but the snapshot does not record it", key)
		}
		value := setting.fallback
		if number, isInt := value.(int); isInt {
			value = float64(number) // knobs arrive as JSON, where every number is a float64
		}
		connector[key] = value
	}
	for key := range kvConnectorOptionKeys {
		if _, known := lmcacheConnectorSettings[key]; !known {
			t.Errorf("the snapshot records %s, which is not a connector setting", key)
		}
	}
	connector[KnobLMCacheLazyOffload], connector[KnobLMCacheSaveUnfullChunk] = true, false // LMCache refuses both on
	knobs := required(connector)
	rendered, err := RenderLMCache(knobs, testServerURL, false)
	if err != nil {
		t.Fatal(err)
	}
	info := KVOffloadFromArgs(append([]string{"--model", "m"}, rendered.VLLMArgs...))
	if info == nil || info.Type != spec.KvOffloadKindLmcache || info.Connector.Name != lmcacheConnector ||
		*info.Connector.ModulePath != lmcacheConnectorModulePath || *info.Connector.Role != lmcacheConnectorRole || *info.Connector.Endpoint != testServerURL {
		t.Fatalf("read back %+v from %q", info, rendered.VLLMArgs)
	}
	for key, want := range connector {
		if got := info.Connector.Options[key]; got != want {
			t.Errorf("option %s = %v, want %v", key, info.Connector.Options[key], want)
		}
	}
}

// TestRenderLMCacheSharedMemoryPool: a pool for engine-driven transfer turns
// lazy allocation off; a pool the server cannot use, lazy allocation with one
// and hugepages with one are refused.
func TestRenderLMCacheSharedMemoryPool(t *testing.T) {
	engine := required(Knobs{lmcacheServerTransferModes: "auto"})
	rendered, err := RenderLMCache(engine, testServerURL, true)
	if err != nil || !slices.Contains(rendered.ServerArgs, "--no-l1-use-lazy") {
		t.Errorf("pool: %q, %v", rendered.ServerArgs, err)
	}
	for name, testCase := range map[string]struct {
		knobs Knobs
		want  string
	}{
		"lazy allocation":              {required(Knobs{lmcacheServerTransferModes: "auto", lmcacheServerLazyL1: true}), "silently drops the pool"},
		"a server only lmcache_driven": {required(nil), "the server accepts only lmcache_driven"},
		"hugepages":                    {required(Knobs{lmcacheServerTransferModes: "auto", lmcacheServerHugepages: true}), "hugepages with a shared-memory pool"},
	} {
		if _, err := RenderLMCache(testCase.knobs, testServerURL, true); err == nil || !strings.Contains(err.Error(), testCase.want) {
			t.Errorf("%s: %v, want %q", name, err, testCase.want)
		}
	}
}

// TestRenderLMCacheRefuses: every combination LMCache refuses and every value
// or knob it cannot take is named, with the reason.
func TestRenderLMCacheRefuses(t *testing.T) {
	for name, testCase := range map[string]struct {
		knobs Knobs
		url   string
		want  string
	}{
		"lazy offload with partial chunks":         {required(Knobs{KnobLMCacheLazyOffload: true, KnobLMCacheSaveUnfullChunk: true}), testServerURL, "saving partial chunks with lazy offload"},
		"engine-driven against the default server": {required(Knobs{lmcacheConnectorMode: "engine_driven"}), testServerURL, "must be one the server accepts"},
		"auto against an engine-driven server":     {required(Knobs{lmcacheServerTransferModes: "engine_driven"}), testServerURL, "auto picks lmcache_driven"},
		"partial chunks with engine-driven":        {required(Knobs{KnobLMCacheSaveUnfullChunk: true, lmcacheConnectorMode: "engine_driven", lmcacheServerTransferModes: "auto"}), testServerURL, "only with lmcache_driven"},
		"isolated IPC on one side only":            {required(Knobs{lmcacheServerIsolatedIPC: true}), testServerURL, "isolated IPC must be the same"},
		"blend with engine-driven":                 {required(Knobs{lmcacheServerEngine: "blend", lmcacheServerTransferModes: "engine_driven", lmcacheConnectorMode: "engine_driven"}), testServerURL, "blend engine needs lmcache_driven"},
		"locking memory on CUDA":                   {required(Knobs{lmcacheServerMlock: true}), testServerURL, "ROCm only"},
		"no memory tier size":                      {Knobs{"lmcache.eviction_policy": "LRU"}, testServerURL, "lmcache.l1_size_gb\" is required"},
		"no eviction policy":                       {Knobs{"lmcache.l1_size_gb": 20.0}, testServerURL, "lmcache.eviction_policy\" is required"},
		"a server choice it does not have":         {required(Knobs{"lmcache.eviction_policy": "bogus"}), testServerURL, "not one of LRU"},
		"text with whitespace":                     {required(Knobs{"lmcache.hash_algorithm": "a b"}), testServerURL, "whitespace"},
		"a chunk of no tokens":                     {required(Knobs{"lmcache.chunk_size": 0.0}), testServerURL, "at least one token"},
		"an eviction ratio above 1":                {required(Knobs{"lmcache.eviction_ratio": 7.0}), testServerURL, "at most 1"},
		"a negative number":                        {required(Knobs{"lmcache.max_workers": -1.0}), testServerURL, "out of range"},
		"a huge number":                            {required(Knobs{"lmcache.l1_size_gb": 1e300}), testServerURL, "out of range"},
		"a reap timeout under the floor":           {required(Knobs{"lmcache.worker_reap_timeout_seconds": 10.0}), testServerURL, "floor"},
		"a negative connector count":               {required(Knobs{"lmcache.mp.lazy_offload_select_count": -3.0}), testServerURL, "out of range"},
		"a vLLM knob":                              {required(Knobs{"vllm.max_num_seqs": 64.0}), testServerURL, "not an LMCache knob"},
		"a field servtuner owns":                   {required(Knobs{"lmcache.http_port": 8080.0}), testServerURL, "servtuner sets --http-port itself"},
		"where the server is":                      {required(Knobs{"lmcache.mp.host": "x"}), testServerURL, "servtuner sets it"},
		"an unknown server knob":                   {required(Knobs{"lmcache.nope": 1.0}), testServerURL, "not a known LMCache server knob"},
		"a connector choice it does not have":      {required(Knobs{KnobLMCacheLazyOffloadPolicy: "LIFO"}), testServerURL, "not one of"},
		"a wrong type":                             {required(Knobs{KnobLMCacheLazyOffload: "yes"}), testServerURL, "a boolean"},
		"a fractional integer":                     {required(Knobs{"lmcache.mp.lazy_offload_threshold": 1.5}), testServerURL, "whole number"},
		"no server URL":                            {required(nil), "", "must be one tcp://host:port"},
		"several servers":                          {required(nil), "tcp://a:1,tcp://b:2", "no comma"},
		"whitespace for a URL":                     {required(nil), " ", "must be one tcp://host:port"},
	} {
		if _, err := RenderLMCache(testCase.knobs, testCase.url, false); err == nil || !strings.Contains(err.Error(), testCase.want) {
			t.Errorf("%s: %v, want %q", name, err, testCase.want)
		}
	}
	// A server that accepts both modes takes either; a host:port needs no scheme.
	if _, err := RenderLMCache(required(Knobs{lmcacheConnectorMode: "engine_driven", lmcacheServerTransferModes: "auto"}), "127.0.0.1:6555", false); err != nil {
		t.Errorf("engine-driven against a server accepting both: %v", err)
	}
}

// TestRenderLMCacheProblemsInOrder: the same bad knobs give the same message.
func TestRenderLMCacheProblemsInOrder(t *testing.T) {
	bad := Knobs{"lmcache.nope": 1.0, "lmcache.alsonope": 1.0, "lmcache.mp.nope": 1.0, "vllm.x": 1.0, "lmcache.chunk_size": -1.0}
	_, first := RenderLMCache(bad, testServerURL, false)
	for range 10 {
		if _, again := RenderLMCache(bad, testServerURL, false); again.Error() != first.Error() {
			t.Fatalf("problems in another order:\n%v\n%v", first, again)
		}
	}
}
