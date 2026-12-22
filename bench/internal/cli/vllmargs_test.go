package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeKnobs(t *testing.T, document string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "knobs.json")
	if err := os.WriteFile(path, []byte(document), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestVLLMArgsSpellsKnobsAsFlags: the deployer's args come from the knob
// table, as a JSON array; an unknown knob is an invalid input (exit 2).
func TestVLLMArgsSpellsKnobsAsFlags(t *testing.T) {
	got := run("vllm-args", "--knobs", writeKnobs(t, `{"vllm.max_num_seqs": 256, "vllm.enable_prefix_caching": false}`))
	if got.code != ExitOK {
		t.Fatalf("exit %d: %s", got.code, got.stderr)
	}
	var args []string
	if err := json.Unmarshal([]byte(got.stdout), &args); err != nil {
		t.Fatalf("not a JSON array: %v\n%s", err, got.stdout)
	}
	if !slices.Equal(args, []string{"--max-num-seqs=256", "--disable-prefix-caching"}) {
		t.Errorf("args = %q", args)
	}
	if empty := run("vllm-args", "--knobs", writeKnobs(t, `{}`)); strings.TrimSpace(empty.stdout) != "[]" {
		t.Errorf("no knobs print [], got %q", empty.stdout)
	}
	if bad := run("vllm-args", "--knobs", writeKnobs(t, `{"vllm.nope": 1}`)); bad.code != ExitInvalidSpec || !strings.Contains(bad.stderr, "vllm.nope") {
		t.Errorf("unknown knob: exit %d, stderr %q", bad.code, bad.stderr)
	}
}

// TestLMCacheArgsRendersBothSides: the server's flags and vLLM's connector arg
// as one JSON object; a combination LMCache refuses is an invalid input.
func TestLMCacheArgsRendersBothSides(t *testing.T) {
	knobs := writeKnobs(t, `{"lmcache.l1_size_gb": 20, "lmcache.eviction_policy": "LRU", "lmcache.supported_transfer_mode": "auto", "lmcache.mp.lazy_offload": true}`)
	got := run("lmcache-args", "--knobs", knobs, "--server-url", "tcp://127.0.0.1:6555", "--shared-memory-pool")
	if got.code != ExitOK {
		t.Fatalf("exit %d: %s", got.code, got.stderr)
	}
	var rendered struct {
		ServerArgs []string `json:"server_args"`
		VLLMArgs   []string `json:"vllm_args"`
	}
	if err := json.Unmarshal([]byte(got.stdout), &rendered); err != nil {
		t.Fatalf("not the JSON object: %v\n%s", err, got.stdout)
	}
	if !slices.Equal(rendered.ServerArgs, []string{"--eviction-policy=LRU", "--l1-size-gb=20", "--supported-transfer-mode=auto", "--no-l1-use-lazy"}) || len(rendered.VLLMArgs) != 1 || !strings.Contains(rendered.VLLMArgs[0], `"lmcache.mp.lazy_offload":true`) {
		t.Errorf("rendered %+v", rendered)
	}
	refused := run("lmcache-args", "--knobs", writeKnobs(t, `{"lmcache.mp.lazy_offload": true, "lmcache.mp.save_unfull_chunk": true}`), "--server-url", "tcp://127.0.0.1:6555")
	if refused.code != ExitInvalidSpec || !strings.Contains(refused.stderr, "lazy offload") {
		t.Errorf("refused combination: exit %d, stderr %q", refused.code, refused.stderr)
	}
	if noURL := run("lmcache-args", "--knobs", knobs); noURL.code != ExitInvalidSpec || !strings.Contains(noURL.stderr, "server-url") {
		t.Errorf("no --server-url: exit %d, stderr %q", noURL.code, noURL.stderr)
	}
}

// TestLMCacheArgsAddsADiskTier: --disk-tier-gb with --disk-path ends the server's args with the
// capped fs_native adapter; one without the other is a usage error.
func TestLMCacheArgsAddsADiskTier(t *testing.T) {
	knobs := writeKnobs(t, `{"lmcache.l1_size_gb": 4, "lmcache.eviction_policy": "LRU"}`)
	got := run("lmcache-args", "--knobs", knobs, "--server-url", "tcp://127.0.0.1:5555", "--disk-tier-gb", "8", "--disk-path", "/var/cache/lmcache")
	if got.code != ExitOK {
		t.Fatalf("exit %d: %s", got.code, got.stderr)
	}
	var rendered struct {
		ServerArgs []string `json:"server_args"`
	}
	if err := json.Unmarshal([]byte(got.stdout), &rendered); err != nil {
		t.Fatalf("not the JSON object: %v\n%s", err, got.stdout)
	}
	if len(rendered.ServerArgs) != 3 || !strings.HasPrefix(rendered.ServerArgs[2], `--l2-adapter={"type":"fs_native","base_path":"/var/cache/lmcache","max_capacity_gb":8,`) {
		t.Errorf("server args %q", rendered.ServerArgs)
	}
	if zero := run("lmcache-args", "--knobs", knobs, "--server-url", "tcp://127.0.0.1:5555", "--disk-tier-gb", "0", "--disk-path", "/d"); zero.code != ExitInvalidSpec || !strings.Contains(zero.stderr, "not a size") {
		t.Errorf("--disk-tier-gb 0: exit %d, stderr %q", zero.code, zero.stderr)
	}
	for _, half := range [][]string{{"--disk-tier-gb", "8"}, {"--disk-path", "/var/cache/lmcache"}} {
		args := append([]string{"lmcache-args", "--knobs", knobs, "--server-url", "tcp://127.0.0.1:5555"}, half...)
		if alone := run(args...); alone.code != ExitInvalidSpec || !strings.Contains(alone.stderr, "go together") {
			t.Errorf("%v alone: exit %d, stderr %q", half, alone.code, alone.stderr)
		}
	}
}

// TestRedactArgsReadsStdin: the api hands over what a launcher reported, which
// may hold a credential, so it goes through neither a file nor the arguments.
func TestRedactArgsReadsStdin(t *testing.T) {
	redact := func(stdin string) (string, error) {
		command := exec.Command(os.Args[0], "redact-args")
		command.Env = append(os.Environ(), runAsCLIEnv+"=1")
		command.Stdin = strings.NewReader(stdin)
		output, err := command.Output()
		return strings.TrimSpace(string(output)), err
	}
	got, err := redact(`["m", "--max-num-seqs=8", "--api-key", "sentinel-secret"]`)
	if want := `["m","--max-num-seqs=8","--api-key","[REDACTED]"]`; err != nil || got != want {
		t.Errorf("redact-args = %s (%v), want %s", got, err, want)
	}
	for _, bad := range []string{``, `{}`, `["m", 8000]`} {
		if got, err := redact(bad); err == nil || got != "" {
			t.Errorf("redact-args of %q = %q, want a refusal and no output", bad, got)
		}
	}
}
