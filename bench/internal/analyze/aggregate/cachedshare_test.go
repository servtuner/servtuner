package aggregate

import (
	"testing"
	"time"

	"github.com/servtuner/servtuner/bench/internal/analyze/input"
	"github.com/servtuner/servtuner/bench/internal/engine"
	"github.com/servtuner/servtuner/bench/internal/spec"
)

// cachedRow is a successful request of input tokens of which cached were served
// from cache.
func cachedRow(ttft, e2e float64, input, cached int64) engine.RequestRow {
	request := row(ttft, e2e, 200)
	request.InputTokens, request.CachedInputTokens = &input, &cached
	return request
}

// TestLatencyByCachedShareGroupsRequests: requests are grouped none (0), some
// (under half) and most (half or more) of the prompt cached, in that order,
// each with its count, TTFT and end-to-end time; failed requests and requests
// whose server did not report cached tokens are left out, and an empty group
// is omitted.
func TestLatencyByCachedShareGroupsRequests(t *testing.T) {
	var rows []engine.RequestRow
	for range 100 { // p50 needs 100 samples (Rule A)
		rows = append(rows,
			cachedRow(0.40, 1.4, 2000, 32),   // none: the shared lead only
			cachedRow(0.10, 1.1, 2000, 1536), // most: 0.77
			cachedRow(0.12, 1.1, 2000, 1000), // most: exactly half
		)
	}
	rows = append(rows, cachedRow(0.30, 1.3, 2000, 256)) // some: 0.13
	rows = append(rows, cachedRow(0.20, 0.3, 60, 64))    // none: under the floor, though over half a short prompt
	failed := cachedRow(9, 9, 2000, 0)
	failed.Status = 503
	unreported := row(5, 5, 200) // no cached_input_tokens
	rows = append(rows, failed, unreported)

	stage := input.Stage{Index: 1, OfferedRPS: 1, Start: testStart, End: testStart.Add(400 * time.Second)}
	groups := AggregateStage(StageInput{RunID: "run", Stage: stage, Rows: rows}).Aggregate.LatencyByCachedShare
	want := []struct {
		share    spec.CachedShareLatencyShare
		requests int
	}{{spec.CachedShareLatencyShareNone, 101}, {spec.CachedShareLatencyShareSome, 1}, {spec.CachedShareLatencyShareMost, 200}}
	if len(groups) != len(want) {
		t.Fatalf("groups %+v", groups)
	}
	for i, group := range groups {
		if group.Share != want[i].share || group.Requests != want[i].requests {
			t.Errorf("group %d = %s with %d requests, want %s with %d", i, group.Share, group.Requests, want[i].share, want[i].requests)
		}
	}
	none, most := groups[0], groups[2]
	if most.MeanInputTokens != 2000 || most.MeanCachedInputTokens != (1536+1000)/2 {
		t.Errorf("most means: %v input, %v cached", most.MeanInputTokens, most.MeanCachedInputTokens)
	}
	if none.Ttft == nil || most.Ttft == nil || *none.Ttft.P50Seconds.Value != 0.40 || *most.Ttft.P50Seconds.Value != 0.10 {
		t.Errorf("TTFT p50: none %+v, most %+v", none.Ttft, most.Ttft)
	}
	if *none.E2E.P50Seconds.Value != 1.4 || *most.E2E.P50Seconds.Value != 1.1 {
		t.Errorf("E2E p50: none %+v, most %+v", none.E2E, most.E2E)
	}
	// One request is too few for a percentile: it says so, as every summary does.
	if some := groups[1]; some.Ttft == nil || some.Ttft.P50Seconds.Value != nil || some.Ttft.P50Seconds.InsufficientSamplesReason == nil {
		t.Errorf("a one-request group's p50: %+v", some.Ttft)
	}

	// A stage whose server reported no cached tokens has no groups.
	if groups := AggregateStage(StageInput{RunID: "run", Stage: stage, Rows: []engine.RequestRow{row(0.1, 1, 200)}}).Aggregate.LatencyByCachedShare; groups != nil {
		t.Errorf("groups without cached tokens: %+v", groups)
	}
}

// TestCachedShareOf: the floor and the half-way boundary; a request without input tokens, or whose
// server did not report cached tokens, has no share.
func TestCachedShareOf(t *testing.T) {
	for _, c := range []struct {
		input, cached int64
		want          spec.CachedShareLatencyShare
	}{{2000, 64, spec.CachedShareLatencyShareNone}, {2000, 65, spec.CachedShareLatencyShareSome}, {2000, 999, spec.CachedShareLatencyShareSome}, {2000, 1000, spec.CachedShareLatencyShareMost}, {100, 120, spec.CachedShareLatencyShareMost}} {
		if got, _ := CachedShareOf(engine.RequestRow{InputTokens: &c.input, CachedInputTokens: &c.cached}); got != c.want {
			t.Errorf("%d of %d cached: %s, want %s", c.cached, c.input, got, c.want)
		}
	}
	zero, cached := int64(0), int64(5)
	if _, known := CachedShareOf(engine.RequestRow{InputTokens: &zero, CachedInputTokens: &cached}); known {
		t.Error("a share of no input tokens")
	}
	if _, known := CachedShareOf(engine.RequestRow{CachedInputTokens: &cached}); known {
		t.Error("a share without input tokens")
	}
}
