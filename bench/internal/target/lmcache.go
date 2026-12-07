package target

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/servtuner/servtuner/bench/internal/spec"
)

// The LMCache server's frontend, read into the snapshot's
// target_info.kv_offload.server when the RunSpec names it (target.kv_offload):
// /version, /config, /config/adapters and /status, as LMCache v0.5.8 serves
// them. /env is never read: it dumps the process environment, secrets included.

// LMCacheSizeBytesPerGB is LMCache's GB in a size: `lmcache server
// --l1-size-gb G` allocates int(G x 2^30) bytes, as do its other *_gb flags.
// Its throughput histograms count a GB as 1e9 bytes instead
// (analyze.LMCacheBytesPerGB); the two must not be mixed.
const LMCacheSizeBytesPerGB = 1 << 30

// lmcacheL1SizeKey is the /config field that holds the memory tier's size in
// bytes, set by --l1-size-gb.
const lmcacheL1SizeKey = "storage_manager.l1_manager_config.memory_config.size_in_bytes"

// lmcacheConfigKnobs are the /config fields that report the value of a knob in
// the LMCache catalog, by dotted path, with the knob each one reports: the one
// table that turns the snapshot's server.config into captured knobs
// (LMCacheKnobs). Each field is the value LMCache built from that flag
// alone (lmcache.v1.multiprocess.config, lmcache.v1.distributed.config and
// lmcache.v1.mp_observability.config at v0.5.8) and never changes afterwards, so
// a field that differs from a declared knob means the knob was not applied. The
// memory tier's size is the one field in another unit (bytes, converted back
// in lmcacheConfigKnobValue). The worker counts are the effective ones
// (--max-gpu-workers and --max-cpu-workers default to --max-workers), which
// equal a declared value.
//
// Left out because LMCache changes the field after parsing, so a run that
// applied the knob could still read back another value: use_lazy
// (--l1-use-lazy, turned off with hugepages and where memory cannot be pinned),
// store_policy and prefetch_policy (--l2-store-policy and --l2-prefetch-policy,
// rewritten when peer-to-peer writes are on), and init_size_in_bytes
// (--l1-init-size-gb, capped at the tier's size). Left out because another
// setting can turn it on: rocm_host_event_wait (an environment variable).
// Fields LMCache's --l1-manager JSON can override (eviction, the L1 TTLs and
// memory settings) stay: a declared knob the JSON overrode really was not
// applied, and servtuner never passes --l1-manager.
var lmcacheConfigKnobs = map[string]string{
	"mp.chunk_size":                        KnobLMCacheChunkSize,
	"mp.max_workers":                       "lmcache.max_workers",
	"mp.max_gpu_workers":                   "lmcache.max_gpu_workers",
	"mp.max_cpu_workers":                   "lmcache.max_cpu_workers",
	"mp.supported_transfer_mode":           "lmcache.supported_transfer_mode",
	"mp.engine_type":                       "lmcache.engine_type",
	"mp.hash_algorithm":                    "lmcache.hash_algorithm",
	"mp.isolated_ipc":                      "lmcache.isolated_ipc",
	"mp.separate_object_groups":            "lmcache.separate_object_groups",
	"mp.enable_segmented_prefix":           "lmcache.enable_segmented_prefix",
	"mp.enable_dedup_content_fingerprint":  "lmcache.enable_dedup_content_fingerprint",
	"mp.enable_dedup_content_kv":           "lmcache.enable_dedup_content_kv",
	"mp.enable_blend_reorder":              "lmcache.enable_blend_reorder",
	"mp.null_block_id":                     "lmcache.null_block_id",
	"mp.session_ttl_seconds":               "lmcache.session_ttl_seconds",
	"mp.kv_event_log_size":                 "lmcache.kv_event_log_size",
	"mp.worker_reap_timeout_seconds":       "lmcache.worker_reap_timeout_seconds",
	"mp.worker_registration_grace_seconds": "lmcache.worker_registration_grace_seconds",
	lmcacheL1SizeKey:                       KnobLMCacheL1SizeGB,
	"storage_manager.l1_manager_config.memory_config.align_bytes":   "lmcache.l1_align_bytes",
	"storage_manager.l1_manager_config.memory_config.use_hugepages": "lmcache.l1_use_hugepages",
	"storage_manager.l1_manager_config.memory_config.mlock":         "lmcache.l1_mlock",
	"storage_manager.l1_manager_config.write_ttl_seconds":           "lmcache.l1_write_ttl_seconds",
	"storage_manager.l1_manager_config.read_ttl_seconds":            "lmcache.l1_read_ttl_seconds",
	"storage_manager.eviction_config.eviction_policy":               "lmcache.eviction_policy",
	"storage_manager.eviction_config.trigger_watermark":             "lmcache.eviction_trigger_watermark",
	"storage_manager.eviction_config.eviction_ratio":                "lmcache.eviction_ratio",
	"storage_manager.prefetch_inflight_watermark":                   "lmcache.l2_prefetch_inflight_watermark",
	"storage_manager.periodic_notifier_interval_ms":                 "lmcache.periodic_notifier_interval_ms",
	"observability.metrics_sample_rate":                             "lmcache.metrics_sample_rate",
	"observability.extra_logging_enabled":                           "lmcache.enable_extra_logging",
	"observability.extra_logging_interval":                          "lmcache.extra_logging_interval",
	"observability.gc_monitor.enabled":                              "lmcache.enable_gc_monitor",
	"observability.gc_monitor.min_pause_ms":                         "lmcache.gc_monitor_min_pause_ms",
	"observability.gc_monitor.top_objects":                          "lmcache.gc_monitor_top_objects",
}

// lmcacheCopiedNotKnobs are /config fields copied into server.config that
// report no captured knob: mp.transport (a setting servtuner owns, kept to
// explain the server), and the fields LMCache changes after parsing (see
// lmcacheConfigKnobs), which the analyzer still reads for what the server runs
// (use_lazy decides whether there is a shared-memory pool).
var lmcacheCopiedNotKnobs = []string{
	"mp.transport",
	"storage_manager.l1_manager_config.memory_config.use_lazy",
	"storage_manager.store_policy",
	"storage_manager.prefetch_policy",
}

// lmcacheConfigKeys are the /config fields copied into server.config: the
// fields that report a knob and lmcacheCopiedNotKnobs. Nothing else is copied,
// since /config also holds paths, hosts, key files and storage adapter
// settings that can carry credentials.
var lmcacheConfigKeys = func() map[string]bool {
	keys := map[string]bool{}
	for _, key := range lmcacheCopiedNotKnobs {
		keys[key] = true
	}
	for key := range lmcacheConfigKnobs {
		keys[key] = true
	}
	return keys
}()

// CopiesLMCacheConfigKey reports whether the snapshot copies a /config field
// (by dotted path) into kv_offload.server.config.
func CopiesLMCacheConfigKey(key string) bool { return lmcacheConfigKeys[key] }

// lmcacheGBDecimals rounds a memory tier's size in GB read back from bytes.
// LMCache truncates G x 2^30 to whole bytes, so the bytes fall short of the
// size asked for by under one byte; a millionth of a GB (about 1 KiB) absorbs
// that and still tells apart any two sizes typed with six decimals or fewer.
// Coarser rounding would not: at 0.01 GB a declared 0.125 reads back as 0.13.
const lmcacheGBDecimals = 6

// LMCacheSizeGB is a memory tier of the given bytes in LMCache's GB (2^30
// bytes), as the size --l1-size-gb was given: the one conversion the knob
// check, the comparison and the memory-tier advisor share.
func LMCacheSizeGB(bytes float64) float64 {
	scale := math.Pow(10, lmcacheGBDecimals)
	return math.Round(bytes/LMCacheSizeBytesPerGB*scale) / scale
}

// LMCacheKnobs are the LMCache knobs a vLLM's kv_offload reports, under their
// catalog names and in the knobs' own units; nil when it reports none. The
// connector's options (from --kv-transfer-config) give the lmcache.mp.* knobs,
// each under its own key, as RenderLMCache writes them (a boolean setting only
// when it is a JSON boolean); the server's /config
// gives the knobs lmcacheConfigKnobs names. A knob neither reports is absent,
// so a declared one stays unverified.
func LMCacheKnobs(offload *spec.KvOffloadInfo) Knobs {
	if offload == nil {
		return nil
	}
	knobs := Knobs{}
	if offload.Connector != nil {
		for key, value := range offload.Connector.Options {
			setting, isKnob := lmcacheConnectorSettings[key]
			if !isKnob {
				continue
			}
			// LMCache reads a boolean setting with Python's bool(), so any
			// non-empty string, "false" included, turns it on: only a real
			// boolean says what the connector ran with.
			if _, isBool := value.(bool); setting.kind == spec.KnobKindBoolean && !isBool {
				continue
			}
			knobs[key] = value
		}
	}
	if offload.Server != nil {
		for key, value := range offload.Server.Config {
			name, isKnob := lmcacheConfigKnobs[key]
			if !isKnob {
				continue
			}
			if converted, ok := lmcacheConfigKnobValue(key, value); ok {
				knobs[name] = converted
			}
		}
	}
	if len(knobs) == 0 {
		return nil
	}
	return knobs
}

// lmcacheConfigKnobValue is a /config value in its knob's unit: the memory
// tier's bytes in LMCache's GB, every other value as it is.
func lmcacheConfigKnobValue(key string, value spec.KnobValue) (spec.KnobValue, bool) {
	if key != lmcacheL1SizeKey {
		return value, true
	}
	bytes, ok := value.(float64)
	if !ok || bytes <= 0 {
		return nil, false
	}
	return LMCacheSizeGB(bytes), true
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
			if CopiesLMCacheConfigKey(prefix) {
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
