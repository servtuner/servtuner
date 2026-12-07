package main

// The mock as `lmcache server`, the process servtuner's deployer starts beside vLLM in one container
// (api/src/servtuner_api/deployer/lmcache.py): it keeps the memory tier (kvcache.go), serves LMCache's HTTP
// frontend (lmcache.go) on --http-host:--http-port behind --api-key-file, and answers the mock vLLM's lookups
// on its request port (--host:--port), behind the same key, as LMCache 0.5.8 guards both. The real server
// speaks ZMQ there; the mock speaks JSON over HTTP, which only the mock's own vLLM (lmcacheClient) talks to,
// sending the key it reads from LMCACHE_API_KEY_FILE as LMCache's connector does. The memory tier is --l1-size-gb and --chunk-size, its
// KV size and speed LMCACHE_MOCK_BYTES_PER_TOKEN and LMCACHE_MOCK_LOAD_PER_TOKEN; other flags (LMCache's knobs)
// are accepted and ignored.
//
// The same binary answers `python3 -c <code> <url>`, the deployer's health check: a GET of the URL that fails
// on an error status or no answer, as urllib's urlopen does.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	lmcacheCommand         = "lmcache"
	lmcacheDefaultHost     = "localhost" // lmcache server --host default
	lmcacheDefaultPort     = "5555"      // lmcache server --port default
	lmcacheDefaultHTTPHost = "0.0.0.0"   // lmcache server --http-host default
	lmcacheDefaultHTTPPort = "8080"      // lmcache server --http-port default
	lmcacheArgparseExit    = 2
	lmcacheFailureExit     = 1
	// The request port's two routes, the mock's own protocol.
	lmcacheRegisterPath = "/mock/register"
	lmcacheLookupPath   = "/mock/lookup"
	// lmcacheKeyFileEnv is where LMCache's connector, in vLLM, reads the key it sends on the request port.
	lmcacheKeyFileEnv = "LMCACHE_API_KEY_FILE"
	// How long the mock vLLM waits for one answer on the request port: the server is on loopback.
	lmcacheRequestTimeout = 2 * time.Second
	// python3 -c's GET timeout: the deployer's health check passes timeout=2 to urlopen.
	pythonHealthTimeout = 2 * time.Second
	pythonErrorExit     = 1
)

// lmcacheLookupRequest and lmcacheLookupAnswer are one lookup on the request port.
type lmcacheLookupRequest struct {
	Tokens       []string `json:"tokens"`
	GPUHitTokens int      `json:"gpu_hit_tokens"`
}

type lmcacheLookupAnswer struct {
	OffloadTokens  int   `json:"offload_tokens"`
	LoadDelayNanos int64 `json:"load_delay_ns"`
}

// lmcacheServerArgs are the server's flags: --name=value or --name value; a flag with no value is true.
func lmcacheServerArgs(args []string) (map[string]string, error) {
	if len(args) == 0 || args[0] != "server" {
		return nil, errors.New("the mock emulates only `lmcache server`")
	}
	flags := map[string]string{}
	rest := args[1:]
	for i := 0; i < len(rest); i++ {
		arg := rest[i]
		if !strings.HasPrefix(arg, "--") {
			return nil, fmt.Errorf("unrecognized arguments: %s", arg)
		}
		name, value, hasValue := strings.Cut(arg, "=")
		if !hasValue {
			value = "true"
			if i+1 < len(rest) && !strings.HasPrefix(rest[i+1], "--") {
				value = rest[i+1]
				i++
			}
		}
		flags[name] = value
	}
	return flags, nil
}

// lmcacheServerOffload is the memory tier and frontend the flags and LMCACHE_MOCK_* variables describe.
func lmcacheServerOffload(flags map[string]string, environment func(string) string) (*offloadEmulation, error) {
	offload, err := offloadFromEnvironment(environment)
	if err != nil {
		return nil, err
	}
	if value, ok := flags["--l1-size-gb"]; ok {
		size, err := strconv.ParseFloat(value, 64)
		if err != nil || size <= 0 {
			return nil, fmt.Errorf("--l1-size-gb %q: want a positive number", value)
		}
		offload.MemoryBytes = int64(size * lmcacheGiB)
	}
	if value, ok := flags["--chunk-size"]; ok {
		size, err := strconv.Atoi(value)
		if err != nil || size <= 0 {
			return nil, fmt.Errorf("--chunk-size %q: want a positive integer", value)
		}
		offload.ChunkTokens = size
	}
	offload.ListenAddress = net.JoinHostPort(flagOr(flags, "--http-host", lmcacheDefaultHTTPHost), flagOr(flags, "--http-port", lmcacheDefaultHTTPPort))
	if path := flags["--api-key-file"]; path != "" {
		if offload.APIKey, err = readKeyFile("--api-key-file", path); err != nil {
			return nil, err
		}
	}
	return offload, nil
}

func flagOr(flags map[string]string, name, fallback string) string {
	if value := flags[name]; value != "" {
		return value
	}
	return fallback
}

// runLMCacheServer serves until SIGINT or SIGTERM.
func runLMCacheServer(args []string, environment func(string) string, stderr io.Writer) int {
	flags, err := lmcacheServerArgs(args)
	if err != nil {
		fmt.Fprintln(stderr, "usage: lmcache server [options]")
		fmt.Fprintln(stderr, "lmcache server: error:", err)
		return lmcacheArgparseExit
	}
	offload, err := lmcacheServerOffload(flags, environment)
	if err != nil {
		fmt.Fprintln(stderr, "lmcache server:", err)
		return lmcacheFailureExit
	}
	request := net.JoinHostPort(flagOr(flags, "--host", lmcacheDefaultHost), flagOr(flags, "--port", lmcacheDefaultPort))
	requestListener, err := net.Listen("tcp", request)
	if err != nil {
		fmt.Fprintln(stderr, "lmcache server:", err)
		return lmcacheFailureExit
	}
	frontendListener, err := net.Listen("tcp", offload.ListenAddress)
	if err != nil {
		_ = requestListener.Close()
		fmt.Fprintln(stderr, "lmcache server:", err)
		return lmcacheFailureExit
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	fmt.Fprintf(stderr, "INFO lmcache server (servtuner mock): memory tier %d chunks of %d tokens; requests on %s, frontend on %s\n",
		offload.capacityChunks(), offload.ChunkTokens, requestListener.Addr(), frontendListener.Addr())
	if err := serveLMCache(ctx, offload, requestListener, frontendListener); err != nil {
		fmt.Fprintln(stderr, "lmcache server:", err)
		return lmcacheFailureExit
	}
	return 0
}

// serveLMCache serves the request port and the frontend until ctx ends. Tests pass listeners on port 0.
func serveLMCache(ctx context.Context, offload *offloadEmulation, requestListener, frontendListener net.Listener) error {
	// The server keeps only the memory tier: vLLM's GPU cache is the vLLM process's.
	kv := newKVCacheModel(0, 1, 0, offload)
	frontend := newLMCacheFrontend(kv)
	servers := []*http.Server{
		{Handler: requireKey(offload.APIKey, "", lmcacheRequestHandler(kv, frontend)), ReadHeaderTimeout: 10 * time.Second},
		{Handler: frontend.handler, ReadHeaderTimeout: 10 * time.Second},
	}
	listeners := []net.Listener{requestListener, frontendListener}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, server := range servers {
			_ = server.Shutdown(shutdown)
		}
	}()
	results := make(chan error, len(servers))
	for i, server := range servers {
		go func() { results <- server.Serve(listeners[i]) }()
	}
	var first error
	for range servers {
		if err := <-results; !errors.Is(err, http.ErrServerClosed) && first == nil {
			first = err
			stopAll(servers)
		}
	}
	return first
}

// lmcacheRequestHandler is the request port: an engine registers, then looks prompts up.
func lmcacheRequestHandler(kv *kvCacheModel, frontend *lmcacheFrontend) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+lmcacheRegisterPath, func(w http.ResponseWriter, r *http.Request) {
		var engine lmcacheEngine
		if err := json.NewDecoder(r.Body).Decode(&engine); err != nil || engine.Model == "" {
			http.Error(w, "want {model, gpu_blocks, block_size}", http.StatusBadRequest)
			return
		}
		frontend.register(engine)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST "+lmcacheLookupPath, func(w http.ResponseWriter, r *http.Request) {
		var request lmcacheLookupRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.GPUHitTokens < 0 {
			http.Error(w, "want {tokens, gpu_hit_tokens}", http.StatusBadRequest)
			return
		}
		lookup := kv.serveOffload(request.Tokens, request.GPUHitTokens)
		writeJSON(w, http.StatusOK, lmcacheLookupAnswer{OffloadTokens: lookup.offloadTokens, LoadDelayNanos: int64(lookup.loadDelay)})
	})
	return mux
}

// errLMCacheUnauthenticated is the server refusing the client's key, or its lack of one.
var errLMCacheUnauthenticated = errors.New("ZMQ request authentication failed")

// lmcacheClient is the mock vLLM's side of the request port.
type lmcacheClient struct {
	base   string
	key    string // sent as a bearer key when set
	client *http.Client
	// warned is set after the first failed lookup is logged, so a server that went away logs once.
	warned sync.Once
}

// newLMCacheClient reaches the server at a connector URL: tcp://host:port (the scheme is LMCache's
// transport; the mock speaks HTTP to the same address), sending key when it is set.
func newLMCacheClient(url, key string) *lmcacheClient {
	_, address, found := strings.Cut(url, "://")
	if !found {
		address = url
	}
	return &lmcacheClient{base: "http://" + address, key: key, client: &http.Client{Timeout: lmcacheRequestTimeout}}
}

func (c *lmcacheClient) register(engine lmcacheEngine) error {
	_, err := c.post(lmcacheRegisterPath, engine, nil)
	return err
}

func (c *lmcacheClient) lookup(tokens []string, gpuHitTokens int) (lmcacheLookupAnswer, error) {
	var answer lmcacheLookupAnswer
	_, err := c.post(lmcacheLookupPath, lmcacheLookupRequest{Tokens: tokens, GPUHitTokens: gpuHitTokens}, &answer)
	return answer, err
}

func (c *lmcacheClient) reportError(err error) {
	c.warned.Do(func() { log.Printf("openai-mock as vllm: an LMCache lookup failed, served as a miss: %v", err) })
}

func (c *lmcacheClient) post(path string, body, answer any) (int, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return 0, err
	}
	request, err := http.NewRequest(http.MethodPost, c.base+path, bytes.NewReader(payload))
	if err != nil {
		return 0, err
	}
	request.Header.Set("Content-Type", "application/json")
	if c.key != "" {
		request.Header.Set("Authorization", "Bearer "+c.key)
	}
	response, err := c.client.Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusUnauthorized {
		return response.StatusCode, errLMCacheUnauthenticated
	}
	if response.StatusCode/100 != 2 {
		text, _ := io.ReadAll(io.LimitReader(response.Body, 512))
		return response.StatusCode, fmt.Errorf("%s: %s %s", path, response.Status, strings.TrimSpace(string(text)))
	}
	if answer != nil {
		return response.StatusCode, json.NewDecoder(response.Body).Decode(answer)
	}
	return response.StatusCode, nil
}

// pythonHealthCheck answers `python3 -c <code> <url>`: a GET of the URL, no proxy, as urlopen does: an
// error status or no answer fails with urllib's message.
func pythonHealthCheck(args []string, stderr io.Writer) int {
	if len(args) < 2 {
		fmt.Fprintln(stderr, "openai-mock as python3 -c: want <code> <url>")
		return lmcacheArgparseExit
	}
	url := args[len(args)-1]
	client := &http.Client{Timeout: pythonHealthTimeout, Transport: &http.Transport{Proxy: nil}}
	response, err := client.Get(url)
	if err != nil {
		fmt.Fprintf(stderr, "urllib.error.URLError: <urlopen error %v>\n", err)
		return pythonErrorExit
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)
	if response.StatusCode >= http.StatusBadRequest {
		fmt.Fprintf(stderr, "urllib.error.HTTPError: HTTP Error %d: %s\n", response.StatusCode, http.StatusText(response.StatusCode))
		return pythonErrorExit
	}
	return 0
}
