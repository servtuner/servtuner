package launcher

// A KV offload layer beside vLLM: PUT /server with a kv_offload starts `lmcache server <args>` first, waits
// for its frontend to answer /healthcheck (vLLM's connector waits for the server at boot and fails after a
// timeout), then starts vLLM. One call starts or stops the pair, so they never drift apart: stopping or
// restarting the server stops both, and a vLLM that fails to start stops LMCache again. A vLLM that exits,
// in boot or later, stops LMCache too (stopPartner): GET /server then shows vLLM exited and kv_offload
// stopped. An LMCache that exits leaves vLLM serving: vLLM runs on without the offload tier and reconnects
// when an LMCache answers again. The launcher never restarts LMCache alone; a new PUT, which restarts
// both, brings the tier back.
//
// Unlike vLLM's, LMCache's flags are allowlisted (kvOffloadFlags): argparse accepts any unambiguous prefix
// of a flag, and several LMCache flags take a path to write, a key, or a module to import, so a denylist
// cannot hold. The frontend listens on loopback unless the launcher gives it a key, the environment is
// limited to the log level, the frontend's key is read on the host, and LMCache's anonymous usage
// statistics are always off.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/servtuner/servtuner/bench/internal/target"
)

const (
	kvOffloadLogFileName = "lmcache.log"
	// kvOffloadProcess is GET /server/log's ?process= for LMCache's log.
	kvOffloadProcess = "kv_offload"
	// kvOffloadBootTimeout bounds the wait for LMCache's frontend: it allocates its memory tier first,
	// which takes seconds per GB of pinned memory.
	kvOffloadBootTimeout = 3 * time.Minute
	// kvOffloadPollInterval is how often the frontend is asked while it boots.
	kvOffloadPollInterval = 500 * time.Millisecond
	// lmcacheDefaultHTTPHost and lmcacheDefaultHTTPPort are lmcache server's --http-host and --http-port defaults.
	lmcacheDefaultHTTPHost = "127.0.0.1"
	lmcacheDefaultHTTPPort = "8080"
)

// kvOffloadFlags are the LMCache server flags a request may pass, spelled in full, and whether each takes a
// value: where it listens (its frontend off loopback only behind a key, kvOffloadLoopback), the memory tier, eviction,
// chunking, transfer and worker settings, the observability that writes no file, and every other server
// knob of servtuner's LMCache catalog (TestEveryLMCacheKnobPassesTheLauncher). Anything else, an
// abbreviation included, is refused: storage adapters (--l2-adapter can import a module), paths
// (--lookup-hash-log-dir, --trace-output, GDS and Device-DAX), keys, plugins, scripts, load policies,
// tracing and the multi-server features.
var kvOffloadFlags = map[string]bool{
	"--host": true, "--port": true, "--transport": true, "--http-host": true, "--http-port": true,
	"--chunk-size": true, "--hash-algorithm": true, "--engine-type": true, "--supported-transfer-mode": true,
	"--isolated-ipc": false, "--no-isolated-ipc": false, "--shm-name": true,
	"--max-workers": true, "--max-gpu-workers": true, "--max-cpu-workers": true,
	"--l1-size-gb": true, "--l1-use-lazy": false, "--no-l1-use-lazy": false, "--l1-init-size-gb": true,
	"--l1-align-bytes": true, "--l1-use-hugepages": false, "--no-l1-use-hugepages": false,
	"--l1-write-ttl-seconds": true, "--l1-read-ttl-seconds": true,
	"--eviction-policy": true, "--eviction-trigger-watermark": true, "--eviction-ratio": true,
	"--l2-store-policy": true, "--l2-prefetch-policy": true, "--l2-prefetch-inflight-watermark": true,
	"--periodic-notifier-interval-ms": true, "--null-block-id": true,
	"--separate-object-groups": false, "--no-separate-object-groups": false,
	"--session-ttl-seconds": true, "--worker-reap-timeout-seconds": true, "--worker-registration-grace-seconds": true,
	"--kv-event-log-size": true, "--metrics-sample-rate": true, "--event-bus-queue-size": true,
	"--enable-extra-logging": false, "--extra-logging-interval": true,
	"--l2-prefetch-max-in-flight": true, "--enable-segmented-prefix": false, "--enable-blend-reorder": false,
	"--enable-dedup-content-fingerprint": false, "--enable-dedup-content-kv": false,
	"--enable-gc-monitor": false, "--gc-monitor-min-pause-ms": true, "--gc-monitor-top-objects": true,
	"--rocm-host-event-wait": false, "--l1-mlock": false,
}

// kvOffloadLoopback are the --http-host values a launcher without LMCache's key allows. LMCache's frontend
// answers /config, /status and /metrics, and runs admin routes, to whoever reaches it, so it opens on the
// host's network (servtuner's snapshot and Prometheus read it from off the host) only behind the key the
// launcher gives it (--lmcache-api-key-file).
var kvOffloadLoopback = map[string]bool{"127.0.0.1": true, "localhost": true, "::1": true}

// kvOffloadWildcard maps an --http-host that listens on every address to the loopback address the launcher
// polls it at.
var kvOffloadWildcard = map[string]string{"0.0.0.0": "127.0.0.1", "::": "::1"}

// kvOffloadEnv are the variables a request may set in LMCache's environment. LMCache reads keys
// (LMCACHE_API_KEY, the legacy LMCACHE_HTTP_API_KEY) and its usage statistics' destination from the
// environment too, so only the log level is a request's to choose.
var kvOffloadEnv = map[string]bool{"LMCACHE_LOG_LEVEL": true}

// kvOffloadPrivacyEnv turns LMCache's anonymous usage statistics off.
var kvOffloadPrivacyEnv = []string{"DO_NOT_TRACK=1", "LMCACHE_TRACK_USAGE=false"}

// lmcacheKeyFileEnv is where vLLM's LMCache connector reads the key it sends: the server's --api-key-file
// guards the request port the connector talks to as well as the frontend, and refuses a connector without
// it. It has no allowed prefix (allowedEnvPrefixes), so only the launcher sets it.
const lmcacheKeyFileEnv = "LMCACHE_API_KEY_FILE"

// KVOffloadRequest is PUT /server's kv_offload: the LMCache server's args and LMCACHE_ environment, and
// the size of its disk tier in GB (GiB), which the launcher keeps in a directory of its own (0: none).
type KVOffloadRequest struct {
	Args       []string          `json:"args"`
	Env        map[string]string `json:"env"`
	DiskTierGB float64           `json:"disk_tier_gb,omitempty"`
}

// ProcessStatus is GET /server's kv_offload: the LMCache process.
type ProcessStatus struct {
	State     string     `json:"state"`
	PID       int        `json:"pid,omitempty"`
	Args      []string   `json:"args,omitempty"`
	ExitCode  *int       `json:"exit_code,omitempty"`
	StartedAt *time.Time `json:"started_at,omitempty"`
}

// kvOffloadProcessState is the LMCache process the launcher supervises.
type kvOffloadProcessState struct {
	cmd    *exec.Cmd
	done   chan struct{}
	status ProcessStatus
}

// checkKVOffload refuses a kv_offload the host cannot run or that breaks a rule, before anything starts.
func (l *Launcher) checkKVOffload(server string, request *KVOffloadRequest) ([]string, error) {
	if request == nil {
		return nil, nil
	}
	if server != ServerVLLM {
		return nil, errors.New("kv_offload runs beside vLLM only")
	}
	if l.options.LMCache == "" {
		return nil, errors.New("this launcher runs no LMCache: start it with --lmcache <the lmcache executable>")
	}
	if err := checkedKVOffloadArgs(request.Args, l.keyed()); err != nil {
		return nil, err
	}
	if err := l.checkKVOffloadTier(request.Args); err != nil {
		return nil, err
	}
	if err := l.checkKVOffloadDisk(request.DiskTierGB); err != nil {
		return nil, err
	}
	// The memory tier is checked against free memory in StartWithKVOffload, once the pair this
	// one replaces has stopped and released its own tier.
	var problems []string
	env := make([]string, 0, len(request.Env))
	for name, value := range request.Env {
		if !kvOffloadEnv[name] {
			problems = append(problems, name+" is not one a request may set (LMCACHE_LOG_LEVEL)")
			continue
		}
		env = append(env, name+"="+value)
	}
	if len(problems) > 0 {
		return nil, errors.New("kv_offload env: " + strings.Join(problems, "; "))
	}
	return env, nil
}

// checkedKVOffloadArgs accepts only kvOffloadFlags, spelled in full as --flag value or --flag=value, and
// an --http-host on loopback unless the frontend has a key (keyed).
func checkedKVOffloadArgs(args []string, keyed bool) error {
	for i := 0; i < len(args); i++ {
		argument := args[i]
		flag, value, inline := strings.Cut(argument, "=")
		takesValue, allowed := kvOffloadFlags[flag]
		switch {
		case !allowed:
			return fmt.Errorf("kv_offload: %s is not a flag the launcher passes to LMCache (spelled in full; no paths, keys, plugins or storage adapters)", flag)
		case inline && !takesValue:
			return fmt.Errorf("kv_offload: %s takes no value", flag)
		case !inline && takesValue:
			if i+1 >= len(args) {
				return fmt.Errorf("kv_offload: %s needs a value", flag)
			}
			i++
			value = args[i]
			// A value that is itself a flag would hide that flag from these checks.
			if strings.HasPrefix(value, "--") {
				return fmt.Errorf("kv_offload: %s needs a value, not the flag %s", flag, value)
			}
		}
		if flag == "--http-host" && !kvOffloadLoopback[value] && !keyed {
			return fmt.Errorf("kv_offload: --http-host %q: without a key LMCache's frontend listens on loopback only (127.0.0.1, localhost, ::1); "+
				"start the launcher with --lmcache-api-key-file to open it on the host's network", value)
		}
	}
	return nil
}

// keyed reports whether LMCache's frontend gets a key: the key file is read now, not only when the launcher
// started, so a file emptied or removed since keeps the frontend on loopback.
func (l *Launcher) keyed() bool {
	if l.options.LMCacheKeyFile == "" {
		return false
	}
	content, err := os.ReadFile(l.options.LMCacheKeyFile)
	return err == nil && strings.TrimSpace(string(content)) != ""
}

// refused is a start the request itself makes impossible (a memory tier larger than the host has
// free, a port another process holds), found only once the old pair has stopped: PUT /server
// answers it 400, as it does the checks made before anything stops.
type refused struct{ error }

func (r refused) Unwrap() error { return r.error }

// checkKVOffloadMemory refuses a memory tier (--l1-size-gb) larger than the memory the host has available:
// LMCache pins it, and pinning more than is free fails the server (or the host) only after a long boot.
func (l *Launcher) checkKVOffloadMemory(args []string) error {
	return l.checkTierAgainst(args, "MemAvailable", "available")
}

// checkKVOffloadTier refuses, before anything stops, a memory tier that is not a positive number or
// is larger than the host's whole memory (MemTotal): no stop would make room for it, so the server
// running now keeps running.
func (l *Launcher) checkKVOffloadTier(args []string) error {
	return l.checkTierAgainst(args, "MemTotal", "in all")
}

// checkTierAgainst refuses a --l1-size-gb that is not a positive number or exceeds the meminfo field
// named (MemTotal or MemAvailable); with no meminfo there is nothing to check against, and LMCache
// reports a tier it cannot pin itself.
func (l *Launcher) checkTierAgainst(args []string, field, said string) error {
	value, found := flagValue(args, "--l1-size-gb")
	if !found {
		return nil
	}
	gigabytes, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsNaN(gigabytes) || math.IsInf(gigabytes, 0) || gigabytes <= 0 {
		return fmt.Errorf("kv_offload: --l1-size-gb %q is not a positive number", value)
	}
	memory, err := readMemInfo(filepath.Join(l.procDir(), "meminfo"), field)
	if err != nil {
		return nil
	}
	if wanted := gigabytes * target.LMCacheSizeBytesPerGB; wanted > float64(memory) {
		return fmt.Errorf("kv_offload: --l1-size-gb %s asks for %.1f GiB, more than the %.1f GiB this host has %s",
			value, gigabytes, float64(memory)/target.LMCacheSizeBytesPerGB, said)
	}
	return nil
}

func (l *Launcher) procDir() string {
	if l.options.ProcDir != "" {
		return l.options.ProcDir
	}
	return "/proc"
}

// readMemInfo reads a field of /proc/meminfo (MemTotal, MemAvailable), in bytes.
func readMemInfo(path, field string) (int, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(content), "\n") {
		if value, found := strings.CutPrefix(line, field+":"); found {
			kibibytes, err := strconv.Atoi(strings.TrimSuffix(strings.TrimSpace(value), " kB"))
			if err != nil || kibibytes <= 0 {
				return 0, fmt.Errorf("memory: unreadable %s %q", field, line)
			}
			return kibibytes * bytesPerKiB, nil
		}
	}
	return 0, fmt.Errorf("memory: no %s in %s", field, path)
}

// flagValue is the value of a --flag value or --flag=value argument, the last one given.
func flagValue(args []string, flag string) (string, bool) {
	value, found := "", false
	for i, argument := range args {
		if argument == flag && i+1 < len(args) {
			value, found = args[i+1], true
		} else if rest, ok := strings.CutPrefix(argument, flag+"="); ok {
			value, found = rest, true
		}
	}
	return value, found
}

// frontendURL is where the launcher reaches LMCache's frontend, from its --http-host and --http-port: on
// loopback when it listens on every address.
func frontendURL(args []string) string {
	host, port := lmcacheDefaultHTTPHost, lmcacheDefaultHTTPPort
	if value, found := flagValue(args, "--http-host"); found {
		host = value
		if loopback, wildcard := kvOffloadWildcard[value]; wildcard {
			host = loopback
		}
	}
	if value, found := flagValue(args, "--http-port"); found {
		port = value
	}
	return "http://" + net.JoinHostPort(host, port)
}

// startKVOffload starts `lmcache server <args>` and waits until its frontend answers /healthcheck, the
// process exits, or ctx (the start's, which a DELETE cancels) or kvOffloadBootTimeout ends. A frontend that
// already answers before the start belongs to another process, so it is refused rather than mistaken for
// this one. The caller holds startMu, not mu.
func (l *Launcher) startKVOffload(ctx context.Context, args, env []string) (*kvOffloadProcessState, error) {
	frontend := frontendURL(args)
	if answers(ctx, frontend) {
		return nil, refused{fmt.Errorf("another process already answers at %s: stop it, or give LMCache another --http-port", frontend)}
	}
	logFile, err := os.OpenFile(filepath.Join(l.options.LogDir, kvOffloadLogFileName), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open LMCache's log: %w", err)
	}
	commandArgs := append([]string{"server"}, args...)
	if l.options.LMCacheKeyFile != "" {
		commandArgs = append(commandArgs, "--api-key-file", l.options.LMCacheKeyFile)
	}
	cmd := exec.Command(l.options.LMCache, commandArgs...)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	cmd.Env = append(append(append([]string{}, l.options.BaseEnv...), env...), kvOffloadPrivacyEnv...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return nil, fmt.Errorf("start %s: %w", l.options.LMCache, err)
	}
	started := l.options.Now().UTC()
	process := &kvOffloadProcessState{cmd: cmd, done: make(chan struct{}),
		status: ProcessStatus{State: StateRunning, PID: cmd.Process.Pid, Args: args, StartedAt: &started}}
	l.mu.Lock()
	l.kvOffload = process
	l.mu.Unlock()
	go func() {
		err := cmd.Wait()
		_ = logFile.Close()
		l.mu.Lock()
		if process.status.State == StateRunning {
			code := cmd.ProcessState.ExitCode()
			if err != nil && code < 0 {
				code = -1
			}
			process.status.State, process.status.ExitCode = StateExited, &code
		}
		l.mu.Unlock()
		close(process.done)
	}()
	waitCtx, cancel := context.WithTimeout(ctx, l.kvOffloadBootTimeout())
	defer cancel()
	if err := waitHealthy(waitCtx, frontend, process.done); err != nil {
		l.stopKVOffloadProcess(process)
		return nil, fmt.Errorf("LMCache did not come up (its log: GET /server/log?process=%s): %w", kvOffloadProcess, err)
	}
	return process, nil
}

func (l *Launcher) kvOffloadBootTimeout() time.Duration {
	if l.options.KVOffloadBootTimeout > 0 {
		return l.options.KVOffloadBootTimeout
	}
	return kvOffloadBootTimeout
}

// healthClient polls LMCache's frontend; each poll is short so a hung frontend cannot stall the wait.
var healthClient = &http.Client{Timeout: kvOffloadPollInterval * 4}

// answers reports whether something answers 200 at the frontend's /healthcheck now. /healthcheck is open
// in LMCache, so no key is sent.
func answers(ctx context.Context, frontend string) bool {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, frontend+"/healthcheck", nil)
	if err != nil {
		return false
	}
	response, err := healthClient.Do(request)
	if err != nil {
		return false
	}
	_ = response.Body.Close()
	return response.StatusCode == http.StatusOK
}

// waitHealthy polls the frontend's /healthcheck until it answers 200 while the process still runs, the
// process exits (exited closes), or ctx ends.
func waitHealthy(ctx context.Context, frontend string, exited <-chan struct{}) error {
	ticker := time.NewTicker(kvOffloadPollInterval)
	defer ticker.Stop()
	for {
		if answers(ctx, frontend) {
			select {
			case <-exited:
				return errors.New("the LMCache server exited while booting, and something else answers its port")
			default:
				return nil
			}
		}
		select {
		case <-exited:
			return errors.New("the LMCache server exited while booting")
		case <-ctx.Done():
			if errors.Is(context.Cause(ctx), errStartCancelled) {
				return errStartCancelled
			}
			return fmt.Errorf("its frontend at %s did not answer in time", frontend)
		case <-ticker.C:
		}
	}
}

// stopPartner stops the LMCache started with a vLLM that exited on its own, in boot or later: it holds
// pinned memory and a CUDA context that only serve that vLLM. It waits for any start or stop in progress
// (startMu); one that already replaced the pair stopped this LMCache itself, so then nothing is left to do.
// The reverse does not hold: an LMCache that exits leaves vLLM running, which keeps serving without the
// offload tier and reconnects when an LMCache answers again, so GET /server only reports it; a new PUT,
// which restarts both, brings the tier back.
func (l *Launcher) stopPartner(partner *kvOffloadProcessState) {
	if partner == nil {
		return
	}
	l.startMu.Lock()
	defer l.startMu.Unlock()
	l.mu.Lock()
	current := l.kvOffload == partner
	l.mu.Unlock()
	// While partner is current, the vLLM started with it is the one that exited (every start replaces
	// kvOffload first), so stopAll stops only LMCache and clears its disk tier.
	if current {
		l.stopAll()
	}
}

// stopKVOffload ends the current LMCache process.
func (l *Launcher) stopKVOffload() {
	l.mu.Lock()
	process := l.kvOffload
	l.mu.Unlock()
	l.stopKVOffloadProcess(process)
}

// stopKVOffloadProcess ends one LMCache process group: SIGTERM, then SIGKILL after StopGrace.
func (l *Launcher) stopKVOffloadProcess(process *kvOffloadProcessState) {
	l.mu.Lock()
	if process == nil || process.status.State != StateRunning {
		l.mu.Unlock()
		return
	}
	process.status.State = StateStopped
	l.mu.Unlock()
	_ = syscall.Kill(-process.cmd.Process.Pid, syscall.SIGTERM)
	select {
	case <-process.done:
	case <-time.After(StopGrace):
		_ = syscall.Kill(-process.cmd.Process.Pid, syscall.SIGKILL)
		<-process.done
	}
}

// kvOffloadStatus is the LMCache process's status, or nil when none was started.
func (l *Launcher) kvOffloadStatus() *ProcessStatus {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.kvOffload == nil {
		return nil
	}
	status := l.kvOffload.status
	return &status
}
