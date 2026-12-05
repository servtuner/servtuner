package analyze

import (
	"math"
	"time"

	"github.com/servtuner/servtuner/bench/internal/analyze/aggregate"
	"github.com/servtuner/servtuner/bench/internal/analyze/input"
	"github.com/servtuner/servtuner/bench/internal/spec"
)

// splitCountTolerance is how far the requests vLLM finished in the trimmed
// window may stray from the client's successful requests scaled to that window
// before the two are not the same population: aborted requests (client
// timeouts), a router answering some requests itself, or other traffic on the
// server would put server time the client never waited for, or the reverse,
// into other. Wide, because a stage's edges move a few requests either way.
const splitCountTolerance = 0.25

// splitStage is what responseTimeSplit reads of one stage.
type splitStage struct {
	Window   input.Stage
	Interval time.Duration
	// MeanE2ESeconds and Successes are the client's: the mean end-to-end time
	// of the stage's successful requests, and how many there were.
	MeanE2ESeconds float64
	Successes      int
}

// responseTimeSplit is where a stage's mean end-to-end time went: vLLM's mean
// queue, prefill and decode times (each histogram's sum over its count) and the
// rest of the client's mean, which is the network, tokenization, any router and
// the HTTP server. Means add up where percentiles do not, so two runs' splits
// attribute a change in mean end-to-end time to each part.
//
// The client groups requests by when they were scheduled, the counters by when
// they finished, so the window is trimmed by one mean end-to-end time at each
// end, as every derived server statistic is (aggregate.TrimWindow). Nil when the
// client measured no successful request, the trim leaves nothing, the target did
// not report all three phases, or the server finished a different number of
// requests than the client saw succeed (splitCountTolerance).
func responseTimeSplit(series input.SignalSource, stage splitStage) (*spec.ResponseTimeSplit, error) {
	if stage.MeanE2ESeconds <= 0 || stage.Successes <= 0 {
		return nil, nil
	}
	meanE2E := time.Duration(stage.MeanE2ESeconds * float64(time.Second))
	start, end, ok := aggregate.TrimWindow(stage.Window, aggregate.Derived, stage.Interval, meanE2E)
	if !ok {
		return nil, nil
	}
	split := spec.ResponseTimeSplit{E2EMeanSeconds: stage.MeanE2ESeconds}
	var finished, prefillSeconds float64
	for _, phase := range []struct {
		sum, count input.Signal
		into       *float64
	}{
		{input.VLLMQueueSecondsSum, input.VLLMQueueCount, &split.QueueMeanSeconds},
		{input.VLLMPrefillSecondsSum, input.VLLMPrefillCount, &split.PrefillMeanSeconds},
		{input.VLLMDecodeSecondsSum, input.VLLMDecodeCount, &split.DecodeMeanSeconds},
	} {
		mean, count, ok, err := phaseMean(series, phase.sum, phase.count, start, end)
		if err != nil || !ok {
			return nil, err
		}
		*phase.into, finished = mean, count
		if phase.into == &split.PrefillMeanSeconds {
			prefillSeconds = mean * count
		}
	}
	expected := float64(stage.Successes) * end.Sub(start).Seconds() / stage.Window.Duration().Seconds()
	if math.Abs(finished-expected) > splitCountTolerance*expected {
		return nil, nil
	}
	split.OtherMeanSeconds = stage.MeanE2ESeconds - split.QueueMeanSeconds - split.PrefillMeanSeconds - split.DecodeMeanSeconds
	computed, found, err := series.Signal(input.PromptTokensComputed)
	if err != nil {
		return nil, err
	}
	// The counter is read like the histogram's sum (CounterIncrease, the same window), so the
	// two cover the same requests.
	if tokens, ok := aggregate.CounterIncrease(computed, start, end); found && ok && tokens > 0 && prefillSeconds > 0 {
		speed := tokens / prefillSeconds
		split.PrefillTokensPerSecond = &speed
	}
	return &split, nil
}

// phaseMean is a histogram's mean in [start, end): the increase of its sum over
// the increase of its count, with that count.
func phaseMean(series input.SignalSource, sum, count input.Signal, start, end time.Time) (mean, finished float64, ok bool, err error) {
	sums, foundSum, err := series.Signal(sum)
	if err != nil || !foundSum {
		return 0, 0, false, err
	}
	counts, foundCount, err := series.Signal(count)
	if err != nil || !foundCount {
		return 0, 0, false, err
	}
	total, hasTotal := aggregate.CounterIncrease(sums, start, end)
	finished, hasFinished := aggregate.CounterIncrease(counts, start, end)
	if !hasTotal || !hasFinished || finished <= 0 {
		return 0, 0, false, nil
	}
	return total / finished, finished, true, nil
}
