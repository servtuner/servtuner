package lmcache

import (
	"strings"
	"testing"

	"github.com/servtuner/servtuner/bench/internal/spec"
	"github.com/servtuner/servtuner/bench/internal/target"
)

// thrashing is a shared-prefix run whose memory tier is half the size the
// workload needs: it evicts, and LMCache serves a tenth of what the workload
// shares beyond vLLM's own cache. The prefixes hold 20000 tokens at half of
// each prompt, so the tier must hold 40000 tokens below its 0.8 watermark: at
// 12288 bytes a token, 0.57 GiB, which rounds up to 1 GB against 0.25 GB.
func thrashing() Input {
	in := base()
	in.SharedPrefixShare = 0.5
	in.PoolTokens = 20000
	in.BytesPerToken = 12288
	in.MemoryTierBytes = 1 << 28
	stage := sourced(10000, 1000, 400)
	stage.EvictedChunks = 700
	in.Stages = []StageView{stage}
	return in
}

// TestMemoryTierSmall: K2 fires when LMCache evicts while serving less than
// half of the reuse vLLM's cache left it, and names the tier that holds the
// pool below the watermark.
func TestMemoryTierSmall(t *testing.T) {
	got := find(t, Advise(thrashing()), RuleMemoryTierSmall)
	if got.Subject.Name != target.KnobLMCacheL1SizeGB || got.Recommended != 1.0 || got.Current != 0.25 {
		t.Errorf("K2 = %s %v from %v, want %s 1 from 0.25", got.Subject.Name, got.Recommended, got.Current, target.KnobLMCacheL1SizeGB)
	}
	if !strings.Contains(got.Evidence[len(got.Evidence)-1].Text, "40000 tokens: 0.46 GB at 12288 KV bytes per token across the tensor parallel ranks, 0.57 GB") {
		t.Errorf("K2 evidence = %+v, want the 40000 tokens the tier must hold", got.Evidence)
	}

	unknownSize := thrashing()
	unknownSize.BytesPerToken = 0
	if got := find(t, Advise(unknownSize), RuleMemoryTierSmall); got.Recommended != nil || got.Subject.Name != adviceSubject.Name {
		t.Errorf("without bytes per token, K2 = %s %v, want advice without a value", got.Subject.Name, got.Recommended)
	}

	conversation := base()
	conversation.PoolTokens, conversation.MemoryTierTokens, conversation.BytesPerToken = 100000, 50000, 12288
	conversation.Stages = []StageView{{EvictedChunks: 10}}
	if got := find(t, Advise(conversation), RuleMemoryTierSmall); got.Recommended != 2.0 {
		t.Errorf("conversation K2 = %v GB, want 2 (100000 tokens x 12288 bytes / 0.8)", got.Recommended)
	}

	for name, change := range map[string]func(*Input){
		"no evictions":        func(in *Input) { in.Stages[0].EvictedChunks = 0 },
		"LMCache serves half": func(in *Input) { in.Stages[0].KVOffloadTokens = 2500 },
		// vLLM's own cache serves the reuse: nothing is left to miss.
		"the GPU serves it": func(in *Input) { in.Stages[0].GPUCacheTokens = 4800 },
		// The tier holds the pool already, so its size is not what misses: 0.6 GiB
		// holds the 0.57 GiB needed, though the whole GB shown would be 1.
		"the tier holds the pool": func(in *Input) { in.MemoryTierBytes = 6 * (1 << 30) / 10 },
		// vLLM's own cache holds 90% of the shared share: K1's finding.
		"vLLM's cache holds nearly all": func(in *Input) {
			in.SharedPrefixShare = 0.8
			in.Stages[0].GPUCacheTokens, in.Stages[0].KVOffloadTokens = 7300, 50
		},
		// A chunk too long for the prefix explains the miss; K4 says so.
		"the chunk is too long": func(in *Input) { in.PrefixTokens, in.ChunkTokens = 200, 256 },
		"no shared prefix or pool": func(in *Input) {
			in.SharedPrefixShare, in.PoolTokens = 0, 0
		},
	} {
		in := thrashing()
		in.Stages = append([]StageView{}, in.Stages...)
		change(&in)
		if fires(in, RuleMemoryTierSmall) {
			t.Errorf("%s: K2 fired (%s)", name, rules(Advise(in)))
		}
	}
	justShort := thrashing()
	justShort.MemoryTierBytes = 1 << 29 // 0.5 GiB against 0.57 needed
	if got := find(t, Advise(justShort), RuleMemoryTierSmall); got.Recommended != 1.0 {
		t.Errorf("a 0.5 GiB tier: K2 = %v, want 1", got.Recommended)
	}
	fitting := conversation
	fitting.MemoryTierTokens = 200000
	if fires(fitting, RuleMemoryTierSmall) {
		t.Error("K2 fired for conversations that fit the tier")
	}
}

// TestMemoryTierFailing: K3 fires on any allocation failure or prefetch that
// found no room, and names the prefetch watermark only for the latter.
func TestMemoryTierFailing(t *testing.T) {
	in := base()
	in.Stages = []StageView{{AllocFailures: 1567}}
	got := find(t, Advise(in), RuleMemoryTierFailing)
	if strings.Contains(strings.Join(got.Caveats, " "), "prefetch-inflight-watermark") {
		t.Errorf("K3 without prefetch failures names the prefetch watermark: %v", got.Caveats)
	}
	in.Stages = []StageView{{PrefetchNoRoom: 358}}
	got = find(t, Advise(in), RuleMemoryTierFailing)
	if !strings.Contains(strings.Join(got.Caveats, " "), "--l2-prefetch-inflight-watermark") {
		t.Errorf("K3 with prefetch failures omits the prefetch watermark: %v", got.Caveats)
	}
	if strings.Contains(got.Caveats[0], RuleMemoryTierSmall) {
		t.Errorf("K3 without K2 points at it: %v", got.Caveats[0])
	}
	withSize := thrashing()
	withSize.Stages[0].AllocFailures = 10
	if got := find(t, Advise(withSize), RuleMemoryTierFailing); !strings.Contains(got.Caveats[0], "to the size "+RuleMemoryTierSmall+" names") {
		t.Errorf("K3 beside K2 does not point at its size: %v", got.Caveats[0])
	}
	in.Stages = []StageView{{EvictedChunks: 100}}
	if fires(in, RuleMemoryTierFailing) {
		t.Error("K3 fired on evictions alone")
	}
}

// slowDisk is a run whose hits come half from storage, loaded at a tenth of
// the memory tier's speed to the GPU.
func slowDisk() Input {
	in := base()
	in.Stages = []StageView{{MemoryHitTokens: 5000, StorageHitTokens: 5000, LoadGBpsSum: 30, LoadCount: 10, StorageLoadGBpsSum: 3, StorageLoadCount: 10}}
	return in
}

// TestStorageSlow: K6 fires when storage adds a quarter of the hits and loads
// at under a quarter of the memory tier's speed; it mentions eager prefetch
// only while it is off.
func TestStorageSlow(t *testing.T) {
	got := find(t, Advise(slowDisk()), RuleStorageSlow)
	if !strings.Contains(got.Evidence[1].Text, "0.30 GB/s per load against 3.00 GB/s") {
		t.Errorf("K6 evidence = %+v", got.Evidence)
	}
	if !strings.Contains(strings.Join(got.Caveats, " "), target.KnobLMCacheEagerPrefetch) {
		t.Errorf("K6 with eager prefetch off omits it: %v", got.Caveats)
	}
	eager := slowDisk()
	eager.Connector.Options = spec.KvConnectorOptions{target.KnobLMCacheEagerPrefetch: true}
	if got := find(t, Advise(eager), RuleStorageSlow); strings.Contains(strings.Join(got.Caveats, " "), target.KnobLMCacheEagerPrefetch) {
		t.Errorf("K6 with eager prefetch on still recommends it: %v", got.Caveats)
	}
	// With a pool, a known smaller tier and no K2, K6 names the size; with the
	// tier unread it names none, since its evidence says nothing of the size.
	sizedDisk := slowDisk()
	sizedDisk.SharedPrefixShare, sizedDisk.PoolTokens, sizedDisk.BytesPerToken, sizedDisk.MemoryTierBytes = 0.5, 20000, 12288, 1<<28
	if got := find(t, Advise(sizedDisk), RuleStorageSlow); got.Recommended != 1.0 || got.Current != 0.25 {
		t.Errorf("K6 = %v from %v, want 1 from 0.25", got.Recommended, got.Current)
	}
	sizedDisk.MemoryTierBytes = 0
	if got := find(t, Advise(sizedDisk), RuleStorageSlow); got.Recommended != nil {
		t.Errorf("K6 with the tier unread = %v, want no value", got.Recommended)
	}
	// With K2 naming the size, K6 points at it rather than repeat it.
	both := slowDisk()
	both.SharedPrefixShare, both.PoolTokens, both.BytesPerToken, both.MemoryTierBytes = 0.5, 20000, 12288, 1<<28
	both.Stages[0].PromptTokens, both.Stages[0].GPUCacheTokens, both.Stages[0].KVOffloadTokens, both.Stages[0].HasSources = 10000, 1000, 400, true
	both.Stages[0].EvictedChunks = 700
	advice := Advise(both)
	if small, slow := find(t, advice, RuleMemoryTierSmall), find(t, advice, RuleStorageSlow); small.Recommended != 1.0 || slow.Recommended != nil || !strings.Contains(slow.Caveats[0], RuleMemoryTierSmall) {
		t.Errorf("K2 = %v, K6 = %v %v; want K2 1 GB and K6 pointing at it", small.Recommended, slow.Recommended, slow.Caveats[0])
	}
	for name, change := range map[string]func(*Input){
		"storage adds a tenth": func(in *Input) { in.Stages[0].StorageHitTokens = 500 },
		"storage is fast":      func(in *Input) { in.Stages[0].StorageLoadGBpsSum = 20 },
		"no storage loads":     func(in *Input) { in.Stages[0].StorageLoadCount = 0 },
		"no memory loads":      func(in *Input) { in.Stages[0].LoadCount = 0 },
	} {
		in := slowDisk()
		change(&in)
		if fires(in, RuleStorageSlow) {
			t.Errorf("%s: K6 fired (%s)", name, rules(Advise(in)))
		}
	}
}

// TestSlowTransfer: K7 fires only for engine_driven with a lazy memory tier.
func TestSlowTransfer(t *testing.T) {
	in := base()
	in.EngineDriven, in.LazyL1 = true, true
	find(t, Advise(in), RuleSlowTransfer)
	for name, change := range map[string]func(*Input){
		"lmcache_driven":    func(in *Input) { in.EngineDriven = false },
		"a shared pool too": func(in *Input) { in.LazyL1 = false },
	} {
		in := base()
		in.EngineDriven, in.LazyL1 = true, true
		change(&in)
		if fires(in, RuleSlowTransfer) {
			t.Errorf("%s: K7 fired", name)
		}
	}
}
