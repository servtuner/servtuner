package target

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/servtuner/servtuner/bench/internal/spec"
)

// The LMCache server's frontend, read into the snapshot's
// target_info.kv_offload.server when the RunSpec names it (target.kv_offload):
// /version, /config, /config/adapters and /status, as LMCache v0.5.8 serves
// them. /env is never read: it dumps the process environment, secrets included.

// lmcacheConfigKeys are the /config fields copied into server.config, by dotted
// path: settings servtuner can explain or tune. Nothing else is copied, since
// /config also holds paths, hosts, key files and storage adapter settings that
// can carry credentials.
var lmcacheConfigKeys = map[string]bool{
	"mp.chunk_size": true, "mp.max_workers": true, "mp.max_gpu_workers": true, "mp.max_cpu_workers": true,
	"mp.supported_transfer_mode": true, "mp.engine_type": true, "mp.hash_algorithm": true, "mp.isolated_ipc": true,
	"mp.transport": true,
	"storage_manager.l1_manager_config.memory_config.size_in_bytes": true,
	"storage_manager.l1_manager_config.memory_config.use_lazy":      true,
	"storage_manager.eviction_config.eviction_policy":               true,
	"storage_manager.eviction_config.trigger_watermark":             true,
	"storage_manager.eviction_config.eviction_ratio":                true,
	"storage_manager.store_policy":                                  true,
	"storage_manager.prefetch_policy":                               true,
	"storage_manager.prefetch_inflight_watermark":                   true,
}

// lmcacheDefaultTier is the tag of LMCache's single memory tier.
const lmcacheDefaultTier = "_default"

// FetchKVOffloadServer reads what an LMCache server reports about itself. Only
// /version is required; the other pages fill in what they can, and their
// failures are returned joined beside the partial result.
func FetchKVOffloadServer(ctx context.Context, endpoint Endpoint) (*spec.KvOffloadServer, error) {
	body, err := endpoint.get(ctx, "/version")
	if err != nil {
		return nil, err
	}
	var version string
	if json.Unmarshal(body, &version) != nil || version == "" {
		return nil, errors.New("GET /version: not a version string")
	}
	server := &spec.KvOffloadServer{Version: version}
	var problems []error
	if document, err := endpoint.getJSON(ctx, "/config"); err != nil {
		problems = append(problems, err)
	} else {
		readLMCacheConfig(document, server)
	}
	if document, err := endpoint.getJSON(ctx, "/config/adapters"); err != nil {
		problems = append(problems, err)
	} else {
		server.StorageTiers = adapterTypes(document)
	}
	if document, err := endpoint.getJSON(ctx, "/status"); err != nil {
		problems = append(problems, err)
	} else {
		readLMCacheStatus(document, server)
	}
	return server, errors.Join(problems...)
}

// readLMCacheConfig copies the allowlisted settings, flattened to dotted names,
// and the transfer mode and eviction policy fields.
func readLMCacheConfig(document any, server *spec.KvOffloadServer) {
	config := map[string]spec.KnobValue{}
	var walk func(prefix string, value any)
	walk = func(prefix string, value any) {
		switch typed := value.(type) {
		case map[string]any:
			for key, inner := range typed {
				name := key
				if prefix != "" {
					name = prefix + "." + key
				}
				walk(name, inner)
			}
		case string, bool, float64:
			if lmcacheConfigKeys[prefix] {
				config[prefix] = typed
			}
		}
	}
	walk("", document)
	if len(config) > 0 {
		server.Config = config
	}
	if mode, ok := config["mp.supported_transfer_mode"].(string); ok && mode != "" {
		server.TransferMode = &mode
	}
	if policy, ok := config["storage_manager.eviction_config.eviction_policy"].(string); ok && policy != "" {
		server.EvictionPolicy = &policy
	}
}

// adapterTypeField is the field of each /config/adapters entry that names the
// adapter's type: {"adapters": [{"index", "type_name", "tier", "primary",
// "reconfigurable"}]} in LMCache 0.5.8 (http_apis/config_api.py).
const adapterTypeField = "type_name"

// adapterTypes are the storage adapters' types, in order; never their settings.
func adapterTypes(document any) []string {
	response, _ := document.(map[string]any)
	adapters, _ := response["adapters"].([]any)
	var types []string
	for _, adapter := range adapters {
		fields, _ := adapter.(map[string]any)
		if name, ok := fields[adapterTypeField].(string); ok && name != "" {
			types = append(types, name)
		}
	}
	return types
}

// readLMCacheStatus takes the negotiated chunk size, the memory tier and the
// registered engines from /status.
func readLMCacheStatus(document any, server *spec.KvOffloadServer) {
	status, _ := document.(map[string]any)
	if chunk, ok := wholeJSONNumber(status["chunk_size"]); ok && chunk > 0 {
		server.ChunkSizeTokens = &chunk
	}
	storage, _ := status["storage_manager"].(map[string]any)
	managers, _ := storage["l1_managers"].(map[string]any)
	if tier, ok := managers[lmcacheDefaultTier].(map[string]any); ok {
		if capacity, ok := wholeJSONNumber(tier["memory_total_bytes"]); ok {
			memory := spec.KvOffloadMemoryTier{CapacityBytes: capacity}
			if used, ok := wholeJSONNumber(tier["memory_used_bytes"]); ok {
				memory.UsedBytes = &used
			}
			if backend, ok := tier["backend"].(string); ok && backend != "" {
				memory.Backend = &backend
			}
			server.MemoryTier = &memory
		}
	}
	contexts, _ := status["cache_context_meta"].(map[string]any)
	ids := make([]string, 0, len(contexts))
	for id := range contexts {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		meta, _ := contexts[id].(map[string]any)
		model, _ := meta["model_name"].(string)
		if model == "" {
			continue
		}
		engine := spec.KvOffloadEngine{Model: model}
		if ranks, ok := wholeJSONNumber(meta["world_size"]); ok && ranks > 0 {
			engine.WorldSize = &ranks
		}
		layout, _ := meta["kv_cache_layout"].(map[string]any)
		if bytes, ok := wholeJSONNumber(layout["cache_size_per_token"]); ok && bytes > 0 {
			engine.KvBytesPerToken = &bytes
		}
		if blocks, ok := wholeJSONNumber(layout["num_blocks"]); ok {
			engine.GpuBlocks = &blocks
		}
		groups, _ := layout["kernel_groups"].([]any)
		if len(groups) > 0 {
			group, _ := groups[0].(map[string]any)
			if tokens, ok := wholeJSONNumber(group["tokens_per_block"]); ok && tokens > 0 {
				engine.TokensPerBlock = &tokens
			}
		}
		server.Engines = append(server.Engines, engine)
	}
}

// wholeJSONNumber is a JSON number that is a whole number at least 0.
func wholeJSONNumber(value any) (int, bool) {
	number, ok := value.(float64)
	if !ok || number < 0 || number != float64(int(number)) {
		return 0, false
	}
	return int(number), true
}

// kvOffloadServerProblem is the server_absent_reason for a frontend that could
// not be read: the request's failure, which never quotes a response body.
func kvOffloadServerProblem(err error) string {
	return strings.TrimSpace(fmt.Sprintf("reading the LMCache frontend failed: %v", err))
}
