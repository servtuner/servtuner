package launcher

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeLMCache logs its args and the environment the launcher gave it, exits
// like a failed boot on --fail, and otherwise serves until stopped. Its
// frontend is a test server: the launcher polls --http-host and --http-port.
const fakeLMCache = `#!/bin/sh
echo "args: $*"
echo "do not track: $DO_NOT_TRACK track usage: $LMCACHE_TRACK_USAGE level: $LMCACHE_LOG_LEVEL"
for arg in "$@"; do
  if [ "$arg" = "--fail" ]; then
    echo "RuntimeError: cudaHostAlloc failed: 2"
    exit 1
  fi
done
trap 'exit 0' TERM
sleep 300 &
wait
`

// frontend is a stand-in LMCache frontend answering /healthcheck with status.
func frontend(t *testing.T, status int) (host, port string) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthcheck" {
			w.WriteHeader(status)
		}
	}))
	t.Cleanup(server.Close)
	host, port, _ = net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
	return host, port
}

// newKVOffloadLauncher is newTestLauncher with an lmcache executable, a key
// file for its frontend, a short boot timeout, and meminfo saying 8 GiB is available.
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
	l := New(Options{
		VLLM: vllm, SGLangPython: filepath.Join(dir, "python"), LMCache: filepath.Join(dir, "lmcache"), LMCacheKeyFile: filepath.Join(dir, "lmcache-key"),
		LogDir: dir, Token: token, BaseEnv: []string{"PATH=" + os.Getenv("PATH")}, ProcDir: proc,
		KVOffloadBootTimeout: 2 * time.Second,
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
	_, server, _ := newKVOffloadLauncher(t, "")
	host, port := frontend(t, http.StatusOK)
	response, body := call(t, server, http.MethodPut, "/server", withKVOffload(host, port))
	if response.StatusCode != http.StatusOK {
		t.Fatalf("PUT /server: %d %s", response.StatusCode, body)
	}
	got := status(t, server)
	if got.State != StateRunning || got.KVOffload == nil || got.KVOffload.State != StateRunning || got.KVOffload.PID == 0 {
		t.Fatalf("status %+v, kv_offload %+v", got, got.KVOffload)
	}
	eventually(t, func() bool { return strings.Contains(readLog(t, server, kvOffloadProcess), "do not track") }, "LMCache's log")
	log := readLog(t, server, kvOffloadProcess)
	for _, want := range []string{"args: server --http-host " + host, "--l1-size-gb 2", "--api-key-file", "do not track: 1 track usage: false level: DEBUG"} {
		if !strings.Contains(log, want) {
			t.Errorf("LMCache's log lacks %q:\n%s", want, log)
		}
	}
	call(t, server, http.MethodDelete, "/server", nil)
	stopped := status(t, server)
	if stopped.State != StateStopped || stopped.KVOffload == nil || stopped.KVOffload.State != StateStopped {
		t.Errorf("after DELETE: %+v, kv_offload %+v", stopped, stopped.KVOffload)
	}
}

// TestKVOffloadRequestsAreChecked: LMCache only beside vLLM, only on a host
// that runs it, with no key or code-loading flag, only LMCACHE_ variables the
// launcher does not own, and a memory tier the host has room for.
func TestKVOffloadRequestsAreChecked(t *testing.T) {
	_, server, _ := newKVOffloadLauncher(t, "")
	host, port := frontend(t, http.StatusOK)
	sglang := withKVOffload(host, port)
	sglang["server"] = ServerSGLang
	refusedEnv := withKVOffload(host, port)
	refusedEnv["kv_offload"].(map[string]any)["env"] = map[string]string{"LMCACHE_TRACK_USAGE": "true"}
	foreignEnv := withKVOffload(host, port)
	foreignEnv["kv_offload"].(map[string]any)["env"] = map[string]string{"PYTHONPATH": "/tmp"}
	for name, testCase := range map[string]struct {
		body map[string]any
		want string
	}{
		"beside SGLang":         {sglang, "beside vLLM only"},
		"a key file":            {withKVOffload(host, port, "--api-key-file", "/tmp/k"), "--api-key-file is refused"},
		"a load policy class":   {withKVOffload(host, port, "--kv-load-policy=pkg.mod:Class"), "--kv-load-policy is refused"},
		"remote scripts":        {withKVOffload(host, port, "--run-script-api-enabled"), "--run-script-api-enabled is refused"},
		"usage statistics on":   {refusedEnv, "LMCACHE_TRACK_USAGE is the launcher's to set"},
		"another variable":      {foreignEnv, "PYTHONPATH has not the prefix LMCACHE_"},
		"more memory than free": {withKVOffload(host, port, "--l1-size-gb", "12"), "more than the 8.0 GiB this host has available"},
	} {
		response, body := call(t, server, http.MethodPut, "/server", testCase.body)
		if response.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), testCase.want) {
			t.Errorf("%s: %d %s, want 400 with %q", name, response.StatusCode, body, testCase.want)
		}
	}
	if got := status(t, server); got.State != StateNone || got.KVOffload != nil {
		t.Errorf("a refused request started something: %+v", got)
	}
	plain, plainServer := newTestLauncher(t)
	_ = plain
	if response, body := call(t, plainServer, http.MethodPut, "/server", withKVOffload(host, port)); response.StatusCode != http.StatusBadRequest ||
		!strings.Contains(string(body), "runs no LMCache") {
		t.Errorf("a host without LMCache: %d %s", response.StatusCode, body)
	}
}

// TestKVOffloadThatFailsToBootStartsNoVLLM: an LMCache that exits while booting,
// or whose frontend never answers, fails the request, and vLLM never starts.
func TestKVOffloadThatFailsToBootStartsNoVLLM(t *testing.T) {
	for name, testCase := range map[string]struct {
		status int
		extra  []string
		want   string
	}{
		"exits while booting":    {http.StatusOK, []string{"--fail"}, "exited while booting"},
		"frontend never healthy": {http.StatusServiceUnavailable, nil, "did not answer in time"},
	} {
		_, server, _ := newKVOffloadLauncher(t, "")
		host, port := frontend(t, testCase.status)
		if testCase.extra != nil {
			// Nothing listens here, so only the process's exit ends the wait.
			listener, _ := net.Listen("tcp", "127.0.0.1:0")
			host, port, _ = net.SplitHostPort(listener.Addr().String())
			_ = listener.Close()
		}
		response, body := call(t, server, http.MethodPut, "/server", withKVOffload(host, port, testCase.extra...))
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
	host, port := frontend(t, http.StatusOK)
	response, body := call(t, server, http.MethodPut, "/server", withKVOffload(host, port))
	if response.StatusCode != http.StatusInternalServerError {
		t.Fatalf("PUT /server: %d %s", response.StatusCode, body)
	}
	got := status(t, server)
	if got.KVOffload == nil || got.KVOffload.State != StateStopped {
		t.Errorf("LMCache after vLLM failed to start: %+v", got.KVOffload)
	}
	if _, err := os.Stat(filepath.Join(dir, kvOffloadLogFileName)); err != nil {
		t.Errorf("LMCache's log: %v", err)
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
