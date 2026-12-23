package loadgen

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/servtuner/servtuner/bench/internal/engine"
	"github.com/servtuner/servtuner/bench/internal/spec"
	"github.com/servtuner/servtuner/bench/internal/tlstest"
)

// warmedSpec warms up for 500ms at rate, then offers one 500ms stage.
func warmedSpec(endpoint string, rate float64) spec.RunSpec {
	runSpec := specFor(endpoint, plainTLS, false, rate, 500*time.Millisecond)
	runSpec.Load.Warmup = "500ms"
	return runSpec
}

func stageRows(rows []engine.RequestRow) (count int) {
	for _, row := range rows {
		if row.Phase == engine.RowPhaseStage {
			count++
		}
	}
	return count
}

func refusing(t *testing.T) string {
	t.Helper()
	server := tlstest.NewPlainServer(t, usageHandler(0))
	server.Close()
	return server.URL + "/v1"
}

func TestADeadTargetEndsTheRunBeforeItsLadder(t *testing.T) {
	broken := func(status int, body string) string {
		return platformServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			time.Sleep(50 * time.Millisecond) // the last ones are still in flight when warmup ends
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}))
	}
	for name, test := range map[string]struct {
		endpoint      string
		want          []string
		isUnreachable bool
	}{
		"refused":     {refusing(t), []string{"warmup requests failed (connection_refused ", "before its first stage"}, true},
		"wrong model": {broken(404, `{"error":{"message":"no such model"}}`), []string{"(http_404 ", `the target said "no such model"`}, false},
	} {
		t.Run(name, func(t *testing.T) {
			runSpec := warmedSpec(test.endpoint, 40)
			sink := &collectingSink{}
			result, err := runAll(t, prepare(t, Options{}, runSpec), runSpec, sink)
			if err == nil || errors.Is(err, engine.ErrTargetUnreachable) != test.isUnreachable {
				t.Fatalf("err = %v, want unreachable %v", err, test.isUnreachable)
			}
			for _, want := range test.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("err = %v, want %q", err, want)
				}
			}
			rows := sink.snapshot()
			if len(rows) < minimumWarmupVerdict || stageRows(rows) != 0 || len(result.Windows) != 1 {
				t.Errorf("%d rows, %d of a stage, %d windows: want the warmup's only", len(rows), stageRows(rows), len(result.Windows))
			}
		})
	}
}

// Anything short of every request failing leaves the run as it was.
func TestATargetThatMayAnswerGetsItsLadder(t *testing.T) {
	var served atomic.Int64
	oneAnswer := platformServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if served.Add(1) == 3 {
			usageHandler(0).ServeHTTP(w, r)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	brokenStream := platformServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = io.WriteString(w, "{") // 200, then cut short
	}))
	var arrived atomic.Int64
	slowLast := platformServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if arrived.Add(1) > 15 { // still in flight when warmup ends, after the others failed
			usageHandler(300*time.Millisecond).ServeHTTP(w, r)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	for name, test := range map[string]struct {
		endpoint string
		rate     float64
		options  Options
	}{
		"one request answered":          {oneAnswer, 40, Options{}},
		"answers whose bodies are cut":  {brokenStream, 40, Options{}},
		"an answer still on its way":    {slowLast, 40, Options{}},
		"too few requests to say":       {refusing(t), 10, Options{}},
		"one shard sees only its share": {refusing(t), 80, Options{ShardCount: 2}},
	} {
		t.Run(name, func(t *testing.T) {
			runSpec := warmedSpec(test.endpoint, test.rate)
			sink := &collectingSink{}
			result, err := runAll(t, prepare(t, test.options, runSpec), runSpec, sink)
			if err != nil || stageRows(sink.snapshot()) == 0 {
				t.Fatalf("err = %v, %d stage rows", err, stageRows(sink.snapshot()))
			}
			if len(result.Windows) != 2 || !result.Windows[0].End.Equal(result.Windows[1].Start) {
				t.Errorf("windows %+v, want warmup then stage, touching", result.Windows)
			}
		})
	}
}

// A target that hangs has not failed yet: the run goes on, as it would have.
func TestAHangingTargetIsNotJudgedInWarmup(t *testing.T) {
	release := make(chan struct{})
	endpoint := platformServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
		usageHandler(0).ServeHTTP(w, r)
	}))
	time.AfterFunc(800*time.Millisecond, func() { close(release) })
	runSpec := warmedSpec(endpoint, 40)
	sink := &collectingSink{}
	if _, err := runAll(t, prepare(t, Options{}, runSpec), runSpec, sink); err != nil || stageRows(sink.snapshot()) == 0 {
		t.Fatalf("err = %v, %d stage rows", err, stageRows(sink.snapshot()))
	}
}

// Priming comes after the verdict, so a dead target is not primed either.
func TestADeadTargetIsNotPrimed(t *testing.T) {
	runSpec := warmedSpec(refusing(t), 40)
	runSpec.Engine.Type = spec.EngineTypeLoadgen
	runSpec.Workload.Dataset.SharedPrefix = &spec.SharedPrefix{Groups: 4, Tokens: 8}
	e := prepare(t, Options{}, runSpec)
	if _, err := runAll(t, e, runSpec, &collectingSink{}); !errors.Is(err, engine.ErrTargetUnreachable) {
		t.Fatalf("err = %v", err)
	}
	if _, _, ran := e.PrimeOutcome(); ran {
		t.Error("the prime phase ran")
	}
}
