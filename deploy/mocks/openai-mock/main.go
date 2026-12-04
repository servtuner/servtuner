// Command openai-mock is an OpenAI-compatible target with configurable
// latency, used to exercise servtuner without GPUs.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

// version is the release that built this binary; GoReleaser and the image build set it with -ldflags.
var version = "0.0.0-dev"

func main() {
	if filepath.Base(os.Args[0]) == vllmCommand {
		os.Exit(runVLLM(os.Args[1:], osEnvironment, os.Stdout, os.Stderr, time.Sleep))
	}
	if filepath.Base(os.Args[0]) == lmcacheCommand {
		os.Exit(runLMCacheServer(os.Args[1:], osEnvironment, os.Stderr))
	}
	if filepath.Base(os.Args[0]) == sglangPython && len(os.Args) > 1 && os.Args[1] == "-c" {
		os.Exit(pythonHealthCheck(os.Args[2:], os.Stderr))
	}
	if filepath.Base(os.Args[0]) == sglangPython {
		os.Exit(runSGLang(os.Args[1:], osEnvironment, os.Stdout, os.Stderr, time.Sleep))
	}
	if versionRequested(os.Args[1:]) {
		fmt.Println(version)
		return
	}
	cfg, err := loadConfig(os.Args[1:], osEnvironment, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "openai-mock:", err)
		os.Exit(2)
	}
	if err := runUntilSignal(cfg); err != nil {
		log.Fatalf("openai-mock: %v", err)
	}
}

// versionRequested is true for exactly --version (or -version), as servtuner --version.
func versionRequested(args []string) bool {
	return len(args) == 1 && (args[0] == "--version" || args[0] == "-version")
}

// runUntilSignal serves until SIGINT or SIGTERM.
func runUntilSignal(cfg Config) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return run(ctx, cfg)
}

func run(ctx context.Context, cfg Config) error {
	listener, err := net.Listen("tcp", cfg.ListenAddress)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.ListenAddress, err)
	}
	var metricsListener net.Listener
	if cfg.MetricsListenAddress != "" {
		metricsListener, err = net.Listen("tcp", cfg.MetricsListenAddress)
		if err != nil {
			return fmt.Errorf("listen for metrics on %s: %w", cfg.MetricsListenAddress, err)
		}
	}
	return serve(ctx, cfg, listener, metricsListener)
}

// serve runs the mock on an existing listener until ctx ends. metricsListener is nil unless
// cfg.MetricsListenAddress is set; it always serves plain HTTP, with or without TLS. Tests pass listeners on
// port 0.
func serve(ctx context.Context, cfg Config, listener, metricsListener net.Listener) error {
	mainHandler, metricsHandler, m := newHandlers(cfg)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	startMemoryRamp(ctx, cfg.Faults, m, ticker.C)
	servers := []*http.Server{{Handler: mainHandler, ReadHeaderTimeout: 10 * time.Second}}

	if cfg.TLS == tlsOn {
		tlsConfig, err := serverTLSConfig(cfg)
		if err != nil {
			return err
		}
		listener = tls.NewListener(listener, tlsConfig)
	}

	listeners := []net.Listener{listener}
	if metricsListener != nil {
		servers = append(servers, &http.Server{Handler: metricsHandler, ReadHeaderTimeout: 10 * time.Second})
		listeners = append(listeners, metricsListener)
	}
	if m.lmcache != nil {
		// LMCache's frontend is plain HTTP on its own port, as lmcache server serves it without TLS options.
		address := cfg.VLLM.Offload.ListenAddress
		offloadListener, err := net.Listen("tcp", address)
		if err != nil {
			for _, open := range listeners {
				_ = open.Close()
			}
			return fmt.Errorf("listen for the LMCache frontend on %s: %w", address, err)
		}
		servers = append(servers, &http.Server{Handler: m.lmcache, ReadHeaderTimeout: 10 * time.Second})
		listeners = append(listeners, offloadListener)
		log.Printf("openai-mock serving LMCache's frontend in plain HTTP on %s", offloadListener.Addr())
	}

	go func() {
		<-ctx.Done()
		shutdownContext, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, httpServer := range servers {
			_ = httpServer.Shutdown(shutdownContext)
		}
	}()

	log.Printf("openai-mock serving model %q on %s (tls %s, client-auth %q)", cfg.ModelName, listener.Addr(), cfg.TLS, cfg.ClientAuth)
	if metricsListener != nil {
		log.Printf("openai-mock serving /metrics in plain HTTP on %s", metricsListener.Addr())
	}
	results := make(chan error, len(servers))
	for i, httpServer := range servers {
		go func() { results <- httpServer.Serve(listeners[i]) }()
	}
	var firstError error
	for range servers {
		if err := <-results; !errors.Is(err, http.ErrServerClosed) && firstError == nil {
			firstError = fmt.Errorf("serve: %w", err)
			stopAll(servers)
		}
	}
	return firstError
}

// stopAll closes every server immediately, so one failed listener does not leave the other running.
func stopAll(servers []*http.Server) {
	for _, httpServer := range servers {
		_ = httpServer.Close()
	}
}

// clientAuthTypes maps --client-auth to crypto/tls.
var clientAuthTypes = map[string]tls.ClientAuthType{
	clientAuthRequired: tls.RequireAndVerifyClientCert,
	clientAuthOptional: tls.VerifyClientCertIfGiven,
	clientAuthNone:     tls.NoClientCert,
}

// serverTLSConfig serves the certificate with the client-certificate policy.
func serverTLSConfig(cfg Config) (*tls.Config, error) {
	certificate, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("load server certificate %s and key %s: %w", cfg.CertFile, cfg.KeyFile, err)
	}
	config := &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{certificate}, ClientAuth: clientAuthTypes[cfg.ClientAuth]}
	if cfg.ClientAuth == clientAuthNone {
		return config, nil
	}
	caPEM, err := os.ReadFile(cfg.ClientCAFile)
	if err != nil {
		return nil, fmt.Errorf("read client CA %s: %w", cfg.ClientCAFile, err)
	}
	clientCAs := x509.NewCertPool()
	if !clientCAs.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("client CA %s contains no PEM certificates", cfg.ClientCAFile)
	}
	config.ClientCAs = clientCAs
	return config, nil
}
