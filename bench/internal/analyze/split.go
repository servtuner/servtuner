package analyze

import (
	"github.com/servtuner/servtuner/bench/internal/analyze/aggregate"
	"github.com/servtuner/servtuner/bench/internal/analyze/input"
	"github.com/servtuner/servtuner/bench/internal/spec"
)

// responseTimeSplit is where a stage's mean end-to-end time went: vLLM's mean
// queue, prefill and decode times in the stage (each histogram's sum over its
// count) and the rest of the client's mean, which is the network, tokenization,
// any router and the HTTP server. Means add up where percentiles do not, so two
// runs' splits attribute a change in mean end-to-end time to each part. Nil when
// the client measured no successful request or the target did not report all
// three phases in the stage.
func responseTimeSplit(series input.SignalSource, stage input.Stage, meanE2ESeconds float64) (*spec.ResponseTimeSplit, error) {
	if meanE2ESeconds <= 0 {
		return nil, nil
	}
	split := spec.ResponseTimeSplit{E2EMeanSeconds: meanE2ESeconds}
	for _, phase := range []struct {
		sum, count input.Signal
		into       *float64
	}{
		{input.VLLMQueueSecondsSum, input.VLLMQueueCount, &split.QueueMeanSeconds},
		{input.VLLMPrefillSecondsSum, input.VLLMPrefillCount, &split.PrefillMeanSeconds},
		{input.VLLMDecodeSecondsSum, input.VLLMDecodeCount, &split.DecodeMeanSeconds},
	} {
		mean, ok, err := phaseMean(series, phase.sum, phase.count, stage)
		if err != nil || !ok {
			return nil, err
		}
		*phase.into = mean
	}
	split.OtherMeanSeconds = meanE2ESeconds - split.QueueMeanSeconds - split.PrefillMeanSeconds - split.DecodeMeanSeconds
	return &split, nil
}

// phaseMean is a histogram's mean in the stage: the increase of its sum over
// the increase of its count, so the requests that finished in the stage.
func phaseMean(series input.SignalSource, sum, count input.Signal, stage input.Stage) (float64, bool, error) {
	sums, foundSum, err := series.Signal(sum)
	if err != nil || !foundSum {
		return 0, false, err
	}
	counts, foundCount, err := series.Signal(count)
	if err != nil || !foundCount {
		return 0, false, err
	}
	total, hasTotal := aggregate.CounterIncrease(sums, stage.Start, stage.End)
	finished, hasFinished := aggregate.CounterIncrease(counts, stage.Start, stage.End)
	if !hasTotal || !hasFinished || finished <= 0 {
		return 0, false, nil
	}
	return total / finished, true, nil
}
