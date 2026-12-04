package pipeline

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/servtuner/servtuner/bench/internal/spec"
	"github.com/servtuner/servtuner/bench/internal/target"
	"github.com/servtuner/servtuner/bench/internal/tlstest"
)

// lmcacheKey is the frontend key the tests mount; it must never reach an error.
const lmcacheKey = "lmcache-frontend-key"

// fakeLMCacheFrontend answers /version with the key, and counts what it served.
func fakeLMCacheFrontend(served *atomic.Int32) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+lmcacheKey {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		served.Add(1)
		if r.URL.Path == "/version" {
			_, _ = w.Write([]byte(`"0.5.8"`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	})
}

// kvOffloadRun is a run of the LMCache RunSpec fixture whose target.kv_offload
// is the given endpoint and tls block, with the Secrets in secretsDir.
func kvOffloadRun(t *testing.T, secretsDir, endpoint string, tls map[string]any) *run {
	t.Helper()
	document, err := os.ReadFile(filepath.Join(examplesRoot, "valid", "vllm-kv-offload-lmcache.json"))
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(document, &raw); err != nil {
		t.Fatal(err)
	}
	offload := raw["target"].(map[string]any)["kv_offload"].(map[string]any)
	offload["endpoint"], offload["tls"] = endpoint, tls
	document, _ = json.Marshal(raw)
	runSpec, err := spec.ParseRunSpec(document)
	if err != nil {
		t.Fatal(err)
	}
	return &run{logger: slog.New(slog.DiscardHandler), secrets: secrets{dir: secretsDir}, runSpec: runSpec}
}

// readFrontend builds the run's TargetRefs and reads the frontend through the
// KV offload hop, as the snapshot does.
func readFrontend(t *testing.T, r *run) (*spec.KvOffloadServer, error) {
	t.Helper()
	ref, _, err := r.targetRefs()
	if err != nil {
		t.Fatalf("targetRefs: %v", err)
	}
	if ref.KVOffload == nil {
		t.Fatal("no KV offload hop")
	}
	server, err := target.FetchKVOffloadServer(context.Background(), *ref.KVOffload)
	if err != nil && strings.Contains(err.Error(), lmcacheKey) {
		t.Errorf("the key reached an error: %v", err)
	}
	return server, err
}

// TestKVOffloadHopTLS: the frontend hop is its own: with TLS it verifies the
// server against its own caSecretRef and presents its own client certificate,
// refuses a server it does not trust, and is refused by a server that wants a
// certificate it does not send; without TLS it speaks plain HTTP. Every request
// carries target.kv_offload.auth's key.
func TestKVOffloadHopTLS(t *testing.T) {
	serverCA, clientCA := tlstest.NewAuthority(t), tlstest.NewAuthority(t)
	var served atomic.Int32
	plain := tlstest.NewPlainServer(t, fakeLMCacheFrontend(&served))
	verified := tlstest.NewTLSServer(t, serverCA, fakeLMCacheFrontend(&served))
	mutual := tlstest.NewMTLSServer(t, serverCA, clientCA, fakeLMCacheFrontend(&served))

	secretsDir := t.TempDir()
	writeSecret(t, secretsDir, "lmcache-key", "token", []byte(lmcacheKey))
	writeSecret(t, secretsDir, "lmcache-ca", "ca.crt", serverCA.CertPEM)
	client := clientCA.IssueClient(t)
	writeSecret(t, secretsDir, "bench-tls", "tls.crt", client.CertPEM)
	writeSecret(t, secretsDir, "bench-tls", "tls.key", client.KeyPEM)
	writeSecret(t, secretsDir, "bench-tls", "ca.crt", serverCA.CertPEM)

	withCA := map[string]any{"enabled": true, "caSecretRef": map[string]any{"name": "lmcache-ca"}}
	withCert := map[string]any{"enabled": true, "clientCert": map[string]any{"secretRef": map[string]any{"name": "bench-tls"}}}
	for name, testCase := range map[string]struct {
		endpoint string
		tls      map[string]any
		wantRead bool
	}{
		"plain":                             {plain.URL, map[string]any{"enabled": false}, true},
		"tls, private CA":                   {verified.URL, withCA, true},
		"tls, untrusted server":             {verified.URL, map[string]any{"enabled": true}, false},
		"client certificate":                {mutual.URL, withCert, true},
		"no client certificate where asked": {mutual.URL, withCA, false},
	} {
		served.Store(0)
		server, err := readFrontend(t, kvOffloadRun(t, secretsDir, testCase.endpoint, testCase.tls))
		if testCase.wantRead && (server == nil || server.Version != "0.5.8" || err != nil) {
			t.Errorf("%s: server %+v, err %v", name, server, err)
		}
		if !testCase.wantRead && (server != nil || served.Load() != 0) {
			t.Errorf("%s: read %+v (%d requests served), want refused", name, server, served.Load())
		}
	}
}

// TestKVOffloadHopKey: an unmounted key Secret asks without a key (the frontend
// refuses, the run carries on); a key with control characters is refused before
// any request, as target.auth's is.
func TestKVOffloadHopKey(t *testing.T) {
	var served atomic.Int32
	frontend := tlstest.NewPlainServer(t, fakeLMCacheFrontend(&served))
	plain := map[string]any{"enabled": false}

	server, err := readFrontend(t, kvOffloadRun(t, t.TempDir(), frontend.URL, plain))
	if server != nil || err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("unmounted key: server %+v, err %v; want a 401", server, err)
	}

	secretsDir := t.TempDir()
	writeSecret(t, secretsDir, "lmcache-key", "token", []byte(lmcacheKey+"\r\nX-Injected: 1"))
	if _, _, err := kvOffloadRun(t, secretsDir, frontend.URL, plain).targetRefs(); err == nil || strings.Contains(err.Error(), lmcacheKey) {
		t.Errorf("control characters: err %v, want refused without the key", err)
	}
}

// TestKVOffloadAddsItsCatalog: a target with kv_offload collects LMCache's
// catalog without the RunSpec naming it, and once when it does; without
// kv_offload it is not collected.
func TestKVOffloadAddsItsCatalog(t *testing.T) {
	r := kvOffloadRun(t, t.TempDir(), "http://lmcache.example:8080", map[string]any{"enabled": false})
	required, _, err := r.catalogNames()
	if err != nil {
		t.Fatal(err)
	}
	count := func(catalogs []spec.CatalogName) int {
		return len(slices.DeleteFunc(slices.Clone(catalogs), func(name spec.CatalogName) bool { return name != target.CatalogLMCache }))
	}
	if count := count(required); count != 1 {
		t.Errorf("required catalogs %v: lmcache %d times, want once", required, count)
	}
	r.runSpec.Prometheus.Catalogs = append(r.runSpec.Prometheus.Catalogs, target.CatalogLMCache)
	if required, _, _ = r.catalogNames(); count(required) != 1 {
		t.Errorf("named in the RunSpec too: %v, want lmcache once", required)
	}
	r.runSpec.Target.KvOffload = nil
	r.runSpec.Prometheus.Catalogs = nil
	if required, _, _ = r.catalogNames(); slices.Contains(required, spec.CatalogName(target.CatalogLMCache)) {
		t.Errorf("without kv_offload: %v, want no lmcache", required)
	}
}
