package analyze

import (
	"math"
	"testing"
	"time"

	"github.com/servtuner/servtuner/bench/internal/analyze/input"
)

// phaseSeries is a cumulative histogram sum and count over a 60s stage, with
// requests finishing at perSecond and each phase taking meanSeconds, sampled
// every 5s from 5s before the stage.
func phaseSeries(start time.Time, perSecond, meanSeconds float64) (sums, counts []input.Sample) {
	for second := -5; second <= 60; second += 5 {
		finished := max(float64(second), 0) * perSecond
		at := start.Add(time.Duration(second) * time.Second)
		sums = append(sums, input.Sample{At: at, Value: finished * meanSeconds})
		counts = append(counts, input.Sample{At: at, Value: finished})
	}
	return sums, counts
}

// TestResponseTimeSplitAddsUpToTheClientsMean: the three server means come from
// each histogram's increase in the stage, and other is what the client saw
// beyond them.
func TestResponseTimeSplitAddsUpToTheClientsMean(t *testing.T) {
	start := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	stage := input.Stage{Index: 0, Start: start, End: start.Add(time.Minute)}
	signals := input.MapSignals{}
	for _, phase := range []struct {
		sum, count input.Signal
		mean       float64
	}{
		{input.VLLMQueueSecondsSum, input.VLLMQueueCount, 0.05},
		{input.VLLMPrefillSecondsSum, input.VLLMPrefillCount, 0.20},
		{input.VLLMDecodeSecondsSum, input.VLLMDecodeCount, 0.60},
	} {
		signals[phase.sum], signals[phase.count] = phaseSeries(start, 10, phase.mean)
	}
	split, err := responseTimeSplit(signals, stage, 0.90)
	if err != nil || split == nil {
		t.Fatalf("split %+v, err %v", split, err)
	}
	near := func(got, want float64) bool { return math.Abs(got-want) < 1e-9 }
	if !near(split.QueueMeanSeconds, 0.05) || !near(split.PrefillMeanSeconds, 0.20) || !near(split.DecodeMeanSeconds, 0.60) ||
		!near(split.OtherMeanSeconds, 0.05) || split.E2EMeanSeconds != 0.90 {
		t.Errorf("split %+v, want 0.05 + 0.20 + 0.60 and 0.05 other of 0.90", split)
	}
}

// TestNoSplitWithoutEveryPhase: a target that does not report all three
// phases (not vLLM), or a stage with no successful request, has no split.
func TestNoSplitWithoutEveryPhase(t *testing.T) {
	start := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	stage := input.Stage{Index: 0, Start: start, End: start.Add(time.Minute)}
	partial := input.MapSignals{}
	partial[input.VLLMQueueSecondsSum], partial[input.VLLMQueueCount] = phaseSeries(start, 10, 0.05)
	if split, err := responseTimeSplit(partial, stage, 0.9); err != nil || split != nil {
		t.Errorf("queue only: %+v, %v", split, err)
	}
	if split, err := responseTimeSplit(input.NoSignals{}, stage, 0); err != nil || split != nil {
		t.Errorf("no requests: %+v, %v", split, err)
	}
}
