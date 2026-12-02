package launcher

// A KV offload layer beside vLLM: PUT /server with a kv_offload starts `lmcache server <args>` first, waits
// for its frontend to answer /healthcheck (vLLM's connector waits for the server at boot and fails after a
// timeout), then starts vLLM. One call starts or stops the pair, so they never drift apart: stopping or
// restarting the server stops both, and a failed vLLM start stops LMCache again.
//
// The same rules as for vLLM hold: no flag that carries a key or loads code, only LMCACHE_ variables, and
// the frontend's key is read on the host. LMCache's anonymous usage statistics are always off.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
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
	// gibibyte is LMCache's GB for --l1-size-gb.
	gibibyte = 1 << 30
)

// kvOffloadRefusedFlags are LMCache flags a request may not pass: keys stay on the host, and nothing may
// make the server load or run code named by a value.
var kvOffloadRefusedFlags = []string{
	"--api-key-file", "--http-api-key-file", "--run-script-api-enabled", "--script-allowed-imports",
	"--runtime-plugin-locations", "--runtime-plugin-config", "--kv-load-policy", "--server-module",
}

// kvOffloadEnvPrefix is the one prefix a request may set in LMCache's environment, less what is refused.
const kvOffloadEnvPrefix = "LMCACHE_"

var kvOffloadRefusedEnv = map[string]bool{
	"LMCACHE_API_KEY": true, "LMCACHE_API_KEY_FILE": true, // keys stay on the host
	"LMCACHE_TRACK_USAGE": true, "LMCACHE_USAGE_TRACK_INTERVAL": true, // usage statistics stay off
}

// kvOffloadPrivacyEnv turns LMCache's anonymous usage statistics off.
var kvOffloadPrivacyEnv = []string{"DO_NOT_TRACK=1", "LMCACHE_TRACK_USAGE=false"}

// KVOffloadRequest is PUT /server's kv_offload: the LMCache server's args and LMCACHE_ environment.
type KVOffloadRequest struct {
	Args []string          `json:"args"`
	Env  map[string]string `json:"env"`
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
	for _, argument := range request.Args {
		for _, flag := range kvOffloadRefusedFlags {
			if argument == flag || strings.HasPrefix(argument, flag+"=") {
				return nil, fmt.Errorf("kv_offload: %s is refused: keys are read on the host, and no value may load code", flag)
			}
		}
	}
	if err := l.checkKVOffloadMemory(request.Args); err != nil {
		return nil, err
	}
	var problems []string
	env := make([]string, 0, len(request.Env))
	for name, value := range request.Env {
		switch {
		case !envNamePattern.MatchString(name):
			problems = append(problems, name+" is not an environment variable name")
		case !strings.HasPrefix(name, kvOffloadEnvPrefix):
			problems = append(problems, name+" has not the prefix "+kvOffloadEnvPrefix)
		case kvOffloadRefusedEnv[name]:
			problems = append(problems, name+" is the launcher's to set")
		default:
			env = append(env, name+"="+value)
		}
	}
	if len(problems) > 0 {
		return nil, errors.New("kv_offload env: " + strings.Join(problems, "; "))
	}
	return env, nil
}

// checkKVOffloadMemory refuses a memory tier (--l1-size-gb) larger than the memory the host has available:
// LMCache pins it, and pinning more than is free fails the server (or the host) only after a long boot.
func (l *Launcher) checkKVOffloadMemory(args []string) error {
	value, found := flagValue(args, "--l1-size-gb")
	if !found {
		return nil
	}
	gigabytes, err := strconv.ParseFloat(value, 64)
	if err != nil || gigabytes <= 0 {
		return fmt.Errorf("kv_offload: --l1-size-gb %q is not a positive number", value)
	}
	available, err := readAvailableMemory(filepath.Join(l.procDir(), "meminfo"))
	if err != nil {
		return nil // nothing to check against: LMCache reports it itself
	}
	if wanted := gigabytes * gibibyte; wanted > float64(available) {
		return fmt.Errorf("kv_offload: --l1-size-gb %s asks for %.1f GiB, more than the %.1f GiB this host has available",
			value, gigabytes, float64(available)/gibibyte)
	}
	return nil
}

func (l *Launcher) procDir() string {
	if l.options.ProcDir != "" {
		return l.options.ProcDir
	}
	return "/proc"
}

// readAvailableMemory reads MemAvailable from /proc/meminfo, in bytes.
func readAvailableMemory(path string) (int, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(content), "\n") {
		if value, found := strings.CutPrefix(line, "MemAvailable:"); found {
			kibibytes, err := strconv.Atoi(strings.TrimSuffix(strings.TrimSpace(value), " kB"))
			if err != nil || kibibytes <= 0 {
				return 0, fmt.Errorf("memory: unreadable MemAvailable %q", line)
			}
			return kibibytes * bytesPerKiB, nil
		}
	}
	return 0, fmt.Errorf("memory: no MemAvailable in %s", path)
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

// frontendURL is where LMCache's frontend answers, from its --http-host and --http-port.
func frontendURL(args []string) string {
	host, port := lmcacheDefaultHTTPHost, lmcacheDefaultHTTPPort
	if value, found := flagValue(args, "--http-host"); found {
		host = value
	}
	if value, found := flagValue(args, "--http-port"); found {
		port = value
	}
	if host == "0.0.0.0" || host == "" {
		host = lmcacheDefaultHTTPHost // a wildcard bind answers on loopback
	}
	return "http://" + net.JoinHostPort(host, port)
}

// startKVOffload starts `lmcache server <args>` and waits until its frontend answers /healthcheck, the
// process exits, or kvOffloadBootTimeout passes. The caller holds no lock.
func (l *Launcher) startKVOffload(args, env []string) error {
	logFile, err := os.OpenFile(filepath.Join(l.options.LogDir, kvOffloadLogFileName), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open LMCache's log: %w", err)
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
		return fmt.Errorf("start %s: %w", l.options.LMCache, err)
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
	ctx, cancel := context.WithTimeout(context.Background(), l.kvOffloadBootTimeout())
	defer cancel()
	if err := waitHealthy(ctx, frontendURL(args), process.done, l.options.LMCacheKey); err != nil {
		l.stopKVOffload()
		return fmt.Errorf("LMCache did not come up (its log: GET /server/log?process=%s): %w", kvOffloadProcess, err)
	}
	return nil
}

func (l *Launcher) kvOffloadBootTimeout() time.Duration {
	if l.options.KVOffloadBootTimeout > 0 {
		return l.options.KVOffloadBootTimeout
	}
	return kvOffloadBootTimeout
}

// waitHealthy polls the frontend's /healthcheck until it answers 200, the process exits (exited closes),
// or ctx ends. /healthcheck needs no key; key is sent anyway when set, in case a version guards it.
func waitHealthy(ctx context.Context, frontend string, exited <-chan struct{}, key string) error {
	client := &http.Client{Timeout: kvOffloadPollInterval * 4}
	ticker := time.NewTicker(kvOffloadPollInterval)
	defer ticker.Stop()
	for {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, frontend+"/healthcheck", nil)
		if err != nil {
			return err
		}
		if key != "" {
			request.Header.Set("Authorization", "Bearer "+key)
		}
		if response, err := client.Do(request); err == nil {
			_ = response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return nil
			}
		}
		select {
		case <-exited:
			return errors.New("the LMCache server exited while booting")
		case <-ctx.Done():
			return fmt.Errorf("its frontend at %s did not answer in time", frontend)
		case <-ticker.C:
		}
	}
}

// stopKVOffload ends LMCache's process group: SIGTERM, then SIGKILL after StopGrace.
func (l *Launcher) stopKVOffload() {
	l.mu.Lock()
	process := l.kvOffload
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
