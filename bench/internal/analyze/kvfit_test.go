package analyze

import (
	"testing"
	"time"

	"github.com/servtuner/servtuner/bench/internal/analyze/input"
	"github.com/servtuner/servtuner/bench/internal/spec"
)

// TestReusedPool: shared prefixes together, or the most the conversations in
// progress have sent and will resend at once, by how their slots line up;
// nothing for a workload that reuses no KV cache.
func TestReusedPool(t *testing.T) {
	const staggered, aligned = spec.WorkloadInfoConversationLayoutStaggered, spec.WorkloadInfoConversationLayoutAligned
	dataset := func(prefix *spec.SharedPrefix, out float64) *spec.Dataset {
		return &spec.Dataset{InputTokens: spec.TokenDistribution{Mean: 256}, OutputTokens: spec.TokenDistribution{Mean: out}, SharedPrefix: prefix}
	}
	sixTurns := &spec.Conversation{Turns: 6, Concurrent: 64}
	for name, testCase := range map[string]struct {
		workload spec.Workload
		layout   spec.WorkloadInfoConversationLayout
		reuse    spec.KvCacheFitReuse
		pool     float64
	}{
		"shared prefix":            {spec.Workload{Dataset: dataset(&spec.SharedPrefix{Tokens: 1750, Groups: 48}, 128)}, "", spec.KvCacheFitReuseSharedPrefix, 84000},
		"shared prefix, staggered": {spec.Workload{Dataset: dataset(&spec.SharedPrefix{Tokens: 1750, Groups: 48}, 128)}, staggered, spec.KvCacheFitReuseSharedPrefix, 84000},
		// Aligned, at their last turn, 64 conversations of 6 turns resend 5
		// user messages of 256 tokens and 4 replies of 128; the 5th reply is
		// new. A bundle that recorded no layout was aligned.
		"conversation, aligned":      {spec.Workload{Dataset: dataset(nil, 128), Conversation: sixTurns}, aligned, spec.KvCacheFitReuseConversation, 64 * (5*256 + 4*128)},
		"conversation, unrecorded":   {spec.Workload{Dataset: dataset(nil, 128), Conversation: sixTurns}, "", spec.KvCacheFitReuseConversation, 64 * (5*256 + 4*128)},
		"chat-multiturn, aligned":    {spec.Workload{Dataset: dataset(nil, 256), Conversation: sixTurns}, aligned, spec.KvCacheFitReuseConversation, 147456},
		"chat-multiturn, unrecorded": {spec.Workload{Dataset: dataset(nil, 256), Conversation: sixTurns}, "", spec.KvCacheFitReuseConversation, 147456},
		// Two turns reuse only the first user message; a spec built in Go takes the default 64.
		"two turns, default concurrent": {spec.Workload{Dataset: dataset(nil, 128), Conversation: &spec.Conversation{Turns: 2}}, "", spec.KvCacheFitReuseConversation, 64 * 256},
		// Staggered, half the slots are at turn 0 and keep its user message;
		// the other half are at their last turn and keep nothing.
		"two turns, staggered": {spec.Workload{Dataset: dataset(nil, 128), Conversation: &spec.Conversation{Turns: 2}}, staggered, spec.KvCacheFitReuseConversation, 64 * 256 / 2},
		"one-turn chats":       {spec.Workload{Dataset: dataset(nil, 128), Conversation: &spec.Conversation{Turns: 1, Concurrent: 64}}, staggered, "", 0},
		"no reuse":             {spec.Workload{Dataset: dataset(nil, 128)}, "", "", 0},
	} {
		if reuse, pool := reusedPool(testCase.workload, testCase.layout); reuse != testCase.reuse || pool != testCase.pool {
			t.Errorf("%s: %q %v, want %q %v", name, reuse, pool, testCase.reuse, testCase.pool)
		}
	}
	// chat-multiturn staggered: a slot after turn k keeps (2k + 1) x 256
	// tokens, nothing after turn 5. 64 slots over 6 offsets put 11 at offsets
	// 0 to 3 and 10 at 4 and 5; the fullest round has the 4 extra slots at
	// turns 1 to 4: 10 x 6400 + 768 + 1280 + 1792 + 2304.
	if reuse, pool := reusedPool(spec.Workload{Dataset: dataset(nil, 256), Conversation: sixTurns}, staggered); reuse != spec.KvCacheFitReuseConversation || pool != 70144 {
		t.Errorf("chat-multiturn, staggered: %q %v, want 70144", reuse, pool)
	}
	// Fewer slots than turns: slots 0 and 1 peak together just after turns 3
	// and 4, 9 user messages and 7 replies, not the mean over the turns.
	if _, pool := reusedPool(spec.Workload{Dataset: dataset(nil, 128), Conversation: &spec.Conversation{Turns: 6, Concurrent: 2}}, staggered); pool != 9*256+7*128 {
		t.Errorf("two slots over six turns, staggered: %v, want %v", pool, 9*256+7*128)
	}
}

// TestMemoryTierCapacityTokens: the memory tier's bytes up to its eviction
// watermark over the KV bytes per token of the engine serving the run's model,
// or the size every engine agrees on; nothing without either.
func TestMemoryTierCapacityTokens(t *testing.T) {
	small, large, two := 12288, 24576, 2
	snapshot := func(server *spec.KvOffloadServer) *spec.TargetSnapshot {
		return &spec.TargetSnapshot{Workloads: []spec.Workload_2{{Role: spec.WorkloadRoleTarget, TargetInfo: &spec.TargetInfo{
			KvOffload: &spec.KvOffloadInfo{Type: spec.KvOffloadKindLmcache, Server: server},
		}}}}
	}
	tier := &spec.KvOffloadMemoryTier{CapacityBytes: 12288 * 1000}
	server := func(config map[string]spec.KnobValue, engines ...spec.KvOffloadEngine) *spec.TargetSnapshot {
		return snapshot(&spec.KvOffloadServer{Version: "0.5.8", MemoryTier: tier, Config: config, Engines: engines})
	}
	for name, testCase := range map[string]struct {
		snapshot *spec.TargetSnapshot
		want     float64
	}{
		// 1000 tokens of capacity; eviction starts at 0.8 of it by default.
		"default watermark":    {server(nil, spec.KvOffloadEngine{Model: "m", KvBytesPerToken: &small}), 800},
		"configured watermark": {server(map[string]spec.KnobValue{LMCacheWatermarkKey: 0.5}, spec.KvOffloadEngine{Model: "m", KvBytesPerToken: &small}), 500},
		"the run's model wins": {server(nil, spec.KvOffloadEngine{Model: "other", KvBytesPerToken: &large}, spec.KvOffloadEngine{Model: "m", KvBytesPerToken: &small}), 800},
		"engines that agree":   {server(nil, spec.KvOffloadEngine{Model: "a", KvBytesPerToken: &large}, spec.KvOffloadEngine{Model: "b", KvBytesPerToken: &large}), 400},
		// Two tensor parallel ranks each store their share of every token in the one tier.
		"tensor parallel": {server(nil, spec.KvOffloadEngine{Model: "m", KvBytesPerToken: &small, WorldSize: &two}), 400},
	} {
		if tokens, ok := memoryTierCapacityTokens("m", nil, testCase.snapshot); !ok || tokens != testCase.want {
			t.Errorf("%s: tokens %v, ok %v; want %v", name, tokens, ok, testCase.want)
		}
	}
	for name, unsized := range map[string]*spec.TargetSnapshot{
		"no server":                  snapshot(nil),
		"no memory tier":             snapshot(&spec.KvOffloadServer{Version: "0.5.8", Engines: []spec.KvOffloadEngine{{Model: "m", KvBytesPerToken: &small}}}),
		"no bytes per token":         server(nil, spec.KvOffloadEngine{Model: "m"}),
		"other models that disagree": server(nil, spec.KvOffloadEngine{Model: "a", KvBytesPerToken: &small}, spec.KvOffloadEngine{Model: "b", KvBytesPerToken: &large}),
		"no kv_offload at all":       {Workloads: []spec.Workload_2{{Role: spec.WorkloadRoleTarget, TargetInfo: &spec.TargetInfo{}}}},
	} {
		if tokens, ok := memoryTierCapacityTokens("m", unsized); ok {
			t.Errorf("%s: %v tokens", name, tokens)
		}
	}
}

// TestStageTransfer: each direction is its histogram's sum over count inside
// the trimmed window, so transfers before the trimmed start, at another speed,
// are left out; a direction with no transfer is left out, and a stage with none
// has no transfer at all.
func TestStageTransfer(t *testing.T) {
	loads := tokenSignals(map[input.Signal]float64{input.LMCacheLoadGBpsSum: 2 * 12, input.LMCacheLoadCount: 2, input.LMCacheStoreGBpsSum: 0, input.LMCacheStoreCount: 0}, 0)
	// 100 loads at 1 GB/s between the 5s and 10s scrapes, before the trim's 10s.
	for i := range loads[input.LMCacheLoadCount] {
		if !loads[input.LMCacheLoadCount][i].At.Before(splitStart.Add(10 * time.Second)) {
			loads[input.LMCacheLoadCount][i].Value += 100
			loads[input.LMCacheLoadGBpsSum][i].Value += 100
		}
	}
	transfer, err := stageTransfer(loads, tokenStage, 5*time.Second, 10, 0, nil)
	if err != nil || transfer == nil || transfer.LoadMeanGbPerSecond == nil || *transfer.LoadMeanGbPerSecond != 12 || transfer.StoreMeanGbPerSecond != nil {
		t.Errorf("loads only: %+v, err %v", transfer, err)
	}
	// 12 GB/s of 12,288-byte tokens is 976,562.5 tokens a second. Against a prefill of 5,000
	// a second, 1,000 tokens take 200 ms to compute and 1.024 ms to load: 198.976 ms saved.
	prefill := 5000.0
	transfer, err = stageTransfer(loads, tokenStage, 5*time.Second, 10, 12288, &prefill)
	if err != nil || transfer == nil || transfer.LoadTokensPerSecond == nil || !near(*transfer.LoadTokensPerSecond, 976562.5) ||
		transfer.SavedMsPer1KTokens == nil || !near(*transfer.SavedMsPer1KTokens, 198.976) {
		t.Errorf("in tokens: %+v, err %v", transfer, err)
	}
	// A prefill of 2,000,000 tokens a second computes 1,000 in 0.5 ms, under the 1.024 ms
	// a load takes: the hit costs 0.524 ms.
	fast := 2e6
	if transfer, err = stageTransfer(loads, tokenStage, 5*time.Second, 10, 12288, &fast); err != nil || transfer.SavedMsPer1KTokens == nil || !near(*transfer.SavedMsPer1KTokens, -0.524) {
		t.Errorf("a load slower than prefill: %+v, err %v", transfer, err)
	}
	if transfer, err = stageTransfer(loads, tokenStage, 5*time.Second, 10, 12288, nil); err != nil || transfer.LoadTokensPerSecond == nil || transfer.SavedMsPer1KTokens != nil {
		t.Errorf("no prefill speed: %+v, err %v", transfer, err)
	}
	if transfer, err = stageTransfer(loads, tokenStage, 5*time.Second, 10, 0, &prefill); err != nil || transfer.LoadTokensPerSecond != nil || transfer.SavedMsPer1KTokens != nil {
		t.Errorf("no bytes per token: %+v, err %v", transfer, err)
	}
	for name, signals := range map[string]input.SignalSource{
		"no transfers":      tokenSignals(map[input.Signal]float64{input.LMCacheLoadGBpsSum: 0, input.LMCacheLoadCount: 0}, 0),
		"no lmcache series": input.NoSignals{},
	} {
		if transfer, err := stageTransfer(signals, tokenStage, 5*time.Second, 10, 0, nil); err != nil || transfer != nil {
			t.Errorf("%s: %+v, err %v", name, transfer, err)
		}
	}
}

// TestKVOffloadInTheSnapshotSilencesV13: a vLLM outside Kubernetes has no
// container args, but a snapshot that recorded KV offload says it offloads.
func TestKVOffloadInTheSnapshotSilencesV13(t *testing.T) {
	snapshot := &spec.TargetSnapshot{Workloads: []spec.Workload_2{{Role: spec.WorkloadRoleTarget, TargetInfo: &spec.TargetInfo{
		KvOffload: &spec.KvOffloadInfo{Type: spec.KvOffloadKindLmcache},
	}}}}
	if !hasKVConnector(nil, snapshot) {
		t.Error("a snapshot with kv_offload is a KV connector")
	}
}

// TestLoadSpeedBytesStayPerGPU: LMCache's load throughput is per device, so
// the bytes that turn it into tokens stay one rank's under tensor parallelism,
// while the memory tier counts every rank's.
func TestLoadSpeedBytesStayPerGPU(t *testing.T) {
	perRank, ranks := 12288, 4
	snapshot := &spec.TargetSnapshot{Workloads: []spec.Workload_2{{Role: spec.WorkloadRoleTarget, TargetInfo: &spec.TargetInfo{
		KvOffload: &spec.KvOffloadInfo{Type: spec.KvOffloadKindLmcache, Server: &spec.KvOffloadServer{
			Version: "0.5.8", Engines: []spec.KvOffloadEngine{{Model: "m", KvBytesPerToken: &perRank, WorldSize: &ranks}},
		}},
	}}}}
	if bytes, ok := kvOffloadBytesPerToken("m", snapshot); !ok || bytes != 12288 {
		t.Errorf("load bytes per token %v, %v; want one rank's 12288", bytes, ok)
	}
}
