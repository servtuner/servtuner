package analyze

import (
	"testing"
	"time"

	"github.com/servtuner/servtuner/bench/internal/analyze/input"
)

var splitStart = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

// phaseSignals are vLLM's three phase histograms for a server finishing
// perSecond requests, each phase taking its mean, sampled every 5s from 5s
// before a 60s stage.
func phaseSignals(perSecond, queue, prefill, decode float64) input.MapSignals {
	signals := input.MapSignals{}
	for _, phase := range []struct {
		sum, count input.Signal
		mean       float64
	}{
		{input.VLLMQueueSecondsSum, input.VLLMQueueCount, queue},
		{input.VLLMPrefillSecondsSum, input.VLLMPrefillCount, prefill},
		{input.VLLMDecodeSecondsSum, input.VLLMDecodeCount, decode},
	} {
		for second := -5; second <= 60; second += 5 {
			finished := max(float64(second), 0) * perSecond
			at := splitStart.Add(time.Duration(second) * time.Second)
			signals[phase.sum] = append(signals[phase.sum], input.Sample{At: at, Value: finished * phase.mean})
			signals[phase.count] = append(signals[phase.count], input.Sample{At: at, Value: finished})
		}
	}
	return signals
}

// splitStageOf is a 60s stage whose client saw successes requests succeed with
// a mean end-to-end time of meanE2E.
func splitStageOf(meanE2E float64, successes int) splitStage {
	return splitStage{
		Window: input.Stage{Index: 0, Start: splitStart, End: splitStart.Add(time.Minute)}, Interval: 5 * time.Second,
		MeanE2ESeconds: meanE2E, Successes: successes,
	}
}

// TestResponseTimeSplitAddsUpToTheClientsMean: the three server means come from
// each histogram's increase in the trimmed window, and other is what the client
// saw beyond them.
func TestResponseTimeSplitAddsUpToTheClientsMean(t *testing.T) {
	split, err := responseTimeSplit(phaseSignals(10, 0.05, 0.20, 0.60), splitStageOf(0.90, 600))
	if err != nil || split == nil {
		t.Fatalf("split %+v, err %v", split, err)
	}
	if !near(split.QueueMeanSeconds, 0.05) || !near(split.PrefillMeanSeconds, 0.20) || !near(split.DecodeMeanSeconds, 0.60) ||
		!near(split.OtherMeanSeconds, 0.05) || split.E2EMeanSeconds != 0.90 {
		t.Errorf("split %+v, want 0.05 + 0.20 + 0.60 and 0.05 other of 0.90", split)
	}
}

// TestOtherMayBeNegative: client and server see different samples of a stage,
// so the client's mean can fall a little below the server's phases.
func TestOtherMayBeNegative(t *testing.T) {
	split, err := responseTimeSplit(phaseSignals(10, 0.05, 0.20, 0.60), splitStageOf(0.80, 600))
	if err != nil || split == nil || !near(split.OtherMeanSeconds, -0.05) {
		t.Fatalf("split %+v, err %v; want other -0.05", split, err)
	}
}

// TestNoSplit: a target that does not report all three phases, a stage with no
// successful request, a stage the trim empties, and a server that finished a
// different population of requests than the client saw succeed.
func TestNoSplit(t *testing.T) {
	partial := phaseSignals(10, 0.05, 0.20, 0.60)
	delete(partial, input.VLLMDecodeSecondsSum)
	for name, testCase := range map[string]struct {
		signals input.SignalSource
		stage   splitStage
	}{
		"decode not reported":        {partial, splitStageOf(0.9, 600)},
		"no successful request":      {phaseSignals(10, 0.05, 0.20, 0.60), splitStageOf(0, 0)},
		"the trim leaves nothing":    {phaseSignals(10, 0.05, 0.20, 0.60), splitStageOf(40, 600)},
		"the server finished double": {phaseSignals(20, 0.05, 0.20, 0.60), splitStageOf(0.9, 600)},
		"no vLLM series":             {input.NoSignals{}, splitStageOf(0.9, 600)},
	} {
		if split, err := responseTimeSplit(testCase.signals, testCase.stage); err != nil || split != nil {
			t.Errorf("%s: split %+v, err %v", name, split, err)
		}
	}
}

// TestPrefillTokensPerSecond: the prompt tokens prefilled on the GPU over the prefill
// histogram's sum in the same window. 10 requests a second of 1,000 computed tokens, each
// prefilled in 0.2s, is 1,000 / 0.2 = 5,000 tokens a second; without the counter there is none.
func TestPrefillTokensPerSecond(t *testing.T) {
	signals := phaseSignals(10, 0.05, 0.20, 0.60)
	for _, sample := range signals[input.VLLMPrefillCount] {
		signals[input.PromptTokensComputed] = append(signals[input.PromptTokensComputed], input.Sample{At: sample.At, Value: sample.Value * 1000})
	}
	split, err := responseTimeSplit(signals, splitStageOf(0.90, 600))
	if err != nil || split == nil || split.PrefillTokensPerSecond == nil || !near(*split.PrefillTokensPerSecond, 5000) {
		t.Fatalf("split %+v, err %v; want 5,000 prefill tokens a second", split, err)
	}
	split, err = responseTimeSplit(phaseSignals(10, 0.05, 0.20, 0.60), splitStageOf(0.90, 600))
	if err != nil || split == nil || split.PrefillTokensPerSecond != nil {
		t.Errorf("without the computed-token counter: %+v, err %v", split, err)
	}
}
