package target

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/servtuner/servtuner/bench/internal/spec"
)

// The KV connector a vLLM was started with (--kv-transfer-config), read from
// its container args into the snapshot's target_info.kv_offload.

const (
	kvTransferConfigFlag = "--kv-transfer-config"
	// lmcacheConnectorName marks LMCache's connectors; LMCacheConnectorV1 is the
	// legacy in-process one, which servtuner records but does not analyse.
	lmcacheConnectorName      = "LMCache"
	lmcacheInProcessConnector = "LMCacheConnectorV1"
	// LMCacheShippedModulePrefix is the kv_connector_module_path prefix of the
	// connector LMCache ships; without a module path vLLM loads its vendored copy.
	LMCacheShippedModulePrefix = "lmcache."
	// The connectors' lmcache.mp.host and lmcache.mp.port defaults.
	lmcacheConnectorDefaultHost = "tcp://localhost"
	lmcacheConnectorDefaultPort = "5555"
	// lmcacheTransportScheme is the scheme LMCache's own connector gives a host
	// without one (_ensure_transport_scheme); vLLM's vendored copy dials the host
	// as written.
	lmcacheTransportScheme = "tcp://"
	// KVOffloadNoFrontendReason is server_absent_reason when the RunSpec names no LMCache frontend.
	KVOffloadNoFrontendReason = "the RunSpec names no LMCache frontend (target.kv_offload)"
)

// kvConnectorOptionKeys are the lmcache.mp.* keys whose values are recorded as
// connector options: settings only, never where the server is, its auto-start
// arguments or anything secret.
var kvConnectorOptionKeys = map[string]bool{
	"lmcache.mp.mp_transfer_mode": true, "lmcache.mp.isolated_ipc": true, "lmcache.mp.lazy_offload": true,
	"lmcache.mp.lazy_offload_policy": true, "lmcache.mp.lazy_offload_threshold": true,
	"lmcache.mp.lazy_offload_select_count": true, "lmcache.mp.lazy_offload_horizon_steps": true,
	"lmcache.mp.lazy_offload_max_drain_per_step": true, "lmcache.mp.lazy_offload_max_deferral_seconds": true,
	"lmcache.mp.save_unfull_chunk": true, "lmcache.mp.save_decode_cache": true, "lmcache.mp.eager_prefetch": true,
	"lmcache.mp.nonblocking_lookup_status": true, "lmcache.mp.mq_timeout": true, "lmcache.mp.heartbeat_interval": true,
}

// kvTransferConfig is the part of vLLM's KV transfer config servtuner reads,
// from --kv-transfer-config or /server_info's vllm_config.kv_transfer_config.
type kvTransferConfig struct {
	Connector   string         `json:"kv_connector"`
	ModulePath  string         `json:"kv_connector_module_path"`
	Role        string         `json:"kv_role"`
	ExtraConfig map[string]any `json:"kv_connector_extra_config"`
}

// KVOffloadFromArgs reads a vLLM's --kv-transfer-config (as `--flag value` or
// `--flag=value`) into target_info.kv_offload, or nil when it has none or it is
// not JSON. The server part is the snapshot's to add (the LMCache adapter).
func KVOffloadFromArgs(args []string) *spec.KvOffloadInfo {
	raw, found := flagValue(args, []string{kvTransferConfigFlag})
	if !found {
		return nil
	}
	var config kvTransferConfig
	if json.Unmarshal([]byte(raw), &config) != nil {
		return nil
	}
	return kvOffloadFromConfig(config)
}

// kvOffloadFromServerInfo reads /server_info's vllm_config.kv_transfer_config,
// or nil when the server runs without a connector.
func kvOffloadFromServerInfo(configuration any) *spec.KvOffloadInfo {
	sections, _ := configuration.(map[string]any)
	section, ok := sections["kv_transfer_config"].(map[string]any)
	if !ok {
		return nil
	}
	encoded, err := json.Marshal(section)
	if err != nil {
		return nil
	}
	var config kvTransferConfig
	if json.Unmarshal(encoded, &config) != nil {
		return nil
	}
	return kvOffloadFromConfig(config)
}

func kvOffloadFromConfig(config kvTransferConfig) *spec.KvOffloadInfo {
	if config.Connector == "" {
		return nil
	}
	connector := spec.KvConnector{Name: config.Connector}
	if config.ModulePath != "" {
		connector.ModulePath = &config.ModulePath
	}
	if config.Role != "" {
		connector.Role = &config.Role
	}
	info := &spec.KvOffloadInfo{Type: spec.KvOffloadKindOther, Connector: &connector}
	switch {
	case config.Connector == lmcacheInProcessConnector:
		info.Type = spec.KvOffloadKindInProcess
	case strings.Contains(config.Connector, lmcacheConnectorName):
		info.Type = spec.KvOffloadKindLmcache
		if endpoint := connectorEndpoint(config.ExtraConfig, strings.HasPrefix(config.ModulePath, LMCacheShippedModulePrefix)); endpoint != "" {
			connector.Endpoint = &endpoint
		}
		options := map[string]spec.KnobValue{}
		for key, value := range config.ExtraConfig {
			if !kvConnectorOptionKeys[key] {
				continue
			}
			switch typed := value.(type) {
			case string, bool, float64:
				options[key] = typed
			}
		}
		if len(options) > 0 {
			connector.Options = options
		}
		reason := KVOffloadNoFrontendReason
		info.ServerAbsentReason = &reason
	}
	return info
}

// connectorEndpoint is where LMCache's connector reaches its server, as the
// connector works it out: lmcache.mp.server_urls (a list or a comma-separated
// string; LMCache's own connector only) when it names any, else
// lmcache.mp.host and lmcache.mp.port with their defaults. LMCache's connector
// gives a URL without a scheme tcp://. Empty when a setting has a type the
// connector could not use.
func connectorEndpoint(extra map[string]any, lmcacheShipped bool) string {
	scheme := func(url string) string {
		if lmcacheShipped && !strings.Contains(url, "://") {
			return lmcacheTransportScheme + url
		}
		return url
	}
	if lmcacheShipped {
		var urls []string
		switch configured := extra["lmcache.mp.server_urls"].(type) {
		case string:
			urls = strings.Split(configured, ",")
		case []any:
			for _, url := range configured {
				if text, ok := url.(string); ok {
					urls = append(urls, text)
				}
			}
		}
		var endpoints []string
		for _, url := range urls {
			if url = strings.TrimSpace(url); url != "" {
				endpoints = append(endpoints, scheme(url))
			}
		}
		if len(endpoints) > 0 {
			return strings.Join(endpoints, ",")
		}
	}
	host, port := lmcacheConnectorDefaultHost, lmcacheConnectorDefaultPort
	if value, ok := extra["lmcache.mp.host"]; ok {
		text, isText := value.(string)
		if !isText || text == "" {
			return ""
		}
		host = text
	}
	if value, ok := extra["lmcache.mp.port"]; ok {
		switch typed := value.(type) {
		case float64:
			port = strconv.FormatFloat(typed, 'f', -1, 64)
		case string:
			port = typed
		default:
			return ""
		}
	}
	return scheme(host + ":" + port)
}

// kvOffloadFromWorkload is the connector of the first target container that
// has one.
func kvOffloadFromWorkload(workload spec.Workload_2) *spec.KvOffloadInfo {
	for _, pod := range workload.Pods {
		for _, container := range pod.Containers {
			if info := KVOffloadFromArgs(container.Args); info != nil {
				return info
			}
		}
	}
	return nil
}
