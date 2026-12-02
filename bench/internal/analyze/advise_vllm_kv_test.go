package analyze

import (
	"testing"

	"github.com/servtuner/servtuner/bench/internal/spec"
)

func vllmSnapshot(cacheConfig map[string]string, args ...string) *spec.TargetSnapshot {
	return &spec.TargetSnapshot{Workloads: []spec.Workload_2{{
		Role: spec.WorkloadRoleTarget, TargetType: spec.TargetTypeVllm,
		Pods:       []spec.Pod{{Containers: []spec.Container{{Name: "vllm", Args: args}}}},
		TargetInfo: &spec.TargetInfo{CacheConfig: cacheConfig},
	}}}
}

// TestKVCapacityAndConnectorFromTheSnapshot: the KV cache in tokens is
// num_gpu_blocks x block_size, from the first snapshot that has both, and a
// --kv-transfer-config argument in either form marks a KV connector.
func TestKVCapacityAndConnectorFromTheSnapshot(t *testing.T) {
	sized := vllmSnapshot(map[string]string{"num_gpu_blocks": "2304", "block_size": "16"}, "--model", "m")
	if tokens, ok := kvCapacityTokens(nil, sized); !ok || tokens != 36864 {
		t.Errorf("capacity %v %v, want 36864 tokens", tokens, ok)
	}
	if _, ok := kvCapacityTokens(vllmSnapshot(map[string]string{"block_size": "16"}), nil); ok {
		t.Error("a capacity without num_gpu_blocks")
	}
	if hasKVConnector(sized) {
		t.Error("a connector without --kv-transfer-config")
	}
	for _, args := range [][]string{{"--kv-transfer-config", `{"kv_connector":"LMCacheMPConnector"}`}, {`--kv-transfer-config={"kv_connector":"X"}`}} {
		if !hasKVConnector(vllmSnapshot(nil, args...)) {
			t.Errorf("args %q: no connector found", args)
		}
	}
	if !hasKVConnector(vllmSnapshot(nil, "--kv-offloading-size", "20")) {
		t.Error("vLLM's own offloading flag is offload too")
	}
	if !hasKVConnector(vllmSnapshot(map[string]string{"kv_offloading_size": "20.0"})) {
		t.Error("a kv_offloading_size label (no visible args: a vLLM outside Kubernetes) is offload too")
	}
	if hasKVConnector(vllmSnapshot(map[string]string{"kv_offloading_size": "None"})) {
		t.Error("kv_offloading_size None is no offload")
	}
	unsized := vllmSnapshot(map[string]string{"num_gpu_blocks": "None", "block_size": "16"})
	if tokens, ok := kvCapacityTokens(unsized, sized); !ok || tokens != 36864 {
		t.Errorf("num_gpu_blocks None in the pre snapshot falls through to the post one: %v %v", tokens, ok)
	}
	if pool := prefixPoolTokens(&spec.Dataset{SharedPrefix: &spec.SharedPrefix{Tokens: 1750, Groups: 48}}); pool != 84000 {
		t.Errorf("pool %v, want 84000", pool)
	}
}
