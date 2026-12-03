package target

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/servtuner/servtuner/bench/internal/spec"
)

const testServerURL = "tcp://127.0.0.1:6555"

// TestRenderLMCacheServerArgs: server knobs become flags in name order, a
// false is the negative spelling, and each reads back as the knob it came from.
func TestRenderLMCacheServerArgs(t *testing.T) {
	knobs := Knobs{
		"lmcache.l1_size_gb": 20.0, "lmcache.chunk_size": 256.0, "lmcache.eviction_policy": "LRU",
		"lmcache.l1_use_lazy": false, "lmcache.isolated_ipc": true, "lmcache.mp.isolated_ipc": true,
	}
	rendered, err := RenderLMCache(knobs, testServerURL, false)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"--chunk-size=256", "--eviction-policy=LRU", "--isolated-ipc", "--l1-size-gb=20", "--no-l1-use-lazy"}
	if !slices.Equal(rendered.ServerArgs, want) {
		t.Fatalf("server args %q, want %q", rendered.ServerArgs, want)
	}
	// Read back through the same catalog: every knob's flag carries its value.
	catalog := lmcacheKnobsByName()
	for name, value := range knobs {
		if strings.HasPrefix(name, lmcacheConnectorPrefix) {
			continue
		}
		flag := catalog[name]
		raw, found := flagValue(rendered.ServerArgs, []string{flag.Flag})
		switch value {
		case true:
			found = slices.Contains(rendered.ServerArgs, flag.Flag)
		case false:
			found = slices.Contains(rendered.ServerArgs, flag.NegativeFlags[0])
		default:
			if number, isNumber := value.(float64); isNumber {
				found = found && raw == strconv.FormatFloat(number, 'f', -1, 64)
			} else {
				found = found && raw == value
			}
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

// TestRenderLMCacheConnectorReadsBack: the connector knobs and the server's URL
// land in one --kv-transfer-config for LMCache's own connector, which the vLLM
// adapter reads back as the same connector, endpoint and options.
func TestRenderLMCacheConnectorReadsBack(t *testing.T) {
	rendered, err := RenderLMCache(Knobs{KnobLMCacheLazyOffload: true, "lmcache.mp.mq_timeout": 30.0, "lmcache.mp.lazy_offload_policy": "FIFO"}, testServerURL, false)
	if err != nil {
		t.Fatal(err)
	}
	info := KVOffloadFromArgs(append([]string{"--model", "m"}, rendered.VLLMArgs...))
	if info == nil || info.Type != spec.KvOffloadKindLmcache || info.Connector.Name != lmcacheConnector ||
		*info.Connector.ModulePath != lmcacheConnectorModulePath || *info.Connector.Role != lmcacheConnectorRole || *info.Connector.Endpoint != testServerURL {
		t.Fatalf("read back %+v from %q", info, rendered.VLLMArgs)
	}
	for key, want := range map[string]spec.KnobValue{KnobLMCacheLazyOffload: true, "lmcache.mp.mq_timeout": 30.0, "lmcache.mp.lazy_offload_policy": "FIFO"} {
		if info.Connector.Options[key] != want {
			t.Errorf("option %s = %v, want %v", key, info.Connector.Options[key], want)
		}
	}
	if rendered.ServerArgs == nil || len(rendered.ServerArgs) != 0 {
		t.Errorf("no server knobs render no server args, got %q", rendered.ServerArgs)
	}
}

// TestRenderLMCacheSharedMemoryPool: a shared-memory pool turns lazy memory
// allocation off, and a knob asking for it is refused.
func TestRenderLMCacheSharedMemoryPool(t *testing.T) {
	rendered, err := RenderLMCache(Knobs{}, testServerURL, true)
	if err != nil || !slices.Equal(rendered.ServerArgs, []string{"--no-l1-use-lazy"}) {
		t.Errorf("pool: %q, %v", rendered.ServerArgs, err)
	}
	if _, err := RenderLMCache(Knobs{"lmcache.l1_use_lazy": true}, testServerURL, true); err == nil || !strings.Contains(err.Error(), "lazy allocation") {
		t.Errorf("lazy allocation with a pool: %v", err)
	}
}

// TestRenderLMCacheRefuses: every combination LMCache refuses and every knob it
// cannot spell is named, with the reason.
func TestRenderLMCacheRefuses(t *testing.T) {
	for name, testCase := range map[string]struct {
		knobs Knobs
		url   string
		want  string
	}{
		"lazy offload with partial chunks":         {Knobs{KnobLMCacheLazyOffload: true, KnobLMCacheSaveUnfullChunk: true}, testServerURL, "saving partial chunks with lazy offload"},
		"engine-driven against the default server": {Knobs{lmcacheConnectorMode: "engine_driven"}, testServerURL, "must be one the server accepts"},
		"auto against an engine-driven server":     {Knobs{lmcacheServerTransferModes: "engine_driven"}, testServerURL, "auto picks lmcache_driven"},
		"partial chunks with engine-driven":        {Knobs{KnobLMCacheSaveUnfullChunk: true, lmcacheConnectorMode: "engine_driven", lmcacheServerTransferModes: "auto"}, testServerURL, "only with lmcache_driven"},
		"isolated IPC on one side only":            {Knobs{lmcacheServerIsolatedIPC: true}, testServerURL, "isolated IPC must be the same"},
		"a vLLM knob":                              {Knobs{"vllm.max_num_seqs": 64.0}, testServerURL, "not an LMCache knob"},
		"a field servtuner owns":                   {Knobs{"lmcache.http_port": 8080.0}, testServerURL, "servtuner sets --http-port itself"},
		"where the server is":                      {Knobs{"lmcache.mp.host": "x"}, testServerURL, "servtuner sets it"},
		"an unknown server knob":                   {Knobs{"lmcache.nope": 1.0}, testServerURL, "not a known LMCache server knob"},
		"a choice it does not have":                {Knobs{"lmcache.mp.lazy_offload_policy": "LIFO"}, testServerURL, "not one of"},
		"a wrong type":                             {Knobs{KnobLMCacheLazyOffload: "yes"}, testServerURL, "a boolean"},
		"a fractional integer":                     {Knobs{"lmcache.mp.lazy_offload_threshold": 1.5}, testServerURL, "whole number"},
		"no server URL":                            {Knobs{}, "", "URL is required"},
	} {
		if _, err := RenderLMCache(testCase.knobs, testCase.url, false); err == nil || !strings.Contains(err.Error(), testCase.want) {
			t.Errorf("%s: %v, want %q", name, err, testCase.want)
		}
	}
	// A server that accepts both modes takes either.
	if _, err := RenderLMCache(Knobs{lmcacheConnectorMode: "engine_driven", lmcacheServerTransferModes: "auto"}, testServerURL, false); err != nil {
		t.Errorf("engine-driven against a server accepting both: %v", err)
	}
}
