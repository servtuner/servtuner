package spec_test

import (
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/servtuner/servtuner/bench/internal/analyze"
	"github.com/servtuner/servtuner/bench/internal/spec"
	"github.com/servtuner/servtuner/bench/internal/workload"
)

var updateGolden = flag.Bool("update", false, "rewrite the golden files in testdata/presets")

const presetGoldenDir = "../../testdata/presets"

// presetRunSpec is a RunSpec whose workload block is the argument.
func presetRunSpec(engineType, workloadBlock string) []byte {
	return []byte(`{
  "apiVersion": "servtuner.dev/v2", "kind": "RunSpec", "name": "preset-test",
  "target": {"type": "vllm", "endpoint": "http://vllm.inference.svc:8000/v1", "model": "example/model-8b", "tls": {"enabled": false}},
  "engine": {"type": "` + engineType + `"},
  "workload": ` + workloadBlock + `,
  "load": {"stages": [{"rate": 1, "duration": "90s"}]}
}`)
}

func TestEmbeddedPresetsAreTheCatalog(t *testing.T) {
	presets, err := spec.WorkloadPresets()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, preset := range presets {
		got = append(got, spec.FormatPresetReference(preset.Name, preset.Version))
	}
	want := "agent-prefix@1 chat-long@1 chat-multiturn@1 chat-short@1 decode-long@1 no-reuse@1 prefix-overflow@1 rag-prefill@1 summarize@1"
	if strings.Join(got, " ") != want {
		t.Errorf("presets = %v, want %s", got, want)
	}
}

func TestExpandPresetIsByteStable(t *testing.T) {
	for _, reference := range []string{"chat-short@1", "chat-multiturn@1", "decode-long@1", "summarize@1", "rag-prefill@1", "agent-prefix@1", "chat-long@1", "prefix-overflow@1", "no-reuse@1"} {
		t.Run(reference, func(t *testing.T) {
			runSpec, _, err := spec.LoadRunSpec(presetRunSpec("loadgen", `{"preset": "`+reference+`", "streaming": true, "seed": 3}`))
			if err != nil {
				t.Fatal(err)
			}
			got, err := json.MarshalIndent(map[string]any{"workload": runSpec.Workload, "workload_preset": runSpec.WorkloadPreset}, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			golden := filepath.Join(presetGoldenDir, strings.Replace(reference, "@", ".v", 1)+".expanded.json")
			if *updateGolden {
				if err := os.MkdirAll(presetGoldenDir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(golden, append(got, '\n'), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatal(err)
			}
			if string(append(got, '\n')) != string(want) {
				t.Errorf("expansion changed (rerun with -update if intended):\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

func TestExpandedPresetHashEqualsHandWrittenWorkload(t *testing.T) {
	preset, _, err := spec.LoadRunSpec(presetRunSpec("loadgen",
		`{"preset": "chat-multiturn@1", "streaming": true}`))
	if err != nil {
		t.Fatal(err)
	}
	handWritten, _, err := spec.LoadRunSpec(presetRunSpec("loadgen", `{
    "streaming": true, "api": "chat",
    "dataset": {"type": "synthetic", "input_tokens": {"mean": 256}, "output_tokens": {"mean": 256}},
    "conversation": {"turns": 6}
  }`))
	if err != nil {
		t.Fatal(err)
	}
	presetHash, err := analyze.WorkloadHash(preset.Workload, "")
	if err != nil {
		t.Fatal(err)
	}
	handHash, err := analyze.WorkloadHash(handWritten.Workload, "")
	if err != nil {
		t.Fatal(err)
	}
	if presetHash != handHash {
		t.Errorf("analyze.WorkloadHash differs: preset %s, hand-written %s", presetHash, handHash)
	}
	presetGenerated, err := workload.Hash(preset.Workload, workload.Options{})
	if err != nil {
		t.Fatal(err)
	}
	handGenerated, err := workload.Hash(handWritten.Workload, workload.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if presetGenerated != handGenerated {
		t.Errorf("workload.Hash differs: preset %s, hand-written %s", presetGenerated, handGenerated)
	}
	if preset.WorkloadPreset == nil || preset.WorkloadPreset.Name != "chat-multiturn" || preset.WorkloadPreset.Version != 1 {
		t.Errorf("workload_preset = %+v", preset.WorkloadPreset)
	}
}

func TestExpandPresetRejects(t *testing.T) {
	cases := map[string]struct {
		engine, workload string
		want             error
		message          string
	}{
		"unknown name":    {"loadgen", `{"preset": "chat-tiny@1", "streaming": true}`, spec.ErrUnknownPreset, "available: agent-prefix, chat-long, chat-multiturn"},
		"unknown version": {"loadgen", `{"preset": "chat-short@9", "streaming": true}`, spec.ErrUnknownPreset, "no version 9 (available: 1)"},
		"api":             {"loadgen", `{"preset": "chat-short@1", "streaming": true, "api": "completion"}`, nil, "conflicts with preset chat-short@1"},
		"engine":          {"inference-perf", `{"preset": "chat-multiturn@1", "streaming": true}`, spec.ErrPresetEngine, "runs on [loadgen]"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, _, err := spec.LoadRunSpec(presetRunSpec(c.engine, c.workload))
			if err == nil || (c.want != nil && !errors.Is(err, c.want)) || !strings.Contains(err.Error(), c.message) {
				t.Errorf("err = %v, want %v containing %q", err, c.want, c.message)
			}
		})
	}
}

func TestResolvedDocumentReloadsUnchanged(t *testing.T) {
	first, _, err := spec.LoadRunSpec(presetRunSpec("loadgen", `{"preset": "decode-long@1", "streaming": true}`))
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	again, _, err := spec.LoadRunSpec(resolved)
	if err != nil {
		t.Fatalf("a resolved document must load again: %v", err)
	}
	if again.WorkloadPreset == nil || again.Workload.Preset != nil || again.Workload.Dataset == nil {
		t.Errorf("reloaded workload = %+v, preset %+v", again.Workload, again.WorkloadPreset)
	}
}

// TestASizedPresetsPoolFollowsTheKVCache: prefix-overflow sizes its pool to
// overflow_factor x kv_capacity_tokens, in whole groups of its prefix; groups
// given are taken as they are; without a pool the preset's own groups apply.
// The groups are in the expanded workload, so two sizes are two workload hashes.
func TestASizedPresetsPoolFollowsTheKVCache(t *testing.T) {
	expand := func(pool string) spec.RunSpec {
		t.Helper()
		block := `{"preset": "prefix-overflow@1", "streaming": true` + pool + `}`
		runSpec, _, err := spec.LoadRunSpec(presetRunSpec("loadgen", block))
		if err != nil {
			t.Fatal(err)
		}
		return runSpec
	}
	groups := func(runSpec spec.RunSpec) int { return runSpec.Workload.Dataset.SharedPrefix.Groups }

	// 3 x 37,000 tokens over 1536-token prefixes: 72.3, so 73 groups.
	sized := expand(`, "pool": {"kv_capacity_tokens": 37000}`)
	if groups(sized) != 73 || *sized.Workload.Pool.Groups != 73 || *sized.Workload.Pool.OverflowFactor != 3 || *sized.Workload.Pool.KvCapacityTokens != 37000 {
		t.Errorf("sized pool: groups %d, pool %+v", groups(sized), sized.Workload.Pool)
	}
	if doubled := expand(`, "pool": {"kv_capacity_tokens": 37000, "overflow_factor": 2}`); groups(doubled) != 49 {
		t.Errorf("2x 37,000 tokens: %d groups, want 49", groups(doubled))
	}
	if given := expand(`, "pool": {"groups": 10}`); groups(given) != 10 || given.Workload.Pool.KvCapacityTokens != nil {
		t.Errorf("given groups: %d, pool %+v", groups(given), given.Workload.Pool)
	}
	plain := expand(``)
	if groups(plain) != 64 || plain.Workload.Pool != nil {
		t.Errorf("no pool: %d groups, pool %+v", groups(plain), plain.Workload.Pool)
	}
	hash := func(runSpec spec.RunSpec) string {
		t.Helper()
		value, err := workload.Hash(runSpec.Workload, workload.Options{})
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	if hash(sized) == hash(plain) {
		t.Error("two pool sizes share a workload hash")
	}
	if again := expand(`, "pool": {"groups": 73}`); hash(again) != hash(sized) {
		t.Error("the same groups, sized or given, hash differently")
	}

	// The resolved document loads again with its sized pool unchanged.
	resolved, err := json.Marshal(sized)
	if err != nil {
		t.Fatal(err)
	}
	reloaded, _, err := spec.LoadRunSpec(resolved)
	if err != nil {
		t.Fatalf("a resolved document with a sized pool must load again: %v", err)
	}
	if groups(reloaded) != 73 || hash(reloaded) != hash(sized) {
		t.Errorf("reloaded: %d groups", groups(reloaded))
	}
}

// TestPoolRefusals: a pool needs a sized preset and exactly one of groups or
// kv_capacity_tokens, and overflow_factor goes with kv_capacity_tokens.
func TestPoolRefusals(t *testing.T) {
	for name, c := range map[string]struct{ workload, message string }{
		"unsized preset": {`{"preset": "agent-prefix@1", "streaming": true, "pool": {"groups": 10}}`, "agent-prefix@1 has no pool_sizing"},
		"both":           {`{"preset": "prefix-overflow@1", "streaming": true, "pool": {"groups": 10, "kv_capacity_tokens": 1000}}`, "not both"},
		"neither":        {`{"preset": "prefix-overflow@1", "streaming": true, "pool": {}}`, "give groups or kv_capacity_tokens"},
		"factor alone":   {`{"preset": "prefix-overflow@1", "streaming": true, "pool": {"groups": 10, "overflow_factor": 2}}`, "overflow_factor sizes the pool against kv_capacity_tokens"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := spec.LoadRunSpec(presetRunSpec("loadgen", c.workload)); err == nil || !strings.Contains(err.Error(), c.message) {
				t.Errorf("err = %v, want one containing %q", err, c.message)
			}
		})
	}
}

// TestSizedPresetsHaveSharedPrefixes: pool_sizing sizes dataset.shared_prefix,
// so every preset with it must have one.
func TestSizedPresetsHaveSharedPrefixes(t *testing.T) {
	presets, err := spec.WorkloadPresets()
	if err != nil {
		t.Fatal(err)
	}
	for _, preset := range presets {
		if preset.PoolSizing != nil && preset.Workload.Dataset.SharedPrefix == nil {
			t.Errorf("%s has pool_sizing and no shared_prefix", preset.Name)
		}
	}
}

// TestAPoolBeyondAnyCacheIsRefused: a capacity given in bytes or blocks, or a
// factor that overflows, would size millions of groups (or overflow int):
// beyond MaxPoolGroups, sizing refuses and says what is likely wrong. An exact
// multiple sizes exactly; a pool at the bound is taken.
func TestAPoolBeyondAnyCacheIsRefused(t *testing.T) {
	load := func(pool string) (spec.RunSpec, error) {
		runSpec, _, err := spec.LoadRunSpec(presetRunSpec("loadgen", `{"preset": "prefix-overflow@1", "streaming": true, "pool": `+pool+`}`))
		return runSpec, err
	}
	// 8e9 bytes of KV read as tokens: 15.6 million groups.
	if _, err := load(`{"kv_capacity_tokens": 8000000000}`); err == nil {
		t.Error("a capacity beyond the schema's maximum loaded")
	}
	if _, err := load(`{"kv_capacity_tokens": 900000000, "overflow_factor": 100}`); err == nil || !strings.Contains(err.Error(), "is kv_capacity_tokens in tokens, not bytes or blocks?") {
		t.Errorf("err = %v", err)
	}
	if _, err := load(`{"groups": 100001}`); err == nil {
		t.Error("groups beyond the bound loaded")
	}
	// 4 x 1536 tokens at factor 3: exactly 12 groups.
	if runSpec, err := load(`{"kv_capacity_tokens": 6144}`); err != nil || runSpec.Workload.Dataset.SharedPrefix.Groups != 12 {
		t.Errorf("exact multiple: %v, %+v", err, runSpec.Workload.Pool)
	}
	if runSpec, err := load(`{"groups": 100000}`); err != nil || runSpec.Workload.Dataset.SharedPrefix.Groups != spec.MaxPoolGroups {
		t.Errorf("pool at the bound: %v", err)
	}
}
