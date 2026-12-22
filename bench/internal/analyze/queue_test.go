package analyze_test

import (
	"math"
	"testing"

	"github.com/servtuner/servtuner/bench/internal/analyze"
	"github.com/servtuner/servtuner/bench/internal/analyze/analyzetest"
)

// queueNodes are the derivation values of a scenario's recommendations, by node id.
func queueNodes(t *testing.T, scenario analyzetest.Scenario) map[string]float64 {
	t.Helper()
	run, err := scenario.Run()
	if err != nil {
		t.Fatal(err)
	}
	analysis, err := analyze.Analyze(run)
	if err != nil {
		t.Fatal(err)
	}
	outputs, err := analyze.Recommend(run, analysis)
	if err != nil {
		t.Fatal(err)
	}
	nodes := map[string]float64{}
	for _, node := range outputs.Recommendations.Derivation.Nodes {
		nodes[node.Id] = node.Value
	}
	return nodes
}

// Every Bifrost instance has its own workers and queue, so with two ready
// replicas the 80 RPS of the operating stage are 40 for the C and B of each.
func TestTheQueueingModelIsPerReplica(t *testing.T) {
	nodes := queueNodes(t, analyzetest.ScenarioNamed("bifrost-concurrency-bound"))
	if nodes["queue.lambda"] != 40 || nodes["queue.arrivals_p99"] != 40 {
		t.Errorf("λ = %v and p99 arrivals = %v, want one replica's 40", nodes["queue.lambda"], nodes["queue.arrivals_p99"])
	}
	// The fleet's p99 in flight is 12 on a mean of 10.4: a replica's is
	// 5.2 + 1.6 ÷ √2 = 6.3, and C a whole number.
	if nodes["queue.C"] != 7 {
		t.Errorf("C = %v, want one replica's 7", nodes["queue.C"])
	}
}

// The scenario streams, its TTFT a quarter of its end-to-end time: C slots mean
// four times as many requests in flight for the memory check.
func TestTheMemoryCheckReadsTheWholeRequestOfTheRun(t *testing.T) {
	nodes := queueNodes(t, analyzetest.ScenarioNamed("bifrost-concurrency-bound"))
	if ratio := nodes["queue.L_C"] / nodes["queue.C"]; math.Abs(ratio-4) > 0.05 {
		t.Errorf("requests in flight at C = %v for C = %v, want four times", nodes["queue.L_C"], nodes["queue.C"])
	}
}
