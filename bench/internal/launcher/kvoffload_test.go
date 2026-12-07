package launcher

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/servtuner/servtuner/bench/internal/spec"
	"github.com/servtuner/servtuner/bench/internal/target"
)

// fakeLMCache logs its args and the environment the launcher gave it, exits
// like a failed boot when LMCACHE_LOG_LEVEL is FAIL, and otherwise marks itself
// running (a file beside it) and serves until stopped, holding 5 GiB of the
// fake host's 8 GiB available while it runs. Its frontend is a test
// server that answers only while that file exists: the launcher polls
// --http-host and --http-port.
const fakeLMCache = `#!/bin/sh
echo "args: $*"
echo "do not track: $DO_NOT_TRACK track usage: $LMCACHE_TRACK_USAGE level: $LMCACHE_LOG_LEVEL"
if [ "$LMCACHE_LOG_LEVEL" = "FAIL" ]; then
  echo "RuntimeError: cudaHostAlloc failed: 2"
  exit 1
fi
marker="$(dirname "$0")/lmcache-running"
meminfo="$(dirname "$0")/proc/meminfo"
# The trap comes first: a stop that arrives as soon as the marker exists must still remove it.
trap 'rm -f "$marker"; [ -f "$meminfo" ] && printf "MemTotal: 16777216 kB\nMemAvailable: 8388608 kB\n" > "$meminfo"; exit 0' TERM
touch "$marker"
# Pinning the memory tier takes memory from the host until the server stops.
[ -f "$meminfo" ] && printf 'MemTotal: 16777216 kB\nMemAvailable: 3145728 kB\n' > "$meminfo"
sleep 300 &
wait
`

// frontend is a stand-in LMCache frontend: /healthcheck answers status while
// the fake LMCache in dir runs, and 503 otherwise; with always it answers
// status regardless, as another process holding the port would.
func frontend(t *testing.T, dir string, status int, always bool) (host, port string) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthcheck" {
			return
		}
		if _, err := os.Stat(filepath.Join(dir, "lmcache-running")); err == nil || always {
			w.WriteHeader(status)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)
	host, port, _ = net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
	return host, port
}

// newKVOffloadLauncher is newTestLauncher with SGLang, an lmcache executable,
// a key file for its frontend, a short boot timeout, and meminfo saying 8 GiB
// is available.
func newKVOffloadLauncher(t *testing.T, vllm string) (*Launcher, *httptest.Server, string) {
	t.Helper()
	dir := t.TempDir()
	for name, script := range map[string]string{"vllm": fakeVLLM, "lmcache": fakeLMCache, "python": fakeSGLangPython} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if vllm == "" {
		vllm = filepath.Join(dir, "vllm")
	}
	proc := filepath.Join(dir, "proc")
	if err := os.MkdirAll(proc, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proc, "meminfo"), []byte("MemTotal: 16777216 kB\nMemAvailable: 8388608 kB\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "lmcache-key"), []byte("lmcache-test-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l := New(Options{
		VLLM: vllm, SGLangPython: filepath.Join(dir, "python"), LMCache: filepath.Join(dir, "lmcache"),
		LMCacheKeyFile: filepath.Join(dir, "lmcache-key"), LogDir: dir, Token: token,
		BaseEnv: []string{"PATH=" + os.Getenv("PATH")}, ProcDir: proc, KVOffloadBootTimeout: 2 * time.Second,
	})
	server := httptest.NewServer(l.Handler())
	t.Cleanup(func() {
		l.Stop()
		server.Close()
	})
	return l, server, dir
}

func withKVOffload(host, port string, extra ...string) map[string]any {
	return map[string]any{
		"server": ServerVLLM, "args": []string{"--model", "m"},
		"kv_offload": map[string]any{
			"args": append([]string{"--http-host", host, "--http-port", port, "--l1-size-gb", "2", "--eviction-policy", "LRU"}, extra...),
			"env":  map[string]string{"LMCACHE_LOG_LEVEL": "DEBUG"},
		},
	}
}

func withKVEnv(body map[string]any, env map[string]string) map[string]any {
	body["kv_offload"].(map[string]any)["env"] = env
	return body
}

func readLog(t *testing.T, server *httptest.Server, process string) string {
	t.Helper()
	response, body := call(t, server, http.MethodGet, "/server/log?process="+process, nil)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("log %s: %d %s", process, response.StatusCode, body)
	}
	return string(body)
}

// TestKVOffloadStartsBeforeVLLMAndStopsWithIt: LMCache starts first with its
// args, the frontend key file and usage statistics off, vLLM after it is
// healthy; GET /server shows both, and DELETE stops both.
func TestKVOffloadStartsBeforeVLLMAndStopsWithIt(t *testing.T) {
	_, server, dir := newKVOffloadLauncher(t, "")
	host, port := frontend(t, dir, http.StatusOK, false)
	response, body := call(t, server, http.MethodPut, "/server", withKVOffload(host, port))
	if response.StatusCode != http.StatusOK {
		t.Fatalf("PUT /server: %d %s", response.StatusCode, body)
	}
	got := status(t, server)
	if got.State != StateRunning || got.KVOffload == nil || got.KVOffload.State != StateRunning || got.KVOffload.PID == 0 {
		t.Fatalf("status %+v, kv_offload %+v", got, got.KVOffload)
	}
	log := readLog(t, server, kvOffloadProcess)
	for _, want := range []string{"args: server --http-host " + host, "--l1-size-gb 2", "--api-key-file", "do not track: 1 track usage: false level: DEBUG"} {
		if !strings.Contains(log, want) {
			t.Errorf("LMCache's log lacks %q:\n%s", want, log)
		}
	}
	// vLLM's connector imports LMCache: its usage statistics are off there too.
	eventually(t, func() bool {
		_, vllmLog := call(t, server, http.MethodGet, "/server/log", nil)
		return strings.Contains(string(vllmLog), "vllm do not track: 1")
	}, "DO_NOT_TRACK=1 in vLLM's environment")
	// The server's key guards the request port vLLM's connector talks to: vLLM gets the same key file.
	if _, vllmLog := call(t, server, http.MethodGet, "/server/log", nil); !strings.Contains(string(vllmLog), "lmcache key file: "+filepath.Join(dir, "lmcache-key")) {
		t.Errorf("vLLM's environment lacks LMCache's key file:\n%s", vllmLog)
	}
	call(t, server, http.MethodDelete, "/server", nil)
	stopped := status(t, server)
	if stopped.State != StateStopped || stopped.KVOffload == nil || stopped.KVOffload.State != StateStopped {
		t.Errorf("after DELETE: %+v, kv_offload %+v", stopped, stopped.KVOffload)
	}
}

// TestKVOffloadRequestsAreChecked: LMCache only beside vLLM, only on a host
// that runs it, only allowlisted flags spelled in full, the frontend on
// loopback without a key, only the log level in its environment, and a memory
// tier the host has room for.
func TestKVOffloadRequestsAreChecked(t *testing.T) {
	l, server, dir := newKVOffloadLauncher(t, "")
	l.options.LMCacheKeyFile = "" // a launcher without LMCache's key, before any request
	host, port := frontend(t, dir, http.StatusOK, false)
	sglang := withKVOffload(host, port)
	sglang["server"] = ServerSGLang
	for name, testCase := range map[string]struct {
		body map[string]any
		want string
	}{
		"beside SGLang":                 {sglang, "beside vLLM only"},
		"a key file":                    {withKVOffload(host, port, "--api-key-file", "/tmp/k"), "--api-key-file is not a flag"},
		"an abbreviated key file":       {withKVOffload(host, port, "--http-api-key-f", "/tmp/k"), "--http-api-key-f is not a flag"},
		"a load policy class":           {withKVOffload(host, port, "--kv-load-policy=pkg.mod:Class"), "--kv-load-policy is not a flag"},
		"abbreviated remote scripts":    {withKVOffload(host, port, "--run-script-api"), "--run-script-api is not a flag"},
		"a storage adapter":             {withKVOffload(host, port, "--l2-adapter", `{"type":"plugin"}`), "--l2-adapter is not a flag"},
		"a path to write":               {withKVOffload(host, port, "--trace-output", "/etc/x"), "--trace-output is not a flag"},
		"a frontend off loopback":       {withKVOffload(host, port, "--http-host", "0.0.0.0"), "without a key LMCache's frontend listens on loopback only"},
		"off loopback, inline":          {withKVOffload(host, port, "--http-host=0.0.0.0"), "without a key"},
		"off loopback, given last":      {withKVOffload(host, port, "--http-host", "127.0.0.1", "--http-host", "192.0.2.7"), "without a key"},
		"an empty host":                 {withKVOffload(host, port, "--http-host="), "without a key"},
		"a flag hidden as a value":      {withKVOffload(host, port, "--chunk-size", "--http-host=0.0.0.0"), "--chunk-size needs a value, not the flag"},
		"a switch given a value":        {withKVOffload(host, port, "--no-l1-use-lazy=yes"), "--no-l1-use-lazy takes no value"},
		"usage statistics on":           {withKVEnv(withKVOffload(host, port), map[string]string{"LMCACHE_TRACK_USAGE": "true"}), "LMCACHE_TRACK_USAGE is not one a request may set"},
		"a key in the environment":      {withKVEnv(withKVOffload(host, port), map[string]string{"LMCACHE_HTTP_API_KEY": "mine"}), "LMCACHE_HTTP_API_KEY is not one a request may set"},
		"another variable":              {withKVEnv(withKVOffload(host, port), map[string]string{"PYTHONPATH": "/tmp"}), "PYTHONPATH is not one a request may set"},
		"more memory than free":         {withKVOffload(host, port, "--l1-size-gb", "12"), "more than the 8.0 GiB this host has available"},
		"a memory tier that is no size": {withKVOffload(host, port, "--l1-size-gb", "NaN"), "is not a positive number"},
	} {
		response, body := call(t, server, http.MethodPut, "/server", testCase.body)
		if response.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), testCase.want) {
			t.Errorf("%s: %d %s, want 400 with %q", name, response.StatusCode, body, testCase.want)
		}
	}
	if got := status(t, server); got.State != StateNone || got.KVOffload != nil {
		t.Errorf("a refused request started something: %+v", got)
	}
	_, plainServer := newTestLauncher(t)
	if response, body := call(t, plainServer, http.MethodPut, "/server", withKVOffload(host, port)); response.StatusCode != http.StatusBadRequest ||
		!strings.Contains(string(body), "runs no LMCache") {
		t.Errorf("a host without LMCache: %d %s", response.StatusCode, body)
	}
}

// TestKeyedKVOffloadOpensOnTheNetwork: with LMCache's key, the frontend may
// listen on every address (servtuner reads it from off the host), and the
// launcher still polls it on loopback.
func TestKeyedKVOffloadOpensOnTheNetwork(t *testing.T) {
	// The test frontend listens on 127.0.0.1, where the launcher must poll 0.0.0.0.
	_, server, dir := newKVOffloadLauncher(t, "")
	_, port := frontend(t, dir, http.StatusOK, false)
	response, body := call(t, server, http.MethodPut, "/server", withKVOffload("0.0.0.0", port))
	if response.StatusCode != http.StatusOK {
		t.Fatalf("--http-host 0.0.0.0 with a key: %d %s", response.StatusCode, body)
	}
	if log := readLog(t, server, kvOffloadProcess); !strings.Contains(log, "--http-host 0.0.0.0") || !strings.Contains(log, "--api-key-file") {
		t.Errorf("LMCache's log lacks the host or the key:\n%s", log)
	}
	call(t, server, http.MethodDelete, "/server", nil)
	// Loopback stays allowed with a key.
	_, port = frontend(t, dir, http.StatusOK, false)
	if response, body := call(t, server, http.MethodPut, "/server", withKVOffload("127.0.0.1", port)); response.StatusCode != http.StatusOK {
		t.Errorf("--http-host 127.0.0.1 with a key: %d %s", response.StatusCode, body)
	}
	call(t, server, http.MethodDelete, "/server", nil)
	// The key file is read at each request: emptied since the launcher started, it no longer opens the frontend.
	if err := os.WriteFile(filepath.Join(dir, "lmcache-key"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if response, body := call(t, server, http.MethodPut, "/server", withKVOffload("0.0.0.0", port)); response.StatusCode != http.StatusBadRequest ||
		!strings.Contains(string(body), "without a key") {
		t.Errorf("an emptied key file: %d %s, want 400", response.StatusCode, body)
	}
	if got := frontendURL([]string{"--http-host", "0.0.0.0", "--http-port", "9000"}); got != "http://127.0.0.1:9000" {
		t.Errorf("frontendURL for 0.0.0.0 = %s, want loopback", got)
	}
	if got := frontendURL([]string{"--http-host=::", "--http-port=9000"}); got != "http://[::1]:9000" {
		t.Errorf("frontendURL for :: = %s, want loopback", got)
	}
}

// TestKVOffloadThatFailsToBootStartsNoVLLM: an LMCache that exits while
// booting, or whose frontend never answers, fails the request, and vLLM never
// starts.
func TestKVOffloadThatFailsToBootStartsNoVLLM(t *testing.T) {
	for name, testCase := range map[string]struct {
		status int
		level  string
		want   string
	}{
		"exits while booting":    {http.StatusOK, "FAIL", "exited while booting"},
		"frontend never healthy": {http.StatusServiceUnavailable, "INFO", "did not answer in time"},
	} {
		_, server, dir := newKVOffloadLauncher(t, "")
		host, port := frontend(t, dir, testCase.status, false)
		response, body := call(t, server, http.MethodPut, "/server", withKVEnv(withKVOffload(host, port), map[string]string{"LMCACHE_LOG_LEVEL": testCase.level}))
		if response.StatusCode != http.StatusInternalServerError || !strings.Contains(string(body), testCase.want) ||
			!strings.Contains(string(body), "process=kv_offload") {
			t.Errorf("%s: %d %s", name, response.StatusCode, body)
		}
		got := status(t, server)
		if got.State != StateNone || got.KVOffload == nil || got.KVOffload.State == StateRunning {
			t.Errorf("%s: vLLM %s, LMCache %+v; want no vLLM and LMCache not running", name, got.State, got.KVOffload)
		}
	}
}

// TestAVLLMThatCannotStartStopsLMCache: the pair starts together or not at all.
func TestAVLLMThatCannotStartStopsLMCache(t *testing.T) {
	_, server, dir := newKVOffloadLauncher(t, "/nonexistent/vllm")
	host, port := frontend(t, dir, http.StatusOK, false)
	response, body := call(t, server, http.MethodPut, "/server", withKVOffload(host, port))
	if response.StatusCode != http.StatusInternalServerError {
		t.Fatalf("PUT /server: %d %s", response.StatusCode, body)
	}
	if got := status(t, server); got.KVOffload == nil || got.KVOffload.State != StateStopped {
		t.Errorf("LMCache after vLLM failed to start: %+v", got.KVOffload)
	}
}

// startPair starts vLLM with LMCache beside it and returns their status.
func startPair(t *testing.T, server *httptest.Server, dir string) Status {
	t.Helper()
	host, port := frontend(t, dir, http.StatusOK, false)
	if response, body := call(t, server, http.MethodPut, "/server", withKVOffload(host, port)); response.StatusCode != http.StatusOK {
		t.Fatalf("PUT /server: %d %s", response.StatusCode, body)
	}
	got := status(t, server)
	if got.State != StateRunning || got.KVOffload == nil || got.KVOffload.State != StateRunning {
		t.Fatalf("status %+v, kv_offload %+v", got, got.KVOffload)
	}
	return got
}

// TestAVLLMThatExitsStopsLMCache: a vLLM that exits after it started (in boot
// or later) takes the LMCache started with it down too, and GET /server shows
// both down.
func TestAVLLMThatExitsStopsLMCache(t *testing.T) {
	_, server, dir := newKVOffloadLauncher(t, "")
	started := startPair(t, server, dir)
	if err := syscall.Kill(-started.PID, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool {
		got := status(t, server)
		return got.State == StateExited && got.KVOffload.State == StateStopped
	}, "vLLM exited and LMCache stopped")
	eventually(t, func() bool {
		_, err := os.Stat(filepath.Join(dir, "lmcache-running"))
		return os.IsNotExist(err)
	}, "the fake LMCache to end")
}

// TestAnLMCacheThatExitsLeavesVLLMServing: vLLM keeps serving without the
// offload tier when LMCache exits, so the launcher only reports it.
func TestAnLMCacheThatExitsLeavesVLLMServing(t *testing.T) {
	_, server, dir := newKVOffloadLauncher(t, "")
	started := startPair(t, server, dir)
	if err := syscall.Kill(-started.KVOffload.PID, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return status(t, server).KVOffload.State == StateExited }, "LMCache exited")
	if got := status(t, server); got.State != StateRunning || got.PID != started.PID {
		t.Errorf("vLLM after LMCache exited: %+v; want the same vLLM running", got)
	}
}

// TestAPortAnotherProcessAnswersIsRefused: a frontend that already answers
// before LMCache starts is someone else's, so the start is refused (400: the
// request's port is the problem) rather than taken for this LMCache.
func TestAPortAnotherProcessAnswersIsRefused(t *testing.T) {
	_, server, dir := newKVOffloadLauncher(t, "")
	host, port := frontend(t, dir, http.StatusOK, true)
	response, body := call(t, server, http.MethodPut, "/server", withKVOffload(host, port))
	if response.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "another process already answers") {
		t.Fatalf("PUT /server: %d %s", response.StatusCode, body)
	}
	if got := status(t, server); got.State != StateNone || got.KVOffload != nil {
		t.Errorf("something started: %+v", got)
	}
}

// TestAStopCancelsAStartWaitingForLMCache: a DELETE while LMCache boots ends
// the wait instead of letting it run to the boot timeout, and starts no vLLM.
func TestAStopCancelsAStartWaitingForLMCache(t *testing.T) {
	l, server, dir := newKVOffloadLauncher(t, "")
	l.options.KVOffloadBootTimeout = time.Hour // only the DELETE can end the wait within the test
	host, port := frontend(t, dir, http.StatusServiceUnavailable, false)
	result := make(chan string, 1)
	go func() {
		_, body := call(t, server, http.MethodPut, "/server", withKVOffload(host, port))
		result <- string(body)
	}()
	eventually(t, func() bool {
		got := status(t, server)
		return got.KVOffload != nil && got.KVOffload.State == StateRunning
	}, "LMCache booting")
	call(t, server, http.MethodDelete, "/server", nil)
	if body := <-result; !strings.Contains(body, "cancelled") {
		t.Errorf("PUT after DELETE: %s", body)
	}
	if got := status(t, server); got.State != StateNone || got.KVOffload == nil || got.KVOffload.State == StateRunning {
		t.Errorf("after DELETE: vLLM %s, LMCache %+v", got.State, got.KVOffload)
	}
}

// TestAStartWithoutKVOffloadShowsNone: a later start of vLLM alone leaves no
// stale LMCache in the status.
func TestAStartWithoutKVOffloadShowsNone(t *testing.T) {
	_, server, dir := newKVOffloadLauncher(t, "")
	host, port := frontend(t, dir, http.StatusOK, false)
	if response, body := call(t, server, http.MethodPut, "/server", withKVOffload(host, port)); response.StatusCode != http.StatusOK {
		t.Fatalf("with LMCache: %d %s", response.StatusCode, body)
	}
	if response, body := call(t, server, http.MethodPut, "/server", map[string]any{"server": ServerVLLM, "args": []string{"--model", "m"}}); response.StatusCode != http.StatusOK {
		t.Fatalf("without: %d %s", response.StatusCode, body)
	}
	if got := status(t, server); got.State != StateRunning || got.KVOffload != nil {
		t.Errorf("status %+v, kv_offload %+v; want vLLM alone", got, got.KVOffload)
	}
}

// TestLogNamesItsProcess: ?process= picks the server's or LMCache's log, and
// refuses anything else.
func TestLogNamesItsProcess(t *testing.T) {
	_, server, _ := newKVOffloadLauncher(t, "")
	response, body := call(t, server, http.MethodGet, "/server/log?process=other", nil)
	var problem map[string]string
	_ = json.Unmarshal(body, &problem)
	if response.StatusCode != http.StatusBadRequest || !strings.Contains(problem["error"], "server or kv_offload") {
		t.Errorf("unknown process: %d %s", response.StatusCode, body)
	}
	if response, _ := call(t, server, http.MethodGet, "/server/log?process=server", nil); response.StatusCode != http.StatusOK {
		t.Errorf("process=server: %d", response.StatusCode)
	}
}

// TestEveryLMCacheKnobPassesTheLauncher: every server flag the LMCache knob
// catalog renders (and its negative spelling) is one the launcher passes, with
// the same arity, so a knob that deploys on Kubernetes deploys on a host too.
func TestEveryLMCacheKnobPassesTheLauncher(t *testing.T) {
	catalog, err := target.LMCacheKnobCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, knob := range catalog.Knobs {
		if !strings.HasPrefix(knob.Name, "lmcache.") || strings.HasPrefix(knob.Name, "lmcache.mp.") || knob.Flag == "" {
			continue // a connector setting: it goes in vLLM's --kv-transfer-config
		}
		takesValue, allowed := kvOffloadFlags[knob.Flag]
		if wantValue := knob.Kind != spec.KnobKindBoolean && knob.Kind != spec.KnobKindSwitch; !allowed || takesValue != wantValue {
			t.Errorf("%s: %s allowed %v with a value %v, want allowed with a value %v", knob.Name, knob.Flag, allowed, takesValue, wantValue)
		}
		for _, negative := range knob.NegativeFlags {
			if takesValue, allowed := kvOffloadFlags[negative]; !allowed || takesValue {
				t.Errorf("%s: %s is not allowed as a flag without a value", knob.Name, negative)
			}
		}
	}
}

// TestARedeployCountsTheMemoryTheOldTierHeld: the memory tier is checked
// once the pair it replaces has stopped, so a redeploy of a tier larger than
// what is free while the old one runs still starts.
func TestARedeployCountsTheMemoryTheOldTierHeld(t *testing.T) {
	_, server, dir := newKVOffloadLauncher(t, "")
	host, port := frontend(t, dir, http.StatusOK, false)
	body := withKVOffload(host, port, "--l1-size-gb", "6") // 8 GiB free, 3 while it runs
	for attempt := range 2 {
		if response, answer := call(t, server, http.MethodPut, "/server", body); response.StatusCode != http.StatusOK {
			t.Fatalf("deploy %d: %d %s", attempt+1, response.StatusCode, answer)
		}
	}
	if got := status(t, server); got.KVOffload == nil || got.KVOffload.State != StateRunning {
		t.Errorf("after the redeploy: %+v", got.KVOffload)
	}
}

// TestATierNoStopCouldFitLeavesTheRunningPair: a tier larger than the host's
// whole memory, or not a number, is refused before anything stops, so the
// pair already running keeps running.
func TestATierNoStopCouldFitLeavesTheRunningPair(t *testing.T) {
	_, server, dir := newKVOffloadLauncher(t, "")
	host, port := frontend(t, dir, http.StatusOK, false)
	if response, answer := call(t, server, http.MethodPut, "/server", withKVOffload(host, port)); response.StatusCode != http.StatusOK {
		t.Fatalf("first deploy: %d %s", response.StatusCode, answer)
	}
	for tier, want := range map[string]string{"20": "more than the 16.0 GiB this host has in all", "lots": "is not a positive number"} {
		response, answer := call(t, server, http.MethodPut, "/server", withKVOffload(host, port, "--l1-size-gb", tier))
		if response.StatusCode != http.StatusBadRequest || !strings.Contains(string(answer), want) {
			t.Errorf("tier %s: %d %s, want 400 with %q", tier, response.StatusCode, answer, want)
		}
	}
	if got := status(t, server); got.State != StateRunning || got.KVOffload == nil || got.KVOffload.State != StateRunning {
		t.Errorf("the running pair was stopped: %+v, kv_offload %+v", got, got.KVOffload)
	}
}
