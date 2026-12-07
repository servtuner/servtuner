package main

import (
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	dto "github.com/prometheus/client_model/go"
)

// vllmRequestFamilies are the series the vLLM catalog reads from the per-request metrics.
var vllmRequestFamilies = []string{
	"vllm:request_queue_time_seconds", "vllm:request_prefill_time_seconds", "vllm:request_decode_time_seconds",
	"vllm:request_inference_time_seconds", "vllm:e2e_request_latency_seconds", "vllm:time_to_first_token_seconds",
	"vllm:inter_token_latency_seconds", "vllm:request_time_per_output_token_seconds", "vllm:request_prompt_tokens",
	"vllm:request_generation_tokens", "vllm:iteration_tokens_total", "vllm:request_success_total",
}

// gathered maps a family name to its metrics.
func gathered(t *testing.T, m *metrics) map[string][]*dto.Metric {
	t.Helper()
	families, err := m.registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string][]*dto.Metric{}
	for _, family := range families {
		byName[family.GetName()] = family.GetMetric()
	}
	return byName
}

func histogramOf(t *testing.T, families map[string][]*dto.Metric, name string) *dto.Histogram {
	t.Helper()
	metrics := families[name]
	if len(metrics) != 1 || metrics[0].GetHistogram() == nil {
		t.Fatalf("%s: want one histogram, got %v", name, metrics)
	}
	return metrics[0].GetHistogram()
}

// TestVLLMRequestPhasesAddUp: with --max-num-seqs=1 the second request waits for the first, and each
// request's queue, prefill and decode add up to its end-to-end time, streaming or not.
func TestVLLMRequestPhasesAddUp(t *testing.T) {
	const (
		ttft         = 40 * time.Millisecond
		itl          = 10 * time.Millisecond
		perToken     = time.Millisecond
		outputTokens = 5
		promptWords  = 10 // fewer than a block, so the prefix cache never hits and every token is computed
	)
	parsed, _ := parseVLLMArgs([]string{"serve", "m", "--served-model-name=mock-model", "--max-num-seqs=1"})
	cfg, err := vllmConfig(parsed, noEnv)
	if err != nil {
		t.Fatal(err)
	}
	cfg.TimeToFirstToken, cfg.InterTokenLatency, cfg.PrefillPerToken, cfg.OutputTokens = ttft, itl, perToken, outputTokens
	handler, _, m := newHandlers(cfg)
	server := httptest.NewServer(handler)
	defer server.Close()

	prompt := strings.TrimSpace(strings.Repeat("word ", promptWords))
	post := func(stream bool) {
		body := `{"model":"mock-model","stream":` + map[bool]string{true: "true", false: "false"}[stream] +
			`,"messages":[{"role":"user","content":"` + prompt + `"}]}`
		response, err := http.Post(server.URL+chatCompletionsPath, "application/json", strings.NewReader(body))
		if err != nil {
			t.Error(err)
			return
		}
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); post(true) }()
	// The second request is sent once the first holds the only running slot, so it queues.
	for deadline := time.Now().Add(5 * time.Second); readGauge(m.inFlight) < 1; {
		if time.Now().After(deadline) {
			t.Fatal("the first request never started")
		}
		time.Sleep(time.Millisecond)
	}
	go func() { defer wg.Done(); post(false) }()
	wg.Wait()

	families := gathered(t, m)
	sum := func(name string) float64 { return histogramOf(t, families, name).GetSampleSum() }
	for _, name := range vllmRequestFamilies[:len(vllmRequestFamilies)-1] {
		if name == "vllm:inter_token_latency_seconds" || name == "vllm:iteration_tokens_total" {
			continue // observed per token
		}
		if got := histogramOf(t, families, name).GetSampleCount(); got != 2 {
			t.Errorf("%s: %d observations, want one per request", name, got)
		}
	}
	queue, prefill, decode := sum("vllm:request_queue_time_seconds"), sum("vllm:request_prefill_time_seconds"), sum("vllm:request_decode_time_seconds")
	e2e := sum("vllm:e2e_request_latency_seconds")
	// What is left is writing the final chunks, well under a millisecond per request.
	if other := e2e - queue - prefill - decode; other < 0 || other > 0.01 {
		t.Errorf("queue %.4f + prefill %.4f + decode %.4f = %.4f s, e2e %.4f s", queue, prefill, decode, queue+prefill+decode, e2e)
	}
	if inference := sum("vllm:request_inference_time_seconds"); math.Abs(inference-prefill-decode) > 1e-6 {
		t.Errorf("inference %.4f s, prefill + decode %.4f s", inference, prefill+decode)
	}
	plannedPrefill := (ttft + promptWords*perToken).Seconds()
	plannedDecode := (outputTokens - 1) * itl.Seconds()
	if prefill < 2*plannedPrefill || decode < 2*plannedDecode {
		t.Errorf("prefill %.4f s (want at least %.4f), decode %.4f s (want at least %.4f)", prefill, 2*plannedPrefill, decode, 2*plannedDecode)
	}
	// The second request arrived just after the first started, so it waited for nearly all of it.
	if queue < plannedPrefill {
		t.Errorf("queue %.4f s: the second request should have waited for the first (%.4f s)", queue, plannedPrefill+plannedDecode)
	}
	if ttftSum := sum("vllm:time_to_first_token_seconds"); math.Abs(ttftSum-queue-prefill) > 1e-6 {
		t.Errorf("TTFT %.4f s, queue + prefill %.4f s", ttftSum, queue+prefill)
	}
	if itlSum := sum("vllm:inter_token_latency_seconds"); math.Abs(itlSum-decode) > 1e-6 {
		t.Errorf("inter-token latencies add up to %.4f s, decode %.4f s", itlSum, decode)
	}
	if got := histogramOf(t, families, "vllm:inter_token_latency_seconds").GetSampleCount(); got != 2*(outputTokens-1) {
		t.Errorf("%d inter-token latencies, want %d", got, 2*(outputTokens-1))
	}
	for name, want := range map[string]float64{
		"vllm:request_prompt_tokens":     2 * promptWords,
		"vllm:request_generation_tokens": 2 * outputTokens,
		"vllm:iteration_tokens_total":    2 * (promptWords + outputTokens), // every token computed once
	} {
		if got := sum(name); got != want {
			t.Errorf("%s sum %g, want %g", name, got, want)
		}
	}
}

func readGauge(gauge interface{ Write(*dto.Metric) error }) float64 {
	var metric dto.Metric
	_ = gauge.Write(&metric)
	return metric.GetGauge().GetValue()
}

// TestVLLMRequestMetricsAreVLLMs: names, labels and buckets as vLLM 0.34 exports them, and only as vLLM.
func TestVLLMRequestMetricsAreVLLMs(t *testing.T) {
	parsed, _ := parseVLLMArgs([]string{"serve", "Qwen/Qwen3-8B", "--max-model-len=4096"})
	cfg, err := vllmConfig(parsed, noEnv)
	if err != nil {
		t.Fatal(err)
	}
	cfg.TimeToFirstToken, cfg.InterTokenLatency, cfg.OutputTokens = 0, 0, 2
	handler, _, m := newHandlers(cfg)
	server := httptest.NewServer(handler)
	defer server.Close()
	response, err := http.Post(server.URL+completionsPath, "application/json", strings.NewReader(`{"model":"m","prompt":"a b c","max_tokens":2}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()

	families := gathered(t, m)
	for _, name := range vllmRequestFamilies {
		metrics := families[name]
		if len(metrics) == 0 {
			t.Errorf("%s is missing", name)
			continue
		}
		labels := map[string]string{}
		for _, pair := range metrics[0].GetLabel() {
			labels[pair.GetName()] = pair.GetValue()
		}
		if labels["model_name"] != "Qwen/Qwen3-8B" || labels["engine"] != "0" {
			t.Errorf("%s labels %v, want vLLM's model_name and engine", name, labels)
		}
	}
	bounds := func(name string) []float64 {
		var upper []float64
		for _, bucket := range histogramOf(t, families, name).GetBucket() {
			upper = append(upper, bucket.GetUpperBound())
		}
		return upper
	}
	if got := bounds("vllm:e2e_request_latency_seconds"); got[0] != 0.3 || got[len(got)-1] != 7680 {
		t.Errorf("request latency buckets %v", got)
	}
	if got := bounds("vllm:request_prompt_tokens"); got[len(got)-1] != 2000 || len(got) != 11 {
		t.Errorf("request token buckets %v, want 1-2-5 up to --max-model-len", got)
	}
	text := scrape(t, server.URL+"/metrics")
	for _, want := range []string{
		`vllm:request_success_total{engine="0",finished_reason="length",model_name="Qwen/Qwen3-8B"} 1`,
		`vllm:request_success_total{engine="0",finished_reason="stop",model_name="Qwen/Qwen3-8B"} 0`,
		`vllm:request_queue_time_seconds_bucket{engine="0",model_name="Qwen/Qwen3-8B",le="0.3"} 1`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("/metrics lacks %s", want)
		}
	}

	plain := plainConfig()
	sglang := plainConfig()
	sglang.SGLang = defaultSGLangEmulation()
	for mode, cfg := range map[string]Config{"plain": plain, "sglang": sglang} {
		_, _, m := newHandlers(cfg)
		for name := range gathered(t, m) {
			if strings.HasPrefix(name, "vllm:") {
				t.Errorf("%s mode exports %s", mode, name)
			}
		}
	}
}
