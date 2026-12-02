package loadgen

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/servtuner/servtuner/bench/internal/engine"
	"github.com/servtuner/servtuner/bench/internal/spec"
)

// primeRecorder answers chat requests and remembers, in arrival order, each
// request's max_tokens and prompt, and how many priming requests (max_tokens
// 1) were still being answered when a stage request arrived.
type primeRecorder struct {
	mutex          sync.Mutex
	primesInFlight int
	arrivals       []primeArrival
}

type primeArrival struct {
	maxTokens      int
	prompt         string
	primesInFlight int
}

func (p *primeRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		MaxTokens int `json:"max_tokens"`
		Messages  []struct {
			Content string `json:"content"`
		} `json:"messages"`
	}
	raw, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(raw, &body)
	isPrime := body.MaxTokens == 1
	p.mutex.Lock()
	p.arrivals = append(p.arrivals, primeArrival{maxTokens: body.MaxTokens, prompt: body.Messages[0].Content, primesInFlight: p.primesInFlight})
	if isPrime {
		p.primesInFlight++
	}
	p.mutex.Unlock()
	if isPrime {
		time.Sleep(50 * time.Millisecond) // long enough that a stage request sent too early would overlap
		p.mutex.Lock()
		p.primesInFlight--
		p.mutex.Unlock()
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, chatUsageBody)
}

// TestPrimingSendsEachPrefixBeforeTheFirstStage: the priming phase sends every
// shared prefix once, as warmup rows, and the first stage starts only after the
// last of them has been answered; every stage prompt then starts with a primed
// prefix. Priming never calibrates the chars-per-token ratio.
func TestPrimingSendsEachPrefixBeforeTheFirstStage(t *testing.T) {
	recorder := &primeRecorder{}
	runSpec := specFor(platformServer(t, recorder), plainTLS, false, 20, 400*time.Millisecond)
	runSpec.Engine.Type = spec.EngineTypeLoadgen
	runSpec.Workload.Dataset.SharedPrefix = &spec.SharedPrefix{Tokens: 8, Groups: 5}
	e := prepare(t, Options{}, runSpec)
	sink := &collectingSink{}
	result, err := runAll(t, e, runSpec, sink)
	if err != nil {
		t.Fatal(err)
	}

	if len(result.Windows) != 2 || result.Windows[0].Phase.Name != engine.PhaseNamePrime {
		t.Fatalf("windows %+v, want prime then stage-0", result.Windows)
	}
	prime, stage := result.Windows[0], result.Windows[1]
	if !prime.End.Equal(stage.Start) {
		t.Errorf("prime ends %v, stage starts %v: the windows must touch", prime.End, stage.Start)
	}
	if got := prime.End.Sub(prime.Start); got < 250*time.Millisecond {
		t.Errorf("prime lasted %v, want at least 5 groups at 20/s", got)
	}

	recorder.mutex.Lock()
	arrivals := recorder.arrivals
	recorder.mutex.Unlock()
	if len(arrivals) < 6 {
		t.Fatalf("%d requests, want 5 priming requests and some stage requests", len(arrivals))
	}
	var primedPrefixes []string
	for i, arrival := range arrivals[:5] {
		if arrival.maxTokens != 1 {
			t.Fatalf("request %d has max_tokens %d: the five priming requests must come first", i, arrival.maxTokens)
		}
		// A priming prompt is the salt and prefix, a space, then one token of text.
		primedPrefixes = append(primedPrefixes, arrival.prompt[:strings.LastIndex(arrival.prompt, " ")+1])
	}
	for i, arrival := range arrivals[5:] {
		if arrival.maxTokens == 1 {
			t.Fatalf("stage request %d has max_tokens 1", i)
		}
		if arrival.primesInFlight != 0 {
			t.Fatalf("stage request %d arrived while %d priming requests were unanswered", i, arrival.primesInFlight)
		}
		matched := false
		for _, prefix := range primedPrefixes {
			matched = matched || strings.HasPrefix(arrival.prompt, prefix)
		}
		if !matched {
			t.Fatalf("stage request %d starts with no primed prefix: %.40q", i, arrival.prompt)
		}
	}

	var warmupRows int
	for _, row := range sink.snapshot() {
		if row.Phase == engine.RowPhaseWarmup {
			warmupRows++
		}
	}
	if warmupRows != 5 || e.Stats().WarmupRequests != 5 {
		t.Errorf("%d warmup rows, %d warmup requests: want the 5 priming requests", warmupRows, e.Stats().WarmupRequests)
	}
	if info := e.WorkloadInfo(); info.CharsPerToken != nil {
		t.Errorf("priming calibrated chars_per_token to %v; only warmup may", *info.CharsPerToken)
	}
}
