package aggregate

import (
	"math"
	"math/rand/v2"
	"slices"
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

// TestCachedShareChange: mostly cached minus miss, negative when faster, with
// an interval from the 20 batches around it; too few requests, or misses that
// all come before the cached requests so few batches hold both, give the
// reason and no number, and a stage without both groups has no change.
func TestCachedShareChange(t *testing.T) {
	stage := input.Stage{Index: 2, OfferedRPS: 1, Start: testStart, End: testStart.Add(400 * time.Second)}
	changeOf := func(rows []engine.RequestRow) *spec.CachedShareChange {
		return AggregateStage(StageInput{RunID: "run", Stage: stage, Rows: rows}).Aggregate.CachedShareChange
	}
	sentAt := func(request engine.RequestRow, second int) engine.RequestRow {
		request.SentAt = testStart.Add(time.Duration(second) * time.Second)
		return request
	}
	var rows []engine.RequestRow
	for i := range 100 {
		spread := float64(i%10) / 100
		rows = append(rows,
			sentAt(cachedRow(0.40+spread, 1.4+spread, 2000, 32), i),     // miss
			sentAt(cachedRow(0.10+spread/2, 1.2+spread, 2000, 1536), i), // mostly cached: about 300 ms faster to the first token, 200 ms overall
			sentAt(cachedRow(9, 9, 2000, 256), i),                       // partly cached: not in the change
		)
	}
	// Recorded in completion order, not send order: the change sorts them.
	slices.Reverse(rows)
	change := changeOf(rows)
	if change == nil || change.Ttft == nil || change.E2E == nil {
		t.Fatalf("change %+v", change)
	}
	for _, c := range []struct {
		name       string
		difference *spec.GroupDifference
		want       float64
	}{{"ttft", change.Ttft, -0.3 - 0.0225}, {"e2e", change.E2E, -0.2}} {
		d := c.difference
		if d.Value == nil || math.Abs(*d.Value-c.want) > 1e-9 || d.Samples != 100 || d.Batches == nil || *d.Batches != MeanBatches {
			t.Errorf("%s change %+v, want %v from 100 samples in %d batches", c.name, d, c.want, MeanBatches)
			continue
		}
		if !(*d.CiLow <= *d.Value && *d.Value <= *d.CiHigh) || *d.CiHigh-*d.CiLow > 0.05 {
			t.Errorf("%s interval [%v, %v] around %v", c.name, *d.CiLow, *d.CiHigh, *d.Value)
		}
	}
	if ttft := change.Ttft; *ttft.CiHigh-*ttft.CiLow == 0 {
		t.Error("the TTFT change varies from batch to batch, but its interval has no width")
	}

	// 38 requests in the two groups: under two a batch.
	if few := changeOf(rows[len(rows)-57:]).Ttft; few == nil || few.Value != nil || few.InsufficientSamplesReason == nil || few.Samples != 19 {
		t.Errorf("38 requests: %+v", few)
	}
	// Every miss before every mostly cached request: no batch holds both.
	var apart []engine.RequestRow
	for i := range 100 {
		apart = append(apart, sentAt(cachedRow(0.4, 1.4, 2000, 32), i), sentAt(cachedRow(0.1, 1.2, 2000, 1536), 100+i))
	}
	if split := changeOf(apart).E2E; split == nil || split.Value != nil || split.InsufficientSamplesReason == nil || split.Samples != 100 {
		t.Errorf("misses all before the cached requests: %+v", split)
	}

	var cachedOnly []engine.RequestRow
	for _, row := range rows {
		if share, _ := CachedShareOf(row); share != spec.CachedShareLatencyShareNone {
			cachedOnly = append(cachedOnly, row)
		}
	}
	if missing := changeOf(cachedOnly); missing != nil {
		t.Errorf("a change without misses: %+v", missing)
	}
}

// Simulated stages for the coverage test.
const (
	simulatedStages   = 500  // replications: enough for coverage to within about 0.01
	simulatedRequests = 2000 // requests a stage, about a 20 s stage at 100 RPS
	cachedSaving      = 0.2  // seconds the mostly cached requests save: the true change is -cachedSaving
)

// simulatedStage is a stage of misses and mostly cached requests under load.
// Their end-to-end times share an AR(1) queueing term with lag-1
// autocorrelation phi and unit variance, and whether a request is cached
// persists from one request to the next with probability stay, as a
// conversation's later turns come in runs.
func simulatedStage(random *rand.Rand, phi, stay float64) *cachedShares {
	var shares cachedShares
	queue, most := random.NormFloat64(), random.IntN(2) == 0
	for i := range simulatedRequests {
		if i > 0 {
			queue = phi*queue + math.Sqrt(1-phi*phi)*random.NormFloat64()
			if random.Float64() >= stay {
				most = !most
			}
		}
		e2e, cached := 5+queue, int64(32)
		if most {
			e2e, cached = e2e-cachedSaving, 1536
		}
		request := cachedRow(e2e, e2e, 2000, cached)
		request.SentAt = testStart.Add(time.Duration(i) * 10 * time.Millisecond)
		shares.add(request)
	}
	return &shares
}

// independentHalfWidth is the half-width of a normal 95% interval of the
// change that takes every request as independent, as the bootstrap this
// interval replaced did.
func independentHalfWidth(shares *cachedShares) float64 {
	without, with := shares.e2e[spec.CachedShareLatencyShareNone], shares.e2e[spec.CachedShareLatencyShareMost]
	variance := func(values []float64) float64 {
		return math.Pow(StandardDeviation(values, Mean(values)), 2) / float64(len(values))
	}
	return 1.96 * math.Sqrt(variance(without)+variance(with))
}

// TestCachedShareChangeHoldsUnderAutocorrelation: with lag-1 autocorrelation
// 0.8 in the queueing, as neighbouring requests under load have, and cached
// requests in runs, batch means cover the true change about 95% of the time,
// where an interval that takes the requests as independent covers it far
// less often.
func TestCachedShareChangeHoldsUnderAutocorrelation(t *testing.T) {
	random := rand.New(rand.NewPCG(416, 1)) // seeded, so the coverage is the same every run
	var batched, independent, stages int
	for range simulatedStages {
		shares := simulatedStage(random, 0.8, 0.9)
		change := shares.change()
		if change == nil || change.E2E.Value == nil {
			continue
		}
		stages++
		e2e := change.E2E
		if *e2e.CiLow <= -cachedSaving && -cachedSaving <= *e2e.CiHigh {
			batched++
		}
		if math.Abs(*e2e.Value+cachedSaving) <= independentHalfWidth(shares) {
			independent++
		}
	}
	batchedCoverage, independentCoverage := float64(batched)/float64(stages), float64(independent)/float64(stages)
	t.Logf("coverage over %d stages: batch means %.3f, independent %.3f", stages, batchedCoverage, independentCoverage)
	if stages < simulatedStages*9/10 || batchedCoverage < 0.9 || batchedCoverage > 0.99 || independentCoverage > 0.8 {
		t.Errorf("coverage over %d stages: batch means %.3f, want 0.9 to 0.99; independent %.3f, want under 0.8", stages, batchedCoverage, independentCoverage)
	}
}
