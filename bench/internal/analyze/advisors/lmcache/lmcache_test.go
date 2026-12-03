package lmcache

import (
	"strings"
	"testing"

	"github.com/servtuner/servtuner/bench/internal/spec"
	"github.com/servtuner/servtuner/bench/internal/target"
)

// base is a clean setup: LMCache's own connector, a frontend with a key.
func base() Input {
	modulePath := "lmcache.integration.vllm.lmcache_mp_connector"
	return Input{
		Target:        spec.RecommendationTarget{Role: spec.WorkloadRoleTarget},
		Confidence:    spec.RecommendationConfidenceMedium,
		Connector:     &spec.KvConnector{Name: "LMCacheMPConnector", ModulePath: &modulePath, Options: map[string]spec.KnobValue{}},
		FrontendNamed: true, FrontendKey: true,
	}
}

func rules(recommendations []spec.Recommendation) string {
	var names []string
	for _, recommendation := range recommendations {
		names = append(names, recommendation.Rule)
	}
	return strings.Join(names, ",")
}

func find(t *testing.T, recommendations []spec.Recommendation, rule string) spec.Recommendation {
	t.Helper()
	for _, recommendation := range recommendations {
		if recommendation.Rule == rule {
			return recommendation
		}
	}
	t.Fatalf("%s did not fire: %q", rule, rules(recommendations))
	return spec.Recommendation{}
}

func fires(in Input, rule string) bool { return strings.Contains(rules(Advise(in)), rule) }

func sourced(prompt, gpu, offloaded float64) StageView {
	return StageView{PromptTokens: prompt, GPUCacheTokens: gpu, KVOffloadTokens: offloaded, HasSources: true}
}

// TestOffloadIdle: L1 fires when LMCache loads under 1% while vLLM's own cache
// serves at least 90% of the shared share and LMCache stores chunks.
func TestOffloadIdle(t *testing.T) {
	idle := base()
	idle.SharedPrefixShare = 0.8
	idle.Stages = []StageView{sourced(10000, 7500, 50), sourced(10000, 7800, 0)}
	find(t, Advise(idle), RuleOffloadIdle)

	for name, change := range map[string]func(*Input){
		"LMCache serves 20%": func(in *Input) { in.Stages = []StageView{sourced(10000, 5000, 2000)} },
		// Half the reusable tokens recomputed: the GPU evicts, LMCache is not
		// serving what it should, which is not idle.
		"the GPU serves half": func(in *Input) { in.Stages = []StageView{sourced(10000, 4100, 50)} },
		"no shared prefix":    func(in *Input) { in.SharedPrefixShare = 0 },
		"no sources":          func(in *Input) { in.Stages = []StageView{{}} },
		"nothing stored": func(in *Input) {
			in.Stages = []StageView{{PromptTokens: 10000, GPUCacheTokens: 7500, HasSources: true, HasChunks: true}}
		},
		// A chunk longer than the prefix explains it; L2 says so instead.
		"the chunk is too long": func(in *Input) { in.PrefixTokens, in.ChunkTokens = 200, 256 },
		// Too long with no smaller chunk to recommend: still the explanation.
		"the chunk is too long, nothing shorter helps": func(in *Input) { in.PrefixTokens, in.ChunkTokens = 40, 256 },
	} {
		in := idle
		change(&in)
		if fires(in, RuleOffloadIdle) {
			t.Errorf("%s: L1 fired (%s)", name, rules(Advise(in)))
		}
	}
}

// TestChunkWaste: L2 fires when a chunk is longer than a quarter of the
// prefix, so up to that much of it can go unserved, and recommends the largest
// halving of the configured chunk at most a quarter of the prefix.
func TestChunkWaste(t *testing.T) {
	for name, testCase := range map[string]struct {
		prefix, chunk int
		want          int // 0: silent
	}{
		"a prefix inside one chunk":       {200, 256, 32},
		"a chunk past a quarter":          {300, 256, 64},
		"chunks of a quarter":             {1024, 256, 0},
		"nothing short enough to help":    {40, 256, 0},
		"no negotiated chunk size":        {200, 0, 0},
		"a prefix of four chunks or more": {2048, 256, 0},
	} {
		in := base()
		in.PrefixTokens, in.ChunkTokens, in.ConfiguredChunk = testCase.prefix, testCase.chunk, 256
		if testCase.want == 0 {
			if fires(in, RuleChunkWaste) {
				t.Errorf("%s: L2 fired", name)
			}
			continue
		}
		recommendation := find(t, Advise(in), RuleChunkWaste)
		if recommendation.Recommended != testCase.want || recommendation.Current != 256 || recommendation.Subject.Name != target.KnobLMCacheChunkSize {
			t.Errorf("%s: L2 %v to %v, want 256 to %d", name, recommendation.Current, recommendation.Recommended, testCase.want)
		}
	}
	// The halving is of the size the user set, which the connector rounded up.
	rounded := base()
	rounded.PrefixTokens, rounded.ChunkTokens, rounded.ConfiguredChunk = 420, 208, 200
	if recommendation := find(t, Advise(rounded), RuleChunkWaste); recommendation.Current != 200 || recommendation.Recommended != 100 {
		t.Errorf("L2 %v to %v, want 200 to 100", recommendation.Current, recommendation.Recommended)
	}
}

// TestStoreCost: L3 fires when LMCache reads back under a tenth of what the
// workload could reuse, on a run that reached its knee; it is silent wherever
// lazy offload is already on or could not work.
func TestStoreCost(t *testing.T) {
	storing := func() Input {
		in := base()
		in.IsThroughputBound, in.SharedPrefixShare = true, 0.8
		// 20 of 1000 chunks read back, against 0.1 x 0.8 x 1000 = 80.
		in.Stages = []StageView{{WriteChunks: 1000, ReadChunks: 20, HasChunks: true}}
		return in
	}
	recommendation := find(t, Advise(storing()), RuleStoreCost)
	if recommendation.Recommended != true || recommendation.Current != false || recommendation.Subject.Name != target.KnobLMCacheLazyOffload {
		t.Errorf("L3 %+v, want lazy offload false to true", recommendation)
	}
	noShare := storing()
	noShare.SharedPrefixShare, noShare.Stages[0].ReadChunks = 0, 0
	if text := find(t, Advise(noShare), RuleStoreCost).Evidence[0].Text; !strings.Contains(text, "shares no prefix") || strings.Contains(text, "about 0%") {
		t.Errorf("no shared prefix: %q", text)
	}
	for name, change := range map[string]func(*Input){
		"lazy offload on":          func(in *Input) { in.Connector.Options[target.KnobLMCacheLazyOffload] = true },
		"lazy offload on, as text": func(in *Input) { in.Connector.Options[target.KnobLMCacheLazyOffload] = "true" },
		// LMCache reads the setting by Python truth.
		"lazy offload on, as 1":       func(in *Input) { in.Connector.Options[target.KnobLMCacheLazyOffload] = 1.0 },
		"lazy offload on, as 'false'": func(in *Input) { in.Connector.Options[target.KnobLMCacheLazyOffload] = "false" },
		"no connector read":           func(in *Input) { in.Connector = nil },
		// The chunk explains the empty reads; L2 says so instead.
		"the chunk is too long":                        func(in *Input) { in.PrefixTokens, in.ChunkTokens = 200, 256 },
		"the chunk is too long, nothing shorter helps": func(in *Input) { in.PrefixTokens, in.ChunkTokens = 40, 256 },
		"prefix caching off":                           func(in *Input) { in.PrefixCachingOff = true },
		"saving partial chunks":                        func(in *Input) { in.Connector.Options[target.KnobLMCacheSaveUnfullChunk] = true },
		"a FIFO lazy policy":                           func(in *Input) { in.Connector.Options[target.KnobLMCacheLazyOffloadPolicy] = "FIFO" },
		"no knee":                                      func(in *Input) { in.IsThroughputBound = false },
		"chunks come back":                             func(in *Input) { in.Stages[0].ReadChunks = 200 },
		"no chunk counters":                            func(in *Input) { in.Stages = []StageView{{}} },
		// 8% shared: reading back about 8% of the chunks is LMCache serving
		// all it can, not a waste.
		"a small shared share": func(in *Input) { in.SharedPrefixShare, in.Stages[0].ReadChunks = 0.08, 80 },
	} {
		in := storing()
		change(&in)
		if fires(in, RuleStoreCost) {
			t.Errorf("%s: L3 fired", name)
		}
	}
}

// TestSetupRisks: L4 lists each risk with its own consequence, and is silent
// without one, with or without a connector read.
func TestSetupRisks(t *testing.T) {
	if fires(base(), RuleSetupRisk) {
		t.Error("a clean setup fired L4")
	}
	noConnector := base()
	noConnector.Connector = nil
	if fires(noConnector, RuleSetupRisk) {
		t.Error("no connector read fired L4")
	}
	for name, change := range map[string]func(*Input){
		"the vendored connector": func(in *Input) { in.Connector.ModulePath = nil },
		"lazy offload without prefix caching": func(in *Input) {
			in.Connector.Options[target.KnobLMCacheLazyOffload] = true
			in.PrefixCachingOff = true
		},
		"lazy offload as 1 without prefix caching": func(in *Input) {
			in.Connector.Options[target.KnobLMCacheLazyOffload] = 1.0
			in.PrefixCachingOff = true
		},
		"a frontend without a key": func(in *Input) { in.FrontendKey = false },
	} {
		in := base()
		change(&in)
		recommendation := find(t, Advise(in), RuleSetupRisk)
		if len(recommendation.Evidence) != 1 || len(recommendation.Caveats) != 1 || recommendation.Recommended != nil || recommendation.Subject.Kind != spec.RecommendationSubjectKindAdvice {
			t.Errorf("%s: L4 %+v, want one risk with its consequence and no direction", name, recommendation)
		}
	}
}
