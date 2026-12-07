package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/servtuner/servtuner/bench/internal/spec"
	"github.com/servtuner/servtuner/bench/internal/target"
	"github.com/servtuner/servtuner/bench/internal/tlstest"
)

const frontendKey = "lmc-check-test-0123456789abcdef"

// lmcacheFrontendHandler serves LMCache v0.5.8's recorded frontend pages (the
// target package's testdata), behind frontendKey; pages limits which answer.
func lmcacheFrontendHandler(t *testing.T, pages ...string) http.Handler {
	t.Helper()
	files := map[string]string{"/version": "version", "/config": "config", "/config/adapters": "config-adapters", "/status": "status"}
	if len(pages) == 0 {
		pages = []string{"/version", "/config", "/config/adapters", "/status"}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+frontendKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		name, ok := files[r.URL.Path]
		if !ok || !slices.Contains(pages, r.URL.Path) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		body, err := os.ReadFile(filepath.Join("..", "target", "testdata", "lmcache", name+".json"))
		if err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	})
}

// offloadRequest is a check of a reachable vLLM with target.kv_offload set to
// offload (a JSON object) and an optional Prometheus.
func offloadRequest(t *testing.T, vllmURL, offload, prometheusURL string) spec.CheckTargetRequest {
	t.Helper()
	document := fmt.Sprintf(`{"target": {"type": "vllm", "endpoint": %q, "model": "tiny",
		"auth": {"secretRef": {"name": "vllm-key", "key": "token"}},
		"metrics": {"namespace": "servtuner-external", "pod": "vllm-lan"},
		"kv_offload": %s, "tls": {"enabled": false}}`, vllmURL+"/v1", offload)
	if prometheusURL != "" {
		document += fmt.Sprintf(`, "prometheus": {"url": %q, "tls": {"enabled": false}}`, prometheusURL)
	}
	return checkRequest(t, document+"}")
}

func plainOffload(endpoint string, withKey bool) string {
	auth := ""
	if withKey {
		auth = `"auth": {"secretRef": {"name": "lmcache-key", "key": "token"}},`
	}
	return fmt.Sprintf(`{"type": "lmcache", "endpoint": %q, %s "tls": {"enabled": false}}`, endpoint, auth)
}

// offloadSecrets holds the vLLM's key and, with withKey, the frontend's.
func offloadSecrets(t *testing.T, withKey bool) string {
	t.Helper()
	dir := t.TempDir()
	writeSecret(t, dir, "vllm-key", "token", []byte(checkKey))
	if withKey {
		writeSecret(t, dir, "lmcache-key", "token", []byte(frontendKey+"\n"))
	}
	return dir
}

// lmcachePrometheus answers the vllm marker, and the lmcache marker with one
// series or none.
func lmcachePrometheus(t *testing.T, withSeries bool) string {
	t.Helper()
	server := tlstest.NewPlainServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		result := `[]`
		query := r.FormValue("query")
		if strings.Contains(query, "vllm:") || (withSeries && strings.Contains(query, "lmcache_")) {
			result = fmt.Sprintf(`[{"metric":{"__name__":"x"},"value":[%d,"1"]}]`, time.Now().Unix())
		}
		fmt.Fprintf(w, `{"status":"success","data":{"resultType":"vector","result":%s}}`, result)
	}))
	return server.URL
}

// checkOffload runs the check and returns its kv_offload step; no key, the
// target's or the frontend's, may appear in the result.
func checkOffload(t *testing.T, secretsDir string, request spec.CheckTargetRequest) (spec.CheckTargetResult, spec.TargetCheck) {
	t.Helper()
	result := CheckTarget(context.Background(), CheckOptions{SecretsDir: secretsDir}, request)
	assertNoSecret(t, result)
	if encoded, _ := json.Marshal(result); strings.Contains(string(encoded), frontendKey) {
		t.Fatalf("the result leaks the frontend key: %s", encoded)
	}
	return result, checkNamed(t, result, spec.CheckNameKvOffload)
}

// TestCheckTargetReadsTheKVOffloadFrontend: with its key, the frontend's
// version, memory tier and chunk reach the result, and its series in
// Prometheus make the step ok; without kv_offload there is no step.
func TestCheckTargetReadsTheKVOffloadFrontend(t *testing.T) {
	vllm := tlstest.NewPlainServer(t, fakeOpenAI("tiny"))
	frontend := tlstest.NewPlainServer(t, lmcacheFrontendHandler(t))
	request := offloadRequest(t, vllm.URL, plainOffload(frontend.URL, true), lmcachePrometheus(t, true))
	result, step := checkOffload(t, offloadSecrets(t, true), request)
	if step.Status != spec.CheckStepStatusOk || !strings.Contains(step.Message, "memory tier") {
		t.Errorf("step %+v", step)
	}
	if result.KvOffload == nil || result.KvOffload.Version == "" || result.KvOffload.MemoryTier == nil {
		t.Errorf("kv_offload %+v", result.KvOffload)
	}

	plain := checkRequest(t, fmt.Sprintf(`{"target": %s}`, plainTarget(vllm.URL+"/v1", "tiny", true)))
	without := CheckTarget(context.Background(), CheckOptions{SecretsDir: offloadSecrets(t, false)}, plain)
	if strings.Contains(statuses(without), string(spec.CheckNameKvOffload)) || without.KvOffload != nil {
		t.Errorf("a target without kv_offload has a kv_offload step: %s", statuses(without))
	}
}

// TestCheckTargetKVOffloadWarnings: what a run goes on without is a warning,
// never a failure: a refused or missing key, a frontend that does not answer
// or answers in part, and the layer's series missing from Prometheus.
func TestCheckTargetKVOffloadWarnings(t *testing.T) {
	vllm := tlstest.NewPlainServer(t, fakeOpenAI("tiny"))
	full := tlstest.NewPlainServer(t, lmcacheFrontendHandler(t))
	versionOnly := tlstest.NewPlainServer(t, lmcacheFrontendHandler(t, "/version"))
	closed := tlstest.NewPlainServer(t, http.NotFoundHandler())
	closed.Close()
	for name, c := range map[string]struct {
		offload    string
		withKey    bool
		series     bool
		wantServer bool
		mentions   string
	}{
		"wrong key":       {plainOffload(full.URL, true), false, true, false, "did not answer"},
		"no key Secret":   {plainOffload(full.URL, true), false, true, false, "Secret"},
		"unreachable":     {plainOffload(closed.URL, true), true, true, false, "did not answer"},
		"answers in part": {plainOffload(versionOnly.URL, true), true, true, true, "in part"},
		"no series":       {plainOffload(full.URL, true), true, false, true, "report will have no LMCache metrics"},
	} {
		secretsDir := offloadSecrets(t, c.withKey)
		if name == "wrong key" {
			writeSecret(t, secretsDir, "lmcache-key", "token", []byte("not-the-key"))
		}
		request := offloadRequest(t, vllm.URL, c.offload, lmcachePrometheus(t, c.series))
		result, step := checkOffload(t, secretsDir, request)
		if step.Status != spec.CheckStepStatusWarning || !strings.Contains(step.Message, c.mentions) {
			t.Errorf("%s: step %+v, want a warning that mentions %q", name, step, c.mentions)
		}
		if (result.KvOffload != nil) != c.wantServer {
			t.Errorf("%s: kv_offload %+v, want present %v", name, result.KvOffload, c.wantServer)
		}
		if result.Status == spec.CheckStatusFailed {
			t.Errorf("%s: a warning failed the check: %s", name, statuses(result))
		}
	}
}

// TestCheckTargetKVOffloadFailsWhereARunWould: a frontend hop that cannot be
// built (tls against the URL's scheme) fails the run at resolve, so it fails
// the check too; the target's own checks are not affected.
func TestCheckTargetKVOffloadFailsWhereARunWould(t *testing.T) {
	vllm := tlstest.NewPlainServer(t, fakeOpenAI("tiny"))
	offload := `{"type": "lmcache", "endpoint": "http://lmcache.example:8080", "tls": {"enabled": true}}`
	result, step := checkOffload(t, offloadSecrets(t, false), offloadRequest(t, vllm.URL, offload, ""))
	if step.Status != spec.CheckStepStatusFailed || result.Status != spec.CheckStatusFailed {
		t.Errorf("step %+v, overall %s", step, result.Status)
	}
	if got := checkNamed(t, result, spec.CheckNameModel); got.Status != spec.CheckStepStatusOk {
		t.Errorf("the frontend's hop blocked the target's checks: %s", statuses(result))
	}
}

// TestCheckTargetKVOffloadTLS: the frontend's own hop with TLS, with and
// without a client certificate: an untrusted server and a server that requires
// a certificate the check does not present are not read.
func TestCheckTargetKVOffloadTLS(t *testing.T) {
	vllm := tlstest.NewPlainServer(t, fakeOpenAI("tiny"))
	serverCA, clientCA := tlstest.NewAuthority(t), tlstest.NewAuthority(t)
	tlsFrontend := tlstest.NewTLSServer(t, serverCA, lmcacheFrontendHandler(t))
	mtlsFrontend := tlstest.NewMTLSServer(t, serverCA, clientCA, lmcacheFrontendHandler(t))
	client := clientCA.IssueClient(t)
	secretsDir := offloadSecrets(t, true)
	writeSecret(t, secretsDir, "lmcache-ca", "ca.crt", serverCA.CertPEM)
	writeSecret(t, secretsDir, "bench-tls", "tls.crt", client.CertPEM)
	writeSecret(t, secretsDir, "bench-tls", "tls.key", client.KeyPEM)
	writeSecret(t, secretsDir, "bench-tls", "ca.crt", serverCA.CertPEM)
	writeSecret(t, secretsDir, "stranger-ca", "ca.crt", tlstest.NewAuthority(t).CertPEM)
	withTLS := func(endpoint, tls string) string {
		return fmt.Sprintf(`{"type": "lmcache", "endpoint": %q, "auth": {"secretRef": {"name": "lmcache-key", "key": "token"}}, "tls": %s}`, endpoint, tls)
	}
	trusted := `{"enabled": true, "caSecretRef": {"name": "lmcache-ca"}}`
	certificate := `{"enabled": true, "clientCert": {"secretRef": {"name": "bench-tls"}}}`
	for name, c := range map[string]struct {
		offload  string
		wantRead bool
	}{
		"tls":                               {withTLS(tlsFrontend.URL, trusted), true},
		"tls with a client certificate":     {withTLS(mtlsFrontend.URL, certificate), true},
		"a certificate required, none sent": {withTLS(mtlsFrontend.URL, trusted), false},
		"an untrusted server":               {withTLS(tlsFrontend.URL, `{"enabled": true, "caSecretRef": {"name": "stranger-ca"}}`), false},
		// A run goes on without a Secret the hop names, so the check warns.
		"a client certificate Secret that is not there": {withTLS(mtlsFrontend.URL, `{"enabled": true, "clientCert": {"secretRef": {"name": "absent-tls"}}}`), false},
		"a CA Secret that is not there":                 {withTLS(tlsFrontend.URL, `{"enabled": true, "caSecretRef": {"name": "absent-ca"}}`), false},
	} {
		result, step := checkOffload(t, secretsDir, offloadRequest(t, vllm.URL, c.offload, ""))
		if (result.KvOffload != nil) != c.wantRead {
			t.Errorf("%s: read %v, want %v (%+v)", name, result.KvOffload != nil, c.wantRead, step)
		}
		want := spec.CheckStepStatusOk
		if !c.wantRead {
			want = spec.CheckStepStatusWarning
		}
		if step.Status != want {
			t.Errorf("%s: step %+v, want %s", name, step, want)
		}
		if result.Status == spec.CheckStatusFailed || checkNamed(t, result, spec.CheckNameModel).Status != spec.CheckStepStatusOk {
			t.Errorf("%s: the frontend's hop failed the check or blocked the target's steps: %s", name, statuses(result))
		}
	}
}

// TestKVOffloadSummaryWritesSizesPlainly: a tier of a terabyte or more reads in
// whole GB, never in exponent form, and in LMCache's GB (2^30 bytes), the unit
// --l1-size-gb was given in.
func TestKVOffloadSummaryWritesSizesPlainly(t *testing.T) {
	for gb, want := range map[float64]string{0.5: "0.5", 12.34: "12.3", 512: "512", 1024: "1024", 2000: "2000", 1536.6: "1537"} {
		if got := formatGB(gb); got != want {
			t.Errorf("formatGB(%v) = %q, want %q", gb, got, want)
		}
	}
	offload := &spec.KvOffload{Type: "lmcache"}
	server := &spec.KvOffloadServer{Version: "0.5.8", MemoryTier: &spec.KvOffloadMemoryTier{CapacityBytes: 2000 * target.LMCacheSizeBytesPerGB}}
	if got := kvOffloadSummary(offload, server); !strings.Contains(got, "memory tier 2000 GB") {
		t.Errorf("summary %q", got)
	}
}
