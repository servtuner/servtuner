package analyze

import (
	"testing"
	"time"

	"github.com/servtuner/servtuner/bench/internal/analyze/input"
	"github.com/servtuner/servtuner/bench/internal/spec"
)

// TestReusedPool: shared prefixes together, or every conversation in progress
// at its last turn; nothing for a workload that reuses no KV cache.
func TestReusedPool(t *testing.T) {
	dataset := func(prefix *spec.SharedPrefix) *spec.Dataset {
		return &spec.Dataset{InputTokens: spec.TokenDistribution{Mean: 256}, OutputTokens: spec.TokenDistribution{Mean: 128}, SharedPrefix: prefix}
	}
	for name, testCase := range map[string]struct {
		workload spec.Workload
		reuse    spec.KvCacheFitReuse
		pool     float64
	}{
		"shared prefix": {spec.Workload{Dataset: dataset(&spec.SharedPrefix{Tokens: 1750, Groups: 48})}, spec.KvCacheFitReuseSharedPrefix, 84000},
		// 64 conversations of 6 turns repeat 5 x (256 + 128) tokens at their last turn.
		"conversation":   {spec.Workload{Dataset: dataset(nil), Conversation: &spec.Conversation{Turns: 6, Concurrent: 64}}, spec.KvCacheFitReuseConversation, 64 * 5 * 384},
		"one-turn chats": {spec.Workload{Dataset: dataset(nil), Conversation: &spec.Conversation{Turns: 1, Concurrent: 64}}, "", 0},
		"no reuse":       {spec.Workload{Dataset: dataset(nil)}, "", 0},
	} {
		if reuse, pool := reusedPool(testCase.workload); reuse != testCase.reuse || pool != testCase.pool {
			t.Errorf("%s: %q %v, want %q %v", name, reuse, pool, testCase.reuse, testCase.pool)
		}
	}
}

// TestMemoryTierCapacityTokens: the memory tier's bytes over the first engine
// that reports its KV bytes per token; nothing without either.
func TestMemoryTierCapacityTokens(t *testing.T) {
	perToken := 12288
	snapshot := func(server *spec.KvOffloadServer) *spec.TargetSnapshot {
		return &spec.TargetSnapshot{Workloads: []spec.Workload_2{{Role: spec.WorkloadRoleTarget, TargetInfo: &spec.TargetInfo{
			KvOffload: &spec.KvOffloadInfo{Type: spec.KvOffloadKindLmcache, Server: server},
		}}}}
	}
	tier := &spec.KvOffloadMemoryTier{CapacityBytes: 3 * 12288 * 1000}
	full := snapshot(&spec.KvOffloadServer{Version: "0.5.8", MemoryTier: tier, Engines: []spec.KvOffloadEngine{{Model: "a"}, {Model: "b", KvBytesPerToken: &perToken}}})
	if tokens, ok := memoryTierCapacityTokens(nil, full); !ok || tokens != 3000 {
		t.Errorf("tokens %v, ok %v; want 3000", tokens, ok)
	}
	for name, unsized := range map[string]*spec.TargetSnapshot{
		"no server":            snapshot(nil),
		"no memory tier":       snapshot(&spec.KvOffloadServer{Version: "0.5.8", Engines: []spec.KvOffloadEngine{{Model: "b", KvBytesPerToken: &perToken}}}),
		"no bytes per token":   snapshot(&spec.KvOffloadServer{Version: "0.5.8", MemoryTier: tier, Engines: []spec.KvOffloadEngine{{Model: "a"}}}),
		"no kv_offload at all": {Workloads: []spec.Workload_2{{Role: spec.WorkloadRoleTarget, TargetInfo: &spec.TargetInfo{}}}},
	} {
		if tokens, ok := memoryTierCapacityTokens(unsized); ok {
			t.Errorf("%s: %v tokens", name, tokens)
		}
	}
}

// TestStageTransfer: each direction is its histogram's sum over count inside
// the trimmed window; a direction with no transfer is left out, and a stage
// with none has no transfer at all.
func TestStageTransfer(t *testing.T) {
	loadsOnly := tokenSignals(map[input.Signal]float64{input.LMCacheLoadGBpsSum: 2 * 12, input.LMCacheLoadCount: 2, input.LMCacheStoreGBpsSum: 0, input.LMCacheStoreCount: 0}, 0)
	transfer, err := stageTransfer(loadsOnly, tokenStage, 5*time.Second, 10)
	if err != nil || transfer == nil || transfer.LoadMeanGbPerSecond == nil || *transfer.LoadMeanGbPerSecond != 12 || transfer.StoreMeanGbPerSecond != nil {
		t.Errorf("loads only: %+v, err %v", transfer, err)
	}
	for name, signals := range map[string]input.SignalSource{
		"no transfers":      tokenSignals(map[input.Signal]float64{input.LMCacheLoadGBpsSum: 0, input.LMCacheLoadCount: 0}, 0),
		"no lmcache series": input.NoSignals{},
	} {
		if transfer, err := stageTransfer(signals, tokenStage, 5*time.Second, 10); err != nil || transfer != nil {
			t.Errorf("%s: %+v, err %v", name, transfer, err)
		}
	}
}
