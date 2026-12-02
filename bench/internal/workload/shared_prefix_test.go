package workload

import (
	"slices"
	"strings"
	"testing"

	"github.com/servtuner/servtuner/bench/internal/spec"
)

func sharedPrefixWorkload(tokens, groups int) spec.Workload {
	workload := testWorkload(spec.WorkloadApiCompletion, false)
	workload.Dataset.SharedPrefix = &spec.SharedPrefix{Tokens: tokens, Groups: groups}
	return workload
}

// prefixOf returns the part of a prompt before the separator that follows the
// shared prefix, after the run's salt.
func prefixOf(t *testing.T, generator *Generator, prompt string) string {
	t.Helper()
	body := strings.TrimPrefix(prompt, generator.saltPrefix)
	for group := range generator.prefixes.groups {
		text := generator.prefixes.groups[group].text
		if text != "" && strings.HasPrefix(body, text+" ") {
			return text
		}
	}
	t.Fatalf("prompt starts with no group's prefix: %.60q", body)
	return ""
}

// TestSharedPrefixGroupsRepeatByteForByte: requests share one of `groups`
// prefixes exactly, every group is used, and the whole prompt keeps the
// input_tokens target (the prefix is inside it, not added on top).
func TestSharedPrefixGroupsRepeatByteForByte(t *testing.T) {
	generator := newTestGenerator(t, sharedPrefixWorkload(512, 4), nil, Options{CacheSalt: "run-a"})
	plain := newTestGenerator(t, testWorkload(spec.WorkloadApiCompletion, false), nil, Options{CacheSalt: "run-a"})
	seen := map[string]int{}
	for i := 0; i < 200; i++ {
		request := generator.Next()
		prompt := decodeBody(t, request)["prompt"].(string)
		if !strings.HasPrefix(prompt, generator.saltPrefix) {
			t.Fatalf("request %d: the run's salt must stay first", i)
		}
		seen[prefixOf(t, generator, prompt)]++
		if want := plain.Next().ExpectedInputTokens; request.ExpectedInputTokens != want {
			t.Fatalf("request %d: input tokens %d, want the same target as without a prefix (%d)", i, request.ExpectedInputTokens, want)
		}
		if len(prompt) != request.PromptChars {
			t.Fatalf("request %d: PromptChars %d, prompt %d", i, request.PromptChars, len(prompt))
		}
	}
	if len(seen) != 4 {
		t.Errorf("used %d prefixes, want all 4 groups", len(seen))
	}
	for prefix := range seen {
		// About 512 tokens at the default ratio.
		if tokens := float64(len(prefix)) / generator.calibrator.CharsPerToken("test-model"); tokens < 500 || tokens > 524 {
			t.Errorf("prefix of %.0f tokens, want about 512", tokens)
		}
	}
}

// TestSharedPrefixFollowsCalibration: a prefix first used before calibration
// is sized at the calibrated ratio afterwards, starts with the earlier cut (so
// the prefix cache still sees the shared bytes), and is then byte-identical
// across requests at that ratio.
func TestSharedPrefixFollowsCalibration(t *testing.T) {
	calibrator := NewCalibrator(0)
	generator := newTestGenerator(t, sharedPrefixWorkload(256, 1), calibrator, Options{})
	before := prefixOf(t, generator, decodeBody(t, generator.Next())["prompt"].(string))
	if want := 256 * DefaultCharsPerToken; float64(len(before)) != want {
		t.Fatalf("uncalibrated prefix of %d chars, want %v", len(before), want)
	}
	for i := 0; i < 100; i++ {
		calibrator.Observe("test-model", 10000, 1000) // 10 chars per token
	}
	after := prefixOf(t, generator, decodeBody(t, generator.Next())["prompt"].(string))
	if len(after) != 256*10 {
		t.Fatalf("calibrated prefix of %d chars, want %d (256 tokens at 10 chars per token)", len(after), 256*10)
	}
	if !strings.HasPrefix(after, before) {
		t.Error("the calibrated prefix must start with the uncalibrated one, or the cache loses the warmup's bytes")
	}
	for i := 0; i < 20; i++ {
		if again := prefixOf(t, generator, decodeBody(t, generator.Next())["prompt"].(string)); again != after {
			t.Fatal("requests at the same ratio must share the prefix byte for byte")
		}
	}
}

// TestSharedPrefixCutsAreOneStream: the property the sizing rests on, that a
// shorter cut of a group's stream is the start of a longer one.
func TestSharedPrefixCutsAreOneStream(t *testing.T) {
	prefixes := newSharedPrefixes(&spec.SharedPrefix{Tokens: 300, Groups: 2}, 42)
	long := prefixes.text(1, 7)
	fresh := newSharedPrefixes(&spec.SharedPrefix{Tokens: 300, Groups: 2}, 42)
	for _, ratio := range []float64{3, 4, 5.3, 7} {
		if short := fresh.text(1, ratio); !strings.HasPrefix(long, short) {
			t.Errorf("the cut at %v chars per token is not the start of the cut at 7", ratio)
		}
	}
	if prefixes.text(0, 7) == long {
		t.Error("groups must have their own text")
	}
}

// TestSharedPrefixSizingChangedTheHash: the calibrated sizing sends different
// prompts, so a shared-prefix workload must not keep the hash it had before it.
func TestSharedPrefixSizingChangedTheHash(t *testing.T) {
	const firstSizingHash = "bffc685e28bee43751e3ae1d4d65413c6d31194097a2a655f0fd45f45fbb7d5c" // sized at first use
	workload := testWorkload(spec.WorkloadApiChat, true)
	workload.Dataset.SharedPrefix = &spec.SharedPrefix{Tokens: 256, Groups: 2}
	if newTestGenerator(t, workload, nil, Options{}).Info().Hash == firstSizingHash {
		t.Error("a shared-prefix workload kept the hash of the first sizing")
	}
}

func TestSharedPrefixRunsDiffer(t *testing.T) {
	a := newTestGenerator(t, sharedPrefixWorkload(256, 1), nil, Options{CacheSalt: "run-a"})
	b := newTestGenerator(t, sharedPrefixWorkload(256, 1), nil, Options{CacheSalt: "run-b"})
	promptA := decodeBody(t, a.Next())["prompt"].(string)
	promptB := decodeBody(t, b.Next())["prompt"].(string)
	if promptA[:20] == promptB[:20] {
		t.Error("two runs must not share a prefix: the salt comes first")
	}
}

func TestSharedPrefixHashKeepsOtherHashes(t *testing.T) {
	plain := newTestGenerator(t, testWorkload(spec.WorkloadApiChat, true), nil, Options{})
	if plain.Info().Hash != knownHash {
		t.Fatalf("a workload without a shared prefix changed its hash")
	}
	withPrefix := testWorkload(spec.WorkloadApiChat, true)
	withPrefix.Dataset.SharedPrefix = &spec.SharedPrefix{Tokens: 256, Groups: 2}
	moreGroups := testWorkload(spec.WorkloadApiChat, true)
	moreGroups.Dataset.SharedPrefix = &spec.SharedPrefix{Tokens: 256, Groups: 3}
	hashA := newTestGenerator(t, withPrefix, nil, Options{}).Info().Hash
	hashB := newTestGenerator(t, moreGroups, nil, Options{}).Info().Hash
	if hashA == knownHash || hashA == hashB {
		t.Error("the shared prefix must be part of the hash")
	}
}

func TestSharedPrefixRejections(t *testing.T) {
	tooLong := sharedPrefixWorkload(1024, 2) // input mean is 1024
	conversation := sharedPrefixWorkload(256, 2)
	conversation.Api = spec.WorkloadApiChat
	conversation.Conversation = &spec.Conversation{Turns: 2}
	embeddings := sharedPrefixWorkload(256, 2)
	embeddings.Api = spec.WorkloadApiEmbeddings
	noDataset := testWorkload(spec.WorkloadApiChat, true)
	noDataset.Dataset = nil
	for name, workload := range map[string]spec.Workload{"prefix as long as the prompt": tooLong, "conversation": conversation, "embeddings": embeddings, "no dataset": noDataset} {
		if _, err := New(workload, "m", nil, Options{}); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

// TestEveryPresetBuildsAGenerator: every preset that lists loadgen gives a
// workload this generator accepts.
func TestEveryPresetBuildsAGenerator(t *testing.T) {
	presets, err := spec.WorkloadPresets()
	if err != nil {
		t.Fatal(err)
	}
	for _, preset := range presets {
		if !slices.Contains(preset.Engines, spec.EngineTypeLoadgen) {
			continue
		}
		t.Run(preset.Name, func(t *testing.T) {
			reference := spec.PresetReference(spec.FormatPresetReference(preset.Name, preset.Version))
			runSpec := spec.RunSpec{Engine: spec.Engine{Type: spec.EngineTypeLoadgen}, Workload: spec.Workload{Preset: &reference, Streaming: true}}
			expanded, err := spec.ExpandPreset(runSpec)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := New(expanded.Workload, "m", nil, Options{}); err != nil {
				t.Errorf("preset lists loadgen but the generator refuses it: %v", err)
			}
		})
	}
}

// TestPrimeRequestsSendEachPrefixOnce: priming sends every group's prefix
// exactly as the stage requests send it (after the run's salt, followed by the
// separator), with max_tokens 1, and leaves the request sequence unchanged.
func TestPrimeRequestsSendEachPrefixOnce(t *testing.T) {
	workload := sharedPrefixWorkload(512, 6)
	generator := newTestGenerator(t, workload, nil, Options{CacheSalt: "run-a"})
	untouched := newTestGenerator(t, workload, nil, Options{CacheSalt: "run-a"})

	primes := generator.PrimeRequests()
	if len(primes) != 6 {
		t.Fatalf("%d priming requests, want one per group (6)", len(primes))
	}
	primed := map[string]bool{}
	for i, request := range primes {
		body := decodeBody(t, request)
		if body["max_tokens"].(float64) != 1 {
			t.Errorf("priming request %d: max_tokens %v, want 1", i, body["max_tokens"])
		}
		if request.Index >= 0 {
			t.Errorf("priming request %d has index %d, inside the request sequence", i, request.Index)
		}
		prompt := body["prompt"].(string)
		if len(prompt) != request.PromptChars {
			t.Errorf("priming request %d: PromptChars %d, prompt %d", i, request.PromptChars, len(prompt))
		}
		primed[prefixOf(t, generator, prompt)] = true
	}
	if len(primed) != 6 {
		t.Fatalf("priming covered %d distinct prefixes, want 6", len(primed))
	}
	for i := 0; i < 100; i++ {
		request := generator.Next()
		prompt := decodeBody(t, request)["prompt"].(string)
		if !primed[prefixOf(t, generator, prompt)] {
			t.Fatalf("request %d uses a prefix priming did not send", i)
		}
		if want := untouched.Next(); string(request.Body) != string(want.Body) {
			t.Fatalf("request %d differs from a generator that never primed", i)
		}
	}
}

// TestPrimeRequestsSplitAcrossShards: the shards of a sharded run together
// prime every group exactly once.
func TestPrimeRequestsSplitAcrossShards(t *testing.T) {
	workload := sharedPrefixWorkload(64, 7)
	seen := map[int]int{}
	for shard := range 3 {
		generator := newTestGenerator(t, workload, nil, Options{CacheSalt: "run-a", ShardIndex: shard, ShardCount: 3})
		for _, request := range generator.PrimeRequests() {
			seen[-1-request.Index]++
		}
	}
	for group := range 7 {
		if seen[group] != 1 {
			t.Errorf("group %d primed %d times across shards, want once", group, seen[group])
		}
	}
	if len(seen) != 7 {
		t.Errorf("primed groups %v, want 0 to 6", seen)
	}
}

// TestPrimeRequestsWithoutSharedPrefix: nothing to prime.
func TestPrimeRequestsWithoutSharedPrefix(t *testing.T) {
	generator := newTestGenerator(t, testWorkload(spec.WorkloadApiCompletion, false), nil, Options{})
	if primes := generator.PrimeRequests(); primes != nil {
		t.Errorf("%d priming requests without a shared prefix, want none", len(primes))
	}
}
