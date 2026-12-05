package loadgen

import (
	"context"
	"encoding/json"
	"errors"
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
// request's max_tokens and prompt, and how many priming requests (max_tokens 1)
// were unanswered when it arrived. Priming responses wait until release is
// closed, so a request sent before priming has finished is caught for certain.
// failPrimes answers priming requests with 500.
type primeRecorder struct {
	release    chan struct{}
	failPrimes bool

	mutex          sync.Mutex
	primesInFlight int
	primesSeen     int
	arrivals       []primeArrival
}

type primeArrival struct {
	maxTokens      int
	prompt         string
	messages       int
	primesInFlight int
}

func newPrimeRecorder() *primeRecorder { return &primeRecorder{release: make(chan struct{})} }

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
	p.arrivals = append(p.arrivals, primeArrival{maxTokens: body.MaxTokens, prompt: body.Messages[0].Content, messages: len(body.Messages), primesInFlight: p.primesInFlight})
	if isPrime {
		p.primesInFlight++
		p.primesSeen++
	}
	p.mutex.Unlock()
	if isPrime {
		<-p.release
		p.mutex.Lock()
		p.primesInFlight--
		p.mutex.Unlock()
		if p.failPrimes {
			http.Error(w, "unavailable", http.StatusInternalServerError)
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, chatUsageBody)
}

func (p *primeRecorder) snapshot() (arrivals []primeArrival, primesSeen int) {
	p.mutex.Lock()
	defer p.mutex.Unlock()
	return append([]primeArrival(nil), p.arrivals...), p.primesSeen
}

// releaseAfterPrimes closes release once wantPrimes priming requests have
// arrived and hold has passed. hold is longer than the planned priming phase,
// so an engine that started the first stage on schedule instead of after the
// last answer would send stage requests while priming is held, which the
// recorder sees. Correct code cannot send any then, so the wait cannot make the
// test fail spuriously.
func (p *primeRecorder) releaseAfterPrimes(t *testing.T, wantPrimes int, hold time.Duration) {
	t.Helper()
	go func() {
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if _, seen := p.snapshot(); seen >= wantPrimes {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		time.Sleep(hold)
		close(p.release)
	}()
}

func primingSpec(t *testing.T, recorder *primeRecorder, groups int) spec.RunSpec {
	t.Helper()
	runSpec := specFor(platformServer(t, recorder), plainTLS, false, 20, 300*time.Millisecond)
	runSpec.Engine.Type = spec.EngineTypeLoadgen
	runSpec.Workload.Dataset.SharedPrefix = &spec.SharedPrefix{Tokens: 8, Groups: groups}
	return runSpec
}

// primedPrefixes returns the salt-and-prefix part of each priming prompt
// (everything up to the space before its one token of text).
func primedPrefixes(arrivals []primeArrival) []string {
	var prefixes []string
	for _, arrival := range arrivals {
		if arrival.maxTokens == 1 {
			prefixes = append(prefixes, arrival.prompt[:strings.LastIndex(arrival.prompt, " ")+1])
		}
	}
	return prefixes
}

// assertStageAfterPriming: after the priming requests, no request arrived
// while one was unanswered, and every stage prompt starts with a primed prefix.
func assertStageAfterPriming(t *testing.T, arrivals []primeArrival, wantPrimes int) {
	t.Helper()
	prefixes := primedPrefixes(arrivals)
	if len(prefixes) != wantPrimes {
		t.Fatalf("%d priming requests, want %d", len(prefixes), wantPrimes)
	}
	lastPrime := 0
	for i, arrival := range arrivals {
		if arrival.maxTokens == 1 {
			lastPrime = i
		}
	}
	stage := arrivals[lastPrime+1:]
	if len(stage) == 0 {
		t.Fatal("no stage requests after priming")
	}
	for i, arrival := range stage {
		if arrival.primesInFlight != 0 {
			t.Fatalf("stage request %d arrived while %d priming requests were unanswered", i, arrival.primesInFlight)
		}
		matched := false
		for _, prefix := range prefixes {
			matched = matched || strings.HasPrefix(arrival.prompt, prefix)
		}
		if !matched {
			t.Fatalf("stage request %d starts with no primed prefix: %.40q", i, arrival.prompt)
		}
	}
}

// TestPrimingSendsEachPrefixBeforeTheFirstStage: the priming phase sends every
// shared prefix once, as warmup rows, and the first stage starts only after the
// last of them has been answered. Priming never calibrates the chars-per-token
// ratio, and its outcome is reported.
func TestPrimingSendsEachPrefixBeforeTheFirstStage(t *testing.T) {
	recorder := newPrimeRecorder()
	runSpec := primingSpec(t, recorder, 5)
	recorder.releaseAfterPrimes(t, 5, 400*time.Millisecond)
	e := prepare(t, Options{}, runSpec)
	sink := &collectingSink{}
	result, err := runAll(t, e, runSpec, sink)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Windows) != 2 || result.Windows[0].Phase.Name != engine.PhaseNamePrime {
		t.Fatalf("windows %+v, want prime then stage-0", result.Windows)
	}
	if prime, stage := result.Windows[0], result.Windows[1]; !prime.End.Equal(stage.Start) {
		t.Errorf("prime ends %v, stage starts %v: the windows must touch", prime.End, stage.Start)
	}
	arrivals, _ := recorder.snapshot()
	for i, arrival := range arrivals[:5] {
		if arrival.maxTokens != 1 {
			t.Fatalf("request %d has max_tokens %d: the five priming requests must come first", i, arrival.maxTokens)
		}
	}
	assertStageAfterPriming(t, arrivals, 5)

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
	if groups, primed, ran := e.PrimeOutcome(); !ran || groups != 5 || primed != 5 {
		t.Errorf("prime outcome %d of %d (ran %v), want 5 of 5", primed, groups, ran)
	}
}

// TestPrimingCutsPrefixesAtTheCalibratedRatio: with warmup before it, priming
// sends the prefixes at the ratio warmup calibrated, so the stages, which cut
// them at that ratio too, send exactly the primed bytes. The test server
// reports 20 prompt tokens for every prompt, which moves the ratio far from
// its default.
func TestPrimingCutsPrefixesAtTheCalibratedRatio(t *testing.T) {
	recorder := newPrimeRecorder()
	runSpec := primingSpec(t, recorder, 4)
	runSpec.Load.Warmup = "300ms"
	close(recorder.release)
	e := prepare(t, Options{}, runSpec)
	if _, err := runAll(t, e, runSpec, &collectingSink{}); err != nil {
		t.Fatal(err)
	}
	if info := e.WorkloadInfo(); info.CharsPerToken == nil {
		t.Fatal("warmup did not calibrate chars_per_token")
	}
	arrivals, _ := recorder.snapshot()
	assertStageAfterPriming(t, arrivals, 4)
}

// TestFailedPrimingIsReported: priming requests that fail leave their groups
// cold; the run goes on, and the outcome says none were primed.
func TestFailedPrimingIsReported(t *testing.T) {
	recorder := newPrimeRecorder()
	recorder.failPrimes = true
	close(recorder.release)
	runSpec := primingSpec(t, recorder, 3)
	e := prepare(t, Options{}, runSpec)
	if _, err := runAll(t, e, runSpec, &collectingSink{}); err != nil {
		t.Fatal(err)
	}
	if groups, primed, ran := e.PrimeOutcome(); !ran || groups != 3 || primed != 0 {
		t.Errorf("prime outcome %d of %d (ran %v), want 0 of 3", primed, groups, ran)
	}
}

// TestCancelDuringPrimingStops: cancelling while priming requests are
// unanswered ends the run with the priming window cut short.
func TestCancelDuringPrimingStops(t *testing.T) {
	recorder := newPrimeRecorder()
	runSpec := primingSpec(t, recorder, 3)
	e := prepare(t, Options{}, runSpec)
	phases, err := engine.PlanPhases(runSpec)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for {
			if _, seen := recorder.snapshot(); seen == 3 {
				cancel()
				// Answer the held requests so the drain after cancelling is quick.
				close(recorder.release)
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	result, err := e.Run(ctx, phases, &collectingSink{})
	if err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("Run: %v, want a cancellation error", err)
	}
	if len(result.Windows) != 1 || result.Windows[0].Phase.Name != engine.PhaseNamePrime {
		t.Fatalf("windows %+v, want only the cut-short priming window", result.Windows)
	}
}

// TestNoPrimingReportsNothing: without a shared prefix no priming phase runs.
func TestNoPrimingReportsNothing(t *testing.T) {
	runSpec := specFor(platformServer(t, usageHandler(0)), plainTLS, false, 10, 200*time.Millisecond)
	runSpec.Engine.Type = spec.EngineTypeLoadgen
	e := prepare(t, Options{}, runSpec)
	if _, err := runAll(t, e, runSpec, &collectingSink{}); err != nil {
		t.Fatal(err)
	}
	if _, _, ran := e.PrimeOutcome(); ran {
		t.Error("PrimeOutcome says priming ran without a shared prefix")
	}
}

// TestPrimingSendsAConversationCycleBeforeTheFirstStage: a conversation
// workload primes one cycle, turns x concurrent one-token requests in sequence
// order, as warmup rows, and the first stage starts only after the last of them
// has been answered. Every slot passed one restart in the cycle, so the stage
// never replays a conversation that priming finished.
func TestPrimingSendsAConversationCycleBeforeTheFirstStage(t *testing.T) {
	const turns = 2
	recorder := newPrimeRecorder()
	runSpec := specFor(platformServer(t, recorder), plainTLS, false, 20, 300*time.Millisecond)
	runSpec.Engine.Type = spec.EngineTypeLoadgen
	runSpec.Workload.Conversation = &spec.Conversation{Turns: turns, Concurrent: 3}
	recorder.releaseAfterPrimes(t, 6, 400*time.Millisecond)
	e := prepare(t, Options{}, runSpec)
	sink := &collectingSink{}
	result, err := runAll(t, e, runSpec, sink)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Windows) != 2 || result.Windows[0].Phase.Name != engine.PhaseNamePrime {
		t.Fatalf("windows %+v, want prime then stage-0", result.Windows)
	}
	arrivals, _ := recorder.snapshot()
	opened, finished := map[string]bool{}, map[string]bool{}
	for i, arrival := range arrivals[:6] {
		if arrival.maxTokens != 1 {
			t.Fatalf("request %d has max_tokens %d: the six priming requests must come first", i, arrival.maxTokens)
		}
		opened[arrival.prompt] = true
		if arrival.messages == 2*turns-1 {
			finished[arrival.prompt] = true
		}
	}
	// Slots 0 and 2 start at turn 0 and finish one conversation each; slot 1
	// starts at turn 1, finishing its first conversation, then opens its next.
	if len(opened) != 4 || len(finished) != 3 {
		t.Errorf("priming opened %d conversations and finished %d, want 4 and 3", len(opened), len(finished))
	}
	stage := arrivals[6:]
	if len(stage) == 0 {
		t.Fatal("no stage requests after priming")
	}
	for i, arrival := range stage {
		if arrival.maxTokens == 1 || arrival.primesInFlight != 0 {
			t.Fatalf("stage request %d: max_tokens %d, %d priming requests unanswered", i, arrival.maxTokens, arrival.primesInFlight)
		}
		if finished[arrival.prompt] {
			t.Fatalf("stage request %d replays a conversation priming finished", i)
		}
	}
	if groups, primed, ran := e.PrimeOutcome(); !ran || groups != 6 || primed != 6 {
		t.Errorf("prime outcome %d of %d (ran %v), want 6 of 6", primed, groups, ran)
	}
	if e.Stats().WarmupRequests != 6 {
		t.Errorf("%d warmup requests, want the 6 priming requests", e.Stats().WarmupRequests)
	}
}
