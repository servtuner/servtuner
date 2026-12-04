package analyze

import (
	"testing"
	"time"

	"github.com/servtuner/servtuner/bench/internal/analyze/advisors/lmcache"
	"github.com/servtuner/servtuner/bench/internal/analyze/input"
	"github.com/servtuner/servtuner/bench/internal/spec"
	"github.com/servtuner/servtuner/bench/internal/target"
)

// TestLMCacheStageView: the sources come from the analysis, and the chunk
// counters are read inside the window the token sources use, so chunks
// written before the trimmed start are left out.
func TestLMCacheStageView(t *testing.T) {
	signals := tokenSignals(map[input.Signal]float64{input.LMCacheWriteChunks: 10, input.LMCacheReadChunks: 2}, 0)
	for i := range signals[input.LMCacheWriteChunks] {
		if !signals[input.LMCacheWriteChunks][i].At.Before(splitStart.Add(10 * time.Second)) {
			signals[input.LMCacheWriteChunks][i].Value += 1000 // between the 5s and 10s scrapes
		}
	}
	meanE2E := 10.0
	aggregated := spec.StageAggregate{
		E2E:                &spec.LatencySummary{MeanSeconds: &meanE2E},
		PromptTokenSources: &spec.PromptTokenSources{PromptTokens: 1000, GpuCacheShare: 0.3, KvOffloadShare: 0.2, RecomputedShare: 0.5},
	}
	view, err := lmcacheStageView(signals, tokenStage, aggregated, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	// 35 s inside the trimmed window: 350 written and 70 read.
	if !view.HasSources || !near(view.GPUCacheTokens, 300) || !near(view.KVOffloadTokens, 200) || !view.HasChunks || !near(view.WriteChunks, 350) || !near(view.ReadChunks, 70) {
		t.Errorf("view %+v", view)
	}
	// LMCache exports its read counter only after the first read: none read.
	delete(signals, input.LMCacheReadChunks)
	view, err = lmcacheStageView(signals, tokenStage, aggregated, 5*time.Second)
	if err != nil || !view.HasChunks || view.ReadChunks != 0 || !near(view.WriteChunks, 350) {
		t.Errorf("without a read counter: %+v, %v", view, err)
	}
}

// TestLMCacheOffloadPrefersAReadFrontend: the snapshot whose frontend was read
// wins over an earlier one that could not read it.
func TestLMCacheOffloadPrefersAReadFrontend(t *testing.T) {
	reason := "unreachable"
	snapshot := func(info *spec.KvOffloadInfo) *spec.TargetSnapshot {
		return &spec.TargetSnapshot{Workloads: []spec.Workload_2{{Role: spec.WorkloadRoleTarget, TargetInfo: &spec.TargetInfo{KvOffload: info}}}}
	}
	pre := snapshot(&spec.KvOffloadInfo{Type: spec.KvOffloadKindLmcache, ServerAbsentReason: &reason})
	post := snapshot(&spec.KvOffloadInfo{Type: spec.KvOffloadKindLmcache, Server: &spec.KvOffloadServer{Version: "0.5.8"}})
	if got := lmcacheOffload(pre, post); got == nil || got.Server == nil {
		t.Errorf("got %+v, want the post snapshot's", got)
	}
	if got := lmcacheOffload(pre); got == nil || got.ServerAbsentReason == nil {
		t.Errorf("got %+v, want the pre snapshot's", got)
	}
	if got := lmcacheOffload(snapshot(&spec.KvOffloadInfo{Type: spec.KvOffloadKindOther})); got != nil {
		t.Errorf("another connector: %+v", got)
	}
}

// TestReadLMCacheServer: the memory tier, bytes per token, watermark and lazy
// allocation come from the server's snapshot, and only the connector's own
// setting makes the transfer engine_driven (its auto picks lmcache_driven).
func TestReadLMCacheServer(t *testing.T) {
	perToken, engineDriven := 12288, target.LMCacheModeEngineDriven
	server := &spec.KvOffloadServer{
		Version: "0.5.8", MemoryTier: &spec.KvOffloadMemoryTier{CapacityBytes: 1 << 30},
		Engines:      []spec.KvOffloadEngine{{Model: "m", KvBytesPerToken: &perToken}},
		Config:       spec.KvOffloadServerConfig{LMCacheWatermarkKey: 0.7, lmcacheLazyL1Key: true},
		TransferMode: &engineDriven,
	}
	connector := func(mode string) *spec.KvConnector {
		options := spec.KvConnectorOptions{}
		if mode != "" {
			options[target.KnobLMCacheTransferMode] = mode
		}
		return &spec.KvConnector{Name: "LMCacheMPConnector", Options: options}
	}
	var in lmcache.Input
	readLMCacheServer(&in, &spec.KvOffloadInfo{Type: spec.KvOffloadKindLmcache, Connector: connector(target.LMCacheModeEngineDriven), Server: server}, "m")
	if in.MemoryTierBytes != 1<<30 || in.BytesPerToken != perToken || in.Watermark != 0.7 || !in.LazyL1 || !in.EngineDriven {
		t.Errorf("read %+v", in)
	}
	for _, mode := range []string{"", "auto", "lmcache_driven"} {
		var other lmcache.Input
		readLMCacheServer(&other, &spec.KvOffloadInfo{Type: spec.KvOffloadKindLmcache, Connector: connector(mode), Server: server}, "m")
		if other.EngineDriven {
			t.Errorf("connector mode %q against an engine_driven server read as engine_driven", mode)
		}
	}
}

// TestKVOffloadIsCapturedFromTheConnector: a vLLM's captured knobs say whether
// it ran with LMCache, from the connector in its args, so a declared
// kv_offload is verified.
func TestKVOffloadIsCapturedFromTheConnector(t *testing.T) {
	workload := func(info *spec.TargetInfo) *spec.TargetSnapshot {
		return &spec.TargetSnapshot{Workloads: []spec.Workload_2{{
			Role: spec.WorkloadRoleTarget, TargetInfo: info,
			Pods: []spec.Pod{{Containers: []spec.Container{{Args: []string{"m", "--max-num-seqs=64"}}}}},
		}}}
	}
	runSpec := spec.RunSpec{Target: spec.Target{Type: spec.TargetTypeVllm}}
	connected := &spec.TargetInfo{KvOffload: &spec.KvOffloadInfo{Type: spec.KvOffloadKindLmcache, Connector: &spec.KvConnector{Name: "LMCacheMPConnector"}}}
	// A frontend the RunSpec named, with no connector in the args: vLLM ran without it.
	named := &spec.TargetInfo{KvOffload: &spec.KvOffloadInfo{Type: spec.KvOffloadKindLmcache}}
	for name, testCase := range map[string]struct {
		info *spec.TargetInfo
		want string
	}{"connected": {connected, target.KVOffloadOn}, "named only": {named, target.KVOffloadOff}, "plain": {nil, target.KVOffloadOff}} {
		knobs, err := capturedKnobs(runSpec, workload(testCase.info))
		if err != nil || knobs[target.KnobKVOffload] != testCase.want {
			t.Errorf("%s: kv_offload %v (%v), want %s", name, knobs[target.KnobKVOffload], err, testCase.want)
		}
	}
}
