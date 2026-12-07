package main

// vLLM's per-request histograms, from the mock's real timings. vLLM 0.34 records every finished request
// once (vllm/v1/metrics/stats.py, update_from_finished_request), from four timestamps:
//   - queue is queued to scheduled: here, waiting in Faults.Admit for a running slot (--max-num-seqs), plus
//     any extra-latency fault;
//   - prefill is scheduled to the first token: the base TTFT plus the prefill delay (tokens computed and,
//     with LMCache, tokens loaded);
//   - decode is the first token to the last: the inter-token delays;
//   - inference is prefill plus decode, and e2e is arrival to finish.
// Names, labels (model_name, engine) and buckets are vLLM 0.34's (vllm/v1/metrics/loggers.py and
// vllm/v1/metrics/buckets.py at v0.34.0).

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// vLLM 0.34's default buckets (vllm/v1/metrics/buckets.py).
var (
	vllmRequestLatencyBuckets = []float64{0.3, 0.5, 0.8, 1.0, 1.5, 2.0, 2.5, 5.0, 10.0, 15.0, 20.0, 30.0, 40.0,
		50.0, 60.0, 120.0, 240.0, 480.0, 960.0, 1920.0, 7680.0}
	vllmTimeToFirstTokenBuckets = []float64{0.001, 0.005, 0.01, 0.02, 0.04, 0.06, 0.08, 0.1, 0.25, 0.5, 0.75,
		1.0, 2.5, 5.0, 7.5, 10.0, 20.0, 40.0, 80.0, 160.0, 640.0, 2560.0}
	vllmInterTokenLatencyBuckets = []float64{0.01, 0.025, 0.05, 0.075, 0.1, 0.15, 0.2, 0.3, 0.4, 0.5, 0.75, 1.0,
		2.5, 5.0, 7.5, 10.0, 20.0, 40.0, 80.0}
	vllmIterationTokensBuckets = []float64{1, 8, 16, 32, 64, 128, 256, 512, 1024, 2048, 4096, 8192, 16384}
)

// vllmRequestTokensBuckets is vLLM's build_1_2_5_buckets(max_model_len): 1, 2, 5, 10, 20, 50, ... up to it.
func vllmRequestTokensBuckets(maxModelLen int) []float64 {
	var buckets []float64
	for scale := 1; ; scale *= 10 {
		for _, mantissa := range []int{1, 2, 5} {
			if mantissa*scale > maxModelLen {
				return buckets
			}
			buckets = append(buckets, float64(mantissa*scale))
		}
	}
}

// requestTimes are one request's timestamps, as vLLM's request stats keep them.
type requestTimes struct {
	arrival, scheduled, firstToken, lastToken time.Time
}

// finishedRequest is what vLLM records of a request when it finishes.
type finishedRequest struct {
	times            requestTimes
	finished         time.Time
	promptTokens     int
	computedTokens   int // prompt tokens prefilled, not served by a cache
	generationTokens int
	finishReason     string
}

type vllmRequestMetrics struct {
	queue, prefill, decode, inference, e2e prometheus.Histogram
	timeToFirstToken, interToken, tpot     prometheus.Histogram
	promptTokens, generationTokens         prometheus.Histogram
	iterationTokens                        prometheus.Histogram
	success                                *prometheus.CounterVec
}

func newVLLMRequestMetrics(registry *prometheus.Registry, model string, maxModelLen int) *vllmRequestMetrics {
	labels := prometheus.Labels{"model_name": model, "engine": "0"}
	histogram := func(name, help string, buckets []float64) prometheus.Histogram {
		h := prometheus.NewHistogram(prometheus.HistogramOpts{Name: name, Help: help, Buckets: buckets, ConstLabels: labels})
		registry.MustRegister(h)
		return h
	}
	if maxModelLen <= 0 {
		maxModelLen = vllmMockMaxModelLen
	}
	tokenBuckets := vllmRequestTokensBuckets(maxModelLen)
	v := &vllmRequestMetrics{
		queue:            histogram("vllm:request_queue_time_seconds", "Histogram of time spent in WAITING phase for request.", vllmRequestLatencyBuckets),
		prefill:          histogram("vllm:request_prefill_time_seconds", "Histogram of time spent in PREFILL phase for request.", vllmRequestLatencyBuckets),
		decode:           histogram("vllm:request_decode_time_seconds", "Histogram of time spent in DECODE phase for request.", vllmRequestLatencyBuckets),
		inference:        histogram("vllm:request_inference_time_seconds", "Histogram of time spent in RUNNING phase for request.", vllmRequestLatencyBuckets),
		e2e:              histogram("vllm:e2e_request_latency_seconds", "Histogram of e2e request latency in seconds.", vllmRequestLatencyBuckets),
		timeToFirstToken: histogram("vllm:time_to_first_token_seconds", "Histogram of time to first token in seconds.", vllmTimeToFirstTokenBuckets),
		interToken:       histogram("vllm:inter_token_latency_seconds", "Histogram of inter-token latency in seconds.", vllmInterTokenLatencyBuckets),
		tpot:             histogram("vllm:request_time_per_output_token_seconds", "Histogram of time_per_output_token_seconds per request.", vllmInterTokenLatencyBuckets),
		promptTokens:     histogram("vllm:request_prompt_tokens", "Number of prefill tokens processed.", tokenBuckets),
		generationTokens: histogram("vllm:request_generation_tokens", "Number of generation tokens processed.", tokenBuckets),
		iterationTokens:  histogram("vllm:iteration_tokens_total", "Histogram of number of tokens per engine_step.", vllmIterationTokensBuckets),
		success: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "vllm:request_success_total", Help: "Count of successfully processed requests.", ConstLabels: labels,
		}, []string{"finished_reason"}),
	}
	registry.MustRegister(v.success)
	for _, reason := range []string{"stop", "length", "abort", "error", "repetition"} {
		v.success.WithLabelValues(reason) // vLLM exports every reason from the start
	}
	return v
}

// observe records a finished request, as vLLM does once per request.
func (v *vllmRequestMetrics) observe(r finishedRequest) {
	t := r.times
	decode := t.lastToken.Sub(t.firstToken).Seconds()
	v.queue.Observe(t.scheduled.Sub(t.arrival).Seconds())
	v.prefill.Observe(t.firstToken.Sub(t.scheduled).Seconds())
	v.decode.Observe(decode)
	v.inference.Observe(t.lastToken.Sub(t.scheduled).Seconds())
	v.e2e.Observe(r.finished.Sub(t.arrival).Seconds())
	v.timeToFirstToken.Observe(t.firstToken.Sub(t.arrival).Seconds())
	tpot := 0.0
	if gaps := r.generationTokens - 1; gaps > 0 {
		tpot = decode / float64(gaps)
		// vLLM observes each gap as it happens; the mock's gaps are all the planned inter-token latency,
		// so their mean stands in for each and the sum is exact.
		for range gaps {
			v.interToken.Observe(tpot)
		}
	}
	v.tpot.Observe(tpot)
	v.promptTokens.Observe(float64(r.promptTokens))
	v.generationTokens.Observe(float64(r.generationTokens))
	// The mock has no engine steps of its own: this request's prefill step (the tokens computed and the
	// first generated), then one step per further token. The sum is vLLM's (tokens processed); the count
	// is per request, not per batch.
	if r.generationTokens > 0 {
		v.iterationTokens.Observe(float64(r.computedTokens + 1))
		for range r.generationTokens - 1 {
			v.iterationTokens.Observe(1)
		}
	}
	v.success.WithLabelValues(r.finishReason).Inc()
}

// vllmMaxModelLen is --max-model-len, else the mock model's context length.
func vllmMaxModelLen(parsed vllmArgs) int {
	return int(parsed.number("--max-model-len", vllmMockMaxModelLen))
}
