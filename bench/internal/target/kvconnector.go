package target

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/servtuner/servtuner/bench/internal/spec"
)

// The KV connector a vLLM was started with (--kv-transfer-config), read from
// its container args into the snapshot's target_info.kv_offload.

const (
	kvTransferConfigFlag = "--kv-transfer-config"
	// lmcacheConnectorName marks LMCache's connectors; LMCacheConnectorV1 is the
	// legacy in-process one, which servtuner records but does not analyse.
	lmcacheConnectorName       = "LMCache"
	lmcacheInProcessConnector  = "LMCacheConnectorV1"
	lmcacheConnectorDefaultURL = "tcp://localhost:5555" // the connector's lmcache.mp.host and lmcache.mp.port defaults
	// KVOffloadNoFrontendReason is server_absent_reason when the RunSpec names no LMCache frontend.
	KVOffloadNoFrontendReason = "the RunSpec names no LMCache frontend (target.kv_offload)"
)

// kvConnectorOptionKeys are the lmcache.mp.* keys recorded as connector
// options: settings only, never where the server is or anything secret.
var kvConnectorOptionKeys = map[string]bool{
	"lmcache.mp.mp_transfer_mode": true, "lmcache.mp.isolated_ipc": true, "lmcache.mp.lazy_offload": true,
	"lmcache.mp.lazy_offload_policy": true, "lmcache.mp.lazy_offload_threshold": true,
	"lmcache.mp.lazy_offload_select_count": true, "lmcache.mp.lazy_offload_horizon_steps": true,
	"lmcache.mp.lazy_offload_max_drain_per_step": true, "lmcache.mp.lazy_offload_max_deferral_seconds": true,
	"lmcache.mp.save_unfull_chunk": true, "lmcache.mp.save_decode_cache": true, "lmcache.mp.eager_prefetch": true,
	"lmcache.mp.nonblocking_lookup_status": true, "lmcache.mp.mq_timeout": true, "lmcache.mp.heartbeat_interval": true,
}

// KVOffloadFromArgs reads a vLLM's --kv-transfer-config (as `--flag value` or
// `--flag=value`) into target_info.kv_offload, or nil when it has none or it is
// not JSON. The server part is the snapshot's to add (the LMCache adapter).
func KVOffloadFromArgs(args []string) *spec.KvOffloadInfo {
	raw, found := "", false
	for i, argument := range args {
		if argument == kvTransferConfigFlag && i+1 < len(args) {
			raw, found = args[i+1], true
		} else if value, ok := strings.CutPrefix(argument, kvTransferConfigFlag+"="); ok {
			raw, found = value, true
		}
	}
	if !found {
		return nil
	}
	var config struct {
		Connector   string         `json:"kv_connector"`
		ModulePath  string         `json:"kv_connector_module_path"`
		Role        string         `json:"kv_role"`
		ExtraConfig map[string]any `json:"kv_connector_extra_config"`
	}
	if json.Unmarshal([]byte(raw), &config) != nil || config.Connector == "" {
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
		endpoint := connectorEndpoint(config.ExtraConfig)
		connector.Endpoint = &endpoint
		options := map[string]spec.KnobValue{}
		for key, value := range config.ExtraConfig {
			if !kvConnectorOptionKeys[key] {
				continue
			}
			switch typed := value.(type) {
			case string, bool, float64:
				options[key] = typed
			case []any:
				parts := make([]string, len(typed))
				for i, part := range typed {
					parts[i] = fmt.Sprint(part)
				}
				options[key] = strings.Join(parts, ",")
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

// connectorEndpoint is where LMCache's connector reaches its server:
// lmcache.mp.server_urls when set, else lmcache.mp.host and lmcache.mp.port
// with their defaults, with the tcp:// scheme a bare host is given.
func connectorEndpoint(extra map[string]any) string {
	switch urls := extra["lmcache.mp.server_urls"].(type) {
	case string:
		if urls != "" {
			return urls
		}
	case []any:
		parts := make([]string, len(urls))
		for i, url := range urls {
			parts[i] = fmt.Sprint(url)
		}
		return strings.Join(parts, ",")
	}
	host, port := "tcp://localhost", "5555"
	if value, ok := extra["lmcache.mp.host"]; ok {
		host = fmt.Sprint(value)
	}
	if value, ok := extra["lmcache.mp.port"]; ok {
		if number, isNumber := value.(float64); isNumber {
			port = fmt.Sprintf("%d", int(number))
		} else {
			port = fmt.Sprint(value)
		}
	}
	if !strings.Contains(host, "://") {
		host = "tcp://" + host
	}
	if host == "tcp://localhost" && port == "5555" {
		return lmcacheConnectorDefaultURL
	}
	return host + ":" + port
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
